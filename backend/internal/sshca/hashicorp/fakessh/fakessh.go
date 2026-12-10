// Package fakessh is a stand-in for a HashiCorp Vault / OpenBao SSH secrets
// engine, for tests (as secretstore/aws/fakeaws is for AWS Secrets Manager).
// It answers over TLS: an AppRole login, a mount's public_key, and
// <mount>/sign/<role> bounded by the role's fields as SC0 item 7 saw both
// products apply them on 2026-12-04/05, refusing with their words, copied
// from the session's records (cronomicon-dev/scratch/item7-*-2026-12-05.txt;
// the unknown role's from Vault's source, which the session did not ask): a ttl over
// max_ttl is refused, not cut; a key id asked of a role without
// allow_user_key_ids is refused; default_extensions are added whenever the
// request names none; algorithm_signer chooses an RSA CA's signature.
package fakessh

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// Role is one role of a mount, with the fields that bound a signature.
type Role struct {
	AllowUserCertificates bool
	AllowedUsers          []string // "*" is any
	MaxTTL                time.Duration
	AllowUserKeyIDs       bool
	AllowedExtensions     []string // "*" is any; nil lets the caller name none
	DefaultExtensions     map[string]string
	AllowedCriticalOpts   []string // empty allows any (as the products do)
	DefaultCriticalOpts   map[string]string
	AlgorithmSigner       string // ssh-rsa, rsa-sha2-256, rsa-sha2-512; "" is rsa-sha2-256
	NotBeforeDuration     time.Duration
	AllowEmptyPrincipals  bool
	// RefusedKeyTypes are the user key types allowed_user_key_lengths leaves
	// out ("ed25519", "ec", "rsa").
	RefusedKeyTypes []string
	// ClockAhead makes the store's clock run ahead of the caller's.
	ClockAhead time.Duration
}

// GoodRole is a role as the manual will give it: it passes Test signing.
func GoodRole(users ...string) Role {
	return Role{
		AllowUserCertificates: true, AllowedUsers: users, MaxTTL: 24 * time.Hour, AllowUserKeyIDs: true,
		AllowedExtensions: []string{"permit-pty"}, AllowedCriticalOpts: []string{"source-address"},
		AlgorithmSigner: "rsa-sha2-512", NotBeforeDuration: 30 * time.Second,
	}
}

// Mount is one SSH engine mount: its CA and roles.
type Mount struct {
	CA    ssh.Signer
	Roles map[string]Role
	// SerialOverride, when set, is answered as serial_number in place of the
	// certificate's (a store whose record disagrees with what it signed).
	SerialOverride string
}

// Server is a running fake.
type Server struct {
	*httptest.Server
	mu       sync.Mutex
	roleID   string
	secretID string
	mounts   map[string]*Mount
	// Requests are "METHOD path" in the order received.
	Requests []string
}

// New starts a fake that accepts the AppRole roleID / secretID. Close it.
func New(roleID, secretID string) *Server {
	s := &Server{roleID: roleID, secretID: secretID, mounts: map[string]*Mount{}}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(s.serve))
	return s
}

// CAPEM is the fake's TLS certificate, for a connection's CA bundle.
func (s *Server) CAPEM() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}))
}

// SetMount adds or replaces a mount (a CA replaced under Cronomicon, as
// OpenBao's second config/ca does, is a SetMount with another CA).
func (s *Server) SetMount(path string, m *Mount) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mounts[path] = m
}

// Mutate changes a mount's roles under the lock.
func (s *Server) Mutate(path string, f func(*Mount)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s.mounts[path])
}

// Calls returns the requests received so far.
func (s *Server) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.Requests)
}

const token = "fake-token"

func fail(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string][]string{"errors": {msg}})
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Requests = append(s.Requests, r.Method+" "+r.URL.Path)
	path := strings.TrimPrefix(r.URL.Path, "/v1/")
	switch {
	case r.Method == http.MethodPost && path == "auth/approle/login":
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["role_id"] != s.roleID || body["secret_id"] != s.secretID {
			fail(w, http.StatusBadRequest, "invalid role or secret ID")
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"auth": map[string]any{"client_token": token, "lease_duration": 3600}})
	case r.Method == http.MethodGet && path == "sys/health":
		_, _ = w.Write([]byte(`{"initialized":true,"sealed":false}`))
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/public_key"):
		m := s.mounts[strings.TrimSuffix(path, "/public_key")]
		if m == nil {
			fail(w, http.StatusNotFound, "no handler for route")
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write(ssh.MarshalAuthorizedKey(m.CA.PublicKey()))
	case r.Method == http.MethodPost && strings.Contains(path, "/sign/"):
		if r.Header.Get("X-Vault-Token") != token {
			fail(w, http.StatusForbidden, "permission denied")
			return
		}
		i := strings.LastIndex(path, "/sign/")
		m := s.mounts[path[:i]]
		if m == nil {
			fail(w, http.StatusNotFound, "no handler for route")
			return
		}
		role, ok := m.Roles[path[i+len("/sign/"):]]
		if !ok {
			fail(w, http.StatusBadRequest, "Unknown role: "+path[i+len("/sign/"):])
			return
		}
		s.sign(w, r, m, role)
	default:
		fail(w, http.StatusNotFound, "no handler for route")
	}
}

type signBody struct {
	PublicKey       string            `json:"public_key"`
	TTL             string            `json:"ttl"`
	ValidPrincipals string            `json:"valid_principals"`
	CertType        string            `json:"cert_type"`
	KeyID           string            `json:"key_id"`
	CriticalOptions map[string]string `json:"critical_options"`
	Extensions      map[string]string `json:"extensions"`
}

func (s *Server) sign(w http.ResponseWriter, r *http.Request, m *Mount, role Role) {
	var b signBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		fail(w, http.StatusBadRequest, "bad body")
		return
	}
	if b.CertType != "" && b.CertType != "user" || !role.AllowUserCertificates {
		fail(w, http.StatusBadRequest, "cert_type 'user' is not allowed by role")
		return
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(b.PublicKey))
	if err != nil {
		fail(w, http.StatusBadRequest, "failed to parse public_key as SSH key")
		return
	}
	keyType := map[string]string{ssh.KeyAlgoED25519: "ed25519", ssh.KeyAlgoECDSA256: "ec", ssh.KeyAlgoECDSA384: "ec",
		ssh.KeyAlgoECDSA521: "ec", ssh.KeyAlgoRSA: "rsa"}[pub.Type()]
	if slices.Contains(role.RefusedKeyTypes, keyType) {
		fail(w, http.StatusBadRequest, fmt.Sprintf("public_key failed to meet the key requirements: key of type %s is not allowed", keyType))
		return
	}
	ttl, err := time.ParseDuration(b.TTL)
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid ttl")
		return
	}
	if role.MaxTTL > 0 && ttl > role.MaxTTL {
		fail(w, http.StatusBadRequest, fmt.Sprintf("ttl is larger than maximum allowed %d", int64(role.MaxTTL/time.Second)))
		return
	}
	var principals []string
	if b.ValidPrincipals != "" {
		principals = strings.Split(b.ValidPrincipals, ",")
	}
	if len(principals) == 0 && !role.AllowEmptyPrincipals {
		fail(w, http.StatusBadRequest, "empty valid principals not allowed by role")
		return
	}
	for _, p := range principals {
		if !slices.Contains(role.AllowedUsers, "*") && !slices.Contains(role.AllowedUsers, p) {
			fail(w, http.StatusBadRequest, fmt.Sprintf("%s is not a valid value for valid_principals", p))
			return
		}
	}
	keyID := "vault-approle-" + strconv.Itoa(len(s.Requests))
	if b.KeyID != "" {
		if !role.AllowUserKeyIDs {
			fail(w, http.StatusBadRequest, "setting key_id is not allowed by role")
			return
		}
		keyID = b.KeyID
	}
	ext := map[string]string{}
	if len(b.Extensions) == 0 {
		for k, v := range role.DefaultExtensions {
			ext[k] = v
		}
	} else {
		for k, v := range b.Extensions {
			if !slices.Contains(role.AllowedExtensions, "*") && !slices.Contains(role.AllowedExtensions, k) {
				fail(w, http.StatusBadRequest, fmt.Sprintf("extensions [%s] are not on allowed list", k))
				return
			}
			ext[k] = v
		}
	}
	crit := map[string]string{}
	if len(b.CriticalOptions) == 0 {
		for k, v := range role.DefaultCriticalOpts {
			crit[k] = v
		}
	} else {
		for k, v := range b.CriticalOptions {
			if len(role.AllowedCriticalOpts) > 0 && !slices.Contains(role.AllowedCriticalOpts, k) {
				fail(w, http.StatusBadRequest, fmt.Sprintf("critical options not on allowed list: [%s]", k))
				return
			}
			crit[k] = v
		}
	}
	now := time.Now().Add(role.ClockAhead)
	var sb [8]byte
	_, _ = rand.Read(sb[:])
	cert := &ssh.Certificate{
		Key: pub, Serial: binary.BigEndian.Uint64(sb[:]), CertType: ssh.UserCert, KeyId: keyID,
		ValidPrincipals: principals,
		ValidAfter:      uint64(now.Add(-role.NotBeforeDuration).Unix()),
		ValidBefore:     uint64(now.Add(ttl).Unix()),
		Permissions:     ssh.Permissions{CriticalOptions: crit, Extensions: ext},
	}
	signer := m.CA
	if signer.PublicKey().Type() == ssh.KeyAlgoRSA {
		alg := role.AlgorithmSigner
		if alg == "" || alg == "default" {
			alg = ssh.KeyAlgoRSASHA256
		}
		signer, err = ssh.NewSignerWithAlgorithms(m.CA.(ssh.AlgorithmSigner), []string{alg})
		if err != nil {
			fail(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if err := cert.SignCert(rand.Reader, signer); err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	serial := strconv.FormatUint(cert.Serial, 16)
	if m.SerialOverride != "" {
		serial = m.SerialOverride
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{
		"serial_number": serial,
		"signed_key":    string(ssh.MarshalAuthorizedKey(cert)),
	}})
}

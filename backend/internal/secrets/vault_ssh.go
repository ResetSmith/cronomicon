package secrets

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// SSHSigner is the optional interface of a store client that can sign SSH
// certificates with its SSH secrets engine (2.5.8 SC-5). Signing is the one
// write a secret store client makes, and the one recorded exception to 2.5.5's
// read-only stores: VaultClient still has no Write, and a test pins the set
// of requests the HashiCorp client sends that are not GETs (its login, and a
// sign for each of an agency's issuer rows). Cronomicon never creates,
// rotates or deletes a CA in the store.
type SSHSigner interface {
	// SignSSH asks <mount>/sign/<role> to sign a user certificate.
	SignSSH(ctx context.Context, mount, role string, req SSHSignRequest) (SSHSignResponse, error)
	// SSHCAPublicKey reads <mount>/public_key: the mount's CA public key, in
	// authorized-keys form. Unauthenticated in both products.
	SSHCAPublicKey(ctx context.Context, mount string) (string, error)
}

// SSHSignRequest is the sign endpoint's request, as both products read it
// (SC0 item 7): there is no "valid from" or "valid until", only a lifetime;
// the role's not_before_duration sets the start.
type SSHSignRequest struct {
	PublicKey       string            // authorized-keys form
	TTL             time.Duration     // whole seconds
	ValidPrincipals []string          // never empty: an empty list is the widest (SC-6)
	KeyID           string            // always asked (question 259)
	Extensions      map[string]string // names with empty values
	CriticalOptions map[string]string
}

// SSHSignResponse is what the store answered: the certificate and its serial
// as the store writes it (hexadecimal, SC-6).
type SSHSignResponse struct {
	SignedKey    string
	SerialNumber string
}

// ErrStoreRefused wraps a 4xx answer from the store: the store's own words
// follow, which Test signing turns into a finding (SC0 item 7).
var ErrStoreRefused = errors.New("the store refused")

// A mount is one or more path segments, a role one segment, each of letters,
// digits, '.', '_' and '-', never '.' or '..': they are placed in a URL path.
var (
	sshMountRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*$`)
	sshRoleRE  = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
)

// ValidSSHMount refuses a mount that is not a plain path.
func ValidSSHMount(mount string) error {
	if !sshMountRE.MatchString(mount) {
		return fmt.Errorf("the mount %q is not a path of letters, digits, '.', '_' and '-'", mount)
	}
	for _, seg := range strings.Split(mount, "/") {
		if seg == "." || seg == ".." {
			return fmt.Errorf("the mount %q has a '.' or '..' segment", mount)
		}
	}
	if strings.HasPrefix(mount, "sys/") || mount == "sys" || strings.HasPrefix(mount, "auth/") || mount == "auth" {
		return fmt.Errorf("the mount %q is not a secrets engine", mount)
	}
	return nil
}

// ValidSSHRole refuses a role that is not one plain path segment.
func ValidSSHRole(role string) error {
	if !sshRoleRE.MatchString(role) || role == "." || role == ".." {
		return fmt.Errorf("the role %q is not a name of letters, digits, '.', '_' and '-'", role)
	}
	return nil
}

// SignSSH signs through the engine. It is sent once, never retried: a retry
// after a lost answer would sign a second certificate the server never sees.
func (v *httpVaultClient) SignSSH(ctx context.Context, mount, role string, req SSHSignRequest) (SSHSignResponse, error) {
	if err := ValidSSHMount(mount); err != nil {
		return SSHSignResponse{}, err
	}
	if err := ValidSSHRole(role); err != nil {
		return SSHSignResponse{}, err
	}
	if len(req.ValidPrincipals) == 0 || req.KeyID == "" || req.TTL < time.Second {
		return SSHSignResponse{}, errors.New("vault ssh sign: a request names its principals, its key id and a lifetime")
	}
	token, err := v.ensureToken()
	if err != nil {
		return SSHSignResponse{}, err
	}
	ext := req.Extensions
	if ext == nil {
		ext = map[string]string{}
	}
	crit := req.CriticalOptions
	if crit == nil {
		crit = map[string]string{}
	}
	body := map[string]any{
		"public_key":       req.PublicKey,
		"cert_type":        "user",
		"ttl":              fmt.Sprintf("%ds", int64(req.TTL/time.Second)),
		"valid_principals": strings.Join(req.ValidPrincipals, ","),
		"key_id":           req.KeyID,
		"extensions":       ext,
		"critical_options": crit,
	}
	var out struct {
		Data struct {
			SerialNumber string `json:"serial_number"`
			SignedKey    string `json:"signed_key"`
		} `json:"data"`
	}
	path := "/v1/" + mount + "/sign/" + role
	payload, err := jsonBody(body)
	if err != nil {
		return SSHSignResponse{}, err
	}
	if err := ctx.Err(); err != nil {
		return SSHSignResponse{}, err
	}
	if _, err := v.doOnceCtx(ctx, http.MethodPost, path, token, payload, true, &out); err != nil {
		if isClientRefusal(err) {
			return SSHSignResponse{}, fmt.Errorf("%w: %w", ErrStoreRefused, err)
		}
		return SSHSignResponse{}, err
	}
	if out.Data.SignedKey == "" {
		return SSHSignResponse{}, fmt.Errorf("vault ssh sign: %s answered no signed_key", path)
	}
	return SSHSignResponse{SignedKey: strings.TrimSpace(out.Data.SignedKey), SerialNumber: out.Data.SerialNumber}, nil
}

// SSHCAPublicKey reads the mount's CA public key. No token is sent: the
// endpoint is unauthenticated, and the policy SC0 item 7 gives the AppRole
// names nothing to read.
func (v *httpVaultClient) SSHCAPublicKey(ctx context.Context, mount string) (string, error) {
	if err := ValidSSHMount(mount); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.addr+"/v1/"+mount+"/public_key", nil)
	if err != nil {
		return "", err
	}
	if v.namespace != "" {
		req.Header.Set("X-Vault-Namespace", v.namespace)
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("vault unavailable: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("vault GET /v1/%s/public_key: status %d: %s", mount, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return strings.TrimSpace(string(b)), nil
}

// isClientRefusal reports whether a doOnce error is a 4xx other than 429.
func isClientRefusal(err error) bool {
	var se *statusError
	return errors.As(err, &se) && se.code >= 400 && se.code < 500 && se.code != http.StatusTooManyRequests
}

package sshca_test

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/sshca"
)

var rsaCA = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 3072) })

func signerOf(t *testing.T, k any) ssh.Signer {
	t.Helper()
	s, err := ssh.NewSignerFromKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func edSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return signerOf(t, k)
}

func baseRequest(t *testing.T, now time.Time) sshca.Request {
	return sshca.Request{
		PublicKey:       edSigner(t).PublicKey(),
		KeyID:           "crn:trace:runner:job",
		Principals:      []string{"deploy", "ops"},
		ValidBefore:     now.Add(time.Hour),
		Extensions:      []string{sshca.ExtPermitPTY},
		CriticalOptions: map[string]string{sshca.OptSourceAddress: "192.0.2.10/32"},
	}
}

// certFor builds the certificate a well-behaved issuer would return for r,
// then lets mut change it before ca signs it.
func certFor(t *testing.T, r sshca.Request, ca ssh.Signer, now time.Time, mut func(*ssh.Certificate)) *ssh.Certificate {
	t.Helper()
	ext := map[string]string{}
	for _, e := range r.Extensions {
		ext[e] = ""
	}
	crit := map[string]string{}
	for k, v := range r.CriticalOptions {
		crit[k] = v
	}
	c := &ssh.Certificate{
		Key: r.PublicKey, Serial: 42, CertType: ssh.UserCert, KeyId: r.KeyID,
		ValidPrincipals: append([]string(nil), r.Principals...),
		ValidAfter:      uint64(now.Add(-30 * time.Second).Unix()),
		ValidBefore:     uint64(r.ValidBefore.Unix()),
		Permissions:     ssh.Permissions{CriticalOptions: crit, Extensions: ext},
	}
	if mut != nil {
		mut(c)
	}
	if len(c.ValidPrincipals) == 0 {
		signWithoutPrincipals(t, c, ca)
		return c
	}
	if err := c.SignCert(rand.Reader, ca); err != nil {
		t.Fatal(err)
	}
	return c
}

// signWithoutPrincipals signs c as SignCert does, without its refusal of a
// certificate with no principals (x/crypto 0.60): an issuer outside Cronomicon
// may still return one, which Check must refuse, so the test makes one. The
// signed bytes are x/crypto's bytesForSigning: Marshal with no signature, less
// the signature's trailing length.
func signWithoutPrincipals(t *testing.T, c *ssh.Certificate, ca ssh.Signer) {
	t.Helper()
	c.Nonce = make([]byte, 32)
	if _, err := rand.Read(c.Nonce); err != nil {
		t.Fatal(err)
	}
	c.SignatureKey = ca.PublicKey()
	c.Signature = nil
	out := c.Marshal()
	sig, err := ca.Sign(rand.Reader, out[:len(out)-4])
	if err != nil {
		t.Fatal(err)
	}
	c.Signature = sig
}

func TestCheckRefusesWhatIsWider(t *testing.T) {
	now := time.Now()
	ca := edSigner(t)
	r := baseRequest(t, now)
	if err := sshca.Check(r, ca.PublicKey(), certFor(t, r, ca, now, nil), now); err != nil {
		t.Fatalf("a certificate as asked: %v", err)
	}

	narrower := map[string]func(*ssh.Certificate){
		"one principal of two":     func(c *ssh.Certificate) { c.ValidPrincipals = []string{"ops"} },
		"no extension":             func(c *ssh.Certificate) { c.Extensions = map[string]string{} },
		"ends sooner":              func(c *ssh.Certificate) { c.ValidBefore -= 600 },
		"starts later":             func(c *ssh.Certificate) { c.ValidAfter = uint64(now.Unix()) },
		"starts four minutes back": func(c *ssh.Certificate) { c.ValidAfter = uint64(now.Add(-4 * time.Minute).Unix()) },
	}
	for name, mut := range narrower {
		if err := sshca.Check(r, ca.PublicKey(), certFor(t, r, ca, now, mut), now); err != nil {
			t.Errorf("%s is narrower and allowed: %v", name, err)
		}
	}

	wider := map[string]func(*ssh.Certificate){
		"no principals":            func(c *ssh.Certificate) { c.ValidPrincipals = nil },
		"another principal":        func(c *ssh.Certificate) { c.ValidPrincipals = []string{"deploy", "root"} },
		"ends later":               func(c *ssh.Certificate) { c.ValidBefore += 1 },
		"never ends":               func(c *ssh.Certificate) { c.ValidBefore = ssh.CertTimeInfinity },
		"starts six minutes back":  func(c *ssh.Certificate) { c.ValidAfter = uint64(now.Add(-6 * time.Minute).Unix()) },
		"starts at zero":           func(c *ssh.Certificate) { c.ValidAfter = 0 },
		"an added extension":       func(c *ssh.Certificate) { c.Extensions["permit-agent-forwarding"] = "" },
		"an extension with value":  func(c *ssh.Certificate) { c.Extensions[sshca.ExtPermitPTY] = "x" },
		"no source-address":        func(c *ssh.Certificate) { c.CriticalOptions = map[string]string{} },
		"another source-address":   func(c *ssh.Certificate) { c.CriticalOptions[sshca.OptSourceAddress] = "0.0.0.0/0" },
		"an added critical option": func(c *ssh.Certificate) { c.CriticalOptions["force-command"] = "/bin/sh" },
		"a host certificate":       func(c *ssh.Certificate) { c.CertType = ssh.HostCert },
		"another key id":           func(c *ssh.Certificate) { c.KeyId = "vault-token-display-name" },
		"another public key":       func(c *ssh.Certificate) { c.Key = edSigner(t).PublicKey() },
		"an empty window":          func(c *ssh.Certificate) { c.ValidAfter = c.ValidBefore },
	}
	for name, mut := range wider {
		if err := sshca.Check(r, ca.PublicKey(), certFor(t, r, ca, now, mut), now); !errors.Is(err, sshca.ErrIssued) {
			t.Errorf("%s: %v, want ErrIssued", name, err)
		}
	}

	// Signed by a CA that is not the slot's recorded one (SC-6).
	other := edSigner(t)
	if err := sshca.Check(r, ca.PublicKey(), certFor(t, r, other, now, nil), now); !errors.Is(err, sshca.ErrIssued) {
		t.Errorf("another CA: %v", err)
	}
	// A signature changed after signing.
	c := certFor(t, r, ca, now, nil)
	c.Signature.Blob[0] ^= 0xff
	if err := sshca.Check(r, ca.PublicKey(), c, now); !errors.Is(err, sshca.ErrIssued) {
		t.Errorf("broken signature: %v", err)
	}
	// A signed field changed after signing.
	c = certFor(t, r, ca, now, nil)
	c.Serial++
	if err := sshca.Check(r, ca.PublicKey(), c, now); !errors.Is(err, sshca.ErrIssued) {
		t.Errorf("changed serial: %v", err)
	}
	// A CA of a type that is not accepted signs nothing at run time either.
	small, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	weak := signerOf(t, small)
	if err := sshca.Check(r, weak.PublicKey(), certFor(t, r, weak, now, nil), now); !errors.Is(err, sshca.ErrUnsupportedCA) {
		t.Errorf("an RSA 2048 CA: %v", err)
	}
	if err := sshca.Check(r, ca.PublicKey(), nil, now); !errors.Is(err, sshca.ErrIssued) {
		t.Errorf("nil: %v", err)
	}
}

// A store whose clock is ahead by more than its role's not_before_duration
// stamps a start still to come: Test signing passed it and a host on the
// right time refused the login until then (found on review, 2026-12-14).
func TestCheckRefusesAStartStillToCome(t *testing.T) {
	now := time.Now()
	ca := edSigner(t)
	r := baseRequest(t, now)
	for name, ahead := range map[string]time.Duration{"now": 0, "under a second ahead": 900 * time.Millisecond} {
		c := certFor(t, r, ca, now, func(c *ssh.Certificate) { c.ValidAfter = uint64(now.Add(ahead).Unix()) })
		if err := sshca.Check(r, ca.PublicKey(), c, now); err != nil {
			t.Errorf("a start %s: %v", name, err)
		}
	}
	for _, ahead := range []time.Duration{3 * time.Second, 20 * time.Second, 5 * time.Minute} {
		c := certFor(t, r, ca, now, func(c *ssh.Certificate) { c.ValidAfter = uint64(now.Add(ahead).Unix()) })
		err := sshca.Check(r, ca.PublicKey(), c, now)
		if !errors.Is(err, sshca.ErrIssued) || !strings.Contains(err.Error(), "not valid until") {
			t.Errorf("a start %s ahead: %v, want ErrIssued naming when it starts", ahead, err)
		}
	}
}

// An RSA CA's signature is SHA-2; one signed with ssh-rsa (SHA-1), as a store
// signs when its role says so, is discarded (SC-6).
func TestCheckRefusesSHA1(t *testing.T) {
	now := time.Now()
	k, err := rsaCA()
	if err != nil {
		t.Fatal(err)
	}
	base := signerOf(t, k)
	r := baseRequest(t, now)
	for alg, ok := range map[string]bool{ssh.KeyAlgoRSASHA256: true, ssh.KeyAlgoRSASHA512: true, ssh.KeyAlgoRSA: false} {
		s, err := ssh.NewSignerWithAlgorithms(base.(ssh.AlgorithmSigner), []string{alg})
		if err != nil {
			t.Fatal(err)
		}
		err = sshca.Check(r, base.PublicKey(), certFor(t, r, s, now, nil), now)
		if ok && err != nil {
			t.Errorf("%s: %v", alg, err)
		}
		if !ok && !errors.Is(err, sshca.ErrIssued) {
			t.Errorf("%s: %v, want ErrIssued", alg, err)
		}
	}
}

func TestAlgorithmOfRefusesWeakCAs(t *testing.T) {
	small, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sshca.AlgorithmOf(signerOf(t, small).PublicKey()); !errors.Is(err, sshca.ErrUnsupportedCA) {
		t.Errorf("RSA 2048: %v", err)
	}
	for curve, want := range map[elliptic.Curve]string{elliptic.P256(): sshca.AlgECDSAP256, elliptic.P384(): sshca.AlgECDSAP384, elliptic.P521(): sshca.AlgECDSAP521} {
		k, err := ecdsa.GenerateKey(curve, rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := sshca.AlgorithmOf(signerOf(t, k).PublicKey()); err != nil || got != want {
			t.Errorf("%s: %q %v", want, got, err)
		}
	}
	k, _ := rsaCA()
	if got, err := sshca.AlgorithmOf(signerOf(t, k).PublicKey()); err != nil || got != "rsa-3072" || !sshca.IsRSA(got) {
		t.Errorf("RSA 3072: %q %v", got, err)
	}
	if sshca.IsRSA(sshca.AlgEd25519) {
		t.Error("ed25519 is not RSA")
	}
	if _, err := sshca.AlgorithmOf(nil); !errors.Is(err, sshca.ErrUnsupportedCA) {
		t.Errorf("nil: %v", err)
	}
}

// Check reads OpenSSH's own certificates as it reads the built-in issuer's:
// what a store returns is made by another implementation (SC2 depends on it).
func TestCheckReadsSSHKeygenCertificates(t *testing.T) {
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen not available")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(keygen, args...).CombinedOutput(); err != nil {
			t.Fatalf("ssh-keygen %v: %v\n%s", args, err, out)
		}
	}
	run("-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(dir, "user"))
	userPub := readPub(t, filepath.Join(dir, "user.pub"))
	for _, tc := range []struct {
		name, keyType, sigAlg string
		ok                    bool
	}{
		{"ecdsa", "ecdsa", "", true},
		{"rsa-sha2-256", "rsa", "rsa-sha2-256", true},
		{"rsa-sha2-512", "rsa", "rsa-sha2-512", true},
		{"ssh-rsa", "rsa", "ssh-rsa", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ca := filepath.Join(dir, "ca-"+tc.name)
			args := []string{"-q", "-t", tc.keyType, "-N", "", "-f", ca}
			if tc.keyType == "rsa" {
				args = append(args, "-b", "3072")
			}
			run(args...)
			sign := []string{"-q", "-s", ca, "-I", "crn:trace:runner:job", "-n", "deploy",
				"-O", "clear", "-O", "permit-pty", "-V", "-1m:+30m", "-z", "12345"}
			if tc.sigAlg != "" {
				sign = append(sign, "-t", tc.sigAlg)
			}
			certPath := filepath.Join(dir, "user-cert.pub")
			_ = os.Remove(certPath)
			run(append(sign, filepath.Join(dir, "user.pub"))...)
			certKey := readPub(t, certPath)
			cert, ok := certKey.(*ssh.Certificate)
			if !ok {
				t.Fatalf("not a certificate: %T", certKey)
			}
			now := time.Now()
			r := sshca.Request{PublicKey: userPub, KeyID: "crn:trace:runner:job", Principals: []string{"deploy"},
				ValidBefore: now.Add(31 * time.Minute), Extensions: []string{sshca.ExtPermitPTY}}
			err := sshca.Check(r, readPub(t, ca+".pub"), cert, now)
			if tc.ok && err != nil {
				t.Errorf("%v", err)
			}
			if !tc.ok && (!errors.Is(err, sshca.ErrIssued) || !strings.Contains(err.Error(), "ssh-rsa")) {
				t.Errorf("%v, want a refusal naming ssh-rsa", err)
			}
		})
	}
}

func readPub(t *testing.T, path string) ssh.PublicKey {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	k, _, _, _, err := ssh.ParseAuthorizedKey(b)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestRequestValidate(t *testing.T) {
	now := time.Now()
	if err := baseRequest(t, now).Validate(now); err != nil {
		t.Fatalf("a good request: %v", err)
	}
	// A comma is a list separator to a store: one principal of "a,b" would
	// be signed as two (the review of 2026-12-07, finding 7).
	for _, p := range []string{"a,b", "a b", "a\tb", ""} {
		r := baseRequest(t, now)
		r.Principals = []string{p}
		if err := r.Validate(now); !errors.Is(err, sshca.ErrInvalidRequest) {
			t.Errorf("principal %q: %v", p, err)
		}
	}
}

// Finding 6: a FIDO key carries an ed25519 or P-256 key inside and is
// neither, as a CA or as a per-run key.
func TestFIDOKeysAreNotTheirInnerType(t *testing.T) {
	for _, line := range []string{
		"sk-ssh-ed25519@openssh.com AAAAGnNrLXNzaC1lZDI1NTE5QG9wZW5zc2guY29tAAAAIE5vbmVPZlRoZXNlQnl0ZXNNYXR0ZXJGb3JUaGVUZXN0AAAABHNzaDo=",
	} {
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if _, err := sshca.AlgorithmOf(pub); !errors.Is(err, sshca.ErrUnsupportedCA) {
			t.Errorf("%s as a CA: %v", pub.Type(), err)
		}
		if kt := sshca.KeyTypeOf(pub); kt != "" {
			t.Errorf("%s as a per-run key: %q", pub.Type(), kt)
		}
	}
}

func TestFailingIssuer(t *testing.T) {
	cause := errors.New("its key cannot be opened")
	iss := sshca.Failing(sshca.KindBuiltin, cause)
	if _, err := iss.Sign(t.Context(), baseRequest(t, time.Now())); !errors.Is(err, sshca.ErrIssuerUnusable) || !errors.Is(err, cause) {
		t.Errorf("sign: %v", err)
	}
	if _, err := iss.PublicKeys(t.Context()); !errors.Is(err, sshca.ErrIssuerUnusable) {
		t.Errorf("public keys: %v", err)
	}
	if iss.Kind() != sshca.KindBuiltin {
		t.Errorf("kind %q", iss.Kind())
	}
}

func TestRegistry(t *testing.T) {
	if _, err := sshca.Lookup("nope"); !errors.Is(err, sshca.ErrUnknownKind) {
		t.Errorf("unknown: %v", err)
	}
}

// Each refusal of the validity window is its own error beside ErrIssued, so
// the caller can put a store's down to its clock (2026-12-15); its words are
// the ones Check has always used.
func TestCheckNamesWhichSideOfTheWindow(t *testing.T) {
	now := time.Now()
	ca := edSigner(t)
	r := baseRequest(t, now)
	for name, c := range map[string]struct {
		mut   func(*ssh.Certificate)
		which error
		words string
	}{
		"the end later than asked": {func(c *ssh.Certificate) { c.ValidBefore = uint64(r.ValidBefore.Add(time.Minute).Unix()) },
			sshca.ErrEndsAfterAsked, "it is valid until after the end asked"},
		"the start too far back": {func(c *ssh.Certificate) { c.ValidAfter = uint64(now.Add(-sshca.StartTolerance - time.Minute).Unix()) },
			sshca.ErrStartsTooEarly, "it is valid from more than 5m0s ago"},
		"the start still to come": {func(c *ssh.Certificate) { c.ValidAfter = uint64(now.Add(20 * time.Second).Unix()) },
			sshca.ErrStartsLater, "it is not valid until 20s from now"},
	} {
		err := sshca.Check(r, ca.PublicKey(), certFor(t, r, ca, now, c.mut), now)
		if !errors.Is(err, sshca.ErrIssued) || !errors.Is(err, c.which) || !strings.HasSuffix(err.Error(), ": "+c.words) {
			t.Errorf("%s: %v, want ErrIssued and %v, ending %q", name, err, c.which, c.words)
		}
		for _, other := range []error{sshca.ErrEndsAfterAsked, sshca.ErrStartsTooEarly, sshca.ErrStartsLater} {
			if other != c.which && errors.Is(err, other) {
				t.Errorf("%s: also matches %v", name, other)
			}
		}
	}
}

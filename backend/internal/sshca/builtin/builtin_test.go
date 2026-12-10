package builtin

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/sshca"
)

// RSA keys are slow to make under -race: one of each size per test binary.
var caKeys = struct {
	sync.Mutex
	m map[string][]byte
}{m: map[string][]byte{}}

func caFor(t *testing.T, alg string) ([]byte, ssh.PublicKey) {
	t.Helper()
	caKeys.Lock()
	defer caKeys.Unlock()
	if der, ok := caKeys.m[alg]; ok {
		priv, err := ParsePrivate(der)
		if err != nil {
			t.Fatal(err)
		}
		pub, err := ssh.NewPublicKey(priv.Public())
		if err != nil {
			t.Fatal(err)
		}
		return der, pub
	}
	der, pub, err := Generate(alg)
	if err != nil {
		t.Fatalf("generate %s: %v", alg, err)
	}
	caKeys.m[alg] = der
	return der, pub
}

func newIssuer(t *testing.T, alg string, taken func(context.Context, uint64) (bool, error)) (sshca.Issuer, ssh.PublicKey) {
	t.Helper()
	der, pub := caFor(t, alg)
	priv, err := ParsePrivate(der)
	if err != nil {
		t.Fatal(err)
	}
	k, err := sshca.Lookup(sshca.KindBuiltin)
	if err != nil {
		t.Fatal(err)
	}
	iss, err := k.New(sshca.Config{Agency: "ag", Slot: sshca.SlotActive, CA: pub, Private: priv, SerialTaken: taken})
	if err != nil {
		t.Fatalf("new issuer: %v", err)
	}
	return iss, pub
}

func userKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

func request(t *testing.T) sshca.Request {
	return sshca.Request{
		PublicKey:       userKey(t),
		KeyID:           "crn:0190abcd:runner-1:job-uid",
		Principals:      []string{"deploy", "ansible"},
		ValidBefore:     time.Now().Add(30 * time.Minute),
		Extensions:      []string{sshca.ExtPermitPTY},
		CriticalOptions: map[string]string{sshca.OptSourceAddress: "10.0.0.0/8"},
	}
}

func TestAlgorithmsMakeTheirKeys(t *testing.T) {
	want := map[string]string{
		AlgEd25519:   sshca.AlgEd25519,
		AlgECDSAP256: sshca.AlgECDSAP256,
		AlgRSA3072:   "rsa-3072",
		AlgRSA4096:   "rsa-4096",
	}
	for _, alg := range Algorithms {
		_, pub := caFor(t, alg)
		got, err := sshca.AlgorithmOf(pub)
		if err != nil || got != want[alg] {
			t.Errorf("%s: AlgorithmOf = %q, %v; want %q", alg, got, err, want[alg])
		}
	}
	if _, _, err := Generate("rsa-2048"); !errors.Is(err, ErrUnknownAlgorithm) {
		t.Errorf("rsa-2048: %v, want ErrUnknownAlgorithm", err)
	}
	if Default != AlgEd25519 {
		t.Errorf("the default is %q; SC-4 makes it ed25519", Default)
	}
}

// Every algorithm signs a certificate that passes the server's own check and
// that OpenSSH reads as asked: ssh-keygen -L parses the certificate and, in
// doing so, verifies the CA's signature (sshkey.c, cert_parse).
func TestSignedCertificatesReadByOpenSSH(t *testing.T) {
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen not available")
	}
	for _, alg := range Algorithms {
		t.Run(alg, func(t *testing.T) {
			iss, ca := newIssuer(t, alg, nil)
			r := request(t)
			got, err := iss.Sign(context.Background(), r)
			if err != nil {
				t.Fatalf("sign: %v", err)
			}
			if err := sshca.Check(r, ca, got.Cert, time.Now()); err != nil {
				t.Fatalf("check: %v", err)
			}
			wantSig := map[string]string{
				AlgEd25519: ssh.KeyAlgoED25519, AlgECDSAP256: ssh.KeyAlgoECDSA256,
				AlgRSA3072: ssh.KeyAlgoRSASHA512, AlgRSA4096: ssh.KeyAlgoRSASHA512,
			}[alg]
			if got.Cert.Signature.Format != wantSig {
				t.Errorf("signature format %q, want %q", got.Cert.Signature.Format, wantSig)
			}

			dir := t.TempDir()
			path := filepath.Join(dir, "id-cert.pub")
			if err := os.WriteFile(path, []byte(got.AuthorizedLine()+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command(keygen, "-L", "-f", path).CombinedOutput()
			if err != nil {
				t.Fatalf("ssh-keygen -L: %v\n%s", err, out)
			}
			text := string(out)
			for _, want := range []string{
				"Type: ssh-ed25519-cert-v01@openssh.com user certificate",
				"Signing CA: ",
				`Key ID: "crn:0190abcd:runner-1:job-uid"`,
				"Serial: " + strconv.FormatUint(got.Cert.Serial, 10),
				"deploy",
				"ansible",
				"permit-pty",
				"source-address 10.0.0.0/8",
			} {
				if !strings.Contains(text, want) {
					t.Errorf("ssh-keygen -L lacks %q:\n%s", want, text)
				}
			}
			caLine := lineWith(text, "Signing CA:")
			if !strings.Contains(caLine, ssh.FingerprintSHA256(ca)) {
				t.Errorf("signing CA line %q does not name the CA %s", caLine, ssh.FingerprintSHA256(ca))
			}
			if !strings.Contains(caLine, "(using "+wantSig+")") {
				t.Errorf("signing CA line %q: want the signature %s", caLine, wantSig)
			}
			for _, absent := range []string{"permit-port-forwarding", "permit-agent-forwarding", "permit-X11-forwarding", "permit-user-rc"} {
				if strings.Contains(text, absent) {
					t.Errorf("ssh-keygen -L shows %q, which was never asked:\n%s", absent, text)
				}
			}

			// A certificate whose signed part was changed after signing does
			// not load in OpenSSH: the check above is a real verification.
			bad := *got.Cert
			bad.KeyId = "crn:someone-else"
			badPath := filepath.Join(dir, "bad-cert.pub")
			if err := os.WriteFile(badPath, ssh.MarshalAuthorizedKey(&bad), 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(keygen, "-L", "-f", badPath).CombinedOutput(); err == nil {
				t.Errorf("ssh-keygen -L read a certificate with a broken signature:\n%s", out)
			}
		})
	}
}

func lineWith(text, prefix string) string {
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, prefix) {
			return l
		}
	}
	return ""
}

// A shell run's certificate asks for no extension and has none (SC-10).
func TestNoExtensionsWhenNoneAsked(t *testing.T) {
	iss, ca := newIssuer(t, AlgEd25519, nil)
	r := request(t)
	r.Extensions = nil
	r.CriticalOptions = nil
	got, err := iss.Sign(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Cert.Extensions) != 0 || len(got.Cert.CriticalOptions) != 0 {
		t.Errorf("extensions %v, critical options %v; want none", got.Cert.Extensions, got.Cert.CriticalOptions)
	}
	if err := sshca.Check(r, ca, got.Cert, time.Now()); err != nil {
		t.Errorf("check: %v", err)
	}
}

// The start is a minute back and the end the one asked (SC-10).
func TestValidityWindow(t *testing.T) {
	iss, _ := newIssuer(t, AlgEd25519, nil)
	r := request(t)
	before := time.Now()
	got, err := iss.Sign(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if got.Cert.ValidBefore != uint64(r.ValidBefore.Unix()) {
		t.Errorf("valid before %d, want %d", got.Cert.ValidBefore, r.ValidBefore.Unix())
	}
	start := int64(got.Cert.ValidAfter)
	if lo, hi := before.Add(-sshca.BuiltinBackdate).Unix()-1, time.Now().Add(-sshca.BuiltinBackdate).Unix()+1; start < lo || start > hi {
		t.Errorf("valid after %d, want about a minute ago (%d..%d)", start, lo, hi)
	}
}

// The serial is random, never zero, and one the ledger has issued is drawn
// again (SC-6).
func TestSerialAvoidsIssued(t *testing.T) {
	var asked []uint64
	iss, _ := newIssuer(t, AlgEd25519, func(_ context.Context, s uint64) (bool, error) {
		asked = append(asked, s)
		return len(asked) < 3, nil // the first two draws are "issued"
	})
	got, err := iss.Sign(context.Background(), request(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 3 || got.Cert.Serial != asked[2] || got.Cert.Serial == 0 {
		t.Errorf("asked %v, serial %d: want the third draw", asked, got.Cert.Serial)
	}

	iss, _ = newIssuer(t, AlgEd25519, func(context.Context, uint64) (bool, error) { return true, nil })
	if _, err := iss.Sign(context.Background(), request(t)); !errors.Is(err, sshca.ErrIssuerUnusable) {
		t.Errorf("every serial taken: %v, want ErrIssuerUnusable", err)
	}
	iss, _ = newIssuer(t, AlgEd25519, func(context.Context, uint64) (bool, error) { return false, errors.New("ledger down") })
	if _, err := iss.Sign(context.Background(), request(t)); err == nil {
		t.Error("a ledger that cannot be read signed anyway")
	}

	seen := map[uint64]bool{}
	iss, _ = newIssuer(t, AlgEd25519, nil)
	for range 20 {
		got, err := iss.Sign(context.Background(), request(t))
		if err != nil {
			t.Fatal(err)
		}
		if seen[got.Cert.Serial] {
			t.Fatalf("serial %d drawn twice in 20", got.Cert.Serial)
		}
		seen[got.Cert.Serial] = true
	}
}

// The issuer refuses to be built over a private key that is not the row's
// recorded CA, and a request no issuer may sign.
func TestNewAndSignRefuse(t *testing.T) {
	der, _ := caFor(t, AlgEd25519)
	priv, err := ParsePrivate(der)
	if err != nil {
		t.Fatal(err)
	}
	k, _ := sshca.Lookup(sshca.KindBuiltin)
	_, other := caFor(t, AlgECDSAP256)
	if _, err := k.New(sshca.Config{CA: other, Private: priv}); err == nil {
		t.Error("built over another CA's public key")
	}
	if _, err := k.New(sshca.Config{CA: other}); err == nil {
		t.Error("built with no private key")
	}
	if err := k.Validate(map[string]string{"mount": "x"}); err == nil {
		t.Error("the built-in issuer took a setting")
	}

	iss, _ := newIssuer(t, AlgEd25519, nil)
	for name, mut := range map[string]func(*sshca.Request){
		"no key id":       func(r *sshca.Request) { r.KeyID = "" },
		"no principals":   func(r *sshca.Request) { r.Principals = nil },
		"blank principal": func(r *sshca.Request) { r.Principals = []string{" "} },
		"repeated":        func(r *sshca.Request) { r.Principals = []string{"a", "a"} },
		"ended":           func(r *sshca.Request) { r.ValidBefore = time.Now().Add(-time.Second) },
		"forwarding":      func(r *sshca.Request) { r.Extensions = []string{"permit-agent-forwarding"} },
		"force-command":   func(r *sshca.Request) { r.CriticalOptions = map[string]string{"force-command": "/bin/true"} },
		"no key":          func(r *sshca.Request) { r.PublicKey = nil },
	} {
		r := request(t)
		mut(&r)
		if _, err := iss.Sign(context.Background(), r); !errors.Is(err, sshca.ErrInvalidRequest) {
			t.Errorf("%s: %v, want ErrInvalidRequest", name, err)
		}
	}
	// A certificate is not a public key to certify.
	r := request(t)
	got, err := iss.Sign(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	r.PublicKey = got.Cert
	if _, err := iss.Sign(context.Background(), r); !errors.Is(err, sshca.ErrInvalidRequest) {
		t.Errorf("a certificate as the key: %v", err)
	}
}

func TestStoreCATypes(t *testing.T) {
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := ssh.NewPublicKey(&p384.PublicKey)
	if alg, err := sshca.AlgorithmOf(pub); err != nil || alg != sshca.AlgECDSAP384 {
		t.Errorf("P-384: %q %v", alg, err)
	}
}

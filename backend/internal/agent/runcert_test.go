package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/ResetSmith/cronomicon/internal/runnerproto"
	"github.com/ResetSmith/cronomicon/internal/sshca"
)

// testCA is a CA of keyType's algorithm family (an RSA CA signs with SHA-2).
func testCA(t *testing.T, keyType string) ssh.Signer {
	t.Helper()
	priv, _, err := sshca.GeneratePerRunKey(keyType)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromSigner(priv)
	if err != nil {
		t.Fatal(err)
	}
	if keyType == sshca.KeyRSA3072 {
		s, err = ssh.NewSignerWithAlgorithms(s.(ssh.AlgorithmSigner), []string{ssh.KeyAlgoRSASHA512})
		if err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// certAsker signs what it is asked with ca, as the server would, and counts.
type certAsker struct {
	ca         ssh.Signer
	principals []string
	life       time.Duration
	wantType   string // when set, any other key type is refused wrong_key_type
	refuse     error  // when set, every ask is refused with it
	sourceAddr string // when set, the certificate's source-address
	serial     atomic.Uint64
	asked      []string // the key type of each ask
	mu         sync.Mutex
}

func (a *certAsker) ask(_ context.Context, pub ssh.PublicKey) (*signedCertificate, error) {
	a.mu.Lock()
	a.asked = append(a.asked, sshca.KeyTypeOf(pub))
	a.mu.Unlock()
	if a.refuse != nil {
		return nil, a.refuse
	}
	if a.wantType != "" && sshca.KeyTypeOf(pub) != a.wantType {
		return nil, &certRefusal{status: 422, code: "wrong_key_type", message: "wrong key type", keyType: a.wantType}
	}
	now := time.Now()
	c := &ssh.Certificate{
		Key: pub, Serial: a.serial.Add(1), CertType: ssh.UserCert, KeyId: "crn:trace:r1:job",
		ValidPrincipals: a.principals,
		ValidAfter:      uint64(now.Add(-time.Minute).Unix()),
		ValidBefore:     uint64(now.Add(a.life).Unix()),
	}
	if a.sourceAddr != "" {
		c.CriticalOptions = map[string]string{"source-address": a.sourceAddr}
	}
	if err := c.SignCert(rand.Reader, a.ca); err != nil {
		return nil, err
	}
	return &signedCertificate{
		RunCertificateResponse: runnerproto.RunCertificateResponse{
			Certificate: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(c))), KeyID: c.KeyId,
			Serial: strconv.FormatUint(c.Serial, 10), Principals: c.ValidPrincipals, Purpose: "run",
			ValidBefore: time.Unix(int64(c.ValidBefore), 0).UTC().Format(time.RFC3339),
		},
		serverNow: now,
	}, nil
}

func (a *certAsker) asks() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.asked...)
}

// certHost is an SSH server that trusts ca's user certificates (and, when
// set, one plain key), records each login's user and key, and runs any
// command with exit 0.
type certHost struct {
	addr    string
	hostKey ssh.PublicKey
	mu      sync.Mutex
	logins  []string // "user certificate" or "user key"
}

func newCertHost(t *testing.T, ca ssh.PublicKey, plain ssh.PublicKey, refuseUser string) *certHost {
	t.Helper()
	h := &certHost{}
	hostSigner := testCA(t, sshca.KeyEd25519)
	checker := &ssh.CertChecker{IsUserAuthority: func(auth ssh.PublicKey) bool {
		return ca != nil && bytes.Equal(auth.Marshal(), ca.Marshal())
	}}
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if conn.User() == refuseUser {
				return nil, errors.New("refused")
			}
			if plain != nil && bytes.Equal(key.Marshal(), plain.Marshal()) {
				h.mu.Lock()
				h.logins = append(h.logins, conn.User()+" key")
				h.mu.Unlock()
				return &ssh.Permissions{}, nil
			}
			p, err := checker.Authenticate(conn, key)
			if err == nil {
				h.mu.Lock()
				h.logins = append(h.logins, conn.User()+" certificate")
				h.mu.Unlock()
			}
			return p, err
		},
	}
	cfg.AddHostKey(hostSigner)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serveSSHConn(c, cfg)
		}
	}()
	h.addr, h.hostKey = ln.Addr().String(), hostSigner.PublicKey()
	return h
}

func (h *certHost) seen() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.logins...)
}

// target is h as a manifest target logging in as user.
func (h *certHost) target(name, user string) runnerproto.ManifestTarget {
	host, port, _ := net.SplitHostPort(h.addr)
	p, _ := strconv.Atoi(port)
	return runnerproto.ManifestTarget{Name: name, Address: host, Port: p, User: user, Auth: "certificate"}
}

// knownHosts writes a known_hosts file trusting every host given.
func knownHosts(t *testing.T, hosts ...*certHost) string {
	t.Helper()
	var b strings.Builder
	for _, h := range hosts {
		host, port, _ := net.SplitHostPort(h.addr)
		b.WriteString("[" + host + "]:" + port + " " + string(ssh.MarshalAuthorizedKey(h.hostKey)))
	}
	p := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// 2.5.8 SC-13: each per-run key type, under a CA of its family, logs a shell
// run in with the certificate.
func TestACertificateRunLogsInWithEachKeyType(t *testing.T) {
	for _, kt := range []string{sshca.KeyEd25519, sshca.KeyECDSAP256, sshca.KeyRSA3072} {
		t.Run(kt, func(t *testing.T) {
			ca := testCA(t, kt)
			h := newCertHost(t, ca.PublicKey(), nil, "")
			a := &certAsker{ca: ca, principals: []string{"deploy"}, life: time.Hour}
			rc, err := obtainCert(context.Background(), kt, a.ask)
			if err != nil {
				t.Fatal(err)
			}
			if got := sshca.KeyTypeOf(rc.current().cert.Key); got != kt {
				t.Fatalf("key type %q", got)
			}
			r := (&sshRunner{knownHostsFile: knownHosts(t, h)}).withCertificate(rc)
			var lines []string
			code, _ := r.fanOut(context.Background(), []runnerproto.ManifestTarget{h.target("web01", "deploy")},
				buildRemoteCommand(&runnerproto.ManifestResponse{RunType: "bash", Body: "true"}), func(l string) { lines = append(lines, l) })
			if code != 0 || strings.Join(h.seen(), ",") != "deploy certificate" {
				t.Errorf("exit %d, logins %v, log %v", code, h.seen(), lines)
			}
		})
	}
}

// SC-7: a certificate run logs in with nothing but its certificate. A host
// that takes a key the runner keeps (named by the target too), and not the
// CA, is not reached.
func TestACertificateRunNeverFallsBackToAKey(t *testing.T) {
	keptPriv, keptPub, err := sshca.GeneratePerRunKey(sshca.KeyEd25519)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(keptPriv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(keyDir, "deploy_key"), pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("deploy_key_env", string(pem.EncodeToMemory(block)))
	ca, other := testCA(t, sshca.KeyEd25519), testCA(t, sshca.KeyEd25519)
	h := newCertHost(t, other.PublicKey(), keptPub, "") // trusts another CA, and the kept key
	rc, err := obtainCert(context.Background(), sshca.KeyEd25519, (&certAsker{ca: ca, principals: []string{"deploy"}, life: time.Hour}).ask)
	if err != nil {
		t.Fatal(err)
	}
	base := &sshRunner{knownHostsFile: knownHosts(t, h), keyDir: keyDir}
	for _, name := range []string{"deploy_key", "deploy_key_env"} {
		tg := h.target("web01", "deploy")
		tg.AuthKeyEnvVar = name
		code, _ := base.withCertificate(rc).fanOut(context.Background(), []runnerproto.ManifestTarget{tg},
			buildRemoteCommand(&runnerproto.ManifestResponse{RunType: "bash", Body: "true"}), func(string) {})
		if code == 0 || len(h.seen()) != 0 {
			t.Errorf("%s: exit %d, logins %v", name, code, h.seen())
		}
	}
	// The same runner, as a key run, does reach it by either name: the host
	// is not the reason the certificate run failed.
	for _, name := range []string{"deploy_key", "deploy_key_env"} {
		tg := h.target("web01", "deploy")
		tg.AuthKeyEnvVar = name
		if code, _ := base.fanOut(context.Background(), []runnerproto.ManifestTarget{tg},
			buildRemoteCommand(&runnerproto.ManifestResponse{RunType: "bash", Body: "true"}), func(string) {}); code != 0 {
			t.Errorf("the key run with %s: exit %d", name, code)
		}
	}
}

// SC-22 (c): a certificate run reaches no host behind a bastion, by any way,
// and says why; the other hosts run.
func TestACertificateRunRefusesAHostBehindABastion(t *testing.T) {
	ca := testCA(t, sshca.KeyEd25519)
	h := newCertHost(t, ca.PublicKey(), nil, "")
	rc, err := obtainCert(context.Background(), sshca.KeyEd25519, (&certAsker{ca: ca, principals: []string{"deploy"}, life: time.Hour}).ask)
	if err != nil {
		t.Fatal(err)
	}
	behind := h.target("web02", "deploy")
	behind.Via = h.addr // the hop would be this very host
	var lines []string
	var mu sync.Mutex
	code, _ := (&sshRunner{knownHostsFile: knownHosts(t, h)}).withCertificate(rc).fanOut(context.Background(),
		[]runnerproto.ManifestTarget{h.target("web01", "deploy"), behind},
		buildRemoteCommand(&runnerproto.ManifestResponse{RunType: "bash", Body: "true"}),
		func(l string) { mu.Lock(); lines = append(lines, l); mu.Unlock() })
	if code == 0 || strings.Join(h.seen(), ",") != "deploy certificate" ||
		!strings.Contains(strings.Join(lines, "\n"), "[web02] cronomicon: host web02 is reached through the bastion") {
		t.Errorf("exit %d, logins %v, log %v", code, h.seen(), lines)
	}
	// dial itself refuses a hop under a certificate run: nothing reaches the
	// would-be bastion.
	before := len(h.seen())
	if _, _, err := (&sshRunner{knownHostsFile: knownHosts(t, h)}).withCertificate(rc).dial(context.Background(), behind, rc.authMethod()); err == nil ||
		len(h.seen()) != before {
		t.Errorf("dial: %v, logins %v", err, h.seen())
	}
}

// SC-10: a wrong_key_type answer makes a key of the type named and asks
// again, once; a server that refuses the type it named is an error.
func TestWrongKeyTypeMakesTheKeyNamed(t *testing.T) {
	ca := testCA(t, sshca.KeyECDSAP256)
	a := &certAsker{ca: ca, principals: []string{"deploy"}, life: time.Hour, wantType: sshca.KeyECDSAP256}
	rc, err := obtainCert(context.Background(), sshca.KeyEd25519, a.ask)
	if err != nil {
		t.Fatal(err)
	}
	if got := a.asks(); strings.Join(got, ",") != "ed25519,ecdsa-p256" || rc.current().keyType != sshca.KeyECDSAP256 {
		t.Errorf("asks %v, key %s", got, rc.current().keyType)
	}
	stubborn := &certAsker{refuse: &certRefusal{status: 422, code: "wrong_key_type", keyType: sshca.KeyECDSAP256}}
	if _, err := obtainCert(context.Background(), sshca.KeyEd25519, stubborn.ask); err == nil || len(stubborn.asks()) != 2 {
		t.Errorf("stubborn: %v after %d asks", err, len(stubborn.asks()))
	}
	refused := &certAsker{refuse: &certRefusal{status: 403, code: "no_certificate_grant", message: "no grant"}}
	_, err = obtainCert(context.Background(), sshca.KeyEd25519, refused.ask)
	if certReason(err) != "no_certificate_grant" || len(refused.asks()) != 1 {
		t.Errorf("refused: %v %q", err, certReason(err))
	}
}

// A certificate that is not for the run's key, or not a user certificate, is
// not installed.
func TestACertificateForAnotherKeyIsRefused(t *testing.T) {
	ca := testCA(t, sshca.KeyEd25519)
	a := &certAsker{ca: ca, principals: []string{"deploy"}, life: time.Hour}
	_, otherPub, _ := sshca.GeneratePerRunKey(sshca.KeyEd25519)
	swapped := func(ctx context.Context, _ ssh.PublicKey) (*signedCertificate, error) { return a.ask(ctx, otherPub) }
	if _, err := obtainCert(context.Background(), sshca.KeyEd25519, swapped); !errors.Is(err, errNotThisKey) {
		t.Errorf("another key's certificate: %v", err)
	}
}

// SC-10: a certificate shorter than the run is renewed before it expires,
// and a host reached after the first one expired is reached with the renewed
// one; the renewal stops when the server refuses it for good.
func TestACertificateIsRenewedBeforeItExpires(t *testing.T) {
	ca := testCA(t, sshca.KeyEd25519)
	h := newCertHost(t, ca.PublicKey(), nil, "")
	a := &certAsker{ca: ca, principals: []string{"deploy"}, life: 3 * time.Second}
	rc, err := obtainCert(context.Background(), sshca.KeyEd25519, a.ask)
	if err != nil {
		t.Fatal(err)
	}
	first := rc.current().cert.Serial
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var said []string
	var mu sync.Mutex
	done := make(chan struct{})
	go func() {
		rc.renewLoop(ctx, time.Time{}, func(l string) { mu.Lock(); said = append(said, l); mu.Unlock() })
		close(done)
	}()
	time.Sleep(4 * time.Second) // the first certificate has expired
	if rc.current().cert.Serial == first {
		t.Fatal("not renewed")
	}
	r := (&sshRunner{knownHostsFile: knownHosts(t, h)}).withCertificate(rc)
	if code, _ := r.fanOut(context.Background(), []runnerproto.ManifestTarget{h.target("web01", "deploy")},
		buildRemoteCommand(&runnerproto.ManifestResponse{RunType: "bash", Body: "true"}), func(string) {}); code != 0 {
		t.Errorf("after the first expired: exit %d", code)
	}
	// The renewal keeps the run's key, and the socket still signs for the
	// certificate listed before it.
	if !bytes.Equal(rc.current().cert.Key.Marshal(), rcFirst(rc, first).cert.Key.Marshal()) {
		t.Error("the renewal made a new key")
	}
	if _, err := (certAgent{rc}).Sign(rcFirst(rc, first).cert, []byte("data")); err != nil {
		t.Errorf("the socket no longer signs for the certificate listed before the renewal: %v", err)
	}
	a.mu.Lock()
	a.refuse = &certRefusal{status: 409, code: "run_past_timeout"}
	a.mu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the renewal went on after a refusal for good")
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(strings.Join(said, "\n"), "certificate renewed") || !strings.Contains(strings.Join(said, "\n"), "run_past_timeout") {
		t.Errorf("said %v", said)
	}
}

func rcFirst(rc *runCert, serial uint64) *certSigner {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	for _, cs := range rc.past {
		if cs.cert.Serial == serial {
			return cs
		}
	}
	return nil
}

// A certificate that lasts the run is not renewed.
func TestACertificateThatLastsTheRunIsNotRenewed(t *testing.T) {
	ca := testCA(t, sshca.KeyEd25519)
	a := &certAsker{ca: ca, principals: []string{"deploy"}, life: 3 * time.Second}
	rc, err := obtainCert(context.Background(), sshca.KeyEd25519, a.ask)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { rc.renewLoop(context.Background(), time.Now().Add(time.Second), func(string) {}); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("renewing a certificate that lasts the run")
	}
	if n := len(a.asks()); n != 1 {
		t.Errorf("%d asks", n)
	}
}

// SC-13: the run's ssh-agent lists the certificate alone, signs for it (an
// RSA key with the SHA-2 algorithm asked for), and takes no change.
func TestTheRunsAgentHoldsTheCertificateAlone(t *testing.T) {
	ca := testCA(t, sshca.KeyRSA3072)
	h := newCertHost(t, ca.PublicKey(), nil, "")
	rc, err := obtainCert(context.Background(), sshca.KeyRSA3072, (&certAsker{ca: ca, principals: []string{"deploy"}, life: time.Hour}).ask)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "crn-ag-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "agent.sock")
	stop, err := serveCertAgent(sock, rc)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ag := agent.NewClient(conn)
	keys, err := ag.List()
	if err != nil || len(keys) != 1 || !bytes.Equal(keys[0].Blob, rc.current().cert.Marshal()) {
		t.Fatalf("list %v %v", keys, err)
	}
	if fi, err := os.Stat(sock); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("socket mode %v %v", fi, err)
	}
	extra, _, _ := sshca.GeneratePerRunKey(sshca.KeyEd25519)
	if err := ag.Add(agent.AddedKey{PrivateKey: extra}); err == nil {
		t.Error("Add was taken")
	}
	if err := ag.RemoveAll(); err == nil {
		t.Error("RemoveAll was taken")
	}
	if err := ag.Lock([]byte("x")); err == nil {
		t.Error("Lock was taken")
	}
	sig, err := ag.SignWithFlags(rc.current().cert, []byte("data"), agent.SignatureFlagRsaSha256)
	if err != nil || sig.Format != ssh.KeyAlgoRSASHA256 {
		t.Fatalf("sign: %v %+v", err, sig)
	}
	if err := rc.current().cert.Key.Verify([]byte("data"), sig); err != nil {
		t.Errorf("verify: %v", err)
	}
	// Logged in through the socket, as ssh would.
	signers, err := ag.Signers()
	if err != nil {
		t.Fatal(err)
	}
	host, port, _ := net.SplitHostPort(h.addr)
	_ = host
	cb, _ := (&sshRunner{knownHostsFile: knownHosts(t, h)}).hostKeyCallback()
	cl, err := ssh.Dial("tcp", h.addr, &ssh.ClientConfig{User: "deploy", Auth: []ssh.AuthMethod{ssh.PublicKeys(signers...)}, HostKeyCallback: cb})
	if err != nil {
		t.Fatalf("login through the agent (port %s): %v", port, err)
	}
	cl.Close()
	conn.Close()
	stop()
	if _, err := os.Stat(sock); !os.IsNotExist(err) {
		t.Errorf("socket left behind: %v", err)
	}
}

// A run that logs in with keys asks for no certificate, and a certificate
// run the server refuses ends with the refusal as its reason.
func TestTheExecutorAsksForACertificateOnlyForACertificateRun(t *testing.T) {
	ca := testCA(t, sshca.KeyEd25519)
	h := newCertHost(t, ca.PublicKey(), nil, "")
	a := &certAsker{ca: ca, principals: []string{"deploy"}, life: time.Hour}
	e := &executor{ssh: &sshRunner{knownHostsFile: knownHosts(t, h)}, settings: &settingsStore{},
		askCert: func(ctx context.Context, trace string, pub ssh.PublicKey) (*signedCertificate, error) {
			return a.ask(ctx, pub)
		}}
	keyRun := &runnerproto.ManifestResponse{TraceID: "t1", RunType: "bash", Body: "true",
		Targets: []runnerproto.ManifestTarget{{Name: "x", Address: "127.0.0.1", Port: 1, AuthKeyEnvVar: "nothing"}}}
	e.run(context.Background(), keyRun, &logBuffer{})
	if n := len(a.asks()); n != 0 {
		t.Errorf("a key run asked %d times", n)
	}
	// Terraform on a certificate scope asks for none either.
	tf := &runnerproto.ManifestResponse{TraceID: "t2", RunType: "terraform", SSHAuth: "certificate", SSHKeyType: sshca.KeyEd25519}
	if needsCertificate(tf) {
		t.Error("terraform needs a certificate")
	}

	certRun := &runnerproto.ManifestResponse{TraceID: "t3", RunType: "bash", Body: "true", SSHAuth: "certificate",
		SSHKeyType: sshca.KeyEd25519, Targets: []runnerproto.ManifestTarget{h.target("web01", "deploy")}}
	buf := &logBuffer{}
	if code := e.run(context.Background(), certRun, buf); code != 0 || len(a.asks()) != 1 ||
		!strings.Contains(buf.buf.String(), "logs in with an SSH certificate and nothing else") {
		t.Errorf("certificate run: exit %d, asks %v, log %s", code, a.asks(), buf.buf.String())
	}
	a.refuse = &certRefusal{status: 409, code: "ssh_certificates_off", message: "SSH certificates are off"}
	buf = &logBuffer{}
	if code := e.run(context.Background(), certRun, buf); code != -1 || !strings.Contains(buf.buf.String(), `"reason":"ssh_certificates_off"`) {
		t.Errorf("refused: exit %d, log %s", code, buf.buf.String())
	}
}

// SC-13 for a local toolchain: the run's own ssh-agent in place of the
// host's, no key wired, and a host behind a bastion left out and failing the
// run (SC-22 c).
func TestAnAnsibleCertificateRunGetsItsOwnAgent(t *testing.T) {
	stateDir, err := os.MkdirTemp("", "crn-st-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	t.Setenv("SSH_AUTH_SOCK", "/host/agent.sock")
	emit, lines := fakeToolchain(t, `echo "sock=$SSH_AUTH_SOCK"; test -S "$SSH_AUTH_SOCK" && echo sock-is-socket; echo "args=$*"`+"\n")
	ca := testCA(t, sshca.KeyEd25519)
	rc, err := obtainCert(context.Background(), sshca.KeyEd25519, (&certAsker{ca: ca, principals: []string{"deploy"}, life: time.Hour}).ask)
	if err != nil {
		t.Fatal(err)
	}
	keyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(keyDir, "deploy_key"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := &runnerproto.ManifestResponse{RunType: "ansible", Body: "- hosts: all\n", SSHAuth: "certificate", EnvPassthrough: []string{}, SSHKeyRef: "deploy_key",
		Targets: []runnerproto.ManifestTarget{{Name: "web01", AuthKeyEnvVar: "deploy_key"}, {Name: "web02", Via: "jump-1"}}}
	code, _ := runLocalToolchainReason(context.Background(), m, Config{StateDir: stateDir, KeyDir: keyDir}, rc, emit)
	out := strings.Join(lines(), "\n")
	if code != 1 || !strings.Contains(out, "sock="+stateDir) || !strings.Contains(out, "sock-is-socket") ||
		strings.Contains(out, "/host/agent.sock") || strings.Contains(out, "--private-key") ||
		!strings.Contains(out, "--limit all:!web02") || !strings.Contains(out, "host web02 is reached through the bastion jump-1") ||
		strings.Contains(out, keyDir) || !strings.Contains(out, "-e ansible_ssh_private_key_file= ") {
		t.Errorf("exit %d:\n%s", code, out)
	}
	// Without web02 the run succeeds; nothing is left in the state directory.
	m.Targets = m.Targets[:1]
	if code, _ := runLocalToolchainReason(context.Background(), m, Config{StateDir: stateDir}, rc, emit); code != 0 {
		t.Errorf("exit %d", code)
	}
	if left, _ := os.ReadDir(stateDir); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// SC-14: a certificate test tries every host handed with every login the
// certificate carries, and answers each.
func TestACertificateTestTriesEachHostAndLogin(t *testing.T) {
	ca := testCA(t, sshca.KeyEd25519)
	h1 := newCertHost(t, ca.PublicKey(), nil, "")
	h2 := newCertHost(t, ca.PublicKey(), nil, "ops") // refuses ops
	rc, err := obtainCert(context.Background(), sshca.KeyEd25519, (&certAsker{ca: ca, principals: []string{"deploy", "ops"}, life: time.Hour}).ask)
	if err != nil {
		t.Fatal(err)
	}
	r := (&sshRunner{knownHostsFile: knownHosts(t, h1, h2)}).withCertificate(rc)
	behind := h1.target("web03", "")
	behind.Via = "jump-1"
	res := r.tryCertificate(context.Background(), []runnerproto.ManifestTarget{h1.target("web01", ""), h2.target("web02", ""), behind}, rc.principals())
	got := map[string]string{}
	for _, p := range res.Hosts {
		got[p.Host+"/"+p.Login] = p.Result
	}
	want := map[string]string{"web01/deploy": "connected", "web01/ops": "connected", "web02/deploy": "connected", "web02/ops": "auth_refused"}
	if len(got) != len(want) {
		t.Fatalf("answers %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %s, want %s", k, got[k], v)
		}
	}
	// A host that never answers is cut off by the window, and the rest kept.
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	go func() {
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(io.Discard, c) }()
		}
	}()
	sh, sp, _ := net.SplitHostPort(silent.Addr().String())
	port, _ := strconv.Atoi(sp)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	res = r.tryCertificate(ctx, []runnerproto.ManifestTarget{h1.target("web01", ""), {Name: "quiet", Address: sh, Port: port}}, []string{"deploy"})
	if time.Since(start) > 4*time.Second || len(res.Hosts) != 1 || res.Hosts[0].Host != "web01" {
		t.Errorf("after %s: %+v", time.Since(start), res)
	}
}

// The review of SC4: the renewal is timed by the server's clock, not the
// agent's (Answers row 27).
func TestTheRenewalIsTimedByTheServersClock(t *testing.T) {
	ca := testCA(t, sshca.KeyEd25519)
	a := &certAsker{ca: ca, principals: []string{"deploy"}, life: time.Hour}
	skewed := func(ctx context.Context, pub ssh.PublicKey) (*signedCertificate, error) {
		got, err := a.ask(ctx, pub)
		if err != nil {
			return nil, err
		}
		// The server's clock is an hour behind the agent's: the certificate
		// ends an hour after the server's now, which the agent's clock reads
		// as now.
		cert, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(got.Certificate))
		c := cert.(*ssh.Certificate)
		c.ValidBefore -= uint64(time.Hour / time.Second)
		c.ValidAfter -= uint64(time.Hour / time.Second)
		if err := c.SignCert(rand.Reader, ca); err != nil {
			return nil, err
		}
		got.Certificate = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(c)))
		got.serverNow = got.serverNow.Add(-time.Hour)
		return got, nil
	}
	rc, err := obtainCert(context.Background(), sshca.KeyEd25519, skewed)
	if err != nil {
		t.Fatal(err)
	}
	if until := time.Until(rc.renewAt); until < 30*time.Minute {
		t.Errorf("renewal in %s, want about 40 minutes", until)
	}
}

// A certificate that ends earlier than the last (the agency's maximum
// lowered) is renewed again, not left to expire.
func TestAShorterRenewalIsRenewedAgain(t *testing.T) {
	ca := testCA(t, sshca.KeyEd25519)
	// 9 s, renewed at 6 s by one of 1 s, which ends 2 s sooner: renewed
	// again before it expires.
	a := &certAsker{ca: ca, principals: []string{"deploy"}, life: 9 * time.Second}
	rc, err := obtainCert(context.Background(), sshca.KeyEd25519, a.ask)
	if err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.life = time.Second
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 8500*time.Millisecond)
	defer cancel()
	go rc.renewLoop(ctx, time.Time{}, func(string) {})
	<-ctx.Done()
	if n := len(a.asks()); n < 3 {
		t.Errorf("%d asks: the shorter certificate was not renewed", n)
	}
}

// The review of SC4, finding 3 and 6: a manifest with no key type still asks
// (the server says why); an ask that failed in a way that may clear is asked
// again, a refusal is not; an answer that is not a user certificate of the
// run's key is refused.
func TestTheFirstAsk(t *testing.T) {
	ca := testCA(t, sshca.KeyEd25519)
	a := &certAsker{ca: ca, principals: []string{"deploy"}, life: time.Hour}
	if _, err := obtainCert(context.Background(), "", a.ask); err != nil || strings.Join(a.asks(), ",") != "ed25519" {
		t.Errorf("no key type: %v %v", err, a.asks())
	}
	old := firstAskBackoff
	firstAskBackoff = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { firstAskBackoff = old })
	flaky := &certAsker{ca: ca, principals: []string{"deploy"}, life: time.Hour}
	n := 0
	ask := func(ctx context.Context, pub ssh.PublicKey) (*signedCertificate, error) {
		if n++; n == 1 {
			return nil, &certRefusal{status: 502, code: "issuer_failed"}
		}
		if n == 2 {
			return nil, errors.New("connection reset")
		}
		return flaky.ask(ctx, pub)
	}
	if _, err := obtainCert(context.Background(), sshca.KeyEd25519, ask); err != nil || n != 3 {
		t.Errorf("flaky: %v after %d", err, n)
	}
	down := &certAsker{refuse: &certRefusal{status: 502, code: "issuer_failed"}}
	if _, err := obtainCert(context.Background(), sshca.KeyEd25519, down.ask); certReason(err) != "issuer_failed" || len(down.asks()) != 3 {
		t.Errorf("down: %q after %d", certReason(err), len(down.asks()))
	}
	hostCert := func(ctx context.Context, pub ssh.PublicKey) (*signedCertificate, error) {
		c := &ssh.Certificate{Key: pub, CertType: ssh.HostCert, ValidPrincipals: []string{"web01"}, ValidBefore: ssh.CertTimeInfinity}
		if err := c.SignCert(rand.Reader, ca); err != nil {
			return nil, err
		}
		return &signedCertificate{RunCertificateResponse: runnerproto.RunCertificateResponse{Certificate: string(ssh.MarshalAuthorizedKey(c))}}, nil
	}
	if _, err := obtainCert(context.Background(), sshca.KeyEd25519, hostCert); !errors.Is(err, errNotThisKey) {
		t.Errorf("a host certificate: %v", err)
	}
}

// A line written after the log is sealed is dropped: the envelope stays last.
func TestNothingIsWrittenAfterTheSeal(t *testing.T) {
	b := &logBuffer{}
	b.writeLine("one")
	b.seal(runnerproto.TrailingEnvelope{ExitCode: 0})
	b.writeLine("late")
	if strings.Contains(b.buf.String(), "late") {
		t.Errorf("%q", b.buf.String())
	}
}

// The review of SC4, finding 2: the exclusions join as the limit does.
func TestExcludeHosts(t *testing.T) {
	for in, want := range map[string]string{"": "all:!c", "web": "web:!c", "a,c,b": "a,c,b,!c"} {
		if got := excludeHosts(in, []string{"c"}); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// The review of SC4, finding 4: hosts that take the connection and never
// speak do not keep a later host from being tried.
func TestStalledHostsDoNotStarveACertificateTest(t *testing.T) {
	old := certTestPairTimeout
	certTestPairTimeout = 300 * time.Millisecond
	t.Cleanup(func() { certTestPairTimeout = old })
	ca := testCA(t, sshca.KeyEd25519)
	h := newCertHost(t, ca.PublicKey(), nil, "")
	rc, err := obtainCert(context.Background(), sshca.KeyEd25519, (&certAsker{ca: ca, principals: []string{"deploy"}, life: time.Hour}).ask)
	if err != nil {
		t.Fatal(err)
	}
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	go func() {
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(io.Discard, c) }()
		}
	}()
	sh, sp, _ := net.SplitHostPort(silent.Addr().String())
	port, _ := strconv.Atoi(sp)
	var targets []runnerproto.ManifestTarget
	for i := range 2 * certTestConcurrency {
		targets = append(targets, runnerproto.ManifestTarget{Name: "quiet" + strconv.Itoa(i), Address: sh, Port: port})
	}
	targets = append(targets, h.target("web01", ""))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	res := (&sshRunner{knownHostsFile: knownHosts(t, h)}).withCertificate(rc).tryCertificate(ctx, targets, []string{"deploy"})
	for _, p := range res.Hosts {
		if p.Host == "web01" && p.Result == "connected" {
			return
		}
	}
	t.Errorf("web01 not reached: %+v", res.Hosts)
}

// A host refuses a certificate held to another source address with nothing
// but "unable to authenticate", so the run's log names the addresses the
// certificate is held to, at the start and again at the refusal (found behind
// NAT on the RHEL 8 VM, 2026-12-14). A certificate with none says nothing.
func TestARefusedCertificateNamesItsSourceAddresses(t *testing.T) {
	ca := testCA(t, sshca.KeyEd25519)
	h := newCertHost(t, ca.PublicKey(), nil, "")
	a := &certAsker{ca: ca, principals: []string{"deploy"}, life: time.Hour, sourceAddr: "192.0.2.7/32"}
	e := &executor{ssh: &sshRunner{knownHostsFile: knownHosts(t, h)}, settings: &settingsStore{},
		askCert: func(ctx context.Context, trace string, pub ssh.PublicKey) (*signedCertificate, error) {
			return a.ask(ctx, pub)
		}}
	run := &runnerproto.ManifestResponse{TraceID: "t1", RunType: "bash", Body: "true", SSHAuth: "certificate",
		SSHKeyType: sshca.KeyEd25519, Targets: []runnerproto.ManifestTarget{h.target("web01", "deploy")}}
	buf := &logBuffer{}
	code := e.run(context.Background(), run, buf)
	log := buf.buf.String()
	if code == 0 || strings.Count(log, "held to the source address(es) 192.0.2.7/32") != 2 ||
		!strings.Contains(log, "cronomicon: connect: refused; the certificate is held") {
		t.Errorf("a refused certificate held to 192.0.2.7/32: exit %d, log:\n%s", code, log)
	}

	a.sourceAddr = ""
	buf = &logBuffer{}
	if code := e.run(context.Background(), run, buf); code != 0 || strings.Contains(buf.buf.String(), "source address") {
		t.Errorf("a certificate with no source address: exit %d, log:\n%s", code, buf.buf.String())
	}
}

// A host in FIPS mode refuses an ed25519 certificate with nothing but "unable
// to authenticate" at the client, so a refused login of an ed25519
// certificate names FIPS mode, in the run's log and in a certificate test's
// detail (which the readiness table shows); an ECDSA one does not (found on a
// RHEL 9.9 FIPS machine, 2026-12-15). The host here trusts another CA.
func TestARefusedEd25519CertificateNamesFIPSMode(t *testing.T) {
	for _, kt := range []string{sshca.KeyEd25519, sshca.KeyECDSAP256} {
		ca := testCA(t, kt)
		h := newCertHost(t, testCA(t, kt).PublicKey(), nil, "")
		a := &certAsker{ca: ca, principals: []string{"deploy"}, life: time.Hour}
		e := &executor{ssh: &sshRunner{knownHostsFile: knownHosts(t, h)}, settings: &settingsStore{},
			askCert: func(ctx context.Context, trace string, pub ssh.PublicKey) (*signedCertificate, error) {
				return a.ask(ctx, pub)
			}}
		run := &runnerproto.ManifestResponse{TraceID: "t1", RunType: "bash", Body: "true", SSHAuth: "certificate",
			SSHKeyType: kt, Targets: []runnerproto.ManifestTarget{h.target("web01", "deploy")}}
		buf := &logBuffer{}
		code := e.run(context.Background(), run, buf)
		log := buf.buf.String()
		named := strings.Contains(log, "cronomicon: connect: refused; the certificate is ed25519") &&
			strings.Contains(log, "Ed25519 keys are not allowed in FIPS mode")
		if code == 0 || named != (kt == sshca.KeyEd25519) {
			t.Errorf("%s: exit %d, FIPS named %v, log:\n%s", kt, code, named, log)
		}

		rc, err := obtainCert(context.Background(), kt, a.ask)
		if err != nil {
			t.Fatal(err)
		}
		res := (&sshRunner{knownHostsFile: knownHosts(t, h)}).withCertificate(rc).
			tryCertificate(context.Background(), []runnerproto.ManifestTarget{h.target("web01", "")}, rc.principals())
		if len(res.Hosts) != 1 || res.Hosts[0].Result != runnerproto.TestAuthRefused ||
			strings.Contains(res.Hosts[0].Detail, "FIPS mode") != (kt == sshca.KeyEd25519) ||
			!strings.Contains(res.Hosts[0].Detail, "unable to authenticate") {
			t.Errorf("%s: the test's answer %+v", kt, res.Hosts)
		}
	}
}

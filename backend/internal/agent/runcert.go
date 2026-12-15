package agent

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/ResetSmith/cronomicon/internal/runnerproto"
	"github.com/ResetSmith/cronomicon/internal/sshca"
)

// SSH certificates (2.5.8 SC-10, SC-13). A run of a scope that logs in with
// certificates makes a key pair of its own, in memory only, of the type the
// manifest names (SSHKeyType: the signing CA's), asks the server to sign its
// public half, and logs in with that certificate and nothing else: never a key
// kept on this runner, a delivered key or the host's ssh-agent (SC-7: nothing
// falls back to a key). The certificate lasts the run (its timeout, capped by
// the agency's maximum validity), and is renewed while the run runs.

// certAskTimeout bounds one request for a certificate.
const certAskTimeout = 30 * time.Second

// certAskAttempts bounds the wrong_key_type exchange: the CA may have changed
// type since the manifest, once (SC-10); a second refusal of the type the
// server itself named is an error, not a loop.
const certAskAttempts = 2

// askCertFunc asks the server to sign pub: a run's route or a test's.
type askCertFunc func(ctx context.Context, pub ssh.PublicKey) (*signedCertificate, error)

// certSigner is the per-run key with its certificate.
type certSigner struct {
	keyType string
	priv    crypto.Signer
	base    ssh.Signer // the per-run key, for the agent socket's signatures
	cert    *ssh.Certificate
	signer  ssh.Signer // the certificate signer the Go client logs in with
	resp    runnerproto.RunCertificateResponse
}

// certSourceAddresses is the certificate's source-address critical option
// (the runner's source addresses, 2.5.8 SC), "" when it has none.
func certSourceAddresses(c *ssh.Certificate) string {
	if c == nil {
		return ""
	}
	return strings.TrimSpace(c.CriticalOptions["source-address"])
}

// sourceAddressNote says what a certificate held to source addresses means
// for a host that sees the runner from elsewhere. A host's refusal of one
// reaches the client only as "unable to authenticate": the address the host
// saw is in its own sshd log and nowhere else (found behind NAT, 2026-12-14).
func sourceAddressNote(from string) string {
	return "the certificate is held to the source address(es) " + from +
		": a host that sees this runner from another address (through NAT or a proxy) refuses it, and its sshd log names the address it saw." +
		" Set the runner's source addresses to the addresses the hosts see"
}

// certUsesEd25519 reports whether a certificate's key or its CA's is ed25519.
func certUsesEd25519(c *ssh.Certificate) bool {
	if c == nil {
		return false
	}
	return c.Key != nil && c.Key.Type() == ssh.KeyAlgoED25519 ||
		c.SignatureKey != nil && c.SignatureKey.Type() == ssh.KeyAlgoED25519
}

// fipsEd25519Note names the likely cause when a host refuses an ed25519
// certificate. A host in FIPS mode refuses every one, and says so only in its
// own sshd log; Cronomicon reads a host's FIPS mode only in a setup run, so a
// host its agency prepares itself was refused with nothing but "unable to
// authenticate" (found on a RHEL 9.9 FIPS machine, 2026-12-15).
const fipsEd25519Note = "the certificate is ed25519 (its key or its CA): a host in FIPS mode refuses every ed25519 certificate, " +
	"and its sshd log says \"Ed25519 keys are not allowed in FIPS mode\". For such hosts the agency's CA must be ECDSA or RSA"

// runCert holds a run's (or a test's) certificate and renews it.
type runCert struct {
	ask askCertFunc
	now func() time.Time

	mu  sync.Mutex
	cur *certSigner
	// past holds every certificate this run was signed, by its blob, so the
	// agent socket still signs for one an ssh process listed before a renewal.
	past map[string]*certSigner
	// renewAt is the local time the certificate is to be renewed at; expires
	// the local time it stops being valid (both from the server's clock, by
	// the time left at its answer).
	renewAt, expires time.Time
}

// firstAskBackoff is how long a first ask that failed in a way that may clear
// (the network, a 5xx, 429) waits before the next; one more ask than waits.
var firstAskBackoff = []time.Duration{2 * time.Second, 5 * time.Second}

// obtainCert makes the per-run key and asks for its certificate. A manifest
// that names no key type (the agency has no issuer, or its type could not be
// read) still asks, with an ed25519 key, so the server says why
// (no_ssh_issuer, or wrong_key_type naming the type; the review of SC4,
// finding 3). An ask that failed in a way that may clear is asked again.
func obtainCert(ctx context.Context, keyType string, ask askCertFunc) (*runCert, error) {
	if keyType == "" {
		keyType = sshca.KeyEd25519
	}
	rc := &runCert{ask: ask, now: time.Now, past: map[string]*certSigner{}}
	for attempt := 0; ; attempt++ {
		err := rc.sign(ctx, keyType)
		if err == nil {
			return rc, nil
		}
		if attempt >= len(firstAskBackoff) || !askMayClear(err) {
			return nil, err
		}
		t := time.NewTimer(firstAskBackoff[attempt])
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, err
		case <-t.C:
		}
	}
}

// askMayClear: a failed ask that may succeed if asked again: no answer, a
// 5xx or 429. Any other refusal is the server's answer for good.
func askMayClear(err error) bool {
	if r, ok := errors.AsType[*certRefusal](err); ok {
		return r.status >= 500 || r.status == 429
	}
	var gen *keyGenError
	return !errors.As(err, &gen) && !errors.Is(err, errNotThisKey)
}

// keyGenError is a per-run key that could not be made.
type keyGenError struct{ err error }

func (e *keyGenError) Error() string { return "make the per-run key: " + e.err.Error() }
func (e *keyGenError) Unwrap() error { return e.err }

// errNotThisKey is an answer that is not a user certificate of the run's key.
var errNotThisKey = errors.New("the server answered with a certificate that is not a user certificate of this run's key")

// sign makes a key of keyType (or keeps the current one, for a renewal of the
// same type), asks for its certificate and installs it. A wrong_key_type
// answer makes a key of the type named and asks again, once.
func (rc *runCert) sign(ctx context.Context, keyType string) error {
	rc.mu.Lock()
	cur := rc.cur
	rc.mu.Unlock()
	var priv crypto.Signer
	var pub ssh.PublicKey
	if cur != nil && cur.keyType == keyType {
		priv, pub = cur.priv, cur.base.PublicKey()
	}
	for attempt := 1; ; attempt++ {
		if priv == nil {
			var err error
			if priv, pub, err = sshca.GeneratePerRunKey(keyType); err != nil {
				return &keyGenError{err}
			}
		}
		actx, cancel := context.WithTimeout(ctx, certAskTimeout)
		asked := rc.now()
		got, err := rc.ask(actx, pub)
		cancel()
		if r, ok := errors.AsType[*certRefusal](err); ok && r.code == "wrong_key_type" && r.keyType != "" &&
			r.keyType != keyType && attempt < certAskAttempts {
			keyType, priv = r.keyType, nil
			continue
		}
		if err != nil {
			return err
		}
		cs, err := installable(keyType, priv, pub, got)
		if err != nil {
			return err
		}
		rc.install(cs, got.serverNow, asked)
		return nil
	}
}

// installable checks what the server answered is a user certificate of this
// key, and builds its signer.
func installable(keyType string, priv crypto.Signer, pub ssh.PublicKey, got *signedCertificate) (*certSigner, error) {
	parsed, _, _, _, err := ssh.ParseAuthorizedKey([]byte(got.Certificate))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errNotThisKey, err)
	}
	cert, ok := parsed.(*ssh.Certificate)
	if !ok || cert.CertType != ssh.UserCert || !bytes.Equal(cert.Key.Marshal(), pub.Marshal()) {
		return nil, errNotThisKey
	}
	base, err := ssh.NewSignerFromSigner(priv)
	if err != nil {
		return nil, err
	}
	signer, err := ssh.NewCertSigner(cert, base)
	if err != nil {
		return nil, err
	}
	return &certSigner{keyType: keyType, priv: priv, base: base, cert: cert, signer: signer, resp: got.RunCertificateResponse}, nil
}

// install makes cs the current certificate and times its renewal: when a
// third of its life is left, by the server's clock (its Date at the answer,
// else the agent's own at the request), so a skewed agent clock does not
// renew late.
func (rc *runCert) install(cs *certSigner, serverNow, asked time.Time) {
	if serverNow.IsZero() {
		serverNow = asked
	}
	before := time.Unix(int64(cs.cert.ValidBefore), 0)
	after := time.Unix(int64(cs.cert.ValidAfter), 0)
	left := before.Sub(serverNow)
	life := before.Sub(after)
	if life <= 0 || life > left {
		life = left
	}
	local := rc.now()
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.cur = cs
	rc.past[string(cs.cert.Marshal())] = cs
	rc.expires = local.Add(left)
	rc.renewAt = local.Add(left - life/3)
}

// current is the certificate signer to log in with now.
func (rc *runCert) current() *certSigner {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.cur
}

// authMethod is the Go client's login: read at every connection, so a host the
// fan-out reaches after a renewal is offered the renewed certificate.
func (rc *runCert) authMethod() ssh.AuthMethod {
	return ssh.PublicKeysCallback(func() ([]ssh.Signer, error) {
		return []ssh.Signer{rc.current().signer}, nil
	})
}

// principals are the logins the current certificate carries.
func (rc *runCert) principals() []string {
	return append([]string(nil), rc.current().cert.ValidPrincipals...)
}

// renewBackoff is how long a failed renewal waits before it asks again.
var renewBackoff = []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, 60 * time.Second}

// renewLoop renews the certificate while ctx lives: at renewAt, and after a
// failure again with backoff (at most every minute) for as long as the run
// runs. A run the server refuses for good (past its timeout, no longer
// certificate-bound, a grant gone) is not renewed again.
// say writes a line to the run's log.
//
// needUntil is the local time the run must end by (its start plus its
// timeout; zero for a run with none): a certificate valid past it is not
// renewed, and neither is one a renewal could not extend.
func (rc *runCert) renewLoop(ctx context.Context, needUntil time.Time, say func(string)) {
	failures := 0
	for {
		rc.mu.Lock()
		wait := rc.renewAt.Sub(rc.now())
		keyType, expires := rc.cur.keyType, rc.expires
		rc.mu.Unlock()
		if failures == 0 && !needUntil.IsZero() && !expires.Before(needUntil) {
			return // it lasts the run
		}
		if failures > 0 {
			wait = renewBackoff[min(failures-1, len(renewBackoff)-1)]
		}
		t := time.NewTimer(max(wait, 0))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		err := rc.sign(ctx, keyType)
		if err == nil {
			failures = 0
			c := rc.current()
			say(fmt.Sprintf("cronomicon: ssh: certificate renewed (serial %s, valid until %s)", c.resp.Serial, c.resp.ValidBefore))
			rc.mu.Lock()
			moved := rc.expires.Sub(expires)
			rc.mu.Unlock()
			if moved > -time.Second && moved < time.Second {
				return // the server signs the same end: the run's timeout is reached
			}
			// Later, or earlier (the agency's maximum lowered meanwhile: the
			// review of SC4, finding 5): renewed again when its time comes.
			continue
		}
		if ctx.Err() != nil {
			return
		}
		if r, ok := errors.AsType[*certRefusal](err); ok && r.status != 429 && r.status < 500 {
			// The server's answer for good (run_past_timeout, run_not_running,
			// a grant removed, certificates off): connections open stay up,
			// new ones fail when the certificate expires.
			say("cronomicon: ssh: the certificate was not renewed: " + err.Error())
			return
		}
		failures++
		rc.mu.Lock()
		expired := !rc.now().Before(rc.expires)
		rc.mu.Unlock()
		if failures == 1 || expired {
			say("cronomicon: ssh: renewing the certificate failed, asking again: " + err.Error())
		}
	}
}

// certAgent is the ssh-agent a local toolchain of a certificate run is given
// (SC-13): it lists the run's certificate and signs with the run's key, and
// nothing else. A process may not add, remove or lock keys through it.
type certAgent struct{ rc *runCert }

var errAgentReadOnly = errors.New("this run's ssh-agent holds the run's certificate only, and takes no change")

func (a certAgent) List() ([]*agent.Key, error) {
	c := a.rc.current()
	return []*agent.Key{{Format: c.cert.Type(), Blob: c.cert.Marshal(), Comment: c.cert.KeyId}}, nil
}

func (a certAgent) Sign(key ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	return a.SignWithFlags(key, data, 0)
}

// SignWithFlags signs for a certificate this run was signed. An RSA key signs
// with the SHA-2 algorithm asked for: sshd from 8.8 refuses SHA-1.
func (a certAgent) SignWithFlags(key ssh.PublicKey, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	blob := key.Marshal()
	a.rc.mu.Lock()
	cs := a.rc.past[string(blob)]
	a.rc.mu.Unlock()
	if cs == nil {
		return nil, errors.New("this run's ssh-agent holds no such key")
	}
	algo := ""
	switch {
	case flags&agent.SignatureFlagRsaSha512 != 0:
		algo = ssh.KeyAlgoRSASHA512
	case flags&agent.SignatureFlagRsaSha256 != 0:
		algo = ssh.KeyAlgoRSASHA256
	}
	if algo == "" {
		return cs.base.Sign(rand.Reader, data)
	}
	as, ok := cs.base.(ssh.AlgorithmSigner)
	if !ok {
		return nil, errors.New("this run's key cannot sign with " + algo)
	}
	return as.SignWithAlgorithm(rand.Reader, data, algo)
}

func (a certAgent) Signers() ([]ssh.Signer, error) {
	return []ssh.Signer{a.rc.current().signer}, nil
}

func (certAgent) Add(agent.AddedKey) error   { return errAgentReadOnly }
func (certAgent) Remove(ssh.PublicKey) error { return errAgentReadOnly }
func (certAgent) RemoveAll() error           { return errAgentReadOnly }
func (certAgent) Lock([]byte) error          { return errAgentReadOnly }
func (certAgent) Unlock([]byte) error        { return errAgentReadOnly }
func (certAgent) Extension(string, []byte) ([]byte, error) {
	return nil, agent.ErrExtensionUnsupported
}

// certReason is the run's status reason for a certificate the server would
// not sign: its refusal code (no_certificate_grant, ssh_certificates_off, …).
func certReason(err error) string {
	if r, ok := errors.AsType[*certRefusal](err); ok {
		return plainCode(r.code)
	}
	return ""
}

// maxUnixSocketPath is the longest path a unix socket may have (sun_path,
// less its terminating NUL).
const maxUnixSocketPath = 107

// serveCertAgent serves rc's certAgent on a unix socket at path, readable by
// this user alone; stop closes it and every connection, and removes it.
func serveCertAgent(path string, rc *runCert) (stop func(), err error) {
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		l.Close()
		return nil, err
	}
	var (
		mu     sync.Mutex
		conns  = map[net.Conn]bool{}
		closed bool
		wg     sync.WaitGroup
	)
	wg.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			if closed {
				mu.Unlock()
				c.Close()
				return
			}
			conns[c] = true
			mu.Unlock()
			wg.Go(func() {
				_ = agent.ServeAgent(certAgent{rc}, c)
				c.Close()
				mu.Lock()
				delete(conns, c)
				mu.Unlock()
			})
		}
	})
	var once sync.Once
	return func() {
		once.Do(func() {
			mu.Lock()
			closed = true
			for c := range conns {
				c.Close()
			}
			mu.Unlock()
			l.Close()
			wg.Wait()
			_ = os.Remove(path)
		})
	}, nil
}

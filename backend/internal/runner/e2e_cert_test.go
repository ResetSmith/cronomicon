package runner

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/agent"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/settings"
	"github.com/ResetSmith/cronomicon/internal/sshca"
)

// 2.5.8 SC4, end to end: the real server signs with the agency's built-in
// CA, the real agent makes its per-run key, asks, and logs in to a host that
// trusts that CA and nothing else; then a connection test with a certificate
// through the same agent.
func TestRunnerAgentE2ECertificateRunAndTest(t *testing.T) {
	h := newE2EHarness(t, "from the certificate host")
	svc := h.svc
	enableInjection(svc) // a KEK, to seal the CA
	ctx := context.Background()
	if _, err := svc.db.Exec(`INSERT OR IGNORE INTO agencies (id, name, created_at) VALUES (?, ?, ?)`, opsAgencyID, opsAgencyName, now()); err != nil {
		t.Fatal(err)
	}
	if err := settings.EnableSSHCertificatesOnNewInstallation(ctx, svc.db); err != nil {
		t.Fatal(err)
	}
	if _, err := settings.CreateBuiltinSSHCA(ctx, svc.db, svc.cfg, opsAgencyID,
		settings.BuiltinSSHCAInput{Slot: sshca.SlotActive, Algorithm: "ecdsa-p256", AcknowledgeCustody: true}, "alice"); err != nil {
		t.Fatalf("a CA: %v", err)
	}
	cas, err := settings.ListAgencySSHCAs(ctx, svc.db, opsAgencyID)
	if err != nil || len(cas) != 1 {
		t.Fatalf("CAs: %v %v", cas, err)
	}
	caPub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(cas[0].PublicKey))
	if err != nil {
		t.Fatal(err)
	}

	// A host that trusts the CA's user certificates, and no key.
	hostSigner, _ := ssh.NewSignerFromKey(mustEd25519(t))
	var mu sync.Mutex
	var logins []string
	checker := &ssh.CertChecker{IsUserAuthority: func(a ssh.PublicKey) bool { return bytes.Equal(a.Marshal(), caPub.Marshal()) }}
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		p, err := checker.Authenticate(conn, key)
		if err == nil {
			c := key.(*ssh.Certificate)
			mu.Lock()
			logins = append(logins, conn.User()+" "+c.KeyId+" "+sshca.KeyTypeOf(c.Key))
			mu.Unlock()
		}
		return p, err
	}}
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
			go e2eServeSSHConn(c, cfg, "from the certificate host")
		}
	}()
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	knownHosts := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(knownHosts, []byte("["+host+"]:"+portStr+" "+string(ssh.MarshalAuthorizedKey(hostSigner.PublicKey()))), 0o600); err != nil {
		t.Fatal(err)
	}

	// The scope logs in with certificates; its one host is that one.
	scopeID := db.NewID()
	mustDB(t, svc, `INSERT INTO scopes(id, name, source, created_at) VALUES (?, 'certweb', 'cronomicon', ?)`, scopeID, now())
	ownScopeForOps(t, svc, scopeID)
	mustDB(t, svc, `UPDATE scopes SET ssh_auth = 'certificate' WHERE id = ?`, scopeID)
	mustDB(t, svc, `INSERT INTO scope_hosts(scope_id, host) VALUES (?, 'web01')`, scopeID)
	mustDB(t, svc, `INSERT INTO ssh_hosts(id, hostname, address, port, username, owner_agency, created_at) VALUES (?, 'web01', ?, ?, 'deploy', ?, ?)`,
		db.NewID(), host, port, opsAgencyID, now())
	insertJobDef(t, svc, "cert-job", "bash", "echo from-job", 0)
	ownJobForOps(t, svc, "cert-job")
	traceID := queueOpsRun(t, svc, "cert-job", "certweb")

	acfg := h.agentConfig(t, "cert-runner", "AGENT_KEY") // its own key, which the host does not take
	acfg.KnownHostsFile = knownHosts
	a, err := agent.New(acfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	actx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { _ = a.Run(actx); close(done) }()
	defer func() { cancel(); <-done }()

	var runnerID string
	if !waitFor(t, 5*time.Second, func() bool {
		_ = svc.db.QueryRow(`SELECT id FROM runners WHERE name = 'cert-runner' AND features LIKE '%ssh-certificates%'`).Scan(&runnerID)
		return runnerID != ""
	}) {
		t.Fatal("the agent did not register with ssh-certificates")
	}
	// The run waits for a grant, then is claimed.
	mustDB(t, svc, `INSERT INTO runner_cert_grants (runner_id, scope_id, principal, agency_id, granted_by, granted_at) VALUES (?, ?, 'deploy', ?, 't', 't')`,
		runnerID, scopeID, opsAgencyID)
	if !waitFor(t, 10*time.Second, func() bool { st, _ := h.runStatus(t, traceID); return st == "success" || st == "failure" }) {
		st, _ := h.runStatus(t, traceID)
		t.Fatalf("the run did not end: %q", st)
	}
	lines, _ := linesTo(mustLogPath(t, svc, traceID))
	log := strings.Join(lines, "\n")
	if st, _ := h.runStatus(t, traceID); st != "success" || !strings.Contains(log, "logs in with an SSH certificate and nothing else (ecdsa-p256 key") ||
		!strings.Contains(log, "[web01] from the certificate host") {
		t.Fatalf("run %s:\n%s", st, log)
	}
	mu.Lock()
	got := strings.Join(logins, ",")
	mu.Unlock()
	if got != "deploy crn:"+traceID+":"+runnerID+":"+jobUIDOf(t, svc, "cert-job")+" ecdsa-p256" {
		t.Errorf("the host saw %q", got)
	}
	var purpose string
	if err := svc.db.QueryRow(`SELECT purpose FROM ssh_cert_issuances WHERE trace_id = ?`, traceID).Scan(&purpose); err != nil || purpose != "run" {
		t.Errorf("ledger: %q %v", purpose, err)
	}

	// A connection test with a certificate, asked as a person would.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/runners/"+runnerID+"/connection-tests",
		strings.NewReader(`{"auth":"certificate","scope":"certweb"}`))
	req.SetPathValue("id", runnerID)
	req = req.WithContext(auth.WithIdentity(req.Context(), auth.Identity{Email: "ops@example.com"}))
	rec := httptest.NewRecorder()
	svc.HandleRequestConnectionTest(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("ask the test: %d %s", rec.Code, rec.Body)
	}
	ct := asTest(t, rec)
	var status, detail string
	if !waitFor(t, 15*time.Second, func() bool {
		_ = svc.db.QueryRow(`SELECT status, COALESCE(detail, '') FROM runner_tests WHERE id = ?`, ct.ID).Scan(&status, &detail)
		return status == "connected" || status == "failed" || status == "refused" || status == "timed_out"
	}) || status != "connected" {
		t.Fatalf("the test: %q %q", status, detail)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(logins) != 2 || !strings.HasPrefix(logins[1], "deploy crn:test:"+ct.ID+":"+runnerID+" ecdsa-p256") {
		t.Errorf("the host saw %v", logins)
	}
}

func mustDB(t *testing.T, svc *Service, q string, args ...any) {
	t.Helper()
	if _, err := svc.db.Exec(q, args...); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
}

func jobUIDOf(t *testing.T, svc *Service, name string) string {
	t.Helper()
	var uid string
	if err := svc.db.QueryRow(`SELECT COALESCE(uid, '-') FROM jobs WHERE name = ?`, name).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	return uid
}

func mustEd25519(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

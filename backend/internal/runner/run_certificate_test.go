package runner

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/runnerproto"
	"github.com/ResetSmith/cronomicon/internal/settings"
	"github.com/ResetSmith/cronomicon/internal/sshca"
)

// certFixture is an agency (a1, alpha) with a built-in ed25519 CA in its
// active slot, a certificate scope "web", an agent r1 that declares
// ssh-certificates and is granted deploy on web and ops on every scope, a job
// with a ten-minute timeout, and r2, another agent of the agency.
type certFixture struct {
	svc *Service
	as  *auth.Service
	ctx context.Context
}

func newCertFixture(t *testing.T) *certFixture {
	t.Helper()
	svc := newTestService(t)
	enableInjection(svc) // a KEK, to seal the CA
	f := &certFixture{svc: svc, as: authSvc(t, svc), ctx: context.Background()}
	insertAgencyRow(t, svc, "a1", "alpha")
	if err := settings.EnableSSHCertificatesOnNewInstallation(f.ctx, svc.db); err != nil {
		t.Fatal(err)
	}
	if _, err := settings.CreateBuiltinSSHCA(f.ctx, svc.db, svc.cfg, "a1",
		settings.BuiltinSSHCAInput{Slot: sshca.SlotActive, Algorithm: "ed25519", AcknowledgeCustody: true}, "alice"); err != nil {
		t.Fatalf("a CA: %v", err)
	}
	f.exec(t, `INSERT INTO scopes (id, name, source, created_at, owner_agency, ssh_auth) VALUES ('sc-web', 'web', 'cronomicon', 't', 'a1', 'certificate')`)
	for _, id := range []string{"r1", "r2"} {
		insertRunner(t, svc, id, id, "online", []string{"bash", "ansible", "terraform"})
		f.exec(t, `UPDATE runners SET owner_agency = 'a1', features = '["ssh-certificates"]' WHERE id = ?`, id)
		addRunnerAgency(t, svc, id, "a1")
		bindRunnerToken(t, svc, "crn_run_"+id, id)
	}
	f.exec(t, `INSERT INTO runner_cert_grants (runner_id, scope_id, principal, agency_id, granted_by, granted_at)
	           VALUES ('r1', 'sc-web', 'deploy', 'a1', 't', 't'), ('r1', '', 'ops', 'a1', 't', 't')`)
	f.exec(t, `INSERT INTO jobs (uid, name, source, run_type, command, scope, timeout_seconds, concurrency_policy, synced_at, owner_agency)
	           VALUES ('uid-j', 'deploy', 'cronomicon', 'bash', 'echo', 'web', 600, 'Allow', 't', 'a1')`)
	return f
}

func (f *certFixture) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := f.svc.db.Exec(q, args...); err != nil {
		t.Fatalf("seed: %v\n%s", err, q)
	}
}

// run inserts a running run of the job on scope web, claimed by r1.
func (f *certFixture) run(t *testing.T, id, runType, startedAt string) {
	t.Helper()
	f.exec(t, `INSERT INTO runs (id, job_name, job_source, job_uid, run_type, scope, agencies_json, status, runner_id,
	                             triggered_by, trigger_kind, executor, started_at, created_at)
	           VALUES (?, 'deploy', 'cronomicon', 'uid-j', ?, 'web', '["alpha"]', 'running', 'r1', 'test', 'manual', 'runner', ?, ?)`,
		id, runType, startedAt, startedAt)
	f.exec(t, `INSERT OR IGNORE INTO run_agencies (run_id, agency) VALUES (?, 'alpha')`, id)
}

func (f *certFixture) ask(t *testing.T, traceID, runnerID string, pub ssh.PublicKey) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(runnerproto.RunCertificateRequest{PublicKey: string(ssh.MarshalAuthorizedKey(pub))})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/"+traceID+"/ssh-certificate", strings.NewReader(string(body)))
	req.SetPathValue("traceId", traceID)
	req.Header.Set("Authorization", "Bearer crn_run_"+runnerID)
	rec := httptest.NewRecorder()
	f.as.RequireRunner(http.HandlerFunc(f.svc.HandleRunCertificate)).ServeHTTP(rec, req)
	return rec
}

func edKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func readCert(t *testing.T, rec *httptest.ResponseRecorder) (runnerproto.RunCertificateResponse, *ssh.Certificate) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("certificate: %d %s", rec.Code, rec.Body)
	}
	var out runnerproto.RunCertificateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(out.Certificate))
	if err != nil {
		t.Fatalf("parse the certificate: %v", err)
	}
	return out, k.(*ssh.Certificate)
}

func code(rec *httptest.ResponseRecorder) string {
	var e struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	return e.Code
}

// 2.5.8 SC-10: the run's certificate names the grants' principals, lasts to
// the run's timeout, carries the source addresses, names the run in its key
// id and is in the ledger; asking again is a renewal; a login the run knows
// narrows it; an Ansible run gets permit-pty.
func TestARunsCertificate(t *testing.T) {
	f := newCertFixture(t)
	started := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	f.run(t, "run-1", "bash", started.Format(time.RFC3339))
	f.exec(t, `UPDATE runners SET cert_source_addresses = '["192.0.2.10","10.0.0.0/8"]' WHERE id = 'r1'`)

	out, c := readCert(t, f.ask(t, "run-1", "r1", edKey(t)))
	if out.Purpose != "run" || out.KeyID != "crn:run-1:r1:uid-j" || c.KeyId != out.KeyID {
		t.Errorf("purpose %q key id %q", out.Purpose, out.KeyID)
	}
	if strings.Join(c.ValidPrincipals, ",") != "deploy,ops" {
		t.Errorf("principals %v", c.ValidPrincipals)
	}
	if len(c.Extensions) != 0 {
		t.Errorf("a shell run's extensions: %v", c.Extensions)
	}
	if got := c.CriticalOptions[sshca.OptSourceAddress]; got != "192.0.2.10,10.0.0.0/8" {
		t.Errorf("source-address %q", got)
	}
	if want := started.Add(600 * time.Second).Unix(); int64(c.ValidBefore) != want {
		t.Errorf("valid before %d, want the run's timeout %d", c.ValidBefore, want)
	}
	var purpose, scopeID, scopeName, runner string
	if err := f.svc.db.QueryRow(`SELECT purpose, scope_id, scope_name, runner_id FROM ssh_cert_issuances WHERE key_id = ?`, out.KeyID).
		Scan(&purpose, &scopeID, &scopeName, &runner); err != nil || purpose != "run" || scopeID != "sc-web" || scopeName != "web" || runner != "r1" {
		t.Errorf("ledger: %v %q %q %q %q", err, purpose, scopeID, scopeName, runner)
	}

	out, _ = readCert(t, f.ask(t, "run-1", "r1", edKey(t)))
	if out.Purpose != "renewal" {
		t.Errorf("the second certificate's purpose %q", out.Purpose)
	}

	// A login the run knows narrows the principals.
	f.exec(t, `UPDATE runs SET ssh_user = 'deploy' WHERE id = 'run-1'`)
	if _, c = readCert(t, f.ask(t, "run-1", "r1", edKey(t))); strings.Join(c.ValidPrincipals, ",") != "deploy" {
		t.Errorf("narrowed principals %v", c.ValidPrincipals)
	}

	// An Ansible run: permit-pty and nothing else.
	f.run(t, "run-a", "ansible", started.Format(time.RFC3339))
	if _, c = readCert(t, f.ask(t, "run-a", "r1", edKey(t))); len(c.Extensions) != 1 || c.Extensions[sshca.ExtPermitPTY] != "" {
		t.Errorf("an Ansible run's extensions: %v", c.Extensions)
	} else if _, ok := c.Extensions[sshca.ExtPermitPTY]; !ok {
		t.Errorf("an Ansible run without permit-pty: %v", c.Extensions)
	}

	// The manifest names the key the CA wants.
	if got, err := settings.SSHPerRunKeyType(f.ctx, f.svc.db, "a1", "active"); err != nil || got != sshca.KeyEd25519 {
		t.Errorf("the per-run key type: %q %v", got, err)
	}
}

// What is refused, and with what.
func TestARunsCertificateRefusals(t *testing.T) {
	f := newCertFixture(t)
	now := time.Now().UTC().Format(time.RFC3339)
	f.run(t, "run-1", "bash", now)

	// Another runner's run: not found.
	if rec := f.ask(t, "run-1", "r2", edKey(t)); rec.Code != http.StatusNotFound {
		t.Errorf("another runner's run: %d %s", rec.Code, rec.Body)
	}
	// A key of another type than the CA signs: wrong_key_type, naming it.
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecPub, _ := ssh.NewPublicKey(&ec.PublicKey)
	rec := f.ask(t, "run-1", "r1", ecPub)
	var wk runnerproto.WrongKeyTypeResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &wk)
	if rec.Code != http.StatusUnprocessableEntity || wk.Code != "wrong_key_type" || wk.KeyType != sshca.KeyEd25519 {
		t.Errorf("an ECDSA key under an ed25519 CA: %d %s", rec.Code, rec.Body)
	}
	// A Terraform run.
	f.run(t, "run-tf", "terraform", now)
	if rec := f.ask(t, "run-tf", "r1", edKey(t)); rec.Code != http.StatusUnprocessableEntity || code(rec) != "run_takes_no_certificate" {
		t.Errorf("a Terraform run: %d %s", rec.Code, rec.Body)
	}
	// A run that has passed its timeout.
	f.run(t, "run-old", "bash", time.Now().UTC().Add(-time.Hour).Format(time.RFC3339))
	if rec := f.ask(t, "run-old", "r1", edKey(t)); rec.Code != http.StatusConflict || code(rec) != "run_past_timeout" {
		t.Errorf("a run past its timeout: %d %s", rec.Code, rec.Body)
	}
	// A run that has ended.
	f.exec(t, `UPDATE runs SET status = 'success' WHERE id = 'run-old'`)
	if rec := f.ask(t, "run-old", "r1", edKey(t)); rec.Code != http.StatusConflict || code(rec) != "run_not_running" {
		t.Errorf("an ended run: %d %s", rec.Code, rec.Body)
	}
	// A login the runner is not granted: no principal, nothing signed.
	f.exec(t, `UPDATE runs SET ssh_user = 'root' WHERE id = 'run-1'`)
	if rec := f.ask(t, "run-1", "r1", edKey(t)); rec.Code != http.StatusForbidden || code(rec) != "no_certificate_grant" {
		t.Errorf("an ungranted login: %d %s", rec.Code, rec.Body)
	}
	f.exec(t, `UPDATE runs SET ssh_user = NULL WHERE id = 'run-1'`)

	// A key scope's run, never certified before: scope_not_certificate.
	f.exec(t, `UPDATE scopes SET ssh_auth = 'key' WHERE id = 'sc-web'`)
	if rec := f.ask(t, "run-1", "r1", edKey(t)); rec.Code != http.StatusConflict || code(rec) != "scope_not_certificate" {
		t.Errorf("a key scope's run: %d %s", rec.Code, rec.Body)
	}
	// SC-8: a run certified while its scope was certificate is renewed after
	// the switch back to keys.
	f.exec(t, `UPDATE scopes SET ssh_auth = 'certificate' WHERE id = 'sc-web'`)
	readCert(t, f.ask(t, "run-1", "r1", edKey(t)))
	f.exec(t, `UPDATE scopes SET ssh_auth = 'key' WHERE id = 'sc-web'`)
	if out, _ := readCert(t, f.ask(t, "run-1", "r1", edKey(t))); out.Purpose != "renewal" {
		t.Errorf("a renewal after the switch back: %q", out.Purpose)
	}
	// Revoke is "stop signing": with its grants gone, not even a renewal.
	f.exec(t, `DELETE FROM runner_cert_grants`)
	if rec := f.ask(t, "run-1", "r1", edKey(t)); rec.Code != http.StatusForbidden || code(rec) != "no_certificate_grant" {
		t.Errorf("a renewal with no grant: %d %s", rec.Code, rec.Body)
	}
	// Nothing refused was recorded.
	var n int
	_ = f.svc.db.QueryRow(`SELECT COUNT(*) FROM ssh_cert_issuances`).Scan(&n)
	if n != 2 {
		t.Errorf("ledger rows %d, want the two signed", n)
	}
}

// SC-15: a deregister, and the reaper's delete, stamp every unexpired
// certificate of the runner revoked.
func TestADeregisterRevokesTheRunnersCertificates(t *testing.T) {
	f := newCertFixture(t)
	f.run(t, "run-1", "bash", time.Now().UTC().Format(time.RFC3339))
	readCert(t, f.ask(t, "run-1", "r1", edKey(t)))
	f.svc.deregisterRunner(f.ctx, "r1", "r1")
	var at, by string
	if err := f.svc.db.QueryRow(`SELECT COALESCE(revoked_at, ''), COALESCE(revoked_by, '') FROM ssh_cert_issuances`).Scan(&at, &by); err != nil ||
		at == "" || by != "system" {
		t.Errorf("after the reaper's delete: %v %q %q", err, at, by)
	}
}

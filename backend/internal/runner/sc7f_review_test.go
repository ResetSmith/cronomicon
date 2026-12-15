package runner

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/runref"
	"github.com/ResetSmith/cronomicon/internal/settings"
	"github.com/ResetSmith/cronomicon/internal/sshca"
	"github.com/ResetSmith/cronomicon/internal/sshsetup"
)

// The review of 2.5.8, item 7: a started run keeps its renewals after its
// agency is renamed (its snapshot keeps the old name; the run's stamped
// owner does not change).
func TestSC7f_ARenewalSurvivesARenameOfTheAgency(t *testing.T) {
	f := newCertFixture(t)
	started := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	f.run(t, "run-1", "bash", started.Format(time.RFC3339))
	readCert(t, f.ask(t, "run-1", "r1", edKey(t)))
	f.exec(t, `UPDATE agencies SET name = 'alpha-renamed' WHERE id = 'a1'`)
	out, _ := readCert(t, f.ask(t, "run-1", "r1", edKey(t)))
	if out.Purpose != "renewal" {
		t.Errorf("after the rename: purpose %q", out.Purpose)
	}
	// A run of another agency's name that no agency holds, with no stamped
	// owner to fall back on, is still refused.
	f.run(t, "run-2", "bash", started.Format(time.RFC3339))
	f.exec(t, `UPDATE runs SET owner_agency = NULL, agencies_json = '["nobody"]' WHERE id = 'run-2'`)
	if rec := f.ask(t, "run-2", "r1", edKey(t)); rec.Code == 200 {
		t.Errorf("a run of no agency was signed: %s", rec.Body)
	}
}

// The review of 2.5.8, item 1: a setup run started to log in with a
// certificate (it names no key) is not handed out once its scope has
// switched to keys; one that names a key, and one on a certificate scope,
// are.
func TestSC7f_ASetupRunStartedForCertificatesIsRefusedAfterASwitch(t *testing.T) {
	f := newCertFixture(t)
	f.exec(t, `INSERT INTO runs (id, job_name, job_source, run_type, scope, agencies_json, status, runner_id, triggered_by, trigger_kind,
	                             executor, started_at, created_at, setup_action, ssh_user, ssh_credential)
	           VALUES ('s-cert', 'cronomicon:setup:retire', 'cronomicon', 'ansible', 'web', '["alpha"]', 'running', 'r1', 't', 'manual', 'runner', 't', 't', 'retire', 'deploy', NULL),
	                  ('s-key', 'cronomicon:setup:prepare_new', 'cronomicon', 'ansible', 'web', '["alpha"]', 'running', 'r1', 't', 'manual', 'runner', 't', 't', 'prepare_new', 'deploy', 'k')`)
	for _, id := range []string{"s-cert", "s-key"} {
		if r, err := runref.RefuseDispatch(f.ctx, f.svc.db, id); err != nil || r != nil {
			t.Errorf("%s on a certificate scope: %v %v", id, r, err)
		}
	}
	f.exec(t, `UPDATE scopes SET ssh_auth = 'key' WHERE id = 'sc-web'`)
	if r, err := runref.RefuseDispatch(f.ctx, f.svc.db, "s-cert"); err != nil || r == nil || r.Code != runref.CodeSetupRunScopeSwitched {
		t.Errorf("a certificate setup run after the switch: %v %v", r, err)
	}
	if r, err := runref.RefuseDispatch(f.ctx, f.svc.db, "s-key"); err != nil || r != nil {
		t.Errorf("a keyed setup run after the switch: %v %v", r, err)
	}
}

// The review of 2.5.8, item 1: a Retire that ends on a scope switched back to
// keys records no retired key and revokes nothing (the keys are the scope's
// jobs' again); its findings are still read.
func TestSC7f_ARetireEndingOnAKeyScopeRevokesNothing(t *testing.T) {
	f := certTestFixture(t)
	ts := time.Now().UTC().Format(time.RFC3339)
	f.exec(t, `INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES ('k-a', 'old_a', 'stored', 't', 'a1')`)
	env := `{"hosts":["web01"],"setup":{"retireKeys":[{"line":"ssh-ed25519 AAAAa","fingerprint":"SHA256:a","credentialId":"k-a","credentialLabel":"old_a"}]}}`
	f.exec(t, `INSERT INTO runs (id, job_name, job_source, run_type, scope, agencies_json, status, runner_id, triggered_by, trigger_kind,
	                             executor, started_at, created_at, setup_action, ssh_user, override_json)
	           VALUES ('retire-1', 'cronomicon:setup:retire', 'cronomicon', 'ansible', 'web', '["alpha"]', 'running', 'r1', 'alice', 'manual', 'runner', ?, ?, 'retire', 'deploy', ?)`,
		ts, ts, env)
	f.exec(t, `INSERT OR IGNORE INTO run_agencies (run_id, agency) VALUES ('retire-1', 'alpha')`)
	p := mustLogPath(t, f.svc, "retire-1")
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(setupMarker(t, "web01", map[string]any{
		"retire": map[string]any{"deploy": map[string]any{"keys": map[string]string{"SHA256:a": "gone"}}}})), 0o600); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE scopes SET ssh_auth = 'key' WHERE id = 'sc-web'`)
	f.svc.finalizeRun(f.ctx, "retire-1", "cronomicon:setup:retire", "web", "r1", "success", nil, 1, "")
	var retired, restricted int
	_ = f.svc.db.QueryRow(`SELECT COUNT(*) FROM scope_retired_keys WHERE scope_id = 'sc-web'`).Scan(&retired)
	_ = f.svc.db.QueryRow(`SELECT runner_restricted FROM ssh_credentials WHERE id = 'k-a'`).Scan(&restricted)
	if retired != 0 || restricted != 0 {
		t.Errorf("on a key scope: %d retired keys recorded, key revoked=%d", retired, restricted)
	}
}

// The review of 2.5.8, item 3, and the route the panel gives after an
// emergency retirement of the only CA and a new one: a Prepare new hosts run
// (keyed) is handed the wiped CA to remove and the new active CA to write,
// as a Prepare hosts run is.
func TestSC7f_PrepareNewHostsRemovesAWipedCAAndWritesTheNewOne(t *testing.T) {
	f := newCertFixture(t)
	var oldID, oldFP string
	if err := f.svc.db.QueryRow(`SELECT id, fingerprint FROM agency_ssh_cas WHERE agency_id = 'a1'`).Scan(&oldID, &oldFP); err != nil {
		t.Fatal(err)
	}
	if err := settings.EmergencyRetireSSHCA(f.ctx, f.svc.db, "a1", oldID, "bob"); err != nil {
		t.Fatal(err)
	}
	ca, err := settings.CreateBuiltinSSHCA(f.ctx, f.svc.db, f.svc.cfg, "a1",
		settings.BuiltinSSHCAInput{Slot: sshca.SlotActive, Algorithm: "ed25519", AcknowledgeCustody: true}, "alice")
	if err != nil {
		t.Fatalf("a new CA: %v", err)
	}
	f.exec(t, `INSERT INTO runs (id, job_name, job_source, run_type, scope, agencies_json, status, runner_id, triggered_by, trigger_kind,
	                             executor, started_at, created_at, setup_action, ssh_user, ssh_credential, override_json)
	           VALUES ('s-new', 'cronomicon:setup:prepare_new', 'cronomicon', 'ansible', 'web', '["alpha"]', 'running', 'r1', 't', 'manual', 'runner', 't', 't',
	                   'prepare_new', 'deploy', 'k', '{"hosts":["web01"]}')`)
	f.exec(t, `INSERT OR IGNORE INTO run_agencies (run_id, agency) VALUES ('s-new', 'alpha')`)
	body, err := f.svc.setupPlaybookFor(f.ctx, "s-new", "prepare_new", "web", "deploy", `{"hosts":["web01"]}`)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`cronomicon_input: "([^"]+)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no input in the playbook")
	}
	raw, _ := base64.StdEncoding.DecodeString(m[1])
	var in sshsetup.Input
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	if in.Action != "prepare_new" || !slices.Contains(in.WipedFingerprints, oldFP) {
		t.Errorf("action %q, wiped %v (want %s)", in.Action, in.WipedFingerprints, oldFP)
	}
	written := false
	for _, l := range in.CALines {
		if l.Fingerprint == oldFP {
			t.Errorf("the wiped CA is still among the lines to write")
		}
		if l.Fingerprint == ca.Fingerprint {
			written = true
		}
	}
	if !written {
		t.Errorf("the new CA is not among the lines to write: %v", in.CALines)
	}
}

// The review of 2.5.8, item 7: before a rename, a started run's agency found
// by its stamped owner is the one its snapshot's name gives, for a job's run
// and for a setup run; after it, only the stamped owner still finds it.
func TestSC7f_TheStampedOwnerAndTheNameAgreeBeforeARename(t *testing.T) {
	f := newCertFixture(t)
	f.run(t, "run-job", "bash", time.Now().UTC().Format(time.RFC3339))
	f.exec(t, `INSERT INTO runs (id, job_name, job_source, run_type, scope, agencies_json, status, runner_id, triggered_by, trigger_kind,
	                             executor, started_at, created_at, setup_action, ssh_user)
	           VALUES ('run-setup', 'cronomicon:setup:prepare', 'cronomicon', 'ansible', 'web', '["alpha"]', 'running', 'r1', 't', 'manual', 'runner', 't', 't', 'prepare', 'deploy')`)
	owners := func(id string) (byName, stamped string) {
		t.Helper()
		if err := f.svc.db.QueryRow(`SELECT `+agencyid.RunScopeOwnerSQL("r.agencies_json")+`, `+
			agencyid.RunScopeOwnerStampedSQL("r.agencies_json", "r.owner_agency")+` FROM runs r WHERE r.id = ?`, id).Scan(&byName, &stamped); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, id := range []string{"run-job", "run-setup"} {
		if n, s := owners(id); n != "a1" || s != "a1" {
			t.Errorf("%s before a rename: by name %q, stamped %q", id, n, s)
		}
		if cert, err := execspec.RunScopeIsCertificate(f.ctx, f.svc.db, id); err != nil || !cert {
			t.Errorf("%s: a certificate run (%v)", id, err)
		}
	}
	f.exec(t, `UPDATE agencies SET name = 'alpha-renamed' WHERE id = 'a1'`)
	insertAgencyRow(t, f.svc, "a9", "alpha") // a later agency takes the old name
	for _, id := range []string{"run-job", "run-setup"} {
		if _, s := owners(id); s != "a1" {
			t.Errorf("%s after a rename: stamped %q, want a1", id, s)
		}
		if cert, err := execspec.RunScopeIsCertificate(f.ctx, f.svc.db, id); err != nil || !cert {
			t.Errorf("%s after a rename: still a certificate run (%v)", id, err)
		}
	}
	// The setup run's handover is not refused as "switched to keys".
	if r, err := runref.RefuseDispatch(f.ctx, f.svc.db, "run-setup"); err != nil || r != nil {
		t.Errorf("the setup run after a rename: refused %v %v", r, err)
	}
}

// The review of 2.5.8, item 8, at the route: a CA of another type made
// active between the route's key-type check and the signature is answered
// 422 wrong_key_type with the type the new CA signs, so the agent makes a key
// of that type and asks again; nothing is recorded for the refused key.
func TestSC7f_AnotherCATypeBetweenTheCheckAndTheSignatureIsWrongKeyType(t *testing.T) {
	f := newCertFixture(t)
	t.Cleanup(func() { testHookBeforeRunCertificateSigned = nil })
	f.run(t, "run-1", "bash", time.Now().UTC().Add(-time.Minute).Truncate(time.Second).Format(time.RFC3339))
	if _, err := settings.CreateBuiltinSSHCA(f.ctx, f.svc.db, f.svc.cfg, "a1",
		settings.BuiltinSSHCAInput{Slot: sshca.SlotNext, Algorithm: "ecdsa-p256", AcknowledgeCustody: true}, "alice"); err != nil {
		t.Fatalf("a next CA: %v", err)
	}
	testHookBeforeRunCertificateSigned = func() {
		if _, err := settings.SwitchSSHIssuer(f.ctx, f.svc.db, "a1", "alice"); err != nil {
			t.Errorf("the switch: %v", err)
		}
	}
	rec := f.ask(t, "run-1", "r1", edKey(t)) // ed25519, which the route's check accepted
	testHookBeforeRunCertificateSigned = nil
	var body struct {
		Code    string `json:"code"`
		KeyType string `json:"keyType"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != 422 || body.Code != "wrong_key_type" || body.KeyType == "" || body.KeyType == "ed25519" {
		t.Fatalf("answer %d %s", rec.Code, rec.Body)
	}
	var n int
	_ = f.svc.db.QueryRow(`SELECT COUNT(*) FROM ssh_cert_issuances WHERE trace_id = 'run-1'`).Scan(&n)
	if n != 0 {
		t.Errorf("%d certificates recorded for a refused key", n)
	}
}

// SC7f's review, carried to 2.5.9's FOa: a connection test whose slot gets a
// CA of another type between the test's checks and its signature is of a CA
// the slot no longer holds. It closes with ssh_ca_changed, as the route's
// fingerprint check says; wrong_key_type would send the agent to make a key
// of the new type for a test that is already closed.
func TestFOa_ACertificateTestWhoseCAChangesTypeWhileSigningIsClosedAsChanged(t *testing.T) {
	f := certTestFixture(t)
	t.Cleanup(func() { testHookBeforeTestCertificateSigned = nil })
	rec := f.askTest(t, "r1", `{"auth":"certificate","scope":"web"}`)
	if rec.Code != 202 {
		t.Fatalf("ask: %d %s", rec.Code, rec.Body)
	}
	id := asTest(t, rec).ID
	f.svc.takeConnectionTests(f.ctx, "r1")
	if rec := f.material(t, "r1", id); rec.Code != 200 {
		t.Fatalf("material: %d %s", rec.Code, rec.Body)
	}
	if _, err := settings.CreateBuiltinSSHCA(f.ctx, f.svc.db, f.svc.cfg, "a1",
		settings.BuiltinSSHCAInput{Slot: sshca.SlotNext, Algorithm: "ecdsa-p256", AcknowledgeCustody: true}, "alice"); err != nil {
		t.Fatalf("a next CA: %v", err)
	}
	testHookBeforeTestCertificateSigned = func() {
		if _, err := settings.SwitchSSHIssuer(f.ctx, f.svc.db, "a1", "alice"); err != nil {
			t.Errorf("the switch: %v", err)
		}
	}
	rec = f.testCert(t, "r1", id, edKey(t))
	testHookBeforeTestCertificateSigned = nil
	var body struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != 409 || body.Code != "ssh_ca_changed" {
		t.Fatalf("answer %d %s", rec.Code, rec.Body)
	}
	if got, _ := f.svc.readTest(f.ctx, "r1", id); got.Status != "refused" {
		t.Errorf("the test is %s, want refused", got.Status)
	}
	var n int
	_ = f.svc.db.QueryRow(`SELECT COUNT(*) FROM ssh_cert_issuances WHERE test_id = ?`, id).Scan(&n)
	if n != 0 {
		t.Errorf("%d certificates recorded for a refused key", n)
	}
}

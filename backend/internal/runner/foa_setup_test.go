package runner

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/runref"
	"github.com/ResetSmith/cronomicon/internal/settings"
)

// 2.5.9 FOa: what 2.5.8's review left for this release, the setup run's half.

// foaSetupRun writes a setup run that a runner took (status running on r1),
// with what its partial uploads put on disk.
func foaSetupRun(t *testing.T, f *certFixture, id, action, override, log string) {
	t.Helper()
	ts := time.Now().UTC().Format(time.RFC3339)
	f.exec(t, `INSERT INTO runs (id, job_name, job_source, run_type, scope, agencies_json, status, runner_id, triggered_by, trigger_kind,
	                             executor, started_at, created_at, setup_action, ssh_user, override_json)
	           VALUES (?, ?, 'cronomicon', 'ansible', 'web', '["alpha"]', 'running', 'r1', 'alice', 'manual', 'runner', ?, ?, ?, 'deploy', ?)`,
		id, "cronomicon:setup:"+action, ts, ts, action, override)
	f.exec(t, `INSERT OR IGNORE INTO run_agencies (run_id, agency) VALUES (?, 'alpha')`, id)
	p := mustLogPath(t, f.svc, id)
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
}

func foaReading(f *certFixture, host, kind, subject string) string {
	var st string
	_ = f.svc.db.QueryRow(`SELECT state FROM scope_host_readings WHERE scope_id = 'sc-web' AND host = ? AND kind = ? AND subject = ?`,
		host, kind, subject).Scan(&st)
	return st
}

// The review of 2.5.8, item 11. A setup run stopped after a runner took it:
// its final upload is refused (the run is no longer running), so what its
// partial uploads put on disk is read at the Stop. A host that printed its
// result gets its findings, every other host it was given a note; no
// readiness test, no revocation. An upload already under way when the Stop
// landed is read when it finishes (lostTheRace), and a later setup run that
// reports for a host, a Retire included, replaces the note.
func TestFOa_AStoppedSetupRunReadsWhatItReportedAndNotesTheRest(t *testing.T) {
	f := certTestFixture(t)
	foaSetupRun(t, f, "setup-s", "prepare", `{"hosts":["web01","web03"],"setup":{"scopeId":"sc-web"}}`,
		setupMarker(t, "web01", map[string]any{"fips": true}))
	f.exec(t, `UPDATE runs SET status = 'killed', killed_by = 'bob', completed_at = 't' WHERE id = 'setup-s'`)
	f.svc.SetupRunEndedUnreported(f.ctx, "setup-s")
	if foaReading(f, "web01", "fips", "") != "on" {
		t.Errorf("web01's result was not read")
	}
	if foaReading(f, "web01", "note", settings.NoteSetupUnreported) != "" || foaReading(f, "web03", "note", settings.NoteSetupUnreported) != "present" {
		t.Errorf("notes: web01 %q web03 %q", foaReading(f, "web01", "note", settings.NoteSetupUnreported),
			foaReading(f, "web03", "note", settings.NoteSetupUnreported))
	}
	var tests int
	_ = f.svc.db.QueryRow(`SELECT COUNT(*) FROM runner_tests`).Scan(&tests)
	if tests != 0 {
		t.Errorf("%d readiness tests queued after a stopped run", tests)
	}

	// The upload under way when the Stop landed: its bytes reach the disk,
	// and the finalize that loses the race reads them.
	p := mustLogPath(t, f.svc, "setup-s")
	fh, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = fh.WriteString(setupMarker(t, "web03", map[string]any{"fips": false}))
	_ = fh.Close()
	f.svc.finalizeRun(f.ctx, "setup-s", "cronomicon:setup:prepare", "web", "r1", "success", nil, 1, "")
	if foaReading(f, "web03", "fips", "") != "off" || foaReading(f, "web03", "note", settings.NoteSetupUnreported) != "" {
		t.Errorf("the late upload: web03 fips %q note %q", foaReading(f, "web03", "fips", ""), foaReading(f, "web03", "note", settings.NoteSetupUnreported))
	}
	var status string
	_ = f.svc.db.QueryRow(`SELECT status FROM runs WHERE id = 'setup-s'`).Scan(&status)
	if status != "killed" {
		t.Errorf("the late upload rewrote the Stop: %s", status)
	}

	// A Retire that reports for a host replaces the note there.
	f.exec(t, `INSERT INTO scope_host_readings (scope_id, host, kind, subject, state, detail, run_id, at)
	           VALUES ('sc-web', 'web03', 'note', ?, 'present', 'run old', 'old', 't')`, settings.NoteSetupUnreported)
	foaSetupRun(t, f, "setup-r", "retire", `{"hosts":["web03"],"setup":{"scopeId":"sc-web"}}`, setupMarker(t, "web03", map[string]any{
		"retire": map[string]any{"deploy": map[string]any{"keys": map[string]string{}}}}))
	f.svc.finalizeRun(f.ctx, "setup-r", "cronomicon:setup:retire", "web", "r1", "success", nil, 1, "")
	if foaReading(f, "web03", "note", settings.NoteSetupUnreported) != "" {
		t.Errorf("a Retire that reported for web03 left the note")
	}
}

// Item 11, the other endings: a run whose runner is lost (the reaper, a
// restart's started=1, a deregister all close through closeLostRuns) notes
// every host it was given; a run stopped before any runner took it touched no
// host and notes nothing; a run that ended by its own upload is not asked.
func TestFOa_ASetupRunEndedWithNoReportNotesItsHosts(t *testing.T) {
	f := certTestFixture(t)
	foaSetupRun(t, f, "setup-l", "prepare", `{"hosts":["web01","web03"],"setup":{"scopeId":"sc-web"}}`, "")
	if n := f.svc.failRunningRuns(f.ctx, "r1"); n != 1 {
		t.Fatalf("closed %d", n)
	}
	for _, h := range []string{"web01", "web03"} {
		if foaReading(f, h, "note", settings.NoteSetupUnreported) != "present" {
			t.Errorf("%s: no note after its runner was lost", h)
		}
	}
	f.exec(t, `DELETE FROM scope_host_readings`)

	// Stopped while queued: no runner, no host.
	f.exec(t, `INSERT INTO runs (id, job_name, job_source, run_type, scope, agencies_json, status, triggered_by, trigger_kind,
	                             executor, created_at, setup_action, ssh_user, override_json, killed_by, completed_at)
	           VALUES ('setup-q', 'cronomicon:setup:prepare', 'cronomicon', 'ansible', 'web', '["alpha"]', 'killed', 'alice', 'manual',
	                   'runner', 't', 'prepare', 'deploy', '{"hosts":["web01"],"setup":{"scopeId":"sc-web"}}', 'bob', 't')`)
	f.svc.SetupRunEndedUnreported(f.ctx, "setup-q")
	// Ended by its upload (a failure): not this path's.
	foaSetupRun(t, f, "setup-u", "prepare", `{"hosts":["web01"],"setup":{"scopeId":"sc-web"}}`, "")
	f.svc.finalizeRun(f.ctx, "setup-u", "cronomicon:setup:prepare", "web", "r1", "failure", nil, 1, "")
	f.svc.SetupRunEndedUnreported(f.ctx, "setup-u")
	var notes int
	_ = f.svc.db.QueryRow(`SELECT COUNT(*) FROM scope_host_readings WHERE kind = 'note'`).Scan(&notes)
	if notes != 0 {
		t.Errorf("%d notes from runs that touched no host or reported", notes)
	}
}

// Item 11: a Retire stopped after its hosts read the key gone is not a Retire
// that succeeded: nothing is recorded as retired and nothing is revoked.
func TestFOa_AStoppedRetireRevokesNothing(t *testing.T) {
	f := certTestFixture(t)
	f.exec(t, `INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES ('k-a', 'old_a', 'stored', 't', 'a1')`)
	foaSetupRun(t, f, "setup-x", "retire",
		`{"hosts":["web01"],"setup":{"scopeId":"sc-web","retireKeys":[{"line":"ssh-ed25519 AAAAa","fingerprint":"SHA256:a","credentialId":"k-a","credentialLabel":"old_a"}]}}`,
		setupMarker(t, "web01", map[string]any{"retire": map[string]any{"deploy": map[string]any{"keys": map[string]string{"SHA256:a": "gone"}}}}))
	f.exec(t, `UPDATE runs SET status = 'success', killed_by = 'bob', completed_at = 't' WHERE id = 'setup-x'`) // a Stop recorded as Success
	f.svc.SetupRunEndedUnreported(f.ctx, "setup-x")
	var restricted, retired int
	_ = f.svc.db.QueryRow(`SELECT runner_restricted FROM ssh_credentials WHERE id = 'k-a'`).Scan(&restricted)
	_ = f.svc.db.QueryRow(`SELECT COUNT(*) FROM scope_retired_keys`).Scan(&retired)
	if restricted != 0 || retired != 0 {
		t.Errorf("a stopped Retire: revoked %d, retired keys %d", restricted, retired)
	}
}

// The review of 2.5.8, item 5: a key the person who started the Retire could
// not have revoked (canAssignKey said no at the route: NotRevoked) comes off
// the hosts and is kept; and a key shared with another agency whose job still
// uses it is kept whatever the envelope says.
func TestFOa_RetireRevokesOnlyWhatItsStarterCould(t *testing.T) {
	f := certTestFixture(t)
	insertAgencyRow(t, f.svc, "a2", "beta")
	f.exec(t, `INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES
	           ('k-a', 'old_a', 'stored', 't', 'a1'), ('k-b', 'old_b', 'stored', 't', 'a1'), ('k-c', 'old_c', 'stored', 't', 'a1')`)
	// k-b is shared with beta from before 2.3.0, and a job of beta uses it.
	f.exec(t, `INSERT OR IGNORE INTO ssh_credential_agencies (credential_id, agency_id) VALUES ('k-b', 'a2')`)
	f.exec(t, `INSERT INTO jobs (uid, name, source, run_type, command, scope, synced_at, owner_agency, ssh_credential)
	           VALUES ('uid-b', 'beta-job', 'cronomicon', 'bash', 'echo', 'web', 't', 'a2', 'old_b')`)
	keys := `[{"line":"ssh-ed25519 AAAAa","fingerprint":"SHA256:a","credentialId":"k-a","credentialLabel":"old_a","notRevoked":"shared"},
	          {"line":"ssh-ed25519 AAAAb","fingerprint":"SHA256:b","credentialId":"k-b","credentialLabel":"old_b"},
	          {"line":"ssh-ed25519 AAAAc","fingerprint":"SHA256:c","credentialId":"k-c","credentialLabel":"old_c"}]`
	foaSetupRun(t, f, "setup-k", "retire", `{"hosts":["web01"],"setup":{"scopeId":"sc-web","retireKeys":`+keys+`}}`,
		setupMarker(t, "web01", map[string]any{"retire": map[string]any{"deploy": map[string]any{"keys": map[string]string{
			"SHA256:a": "gone", "SHA256:b": "gone", "SHA256:c": "gone"}}}}))
	f.svc.finalizeRun(f.ctx, "setup-k", "cronomicon:setup:retire", "web", "r1", "success", nil, 1, "")
	for id, want := range map[string]int{"k-a": 0, "k-b": 0, "k-c": 1} {
		var restricted int
		_ = f.svc.db.QueryRow(`SELECT runner_restricted FROM ssh_credentials WHERE id = ?`, id).Scan(&restricted)
		if restricted != want {
			t.Errorf("%s: revoked %d, want %d", id, restricted, want)
		}
	}
}

// The review of 2.5.8, item 12: a setup run is of the scope the route judged,
// by id. Renamed, or deleted and made again under its name, while the run
// waits: the manifest refuses it, and its findings go to no other scope. A
// run from before 2.5.9 (no id recorded) is found by its name, as it was.
func TestFOa_ASetupRunIsOfTheScopeItWasStartedOn(t *testing.T) {
	f := certTestFixture(t)
	foaSetupRun(t, f, "setup-1", "prepare", `{"hosts":["web01"],"setup":{"scopeId":"sc-web"}}`, "")
	refusal := func(id string) string {
		t.Helper()
		r, err := runref.RefuseDispatch(f.ctx, f.svc.db, id)
		if err != nil {
			t.Fatal(err)
		}
		if r == nil {
			return ""
		}
		return r.Code
	}
	if got := refusal("setup-1"); got != "" {
		t.Fatalf("the same scope: refused %s", got)
	}
	f.exec(t, `UPDATE scopes SET name = 'web-old' WHERE id = 'sc-web'`)
	if got := refusal("setup-1"); got != runref.CodeSetupRunScopeChanged {
		t.Errorf("renamed: %q", got)
	}
	f.exec(t, `INSERT INTO scopes (id, name, source, created_at, owner_agency, ssh_auth) VALUES ('sc-web2', 'web', 'cronomicon', 't', 'a1', 'certificate')`)
	if got := refusal("setup-1"); got != runref.CodeSetupRunScopeChanged {
		t.Errorf("made again under the name: %q", got)
	}
	// Its findings go to the scope it was started on (renamed), not to the
	// new one that has its old name.
	p := mustLogPath(t, f.svc, "setup-1")
	_ = os.WriteFile(p, []byte(setupMarker(t, "web01", map[string]any{"fips": true})), 0o600)
	f.svc.finalizeRun(f.ctx, "setup-1", "cronomicon:setup:prepare", "web", "r1", "failure", nil, 1, "")
	var onOld, onNew int
	_ = f.svc.db.QueryRow(`SELECT COUNT(*) FROM scope_host_readings WHERE scope_id = 'sc-web'`).Scan(&onOld)
	_ = f.svc.db.QueryRow(`SELECT COUNT(*) FROM scope_host_readings WHERE scope_id = 'sc-web2'`).Scan(&onNew)
	if onOld == 0 || onNew != 0 {
		t.Errorf("findings: %d on the scope it was started on, %d on the new one", onOld, onNew)
	}

	// A run from before 2.5.9: by its name.
	foaSetupRun(t, f, "setup-2", "prepare", `{"hosts":["web01"]}`, "")
	if got := refusal("setup-2"); got != "" {
		t.Errorf("a run with no recorded scope: refused %s", got)
	}
}

// Item 11 as the owner answered it: a setup run's final upload that arrives
// after the run was stopped (or its runner lost) is still taken, through the
// real ingest, by the runner that had it, within lateSetupLogWindow: the hosts
// it reports for take their findings and lose the Stop's note, the run's
// status is left as the Stop wrote it, and the runner's slot is released.
// Every other upload to a run that is not running is refused as before: a
// job's run, a setup run no runner took, one ended long ago, another runner.
func TestFOa_AStoppedSetupRunsFinalUploadIsStillTaken(t *testing.T) {
	f := certTestFixture(t)
	post := func(traceID, runnerID, body string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/"+traceID+"/log", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer crn_run_"+runnerID)
		req.SetPathValue("traceId", traceID)
		rec := httptest.NewRecorder()
		f.as.RequireRunner(http.HandlerFunc(f.svc.HandleIngestLog)).ServeHTTP(rec, req)
		return rec.Code
	}
	const envelope = `{"exitCode":137,"durationMs":5,"endedAt":"2026-12-10T00:00:00Z"}`
	final := setupMarker(t, "web03", map[string]any{"fips": false}) + envelope + "\n"

	foaSetupRun(t, f, "setup-s", "prepare", `{"hosts":["web01","web03"],"setup":{"scopeId":"sc-web"}}`,
		setupMarker(t, "web01", map[string]any{"fips": true}))
	f.exec(t, `UPDATE runners SET load = 1 WHERE id = 'r1'`)
	f.exec(t, `UPDATE runs SET status = 'killed', killed_by = 'bob', completed_at = ? WHERE id = 'setup-s'`, now())
	f.svc.SetupRunEndedUnreported(f.ctx, "setup-s") // what the Stop does
	if foaReading(f, "web03", "note", settings.NoteSetupUnreported) != "present" {
		t.Fatalf("the Stop left no note on web03")
	}
	if code := post("setup-s", "r2", final); code == http.StatusNoContent {
		t.Errorf("another runner's upload was taken")
	}
	if code := post("setup-s", "r1", final); code != http.StatusNoContent {
		t.Fatalf("the final upload after the Stop = %d", code)
	}
	if foaReading(f, "web03", "fips", "") != "off" || foaReading(f, "web03", "note", settings.NoteSetupUnreported) != "" {
		t.Errorf("web03 after the late upload: fips %q note %q", foaReading(f, "web03", "fips", ""),
			foaReading(f, "web03", "note", settings.NoteSetupUnreported))
	}
	var status string
	var load int
	_ = f.svc.db.QueryRow(`SELECT status FROM runs WHERE id = 'setup-s'`).Scan(&status)
	_ = f.svc.db.QueryRow(`SELECT load FROM runners WHERE id = 'r1'`).Scan(&load)
	if status != "killed" || load != 0 {
		t.Errorf("status %s (the Stop's is kept), load %d", status, load)
	}

	// Refused as before.
	foaSetupRun(t, f, "setup-old", "prepare", `{"hosts":["web01"],"setup":{"scopeId":"sc-web"}}`, "")
	f.exec(t, `UPDATE runs SET status = 'killed', killed_by = 'bob', completed_at = ? WHERE id = 'setup-old'`,
		time.Now().UTC().Add(-lateSetupLogWindow-time.Minute).Format(time.RFC3339))
	f.exec(t, `INSERT INTO runs (id, job_name, job_source, run_type, scope, agencies_json, status, runner_id, triggered_by, trigger_kind,
	                             executor, started_at, created_at, killed_by, completed_at)
	           VALUES ('job-s', 'deploy', 'cronomicon', 'ansible', 'web', '["alpha"]', 'killed', 'r1', 'alice', 'manual', 'runner', ?, ?, 'bob', ?)`,
		now(), now(), now())
	f.exec(t, `INSERT INTO runs (id, job_name, job_source, run_type, scope, agencies_json, status, runner_id, triggered_by, trigger_kind,
	                             executor, created_at, setup_action, override_json, killed_by, completed_at)
	           VALUES ('setup-q', 'cronomicon:setup:prepare', 'cronomicon', 'ansible', 'web', '["alpha"]', 'killed', 'r1', 'alice', 'manual',
	                   'runner', ?, 'prepare', '{"hosts":["web01"]}', 'bob', ?)`, now(), now())
	f.exec(t, `INSERT INTO runs (id, job_name, job_source, run_type, scope, agencies_json, status, runner_id, triggered_by, trigger_kind,
	                             executor, started_at, created_at, setup_action, override_json, completed_at)
	           VALUES ('setup-done', 'cronomicon:setup:prepare', 'cronomicon', 'ansible', 'web', '["alpha"]', 'failure', 'r1', 'alice', 'manual',
	                   'runner', ?, ?, 'prepare', '{"hosts":["web01"]}', ?)`, now(), now(), now())
	for _, id := range []string{"setup-old", "job-s", "setup-q", "setup-done"} {
		if code := post(id, "r1", final); code != http.StatusConflict {
			t.Errorf("%s: upload = %d, want 409", id, code)
		}
	}
}

// Item 11, the drain that timed out: its stuck setup run notes its hosts as
// a lost one does.
func TestFOa_ASetupRunEndedByADrainTimeoutNotesItsHosts(t *testing.T) {
	f := certTestFixture(t)
	foaSetupRun(t, f, "setup-d", "prepare", `{"hosts":["web01"],"setup":{"scopeId":"sc-web"}}`, "")
	f.svc.forceOfflineOnDrainTimeout(f.ctx, "r1")
	var reason string
	_ = f.svc.db.QueryRow(`SELECT COALESCE(queued_reason, '') FROM runs WHERE id = 'setup-d'`).Scan(&reason)
	if reason != "drain_timeout" || foaReading(f, "web01", "note", settings.NoteSetupUnreported) != "present" {
		t.Errorf("reason %q, note %q", reason, foaReading(f, "web01", "note", settings.NoteSetupUnreported))
	}
}

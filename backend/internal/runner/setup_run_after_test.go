package runner

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/settings"
)

func setupMarker(t *testing.T, host string, f map[string]any) string {
	t.Helper()
	b, _ := json.Marshal(f)
	return "ok: [" + host + "] => {\n" + `    "msg": "CRONOMICON_SETUP_RESULT:` + host + `:` + base64.StdEncoding.EncodeToString(b) + `"` + "\n}\n"
}

// 2.5.8 SC-19 to SC-21: a finished setup run's findings are kept per host and
// key; a Prepare run that succeeded queues a readiness test per granted
// runner; a Retire run that succeeded records its keys and revokes those no
// other scope's job uses; a retired key back on a host raises the notice.
func TestWhatASetupRunFoundIsKept(t *testing.T) {
	f := certTestFixture(t)
	ts := time.Now().UTC().Format(time.RFC3339)
	f.exec(t, `INSERT INTO scope_break_glass (scope_id, public_key, fingerprint, recorded_by, recorded_at) VALUES ('sc-web', 'ssh-ed25519 AAAA', 'SHA256:bg', 'alice', 't')`)
	writeRun := func(id, action, override, log string) {
		t.Helper()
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
	reading := func(host, kind, subject string) string {
		var st string
		_ = f.svc.db.QueryRow(`SELECT state FROM scope_host_readings WHERE scope_id = 'sc-web' AND host = ? AND kind = ? AND subject = ?`, host, kind, subject).Scan(&st)
		return st
	}

	// Prepare: FIPS and the break-glass key per host; a readiness test queued.
	writeRun("setup-1", "prepare", `{"hosts":["web01","web03"]}`, setupMarker(t, "web01", map[string]any{"fips": true,
		"break_glass": map[string]any{"fingerprint": "SHA256:bg", "logins": map[string]string{"deploy": "present"}}})+
		setupMarker(t, "web03", map[string]any{"fips": false,
			"break_glass": map[string]any{"fingerprint": "SHA256:bg", "logins": map[string]string{"deploy": "absent"}}}))
	f.svc.finalizeRun(f.ctx, "setup-1", "cronomicon:setup:prepare", "web", "r1", "success", nil, 1, "")
	if reading("web01", "fips", "") != "on" || reading("web01", "break_glass", "SHA256:bg") != "present" ||
		reading("web03", "break_glass", "SHA256:bg") != "absent" {
		t.Errorf("readings: %s %s %s", reading("web01", "fips", ""), reading("web01", "break_glass", "SHA256:bg"), reading("web03", "break_glass", "SHA256:bg"))
	}
	var tests int
	// The test is the person's who started the run, made by the system for
	// them: no request carries their grants then (SC5g).
	_ = f.svc.db.QueryRow(`SELECT COUNT(*) FROM runner_tests WHERE runner_id = 'r1' AND auth = 'certificate' AND scope = 'web' AND requested_by = 'alice'
	                         AND actor_relation = 'system'`).Scan(&tests)
	if tests != 1 {
		t.Errorf("%d readiness tests queued", tests)
	}

	// Retire: two keys, one still used by another scope's job.
	f.exec(t, `INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES ('k-a', 'old_a', 'stored', 't', 'a1'), ('k-b', 'old_b', 'stored', 't', 'a1')`)
	f.exec(t, `INSERT INTO jobs (uid, name, source, run_type, command, scope, synced_at, owner_agency, ssh_credential)
	           VALUES ('uid-o', 'other', 'cronomicon', 'bash', 'echo', 'other', 't', 'a1', 'old_b')`)
	env := `{"hosts":["web01"],"setup":{"retireKeys":[{"line":"ssh-ed25519 AAAAa","fingerprint":"SHA256:a","credentialId":"k-a","credentialLabel":"old_a"},
		{"line":"ssh-ed25519 AAAAb","fingerprint":"SHA256:b","credentialId":"k-b","credentialLabel":"old_b"}]}}`
	writeRun("setup-2", "retire", env, setupMarker(t, "web01", map[string]any{
		"retire": map[string]any{"deploy": map[string]any{"keys": map[string]string{"SHA256:a": "gone", "SHA256:b": "not_confirmed"}}}}))
	f.svc.finalizeRun(f.ctx, "setup-2", "cronomicon:setup:retire", "web", "r1", "success", nil, 1, "")
	if reading("web01", "retire", "SHA256:a") != "gone" || reading("web01", "retire", "SHA256:b") != "not_confirmed" {
		t.Errorf("retire readings: %s %s", reading("web01", "retire", "SHA256:a"), reading("web01", "retire", "SHA256:b"))
	}
	var retiredKeys int
	_ = f.svc.db.QueryRow(`SELECT COUNT(*) FROM scope_retired_keys WHERE scope_id = 'sc-web'`).Scan(&retiredKeys)
	var aRestricted, bRestricted int
	_ = f.svc.db.QueryRow(`SELECT runner_restricted FROM ssh_credentials WHERE id = 'k-a'`).Scan(&aRestricted)
	_ = f.svc.db.QueryRow(`SELECT runner_restricted FROM ssh_credentials WHERE id = 'k-b'`).Scan(&bRestricted)
	if retiredKeys != 2 || aRestricted != 1 || bRestricted != 0 {
		t.Errorf("retired %d, k-a revoked %d, k-b revoked %d (another scope's job uses it)", retiredKeys, aRestricted, bRestricted)
	}
	// The scope's page tells revoked from kept (the review of SC6, finding 9).
	rk, err := settings.ScopeRetiredKeys(f.ctx, f.svc.db, "sc-web")
	if err != nil {
		t.Fatal(err)
	}
	state := map[string]bool{}
	for _, k := range rk {
		state[k.Fingerprint] = k.Revoked
	}
	if !state["SHA256:a"] || state["SHA256:b"] {
		t.Errorf("revoked per key %v, want a revoked and b kept", state)
	}

	// A later run finds old_a back: the notice; then gone: resolved.
	writeRun("setup-3", "prepare", `{"hosts":["web01"]}`, setupMarker(t, "web01", map[string]any{"retired_present": map[string][]string{"SHA256:a": {"deploy"}}}))
	f.svc.finalizeRun(f.ctx, "setup-3", "cronomicon:setup:prepare", "web", "r1", "success", nil, 1, "")
	open := func() int {
		var n int
		_ = f.svc.db.QueryRow(`SELECT COUNT(*) FROM notices WHERE kind = 'retired_key_present' AND subject = 'sc-web' AND resolved_at IS NULL`).Scan(&n)
		return n
	}
	if reading("web01", "retired_key", "SHA256:a") != "present_again" || open() != 1 {
		t.Errorf("present again: %s, notice %d", reading("web01", "retired_key", "SHA256:a"), open())
	}
	// A host that left the scope keeps no notice open (the review of SC5g,
	// finding 2).
	f.exec(t, `DELETE FROM scope_hosts WHERE scope_id = 'sc-web' AND host = 'web01'`)
	if err := settings.CheckRetiredKeysPresent(f.ctx, f.svc.db); err != nil || open() != 0 {
		t.Errorf("a host that left the scope: notice %d (%v)", open(), err)
	}
	f.exec(t, `INSERT INTO scope_hosts (scope_id, host) VALUES ('sc-web', 'web01')`)
	if err := settings.CheckRetiredKeysPresent(f.ctx, f.svc.db); err != nil || open() != 1 {
		t.Errorf("the host back: notice %d (%v)", open(), err)
	}
	f.exec(t, `UPDATE runner_tests SET status = 'timed_out'`)
	writeRun("setup-4", "prepare", `{"hosts":["web01"]}`, setupMarker(t, "web01", map[string]any{}))
	f.svc.finalizeRun(f.ctx, "setup-4", "cronomicon:setup:prepare", "web", "r1", "success", nil, 1, "")
	if reading("web01", "retired_key", "SHA256:a") != "absent" || open() != 0 {
		t.Errorf("gone again: %s, notice %d", reading("web01", "retired_key", "SHA256:a"), open())
	}
}

// The review of SC5, finding 9: a failed run records no retired key, revokes
// nothing and queues no test; a host whose setup did not finish gives no
// reading; a key not read gone on every host is not revoked.
func TestAFailedOrPartialSetupRunChangesNothingItShouldNot(t *testing.T) {
	f := certTestFixture(t)
	ts := time.Now().UTC().Format(time.RFC3339)
	f.exec(t, `INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES ('k-a', 'old_a', 'stored', 't', 'a1')`)
	run := func(id, action, override, log, status string) {
		t.Helper()
		f.exec(t, `INSERT INTO runs (id, job_name, job_source, run_type, scope, agencies_json, status, runner_id, triggered_by, trigger_kind,
		                             executor, started_at, created_at, setup_action, ssh_user, override_json)
		           VALUES (?, ?, 'cronomicon', 'ansible', 'web', '["alpha"]', 'running', 'r1', 'alice', 'manual', 'runner', ?, ?, ?, 'deploy', ?)`,
			id, "cronomicon:setup:"+action, ts, ts, action, override)
		f.exec(t, `INSERT OR IGNORE INTO run_agencies (run_id, agency) VALUES (?, 'alpha')`, id)
		p := mustLogPath(t, f.svc, id)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte(log), 0o600)
		f.svc.finalizeRun(f.ctx, id, "cronomicon:setup:"+action, "web", "r1", status, nil, 1, "")
	}
	count := func(q string) int {
		var n int
		_ = f.svc.db.QueryRow(q).Scan(&n)
		return n
	}
	env := `{"hosts":["web01","web03"],"setup":{"retireKeys":[{"line":"ssh-ed25519 AAAAa","fingerprint":"SHA256:a","credentialId":"k-a","credentialLabel":"old_a"}]}}`
	gone := map[string]any{"retire": map[string]any{"deploy": map[string]any{"keys": map[string]string{"SHA256:a": "gone"}}}}
	// Failed: nothing recorded, nothing revoked.
	run("f-1", "retire", env, setupMarker(t, "web01", gone)+setupMarker(t, "web03", gone), "failure")
	if count(`SELECT COUNT(*) FROM scope_retired_keys`) != 0 || count(`SELECT runner_restricted FROM ssh_credentials WHERE id = 'k-a'`) != 0 {
		t.Error("a failed Retire recorded or revoked")
	}
	// Succeeded, but web03 said nothing: recorded, not revoked.
	run("f-2", "retire", env, setupMarker(t, "web01", gone), "success")
	if count(`SELECT COUNT(*) FROM scope_retired_keys`) != 1 || count(`SELECT runner_restricted FROM ssh_credentials WHERE id = 'k-a'`) != 0 {
		t.Error("a key not read gone everywhere was revoked")
	}
	// A failed Prepare queues no test; a host whose helper failed gives no reading;
	// a host outside the run's hosts is not taken.
	run("f-3", "prepare", `{"hosts":["web01"]}`, setupMarker(t, "web01", map[string]any{"fips": true, "error": "sshd -t refused"})+
		setupMarker(t, "web03", map[string]any{"fips": true}), "failure")
	if count(`SELECT COUNT(*) FROM runner_tests`) != 0 || count(`SELECT COUNT(*) FROM scope_host_readings WHERE kind = 'fips' AND state = 'on'`) != 0 {
		t.Errorf("tests %d, fips 'on' readings %d", count(`SELECT COUNT(*) FROM runner_tests`), count(`SELECT COUNT(*) FROM scope_host_readings WHERE kind = 'fips' AND state = 'on'`))
	}
	// A run with no host list (the route always writes one) takes no host's
	// findings: none is not "any" (the review of SC5e).
	run("f-4", "prepare", `{}`, setupMarker(t, "web01", map[string]any{"fips": true}), "failure")
	if n := count(`SELECT COUNT(*) FROM scope_host_readings WHERE kind = 'fips' AND state = 'on'`); n != 0 {
		t.Errorf("a run with no host list gave %d fips readings", n)
	}
}

// 2.5.8 SC5g (the review of SC5e, finding 6): the helper's notes are kept per
// host as readings, replaced by every run that sets the host up and left by
// a Retire run; the readiness table carries them, a binary KRL first; a
// binary KRL raises revoked_keys_not_applied until a later run reads the
// file as text.
func TestTheHelpersNotesAreKept(t *testing.T) {
	f := certTestFixture(t)
	ts := time.Now().UTC().Format(time.RFC3339)
	run := func(id, action, log string) {
		t.Helper()
		f.exec(t, `INSERT INTO runs (id, job_name, job_source, run_type, scope, agencies_json, status, runner_id, triggered_by, trigger_kind,
		                             executor, started_at, created_at, setup_action, ssh_user, override_json)
		           VALUES (?, ?, 'cronomicon', 'ansible', 'web', '["alpha"]', 'running', 'r1', 'alice', 'manual', 'runner', ?, ?, ?, 'deploy', '{"hosts":["web01","web02"]}')`,
			id, "cronomicon:setup:"+action, ts, ts, action)
		p := mustLogPath(t, f.svc, id)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(log), 0o600); err != nil {
			t.Fatal(err)
		}
		f.svc.finalizeRun(f.ctx, id, "cronomicon:setup:"+action, "web", "r1", "success", nil, 1, "")
	}
	notes := func(host string) map[string]string {
		out := map[string]string{}
		rows, err := f.svc.db.Query(`SELECT subject, state FROM scope_host_readings WHERE scope_id = 'sc-web' AND host = ? AND kind = 'note'`, host)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var s, st string
			_ = rows.Scan(&s, &st)
			out[s] = st
		}
		return out
	}
	open := func() int {
		var n int
		_ = f.svc.db.QueryRow(`SELECT COUNT(*) FROM notices WHERE kind = 'revoked_keys_not_applied' AND subject = 'sc-web' AND resolved_at IS NULL`).Scan(&n)
		return n
	}

	run("n-1", "prepare", setupMarker(t, "web01", map[string]any{
		"revoked_keys_binary": "/etc/ssh/krl", "order_broken": []string{"SHA256:x"}, "sshd_options_set": []string{"TrustedUserCAKeys"},
		"principals": map[string]string{"deploy": "added", "ops": "shared_file: /etc/ssh/p is every account's principals file: not set",
			"svc": "sshd names no AuthorizedPrincipalsFile: not set"},
		"refused": map[string][]string{"app": {"unsafe_path: /opt/app", "unsafe_path: /opt/app"}},
		// SC7e: the CA lines the run left, so a wiped CA still there is known.
		"ca_file": "/etc/ssh/cronomicon_trusted_user_ca_keys", "ca_fingerprints_written": []string{"SHA256:ca1", "SHA256:ca2"},
	})+setupMarker(t, "web02", map[string]any{"fips_ed25519_skipped": []string{"SHA256:ed"}}))
	got := notes("web01")
	want := map[string]string{"revoked_keys_binary": "present", "ca_order_broken": "present", "sshd_options_set": "set",
		"principals:deploy": "added", "principals:ops": "shared_file", "principals:svc": "not_set", "refused:app": "refused", "ca_lines": "written"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("web01 note %s = %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
	if len(got) != len(want) || notes("web02")["fips_ed25519_skipped"] != "present" {
		t.Errorf("web01 %v, web02 %v", got, notes("web02"))
	}
	if open() != 1 {
		t.Errorf("revoked_keys_not_applied open %d, want 1", open())
	}
	// The readiness table carries them, the binary KRL first.
	rd, err := settings.ScopeReadiness(f.ctx, f.svc.db, "sc-web", "SHA256:ca", "ecdsa-p256")
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, h := range rd {
		if h.Host != "web01" {
			continue
		}
		seen = true
		if len(h.Notes) != len(want) || h.Notes[0].Subject != settings.NoteRevokedKeysBinary || !strings.HasPrefix(h.Notes[0].Detail, "/etc/ssh/krl, which could not be asked") {
			t.Errorf("web01's readiness notes %+v", h.Notes)
		}
	}
	if !seen {
		t.Errorf("web01 is not in the readiness table: %+v", rd)
	}

	// A host that leaves the scope keeps no notice open (the review of
	// SC5g, finding 2); back in the scope, the notice is back.
	f.exec(t, `DELETE FROM scope_hosts WHERE scope_id = 'sc-web' AND host = 'web01'`)
	if err := settings.CheckRevokedKeysNotApplied(f.ctx, f.svc.db); err != nil || open() != 0 {
		t.Errorf("a host that left the scope: notice %d (%v)", open(), err)
	}
	f.exec(t, `INSERT INTO scope_hosts (scope_id, host) VALUES ('sc-web', 'web01')`)
	if err := settings.CheckRevokedKeysNotApplied(f.ctx, f.svc.db); err != nil || open() != 1 {
		t.Errorf("the host back in the scope: notice %d (%v)", open(), err)
	}

	var caLines string
	_ = f.svc.db.QueryRow(`SELECT detail FROM scope_host_readings WHERE scope_id = 'sc-web' AND host = 'web01' AND subject = 'ca_lines'`).Scan(&caLines)
	if caLines != "SHA256:ca1,SHA256:ca2" {
		t.Errorf("ca_lines %q", caLines)
	}
	var detail string
	_ = f.svc.db.QueryRow(`SELECT detail FROM scope_host_readings WHERE scope_id = 'sc-web' AND host = 'web01' AND subject = 'refused:app'`).Scan(&detail)
	if detail != "unsafe_path: /opt/app" {
		t.Errorf("the refusal's detail %q, want the path once", detail)
	}

	// A Retire run replaces the refusals (what it would not edit) and leaves
	// the other notes as they are.
	run("n-2", "retire", setupMarker(t, "web01", map[string]any{"refused": map[string][]string{"deploy": {"not_regular_file: /home/deploy/.ssh/authorized_keys"}}}))
	if got := notes("web01"); len(got) != len(want) || got["refused:app"] != "" || got["refused:deploy"] != "refused" || got["revoked_keys_binary"] != "present" || open() != 1 {
		t.Errorf("after a Retire run: %v, notice %d", got, open())
	}
	// A later run that set the host up replaces them: the KRL is text now.
	run("n-3", "prepare", setupMarker(t, "web01", map[string]any{"principals": map[string]string{"deploy": "present"}})+
		setupMarker(t, "web02", map[string]any{}))
	if got := notes("web01"); len(got) != 1 || got["principals:deploy"] != "present" || len(notes("web02")) != 0 {
		t.Errorf("notes after: web01 %v, web02 %v", got, notes("web02"))
	}
	if open() != 0 {
		t.Errorf("revoked_keys_not_applied still open after the file was read as text")
	}
}

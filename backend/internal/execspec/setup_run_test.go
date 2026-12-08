package execspec

import (
	"testing"
)

// 2.5.8 SC-19: a setup run is told by setup_action. Its become password is
// its own, and a same-named job's (no job may hold the name; this one is
// written past the validator) is never its: not its become password, not
// its Vault passwords, not its bindings.
func TestASetupRunTakesNothingFromASameNamedJob(t *testing.T) {
	pool := commitReadPool(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	exec(`INSERT INTO jobs (name, source, run_type, command, synced_at, become_password_secret, vault_passwords_json)
	      VALUES ('cronomicon:setup:prepare', 'cronomicon', 'ansible', 'x', 't', 'job_pw', '[{"id":"","secret":"vault_pw"}]')`)
	exec(`INSERT INTO reference_bindings (owner_kind, owner_source, owner_name, ref_kind, ref_name, created_at)
	      VALUES ('job', 'cronomicon', 'cronomicon:setup:prepare', 'secret', 'API', 't')`)
	for _, r := range []struct {
		id, setup, become string
		want              [3]bool // become, vault, binding
	}{
		{"setup-none", "prepare", "", [3]bool{false, false, false}},
		{"setup-pw", "prepare", "setup_pw", [3]bool{true, false, false}},
		{"job-run", "", "", [3]bool{true, true, true}}, // a job's run of that name, as before
	} {
		exec(`INSERT INTO runs (id, job_name, job_source, run_type, status, triggered_by, trigger_kind, executor, created_at, setup_action, become_secret)
		      VALUES (?, 'cronomicon:setup:prepare', 'cronomicon', 'ansible', 'queued', 't', 'manual', 'runner', 't', NULLIF(?, ''), NULLIF(?, ''))`,
			r.id, r.setup, r.become)
		var become, vault, binding bool
		if err := pool.QueryRow(`SELECT `+runHasBecomeSQL("r")+`, `+runHasVaultPasswordSQL("r")+`, `+runBindingExistsSQL("b", "r", "1")+`
		                          FROM runs r WHERE r.id = ?`, r.id).Scan(&become, &vault, &binding); err != nil {
			t.Fatal(err)
		}
		if [3]bool{become, vault, binding} != r.want {
			t.Errorf("%s: become %v vault %v binding %v, want %v", r.id, become, vault, binding, r.want)
		}
	}
}

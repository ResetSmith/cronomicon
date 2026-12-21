package db

import "testing"

// 2.7.2 (item 18, UN-Q16): migration 2030 records a service account's past
// workflow starts as 'webhook'. Only 'manual' rows started by an account the
// installation holds (revoked or not) move; a person's run, one whose sign-in
// merely begins with "svc:", and every other kind stay as they were.
func TestPastTokenWorkflowRunsBecomeWebhook(t *testing.T) {
	h := openAt(t, 2020)
	h.exec(`INSERT INTO service_accounts (id, name, token_hash, role, all_scopes, created_by, created_at, revoked_at) VALUES
	          ('sa1', 'ci', 'h1', 'operator', 1, 'admin@x', 't', NULL),
	          ('sa2', 'old-ci', 'h2', 'operator', 1, 'admin@x', 't', '2026-01-01T00:00:00Z')`)
	run := func(id, by, kind string) {
		h.exec(`INSERT INTO workflow_runs (id, workflow_name, status, triggered_by, trigger_kind, created_at)
		        VALUES (?, 'release', 'success', ?, ?, 't')`, id, by, kind)
	}
	run("w-token", "svc:ci", "manual")
	run("w-revoked", "svc:old-ci", "manual")
	run("w-person", "ops@example.com", "manual")
	run("w-lookalike", "svc:nobody", "manual")
	run("w-scheduled", "svc:ci", "scheduled")
	run("w-reaction", "reactor", "reaction")
	h.to(2030)
	for id, want := range map[string]string{
		"w-token": "webhook", "w-revoked": "webhook", "w-person": "manual",
		"w-lookalike": "manual", "w-scheduled": "scheduled", "w-reaction": "reaction",
	} {
		if got := h.str(`SELECT trigger_kind FROM workflow_runs WHERE id = ?`, id); got != want {
			t.Errorf("%s: trigger_kind %q, want %q", id, got, want)
		}
	}
	// Down and up again: the down leaves the rows; a second up finds nothing.
	h.to(2020)
	h.to(2030)
	if n := h.count(`SELECT COUNT(*) FROM workflow_runs WHERE trigger_kind = 'webhook'`); n != 2 {
		t.Errorf("after down and up: %d webhook rows, want 2", n)
	}
}

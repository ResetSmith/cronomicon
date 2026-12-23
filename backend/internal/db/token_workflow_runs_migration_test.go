package db

import "testing"

// 2.7.2 (item 18, UN-Q16): migration 2030 records a service account's past
// workflow starts as 'webhook', by the 'svc:' prefix of triggered_by (an
// account deleted with its agency leaves no row to match), and marks a
// token's workflow deferral still waiting as a token's. A person's run and
// every other kind stay as they were.
func TestPastTokenWorkflowRunsBecomeWebhook(t *testing.T) {
	h := openAt(t, 2020)
	run := func(id, by, kind string) {
		h.exec(`INSERT INTO workflow_runs (id, workflow_name, status, triggered_by, trigger_kind, created_at)
		        VALUES (?, 'release', 'success', ?, ?, 't')`, id, by, kind)
	}
	run("w-token", "svc:ci", "manual")
	run("w-gone", "svc:deleted-with-its-agency", "manual")
	run("w-person", "ops@example.com", "manual")
	run("w-scheduled", "svc:ci", "scheduled")
	run("w-reaction", "reactor", "reaction")
	park := func(id, kind, by string, origin any) {
		h.exec(`INSERT INTO pending_runs (id, kind, name, source, run_at, scheduled_by, created_at, status, origin_kind)
		        VALUES (?, ?, 'release', 'cronomicon', '2099-01-01T00:00:00Z', ?, 't', 'pending', ?)`, id, kind, by, origin)
	}
	park("p-token-wf", "workflow", "svc:ci", nil)
	park("p-person-wf", "workflow", "ops@example.com", nil)
	park("p-token-job", "job", "svc:ci", nil)
	park("p-reaction", "workflow", "reactor", "reaction")
	h.to(2030)
	for id, want := range map[string]string{
		"w-token": "webhook", "w-gone": "webhook", "w-person": "manual",
		"w-scheduled": "scheduled", "w-reaction": "reaction",
	} {
		if got := h.str(`SELECT trigger_kind FROM workflow_runs WHERE id = ?`, id); got != want {
			t.Errorf("%s: trigger_kind %q, want %q", id, got, want)
		}
	}
	for id, want := range map[string]string{
		"p-token-wf": "token", "p-person-wf": "", "p-token-job": "", "p-reaction": "reaction",
	} {
		if got := h.str(`SELECT origin_kind FROM pending_runs WHERE id = ?`, id); got != want {
			t.Errorf("%s: origin_kind %q, want %q", id, got, want)
		}
	}
	// Down and up again: the down leaves the rows; a second up finds nothing.
	h.to(2020)
	h.to(2030)
	if n := h.count(`SELECT COUNT(*) FROM workflow_runs WHERE trigger_kind = 'webhook'`); n != 2 {
		t.Errorf("after down and up: %d webhook rows, want 2", n)
	}
}

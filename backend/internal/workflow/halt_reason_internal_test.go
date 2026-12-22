package workflow

import (
	"context"
	"testing"
)

// 2.7.2: every way a step can stop its workflow without running, by what the
// walk finds of its child. "" is a step that ran: its own page says why.
func TestHaltReason(t *testing.T) {
	e := identityPool(t)
	run := func(id, status, reason, runner string) {
		t.Helper()
		if _, err := e.db.Exec(`INSERT INTO runs (id, job_name, run_type, status, queued_reason, runner_name, triggered_by, trigger_kind, created_at)
			VALUES (?, 'j', 'bash', ?, NULLIF(?, ''), NULLIF(?, ''), 't', 'workflow', 't')`, id, status, reason, runner); err != nil {
			t.Fatal(err)
		}
	}
	child := func(id, status, reason string) {
		t.Helper()
		if _, err := e.db.Exec(`INSERT INTO workflow_runs (id, workflow_name, status, queued_reason, triggered_by, trigger_kind, created_at)
			VALUES (?, 'w', ?, NULLIF(?, ''), 't', 'workflow', 't')`, id, status, reason); err != nil {
			t.Fatal(err)
		}
	}
	run("taken", "failure", "runner_lost", "r1")
	run("stopped", "killed", "", "")
	run("waiting", "queued", "", "")
	run("running", "running", "", "r1")
	run("person", "failure", "Waiting: no runner is online", "")
	if _, err := e.db.Exec(`UPDATE runs SET killed_by = 'ops@example.com' WHERE id = 'person'`); err != nil {
		t.Fatal(err)
	}
	run("skipped", "skipped", "Skipped: a run for this job is already active", "")
	run("code", "failure", "scope_not_found", "")
	child("refused", "skipped", "Refused: the referenced workflow does not exist or is disabled")
	child("halted", "failure", "load did not start: it is disabled")
	child("ran", "failure", "")
	for id, want := range map[string]string{
		"taken": "", "stopped": "", "person": "", "ran": "",
		"running": "s was still running when the workflow stopped waiting for it",
		"waiting": "s did not start: " + haltNotTaken,
		"skipped": "s did not start: a run for this job is already active",
		"code":    "s did not start: scope not found",
		"refused": "s did not start: the referenced workflow does not exist or is disabled",
		"halted":  "s: load did not start: it is disabled",
		"nothing": "s did not start: " + haltNotRecorded,
		"":        "s did not start: " + haltNotRecorded,
	} {
		got, err := e.haltReason(context.Background(), "s", id)
		if err != nil || got != want {
			t.Errorf("%q: %q (%v), want %q", id, got, err, want)
		}
	}
}

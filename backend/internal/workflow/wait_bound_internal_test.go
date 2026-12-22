package workflow

import (
	"context"
	"testing"
	"time"
)

// 2.7.2 (the review of phase 11): at the wait's bound a step no runner took is
// closed, so none takes it after the workflow said it did not start; and one
// taken late has the bound again from its start.
func TestTheWaitBound(t *testing.T) {
	e := identityPool(t)
	ctx := context.Background()
	add := func(id, status string, startedAgo time.Duration) {
		t.Helper()
		var started any
		if startedAgo >= 0 {
			started = time.Now().Add(-startedAgo).UTC().Format(time.RFC3339)
		}
		if _, err := e.db.Exec(`INSERT INTO runs (id, job_name, run_type, status, concurrency_key, started_at, triggered_by, trigger_kind, created_at)
			VALUES (?1, 'j', 'bash', ?2, ?1, ?3, 't', 'workflow', 't')`, id, status, started); err != nil {
			t.Fatal(err)
		}
	}
	add("queued", "queued", -1)
	if got := e.waitForRun(ctx, "queued", 50*time.Millisecond); got != "danger" {
		t.Errorf("not taken: %q", got)
	}
	var status, reason string
	var key *string
	if err := e.db.QueryRow(`SELECT status, queued_reason, concurrency_key FROM runs WHERE id = 'queued'`).Scan(&status, &reason, &key); err != nil {
		t.Fatal(err)
	}
	if status != "skipped" || reason != "Skipped: "+haltNotTaken || key != nil {
		t.Errorf("not taken: status %q, reason %q, key %v; want it closed, holding nothing", status, reason, key)
	}
	if why, _ := e.haltReason(ctx, "s", "queued"); why != "s did not start: "+haltNotTaken {
		t.Errorf("not taken: %q", why)
	}

	add("late", "running", 10*time.Second)
	if more := e.waitMore(ctx, "late", time.Minute); more < 45*time.Second || more > 51*time.Second {
		t.Errorf("taken late: %v more, want what is left of a minute from its start", more)
	}
	add("over", "running", 2*time.Minute)
	if more := e.waitMore(ctx, "over", time.Minute); more > 0 {
		t.Errorf("past its own bound: %v more, want none", more)
	}

	// Taken late, and it ends well: so does the step.
	add("ends", "running", 0)
	go func() {
		time.Sleep(500 * time.Millisecond)
		_, _ = e.db.Exec(`UPDATE runs SET status = 'success' WHERE id = 'ends'`)
	}()
	if got := e.waitForRun(ctx, "ends", 3*time.Second); got != "success" {
		t.Errorf("taken late, then a success: %q", got)
	}
}

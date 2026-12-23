package workflow

import (
	"context"
	"testing"
	"time"
)

// 2.7.2: a step the walk stopped waiting for while its job still runs is not
// retried. The next attempt met the first: refused as already active, which then
// stood as the reason, whatever the job's policy (a step always holds the key);
// or, where the first had ended during the backoff, it ran the job again.
func TestAStepGivenUpOnWhileItRunsIsNotRetried(t *testing.T) {
	for _, policy := range []string{"Allow", "Forbid"} {
		t.Run(policy, func(t *testing.T) {
			e := identityPool(t)
			e.waitGrace = 0
			if _, err := e.db.Exec(`INSERT INTO jobs (uid, name, run_type, concurrency_policy, timeout_seconds, synced_at)
				VALUES ('uid-load', 'load', 'bash', ?, 1, 't')`, policy); err != nil {
				t.Fatal(err)
			}
			// A runner takes every attempt the moment it is queued, and none ends.
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			go func() {
				for ctx.Err() == nil {
					_, _ = e.db.Exec(`UPDATE runs SET status = 'running', runner_name = 'r1', started_at = ? WHERE status = 'queued'`,
						time.Now().Add(-time.Minute).UTC().Format(time.RFC3339))
					time.Sleep(20 * time.Millisecond)
				}
			}()
			two := 2
			res, err := e.Trigger(ctx, TriggerParams{WorkflowName: "nightly", WorkflowID: 1, TriggeredBy: "t@example.com",
				Steps: []Step{{Type: "job", Name: "load", Retries: &two}}})
			if err != nil {
				t.Fatal(err)
			}
			var status, reason string
			for end := time.Now().Add(30 * time.Second); status != "failure"; time.Sleep(50 * time.Millisecond) {
				if err := e.db.QueryRow(`SELECT status, COALESCE(queued_reason, '') FROM workflow_runs WHERE id = ?`, res.TraceID).Scan(&status, &reason); err != nil {
					t.Fatal(err)
				}
				if time.Now().After(end) {
					t.Fatalf("the workflow is still %s", status)
				}
			}
			var runs int
			if err := e.db.QueryRow(`SELECT COUNT(*) FROM runs WHERE workflow_run_id = ?`, res.TraceID).Scan(&runs); err != nil {
				t.Fatal(err)
			}
			if runs != 1 {
				t.Errorf("%d attempts, want the one that still runs", runs)
			}
			if want := "load" + haltStillRuns; reason != want {
				t.Errorf("reason = %q, want %q", reason, want)
			}
		})
	}
}

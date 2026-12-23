package workflow

import (
	"bytes"
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"
)

// 2.7.2: a step the walk stopped waiting for while its job still runs is not
// retried. The next attempt met the first: refused as already active, which then
// stood as the reason, whatever the job's policy (a step always holds the key);
// or, where the first had ended during the backoff, it ran the job again.
func TestAStepIsWhatItsRunWasLeftAs(t *testing.T) {
	e := identityPool(t)
	for id, want := range map[string]struct {
		status string
		goesOn bool
	}{"running": {"danger", true}, "success": {"success", false}, "warning": {"success", false}, "failure": {"danger", false}, "": {"danger", false}} {
		if id != "" {
			if _, err := e.db.Exec(`INSERT INTO runs (id, job_name, run_type, status, triggered_by, trigger_kind, created_at)
				VALUES (?1, 'load', 'bash', ?1, 't', 'workflow', 't')`, id); err != nil {
				t.Fatal(err)
			}
		}
		if status, goesOn := e.asLeft(context.Background(), id); status != want.status || goesOn != want.goesOn {
			t.Errorf("%q: %s, goes on %v; want %+v", id, status, goesOn, want)
		}
	}
}

// Cancelling a workflow is no error: the walk does not go on to read its step.
func TestACancelledWalkLogsNoError(t *testing.T) {
	e := identityPool(t)
	var log lockedBuffer
	e.log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelError}))
	if _, err := e.db.Exec(`INSERT INTO jobs (uid, name, run_type, timeout_seconds, synced_at) VALUES ('uid-load', 'load', 'bash', 60, 't')`); err != nil {
		t.Fatal(err)
	}
	res, err := e.Trigger(context.Background(), TriggerParams{WorkflowName: "nightly", WorkflowID: 1, TriggeredBy: "t@example.com",
		Steps: []Step{{Type: "job", Name: "load"}}})
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		r, err := e.db.Exec(`UPDATE runs SET status = 'running' WHERE workflow_run_id = ? AND status = 'queued'`, res.TraceID)
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := r.RowsAffected(); n == 1 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the step was never queued")
		}
	}
	if !e.Cancel(context.Background(), res.TraceID) {
		t.Fatal("not cancelled")
	}
	time.Sleep(500 * time.Millisecond) // the walk ends
	if out := log.String(); out != "" {
		t.Errorf("logged:\n%s", out)
	}
}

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

// lockedBuffer is a log written by the walk and read by the test.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

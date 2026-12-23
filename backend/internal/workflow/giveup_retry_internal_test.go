package workflow

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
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
	}{"running": {"danger", true}, "success": {"success", false}, "warning": {"success", false}, "failure": {"danger", false}, "skipped": {"danger", false}, "queued": {"danger", true}, "": {"danger", false}} {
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
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, live := liveWalks.Load(res.TraceID); !live {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the walk did not end")
		}
	}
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
				VALUES ('uid-load', 'load', 'bash', ?, 3, 't')`, policy); err != nil {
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

// A step no runner took in its time is a failed attempt: it is retried, and its
// workflow fails with that reason. The walk closes its run as skipped, which is
// not how the step ended.
func TestAStepNoRunnerTookIsRetriedAndFailsItsWorkflow(t *testing.T) {
	e := identityPool(t)
	e.waitGrace = 0
	if _, err := e.db.Exec(`INSERT INTO jobs (uid, name, run_type, timeout_seconds, synced_at) VALUES ('uid-load', 'load', 'bash', 1, 't')`); err != nil {
		t.Fatal(err)
	}
	one := 1
	res, err := e.Trigger(context.Background(), TriggerParams{WorkflowName: "nightly", WorkflowID: 1, TriggeredBy: "t@example.com",
		Steps: []Step{{Type: "job", Name: "load", Retries: &one}}})
	if err != nil {
		t.Fatal(err)
	}
	status, reason := "running", ""
	for end := time.Now().Add(20 * time.Second); status == "running" && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if err := e.db.QueryRow(`SELECT status, COALESCE(queued_reason, '') FROM workflow_runs WHERE id = ?`, res.TraceID).Scan(&status, &reason); err != nil {
			t.Fatal(err)
		}
	}
	var rows, closed int
	if err := e.db.QueryRow(`SELECT COUNT(*), COUNT(CASE WHEN status = 'skipped' AND concurrency_key IS NULL THEN 1 END) FROM runs WHERE workflow_run_id = ?`,
		res.TraceID).Scan(&rows, &closed); err != nil {
		t.Fatal(err)
	}
	if status != "failure" || !strings.Contains(reason, haltNotTaken) || rows != 2 || closed != 2 {
		t.Errorf("the workflow is %s (%q), %d attempts, %d closed; want failure, %q, 2 and 2", status, reason, rows, closed, haltNotTaken)
	}
}

// A cancel reaches a walk of another engine (the scheduler's) through the
// database alone. The last step's run, closed as skipped, is no success.
func TestAWorkflowCancelledAtItsLastStepIsNoSuccess(t *testing.T) {
	e := identityPool(t)
	if _, err := e.db.Exec(`INSERT INTO jobs (uid, name, run_type, synced_at) VALUES ('uid-load', 'load', 'bash', 't')`); err != nil {
		t.Fatal(err)
	}
	res, err := e.Trigger(context.Background(), TriggerParams{WorkflowName: "nightly", WorkflowID: 1, TriggeredBy: "t@example.com",
		Steps: []Step{{Type: "job", Name: "load"}}})
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var n int
		if err := e.db.QueryRow(`SELECT COUNT(*) FROM runs WHERE workflow_run_id = ? AND status = 'queued'`, res.TraceID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 1 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the step was never queued")
		}
	}
	if !New(e.db, e.log).Cancel(context.Background(), res.TraceID) {
		t.Fatal("not cancelled")
	}
	status := "running"
	for end := time.Now().Add(15 * time.Second); status == "running" && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if err := e.db.QueryRow(`SELECT status FROM workflow_runs WHERE id = ?`, res.TraceID).Scan(&status); err != nil {
			t.Fatal(err)
		}
	}
	if status != "failure" {
		t.Errorf("a cancelled workflow is stored as %q", status)
	}
}

// A run no runner took that cannot be closed either stays queued, with its key:
// the step is not retried, and its workflow says no runner took it.
func TestAStepThatCannotBeClosedIsNotRetried(t *testing.T) {
	e := identityPool(t)
	e.waitGrace = 0
	for _, q := range []string{
		`INSERT INTO jobs (uid, name, run_type, timeout_seconds, synced_at) VALUES ('uid-load', 'load', 'bash', 1, 't')`,
		`CREATE TRIGGER no_close BEFORE UPDATE OF status ON runs WHEN NEW.status = 'skipped' BEGIN SELECT RAISE(ABORT, 'busy'); END`,
	} {
		if _, err := e.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	one := 1
	res, err := e.Trigger(context.Background(), TriggerParams{WorkflowName: "nightly", WorkflowID: 1, TriggeredBy: "t@example.com",
		Steps: []Step{{Type: "job", Name: "load", Retries: &one}}})
	if err != nil {
		t.Fatal(err)
	}
	status, reason, rows := "running", "", 0
	for end := time.Now().Add(20 * time.Second); status == "running" && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if err := e.db.QueryRow(`SELECT status, COALESCE(queued_reason, ''), (SELECT COUNT(*) FROM runs WHERE workflow_run_id = w.id) FROM workflow_runs w WHERE id = ?`,
			res.TraceID).Scan(&status, &reason, &rows); err != nil {
			t.Fatal(err)
		}
	}
	if status != "failure" || !strings.Contains(reason, haltNotTaken) || rows != 1 {
		t.Errorf("the workflow is %s (%q), %d attempts; want failure, %q and 1", status, reason, rows, haltNotTaken)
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

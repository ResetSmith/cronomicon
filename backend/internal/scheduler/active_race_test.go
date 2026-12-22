package scheduler

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/cronutil"
)

// 2.7.2 (the review of phase 10): a producer that finds the job free, and loses
// it to another before its own insert, is answered as if it had found it held.
// The race is made with a trigger that takes the job at that moment.

func raceOn(t *testing.T, pool *sql.DB, event, key string) {
	t.Helper()
	if _, err := pool.Exec(fmt.Sprintf(`CREATE TRIGGER race %s BEGIN
		INSERT OR IGNORE INTO runs (id, job_name, job_source, run_type, status, concurrency_key, triggered_by, trigger_kind, created_at)
		VALUES ('racer', 'other', 'git', 'bash', 'running', '%s', 't', 'workflow', '2026-08-11T00:00:00Z'); END`, event, key)); err != nil {
		t.Fatal(err)
	}
}

func TestAFireThatLosesTheJobIsParkedOrSkipped(t *testing.T) {
	for _, tc := range []struct {
		policy          string
		queued, skipped int
	}{{cronutil.PolicyQueue, 1, 0}, {cronutil.PolicyForbid, 0, 1}} {
		t.Run(tc.policy, func(t *testing.T) {
			pool := mustPool(t)
			seedQueueJob(t, pool, "patch", tc.policy)
			raceOn(t, pool, "BEFORE INSERT ON runs WHEN NEW.id <> 'racer' AND NEW.status = 'queued'", "git/patch")
			New(pool, quietLog(), nil).fire("git", "patch", "", "bash", "prod", tc.policy, "git/patch", "nightly", "")
			if n := countRuns(t, pool, "patch", "queued"); n != 0 {
				t.Errorf("%d runs queued beside the one that won", n)
			}
			if d := queueDepth(t, pool, "git/patch"); d != tc.queued {
				t.Errorf("parked = %d, want %d", d, tc.queued)
			}
			if n := countRuns(t, pool, "patch", "skipped"); n != tc.skipped {
				t.Errorf("skipped runs = %d, want %d", n, tc.skipped)
			}
		})
	}
}

// A parked run is not lost to the same race at its promotion: it was deleted
// first, and the insert's failure was only logged.
func TestAPromotionThatLosesTheJobKeepsWaiting(t *testing.T) {
	pool := mustPool(t)
	ctx := context.Background()
	s := New(pool, quietLog(), nil)
	seedQueueJob(t, pool, "patch", cronutil.PolicyQueue)
	if ok, err := TryQueue(ctx, pool, EnqueueParams{JobName: "patch", JobSource: "git", JobUID: "uid-patch", RunType: "bash",
		TriggerKind: "scheduled", TriggeredBy: "scheduler", ConcurrencyKey: "uid-patch", Policy: cronutil.PolicyQueue}); err != nil || !ok {
		t.Fatalf("park: %v %v", ok, err)
	}
	row := func() string {
		t.Helper()
		rows, err := pool.Query(`SELECT * FROM pending_runs`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		cols, _ := rows.Columns()
		out := ""
		for rows.Next() {
			vals := make([]any, len(cols))
			into := make([]any, len(cols))
			for i := range vals {
				into[i] = &vals[i]
			}
			if err := rows.Scan(into...); err != nil {
				t.Fatal(err)
			}
			for i, c := range cols {
				out += fmt.Sprintf("%s=%#v\n", c, vals[i])
			}
		}
		return out
	}
	before := row()
	raceOn(t, pool, "AFTER DELETE ON pending_runs", "uid-patch")
	s.PromotePending(ctx)
	if after := row(); after == "" || after != before {
		t.Errorf("the parked run is not as it was:\n%s\nwas:\n%s", after, before)
	}
	if n := countRuns(t, pool, "patch", "queued"); n != 0 {
		t.Errorf("%d runs queued beside the one that won", n)
	}

	// The job is free again: the parked run starts, once.
	if _, err := pool.Exec(`DROP TRIGGER race`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`UPDATE runs SET status = 'success' WHERE id = 'racer'`); err != nil {
		t.Fatal(err)
	}
	s.PromotePending(ctx)
	if n := countRuns(t, pool, "patch", "queued"); n != 1 || row() != "" {
		t.Errorf("after the job is free: %d queued, still parked %q", n, row())
	}
}

// A workflow step refused because its job was active leaves a skipped row while
// the job is held. A cron fire that meets the same active run must still record
// its own skip, or the detector pages it as a run that never happened.
func TestAStepsSkippedRowDoesNotHideAFiresOwn(t *testing.T) {
	pool := mustPool(t)
	ctx := context.Background()
	s := New(pool, quietLog(), nil)
	seedQueueJob(t, pool, "guarded", cronutil.PolicyForbid)
	now := time.Now().UTC()
	fire := now.Add(-10 * time.Minute).Truncate(time.Second)
	p := EnqueueParams{JobName: "guarded", JobSource: "git", JobUID: "uid-guarded", RunType: "bash",
		TriggerKind: "scheduled", TriggeredBy: "scheduler", ConcurrencyKey: "uid-guarded", ScheduleName: "hourly"}
	if err := EnqueueRun(ctx, pool, p); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`UPDATE runs SET created_at = ?`, now.Add(-2*time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	// As workflow.recordSkippedStep writes it; its own test holds it to no key.
	if _, err := InsertRun(ctx, pool, RunRow{EnqueueParams: EnqueueParams{JobName: "guarded", JobSource: "git", JobUID: "uid-guarded", RunType: "bash",
		TriggerKind: "workflow", TriggeredBy: "t"}, Status: "skipped", Terminal: true,
		QueuedReason: "Skipped: a run for this job is already active", CreatedAt: now.Add(-20 * time.Minute).Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	wrote, err := recordSkippedFire(ctx, pool, p, skipRecord{Reason: "Skipped: a run for this job is already active (Forbid policy)", Mode: dedupeEpisode, At: fire.Format(time.RFC3339)})
	if err != nil || !wrote {
		t.Errorf("the fire's own skip: written=%v err=%v", wrote, err)
	}
	if ok, err := s.fireExplained(ctx, detectionEntry{ownerKind: "job", ownerSource: "git", ownerName: "guarded", ownerUID: "uid-guarded", name: "hourly", cron: "0 * * * *"}, fire, s.location()); err != nil || !ok {
		t.Errorf("the fire is explained=%v err=%v: it would be reported as missed", ok, err)
	}
}

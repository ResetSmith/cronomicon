package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/notify"
)

type alerts []notify.RunEvent

func (a *alerts) RunEnded(ev notify.RunEvent)   { *a = append(*a, ev) }
func (a *alerts) AlertRaised(notify.AlertEvent) {}
func (a *alerts) take() []notify.RunEvent       { out := *a; *a = nil; return out }

// 2.7.2 (the owner, 2026-12-22): a workflow cut off by a restart was marked
// failed, its job runs with it, and nobody was told. It says why, and raises
// one alert.
func TestAWorkflowCutOffByARestartSaysSoOnce(t *testing.T) {
	e := identityPool(t)
	var sent alerts
	e.WithNotifier(&sent)
	ctx := context.Background()
	wf := func(id, parent, reason string, cancelled int, started time.Time) {
		t.Helper()
		if _, err := e.db.Exec(`INSERT INTO workflow_runs
			(id, workflow_id, workflow_name, status, queued_reason, cancelled, parent_workflow_run_id, triggered_by, trigger_kind, created_at, started_at)
			VALUES (?, 1, 'wf-'||?, 'running', NULLIF(?, ''), ?, NULLIF(?, ''), 't', 'scheduled', ?, ?)`,
			id, id, reason, cancelled, parent, started.UTC().Format(time.RFC3339), started.UTC().Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
	}
	job := func(id, wfID, status, reason string) {
		t.Helper()
		if _, err := e.db.Exec(`INSERT INTO runs (id, job_name, run_type, status, queued_reason, workflow_run_id, triggered_by, trigger_kind, created_at)
			VALUES (?, 'j', 'bash', ?, NULLIF(?, ''), ?, 't', 'workflow', 't')`, id, status, reason, wfID); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	wf("plain", "", "", 0, now)
	job("on-agent", "plain", "running", "")
	wf("parent", "", "", 0, now)
	wf("child", "parent", "", 0, now)
	wf("cancelled", "", "", 1, now)
	wf("noted", "", "load did not start: it is disabled", 0, now)
	// The local runner's own sweep ran first and raised the job's alert: the
	// workflow's is another fact, and is still raised.
	wf("local", "", "", 0, now)
	job("on-server", "local", "failure", "executor_lost")
	// Started by the scheduler of this very process, before the sweep.
	wf("live", "", "", 0, now)
	job("live-job", "live", "queued", "")
	liveWalks.Store("live", context.CancelFunc(func() {}))
	t.Cleanup(func() { liveWalks.Delete("live") })

	e.sweepOrphansOnStartup(ctx)
	got := map[string]string{}
	for _, ev := range sent.take() {
		if _, twice := got[ev.TraceID]; twice {
			t.Errorf("%s: alerted twice", ev.TraceID)
		}
		got[ev.TraceID] = ev.Reason
		if ev.JobName != "wf-"+ev.TraceID || ev.OwnerKind != "workflow" || ev.Status != "failure" {
			t.Errorf("alert = %+v", ev)
		}
	}
	want := map[string]string{
		"plain": orphanedByRestart, "parent": orphanedByRestart, "local": orphanedByRestart,
		"noted": "load did not start: it is disabled; " + orphanedByRestart,
	}
	for id, why := range want {
		if got[id] != why {
			t.Errorf("%s: alert reason = %q, want %q", id, got[id], why)
		}
	}
	if len(got) != len(want) {
		t.Errorf("alerts = %v, want one each for %v", got, want)
	}

	state := func(table, id string) string {
		t.Helper()
		var s string
		if err := e.db.QueryRow(`SELECT status || '|' || COALESCE(queued_reason, '') FROM `+table+` WHERE id = ?`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	for id, w := range map[string]string{
		"plain": "failure|" + orphanedByRestart, "child": "failure|" + orphanedByRestart,
		"cancelled": "failure|", "live": "running|",
	} {
		if s := state("workflow_runs", id); s != w {
			t.Errorf("workflow run %s = %q, want %q", id, s, w)
		}
	}
	for id, w := range map[string]string{"on-agent": "failure|orchestrator_lost", "on-server": "failure|executor_lost", "live-job": "queued|"} {
		if s := state("runs", id); s != w {
			t.Errorf("run %s = %q, want %q", id, s, w)
		}
	}
	e.sweepOrphansOnStartup(ctx)
	if again := sent.take(); len(again) != 0 {
		t.Errorf("a second start: alerts = %+v, want none", again)
	}

	// The other way there: past the 24 hours, and no restart to blame.
	wf("old", "", "", 0, now.Add(-25*time.Hour))
	e.reapOrphansOnce(ctx, 24*time.Hour)
	if old := sent.take(); len(old) != 1 || old[0].TraceID != "old" || old[0].Reason != orphanedByAge || strings.Contains(old[0].Reason, "restart") {
		t.Errorf("past 24 hours: alerts = %+v", old)
	}
}

// The scheduler starts before the API's engine and promotes what came due while
// the server was down at once: such a run is walked, by another engine.
func TestTheStartupSweepLeavesThisProcesssOwnWorkflows(t *testing.T) {
	e := identityPool(t)
	if _, err := e.db.Exec(`INSERT INTO jobs (name, run_type, concurrency_policy, synced_at) VALUES ('waits', 'bash', 'Allow', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	var sent alerts
	walker := New(e.db, e.log)
	res, err := walker.Trigger(context.Background(), TriggerParams{WorkflowName: "due", WorkflowID: 1, TriggeredBy: "t", Steps: []Step{{Type: "job", Name: "waits"}}})
	if err != nil {
		t.Fatal(err)
	}
	e.WithNotifier(&sent).sweepOrphansOnStartup(context.Background())
	var status string
	if err := e.db.QueryRow(`SELECT status FROM workflow_runs WHERE id = ?`, res.TraceID).Scan(&status); err != nil || status != "running" {
		t.Errorf("status = %q (%v), want running: it is being walked", status, err)
	}
	if got := sent.take(); len(got) != 0 {
		t.Errorf("alerts = %+v, want none", got)
	}
	// And is forgotten once its walk ends.
	walker.Cancel(context.Background(), res.TraceID)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, live := liveWalks.Load(res.TraceID); !live {
			break
		}
		if time.Now().After(end) {
			t.Fatal("still held as live after its walk ended")
		}
	}
}

// Past 24 hours the walk may be alive in this process. It is stopped with its
// run, whatever the step would have allowed: it went on past the step it read
// as failed, or tried it again, and a sub-workflow's walk went on by itself.
func TestAWorkflowEndedAt24HoursStartsNothingMore(t *testing.T) {
	e := identityPool(t)
	ctx := context.Background()
	for _, j := range []string{"a", "b", "c", "d"} {
		if _, err := e.db.Exec(`INSERT INTO jobs (name, run_type, concurrency_policy, synced_at) VALUES (?, 'bash', 'Allow', '2026-01-01T00:00:00Z')`, j); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.db.Exec(`INSERT INTO workflows (uid, name, source, steps, enabled, synced_at) VALUES
		('u-child', 'child', 'git', '[{"type":"job","name":"c","continueOnError":true},{"type":"job","name":"d"}]', 1, 't')`); err != nil {
		t.Fatal(err)
	}
	yes, once := true, 1
	var sent alerts
	e.WithNotifier(&sent)
	for _, steps := range [][]Step{
		{{Type: "job", Name: "a", Retries: &once, ContinueOnError: &yes}, {Type: "job", Name: "b"}},
		{{Type: "workflow", Name: "sub", Workflow: "child"}},
	} {
		if _, err := e.Trigger(ctx, TriggerParams{WorkflowName: "long", WorkflowID: 1, TriggeredBy: "t", Steps: steps}); err != nil {
			t.Fatal(err)
		}
	}
	count := func(where string) (n int) {
		t.Helper()
		if err := e.db.QueryRow(`SELECT COUNT(*) FROM ` + where).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for end := time.Now().Add(5 * time.Second); count(`runs WHERE status = 'queued'`) < 2; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			var why string
			_ = e.db.QueryRow(`SELECT GROUP_CONCAT(workflow_name || ':' || status || ':' || COALESCE(queued_reason, ''), '; ') FROM workflow_runs`).Scan(&why)
			t.Fatalf("%d steps queued, want a and the sub-workflow's c (%s)", count(`runs WHERE status = 'queued'`), why)
		}
	}
	if _, err := e.db.Exec(`UPDATE workflow_runs SET started_at = '2026-01-01T00:00:00Z' WHERE parent_workflow_run_id IS NULL`); err != nil {
		t.Fatal(err)
	}
	e.reapOrphansOnce(ctx, 24*time.Hour)
	time.Sleep(3 * time.Second) // a walk looks every two
	if n := count(`runs`); n != 2 || count(`runs WHERE status = 'failure'`) != 2 {
		t.Errorf("runs = %d, failed %d; want the two there were, ended", n, count(`runs WHERE status = 'failure'`))
	}
	if n := count(`workflow_runs WHERE status = 'running'`); n != 0 {
		t.Errorf("%d workflow runs still running", n)
	}
	// The walks have ended by now, and left what their rows say alone.
	if n := count(`workflow_runs WHERE parent_workflow_run_id IS NULL AND status = 'failure' AND cancelled = 0 AND queued_reason = '` + orphanedByAge + `'`); n != 2 {
		t.Errorf("workflow runs that say why = %d, want both", n)
	}
	if got := sent.take(); len(got) != 2 || got[0].Reason != orphanedByAge || got[1].Reason != orphanedByAge || got[0].TraceID == got[1].TraceID {
		t.Errorf("alerts = %+v, want one for each workflow started and none for the sub-workflow", got)
	}
	if n := count(`workflow_runs WHERE parent_workflow_run_id IS NOT NULL AND queued_reason = '` + orphanedWithIts + `'`); n != 1 {
		t.Errorf("sub-workflow runs that say why = %d, want 1", n)
	}
}

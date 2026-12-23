package workflow_test

import (
	"context"
	"database/sql"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/notify"
	"github.com/ResetSmith/cronomicon/internal/scheduler"
	"github.com/ResetSmith/cronomicon/internal/workflow"
)

// 2.7.2 (the owner, 2026-12-22): a workflow that failed because a step never
// started raises one alert. No job run failed then, and nothing else told
// anyone. A step that ran and failed has its job's own alert, so the workflow
// raises none: nobody is told twice.

type captured struct {
	mu   sync.Mutex
	runs []notify.RunEvent
}

func (c *captured) RunEnded(ev notify.RunEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.runs = append(c.runs, ev)
}
func (c *captured) AlertRaised(notify.AlertEvent) {}

func (c *captured) take() []notify.RunEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.runs
	c.runs = nil
	return out
}

// takeOne waits for the alert: the run is terminal just before it is raised.
func (c *captured) takeOne(t *testing.T) notify.RunEvent {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		c.mu.Lock()
		n := len(c.runs)
		c.mu.Unlock()
		if n > 0 {
			break
		}
	}
	time.Sleep(100 * time.Millisecond) // a second one would be on its heels
	got := c.take()
	if len(got) != 1 {
		t.Fatalf("alerts = %+v, want exactly one", got)
	}
	return got[0]
}

func (c *captured) none(t *testing.T, what string) {
	t.Helper()
	time.Sleep(300 * time.Millisecond)
	if got := c.take(); len(got) != 0 {
		t.Errorf("%s: alerts = %+v, want none", what, got)
	}
}

func TestAWorkflowWhoseStepNeverStartedRaisesOneAlert(t *testing.T) {
	pool := openPool(t)
	seedJob(t, pool, "importer")
	disableJob(t, pool, "importer")
	seedJob(t, pool, "breaks")
	seedWorkflow(t, pool, "child", `[{"type":"job","name":"importer"}]`)

	sent := &captured{}
	eng := workflow.New(pool, discardLog()).WithNotifier(sent)
	start := func(steps ...workflow.Step) string {
		t.Helper()
		res, err := eng.Trigger(context.Background(), workflow.TriggerParams{WorkflowName: "nightly", WorkflowID: 1, TriggeredBy: "t@example.com", Steps: steps})
		if err != nil {
			t.Fatal(err)
		}
		return res.TraceID
	}
	run := func(want string, steps ...workflow.Step) string {
		t.Helper()
		id := start(steps...)
		if s, _ := waitWorkflowTerminal(t, pool, id); s != want {
			t.Fatalf("workflow = %q, want %q", s, want)
		}
		return id
	}
	const why = "importer did not start: the referenced job is disabled"
	yes := true

	id := run("failure", workflow.Step{Type: "job", Name: "importer"})
	if got, want := sent.takeOne(t), (notify.RunEvent{TraceID: id, JobName: "nightly", OwnerKind: "workflow", Status: "failure", Reason: why}); got != want {
		t.Errorf("alert = %+v\nwant    %+v", got, want)
	}

	// Two steps that never started, side by side: still one workflow.
	seedJob(t, pool, "importer2")
	disableJob(t, pool, "importer2")
	run("failure", workflow.Step{Type: "parallel", Jobs: []workflow.Step{{Type: "job", Name: "importer"}, {Type: "job", Name: "importer2"}}})
	sent.takeOne(t)

	// Through a sub-workflow: the run a person started, and not its child too.
	id = run("failure", workflow.Step{Type: "workflow", Name: "load", Workflow: "child"})
	if got := sent.takeOne(t); got.TraceID != id || got.Reason != "load: "+why {
		t.Errorf("a sub-workflow: alert = %+v, want the parent's (%s)", got, id)
	}

	// A step the workflow goes on past.
	run("success", workflow.Step{Type: "job", Name: "importer", ContinueOnError: &yes})
	run("success", workflow.Step{Type: "workflow", Name: "load", Workflow: "child", ContinueOnError: &yes})
	sent.none(t, "a workflow that went on")

	// A step that ran and failed: its job's alert is the runner's to raise.
	failTaken(t, pool, "breaks")
	run("failure", workflow.Step{Type: "job", Name: "breaks"})
	sent.none(t, "a step that ran and failed")

	// Both at once are two facts: the job's own alert says nothing of the step
	// that never started.
	run("failure", workflow.Step{Type: "parallel", Jobs: []workflow.Step{{Type: "job", Name: "breaks"}, {Type: "job", Name: "importer"}}})
	if got := sent.takeOne(t); got.Reason != why {
		t.Errorf("one ran and failed, one never started: alert = %+v", got)
	}

	// A person who cancels the run needs no telling.
	seedJob(t, pool, "waits")
	id = start(workflow.Step{Type: "job", Name: "waits"})
	time.Sleep(100 * time.Millisecond)
	if !eng.Cancel(context.Background(), id) {
		t.Fatal("not cancelled")
	}
	waitWorkflowTerminal(t, pool, id)
	sent.none(t, "a cancelled run")
}

// failTaken ends every queued run of the job as a runner that took it would.
func failTaken(t *testing.T, pool *sql.DB, job string) {
	t.Helper()
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(20 * time.Millisecond):
				_, _ = pool.Exec(`UPDATE runs SET status = 'failure', runner_name = 'r', exit_code = 1 WHERE job_name = ? AND status = 'queued'`, job)
			}
		}
	}()
}

// Each firer makes an engine of its own: a scheduled workflow, and one parked
// for later, raise it too.
func TestAScheduledWorkflowWhoseStepNeverStartedRaisesTheAlert(t *testing.T) {
	pool := openPool(t)
	seedJob(t, pool, "importer")
	disableJob(t, pool, "importer")
	seedWorkflow(t, pool, "nightly", `[{"type":"job","name":"importer"}]`)
	const source, uid = "git", "uid-nightly"
	if _, err := pool.Exec(`UPDATE workflows SET uid = ? WHERE name = 'nightly'`, uid); err != nil {
		t.Fatal(err)
	}
	sent := &captured{}
	workflow.ScheduledFirer(pool, discardLog(), sent)(context.Background(), scheduler.WorkflowFire{UID: uid, Source: source, Name: "nightly", ScheduleName: "at-two"})
	first := sent.takeOne(t)
	workflow.PendingFirer(pool, discardLog(), sent)(context.Background(), scheduler.PendingWorkflowFire{UID: uid, Source: source, Name: "nightly", TriggeredBy: "t@example.com"})
	second := sent.takeOne(t)
	for _, got := range []notify.RunEvent{first, second} {
		if got.JobName != "nightly" || got.OwnerKind != "workflow" || got.Reason == "" {
			t.Errorf("alert = %+v", got)
		}
	}
	if slices.Contains([]string{"", second.TraceID}, first.TraceID) {
		t.Errorf("the two alerts name the runs %q and %q", first.TraceID, second.TraceID)
	}
}

package workflow_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/workflow"
)

// 2.7.2 (found on the dev stack): two workflows that reach the same job in the
// same moment. The job runs one at a time (uq_runs_active_concurrency), so the
// second step cannot start. Its child run was never written: the workflow read
// Failed with no jobs under it and no reason, and only the server's log knew.
func TestWorkflowStep_WhoseJobIsAlreadyActiveSaysSo(t *testing.T) {
	pool := openPool(t)
	seedJob(t, pool, "importer")

	eng := workflow.New(pool, discardLog())
	first, err := eng.Trigger(context.Background(), workflow.TriggerParams{
		WorkflowName: "parent", WorkflowID: 1, TriggeredBy: "t@example.com",
		Steps: []workflow.Step{{Type: "job", Name: "importer"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var active string
	for end := time.Now().Add(10 * time.Second); active == ""; time.Sleep(10 * time.Millisecond) {
		_ = pool.QueryRow(`SELECT id FROM runs WHERE job_name = 'importer' AND status = 'queued'`).Scan(&active)
		if active == "" && time.Now().After(end) {
			t.Fatal("the first workflow's step was never queued")
		}
	}

	if status := triggerOneStep(t, pool, "importer"); status == "success" {
		t.Error("the second workflow succeeded, though its step did not run")
	}
	var id, status, reason, wfRun, key string
	if err := pool.QueryRow(`SELECT id, status, COALESCE(queued_reason, ''), COALESCE(workflow_run_id, ''), COALESCE(concurrency_key, '')
		FROM runs WHERE job_name = 'importer' AND id <> ?`, active).Scan(&id, &status, &reason, &wfRun, &key); err != nil {
		t.Fatalf("no child run for the refused step: %v", err)
	}
	if status != "skipped" {
		t.Errorf("the refused step's run is %q, want skipped: the job did not fail", status)
	}
	if !strings.HasPrefix(reason, "Skipped: ") || !strings.Contains(reason, "already active") {
		t.Errorf("reason = %q, want it to say the job is already active", reason)
	}
	if wfRun == "" {
		t.Error("the refused step's run names no workflow run")
	}

	// Keyed, it would hide a cron fire's own skip (scheduler
	// TestAStepsSkippedRowDoesNotHideAFiresOwn).
	if key != "" {
		t.Errorf("the refused step's run carries the concurrency key %q", key)
	}
	if got, want := haltReason(t, pool, wfRun), "importer did not start: a run for this job is already active"; got != want {
		t.Errorf("the workflow's reason = %q, want %q", got, want)
	}

	// With retries and continue on error: a row for each attempt, and a
	// workflow that did not stop has nothing to explain.
	two, yes := 2, true
	res, err := eng.Trigger(context.Background(), workflow.TriggerParams{
		WorkflowName: "parent", WorkflowID: 1, TriggeredBy: "t@example.com",
		Steps: []workflow.Step{{Type: "job", Name: "importer", Retries: &two, ContinueOnError: &yes}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := waitWorkflowTerminal(t, pool, res.TraceID); s != "success" {
		t.Errorf("a workflow that continues on the error = %q, want success", s)
	}
	var attempts int
	_ = pool.QueryRow(`SELECT COUNT(*) FROM runs WHERE workflow_run_id = ? AND status = 'skipped'`, res.TraceID).Scan(&attempts)
	if attempts != 3 {
		t.Errorf("attempts recorded = %d, want 3", attempts)
	}
	if got := haltReason(t, pool, res.TraceID); got != "" {
		t.Errorf("a workflow that went on has the reason %q", got)
	}

	// The run that holds the job is untouched, and ends its own workflow.
	if _, err := pool.Exec(`UPDATE runs SET status = 'success', completed_at = created_at WHERE id = ?`, active); err != nil {
		t.Fatal(err)
	}
	if s, _ := waitWorkflowTerminal(t, pool, first.TraceID); s != "success" {
		t.Errorf("the first workflow = %q, want success", s)
	}
}

func haltReason(t *testing.T, pool *sql.DB, wfRun string) string {
	t.Helper()
	var reason string
	if err := pool.QueryRow(`SELECT COALESCE(queued_reason, '') FROM workflow_runs WHERE id = ?`, wfRun).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	return reason
}

// The same words for the engine's other refusals, through a sub-workflow too;
// none for a step that ran and failed, whose log says why.
func TestAWorkflowSaysWhichStepNeverStarted(t *testing.T) {
	pool := openPool(t)
	seedJob(t, pool, "importer")
	disableJob(t, pool, "importer")
	eng := workflow.New(pool, discardLog())
	run := func(steps ...workflow.Step) string {
		t.Helper()
		res, err := eng.Trigger(context.Background(), workflow.TriggerParams{WorkflowName: "parent", WorkflowID: 1, TriggeredBy: "t@example.com", Steps: steps})
		if err != nil {
			t.Fatal(err)
		}
		if s, _ := waitWorkflowTerminal(t, pool, res.TraceID); s != "failure" {
			t.Fatalf("workflow = %q, want failure", s)
		}
		return res.TraceID
	}
	const want = "importer did not start: the referenced job is disabled"
	if got := haltReason(t, pool, run(workflow.Step{Type: "job", Name: "importer"})); got != want {
		t.Errorf("a step: %q, want %q", got, want)
	}
	if got := haltReason(t, pool, run(workflow.Step{Type: "parallel", Jobs: []workflow.Step{{Type: "job", Name: "importer"}}})); got != want {
		t.Errorf("a parallel arm: %q, want %q", got, want)
	}

	// Through a sub-workflow: its own run says it, and so does its parent's.
	seedWorkflow(t, pool, "child", `[{"type":"job","name":"importer"}]`)
	if got := haltReason(t, pool, run(workflow.Step{Type: "workflow", Name: "load", Workflow: "child"})); got != "load: "+want {
		t.Errorf("a sub-workflow: %q, want %q", got, "load: "+want)
	}
	// One that never started at all.
	if got := haltReason(t, pool, run(workflow.Step{Type: "workflow", Name: "gone", Workflow: "nobody"})); !strings.HasPrefix(got, "gone did not start: ") {
		t.Errorf("a sub-workflow that does not exist: %q", got)
	}

	seedJob(t, pool, "binned")
	if _, err := pool.Exec(`UPDATE jobs SET deleted_at = '2026-12-22T00:00:00Z' WHERE name = 'binned'`); err != nil {
		t.Fatal(err)
	}
	if got := haltReason(t, pool, run(workflow.Step{Type: "job", Name: "binned"})); !strings.HasPrefix(got, "binned did not start: ") || !strings.Contains(got, "recycle bin") {
		t.Errorf("a job in the recycle bin: %q", got)
	}

	seedJob(t, pool, "breaks")
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(20 * time.Millisecond):
				_, _ = pool.Exec(`UPDATE runs SET status = 'failure', runner_name = 'r', queued_reason = 'runner_lost' WHERE job_name = 'breaks' AND status = 'queued'`)
			}
		}
	}()
	if got := haltReason(t, pool, run(workflow.Step{Type: "job", Name: "breaks"})); got != "" {
		t.Errorf("a step that ran and failed: the workflow says %q", got)
	}
}

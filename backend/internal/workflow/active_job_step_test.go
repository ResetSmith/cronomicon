package workflow_test

import (
	"context"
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
	var id, status, reason, wfRun string
	if err := pool.QueryRow(`SELECT id, status, COALESCE(queued_reason, ''), COALESCE(workflow_run_id, '')
		FROM runs WHERE job_name = 'importer' AND id <> ?`, active).Scan(&id, &status, &reason, &wfRun); err != nil {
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

	// The run that holds the job is untouched, and ends its own workflow.
	if _, err := pool.Exec(`UPDATE runs SET status = 'success', completed_at = created_at WHERE id = ?`, active); err != nil {
		t.Fatal(err)
	}
	if s, _ := waitWorkflowTerminal(t, pool, first.TraceID); s != "success" {
		t.Errorf("the first workflow = %q, want success", s)
	}
}

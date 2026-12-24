package workflow_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/workflow"
)

// 2.7.3, the owner: a manual stop prevents any retries, of the step and of a
// sub-workflow it is in. A step that failed by itself is tried again as before.
func TestAStepAPersonStoppedIsNotTriedAgain(t *testing.T) {
	t.Parallel()
	const (
		job  = `{"type":"job","name":"stopped"}`
		both = `{"type":"parallel","jobs":[{"type":"job","name":"stopped"},{"type":"job","name":"breaks"}]}`
	)
	step := workflow.Step{Type: "job", Name: "stopped", Retries: new(1)}
	past := step
	past.ContinueOnError = new(true)
	sub := workflow.Step{Type: "workflow", Name: "sub", Workflow: "child", Retries: new(1)}
	// One database made and copied: nine migrations at once wait on the disk.
	made := openPool(t)
	for _, n := range []string{"stopped", "breaks", "next"} {
		seedJob(t, made, n)
	}
	seedWorkflow(t, made, "inner", "["+job+"]")
	for name, c := range map[string]struct {
		step           workflow.Step
		child          string // the sub-workflow's steps
		as             string // what the stop is recorded as; "cancel" cancels the sub-workflow's run
		failsFirst     bool   // the first attempt fails by itself, before anyone stops anything
		runs, children int    // of the job "stopped", of the sub-workflow
		want           string
	}{
		"a step":                           {step: step, as: "killed", runs: 1, want: "failure"},
		"recorded as a failure":            {step: step, as: "failure", runs: 1, want: "failure"},
		"on its second attempt":            {step: step, as: "killed", failsFirst: true, runs: 2, want: "failure"},
		"gone past":                        {step: past, as: "killed", runs: 1, want: "success"},
		"in a sub-workflow":                {step: sub, child: job, as: "killed", runs: 1, children: 1, want: "failure"},
		"in a sub-workflow's own":          {step: sub, child: `{"type":"workflow","name":"inner","workflow":"inner"}`, as: "killed", runs: 1, children: 1, want: "failure"},
		"beside one that failed by itself": {step: sub, child: both, as: "killed", runs: 1, children: 1, want: "failure"},
		"a sub-workflow cancelled":         {step: sub, child: job, as: "cancel", runs: 1, children: 1, want: "failure"},
		// Let past on purpose: what failed after it is tried again, whole.
		"recorded as a success, then a failure": {step: sub, child: job + `,{"type":"job","name":"breaks"}`, as: "success", runs: 2, children: 2, want: "failure"},
	} {
		file := filepath.Join(t.TempDir(), "copy.db")
		if _, err := made.Exec(`VACUUM INTO ?`, file); err != nil {
			t.Fatal(err)
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, err := db.Open(file)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { pool.Close() })
			if c.child != "" {
				seedWorkflow(t, pool, "child", "["+c.child+"]")
			}
			eng := workflow.New(pool, discardLog())
			res, err := eng.Trigger(context.Background(), workflow.TriggerParams{WorkflowName: "nightly", WorkflowID: 1,
				TriggeredBy: "t@example.com", Steps: []workflow.Step{c.step, {Type: "job", Name: "next"}}})
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			defer close(done)
			go func() {
				end := func(job, status, by string) int64 {
					r, err := pool.Exec(`UPDATE runs SET status = ?, killed_by = NULLIF(?, ''), runner_name = 'r1', queued_reason = NULL,
						completed_at = '2026-01-01T00:00:00Z' WHERE job_name = ? AND status = 'queued'`, status, by, job)
					if err != nil {
						return 0
					}
					n, _ := r.RowsAffected()
					return n
				}
				failed := !c.failsFirst
				for tick := time.NewTicker(20 * time.Millisecond); ; {
					select {
					case <-done:
						tick.Stop()
						return
					case <-tick.C:
					}
					end("next", "success", "")
					end("breaks", "failure", "")
					switch {
					case !failed:
						failed = end("stopped", "failure", "") > 0
					case c.as == "cancel":
						var id string
						if pool.QueryRow(`SELECT workflow_run_id FROM runs WHERE job_name = 'stopped' AND status = 'queued'`).Scan(&id) == nil {
							eng.Cancel(context.Background(), id)
						}
					default:
						end("stopped", c.as, "ops@example.com")
					}
				}
			}()
			if status, _ := waitWorkflowTerminal(t, pool, res.TraceID); status != c.want {
				t.Errorf("status = %s, want %s", status, c.want)
			}
			var runs, subs int
			if err := pool.QueryRow(`SELECT (SELECT COUNT(*) FROM runs WHERE job_name = 'stopped'),
				(SELECT COUNT(*) FROM workflow_runs WHERE parent_workflow_run_id = ?)`, res.TraceID).Scan(&runs, &subs); err != nil {
				t.Fatal(err)
			}
			if runs != c.runs || subs != c.children {
				t.Errorf("%d runs and %d sub-workflow runs, want %d and %d", runs, subs, c.runs, c.children)
			}
		})
	}
}

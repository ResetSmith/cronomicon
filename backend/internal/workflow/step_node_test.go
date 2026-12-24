package workflow_test

import (
	"context"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/workflow"
)

// 2.7.3 item 3: every attempt of a step is a run of that step. A retry has an
// id of its own, and nothing said which step it retried.
func TestEveryAttemptOfAStepNamesIt(t *testing.T) {
	t.Parallel()
	pool := openPool(t)
	seedJob(t, pool, "load")
	seedJob(t, pool, "after")
	res, err := workflow.New(pool, discardLog()).Trigger(context.Background(), workflow.TriggerParams{
		WorkflowName: "nightly", WorkflowID: 1, TriggeredBy: "t@example.com",
		Steps: []workflow.Step{{Type: "job", Name: "load", Retries: new(2)}, {Type: "job", Name: "after"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer simulateRuns(pool, res.TraceID, func(job string, attempt int) string {
		if job == "load" && attempt == 1 {
			return "failure"
		}
		return "success"
	})()
	if status, _ := waitWorkflowTerminal(t, pool, res.TraceID); status != "success" {
		t.Fatalf("status = %s", status)
	}
	rows, err := pool.Query(`SELECT job_name, id, step_node_id FROM runs WHERE workflow_run_id = ? ORDER BY rowid`, res.TraceID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	ids, nodes := map[string][]string{}, map[string][]string{}
	for rows.Next() {
		var job, id, node string
		if err := rows.Scan(&job, &id, &node); err != nil {
			t.Fatal(err)
		}
		ids[job], nodes[job] = append(ids[job], id), append(nodes[job], node)
	}
	if len(ids["load"]) != 2 || len(ids["after"]) != 1 {
		t.Fatalf("runs = %v", ids)
	}
	first := ids["load"][0]
	if nodes["load"][0] != first || nodes["load"][1] != first || ids["load"][1] == first {
		t.Errorf("load: runs %v of steps %v", ids["load"], nodes["load"])
	}
	if nodes["after"][0] != ids["after"][0] {
		t.Errorf("after: run %v of step %v", ids["after"], nodes["after"])
	}
}

// The attempt that finds its job already active leaves a skipped row by a way
// of its own, and it is the same step's too.
func TestAnAttemptRefusedAsActiveNamesItsStep(t *testing.T) {
	t.Parallel()
	pool := openPool(t)
	seedJob(t, pool, "load")
	eng := workflow.New(pool, discardLog())
	run := func() string {
		res, err := eng.Trigger(context.Background(), workflow.TriggerParams{WorkflowName: "nightly", WorkflowID: 1,
			TriggeredBy: "t@example.com", Steps: []workflow.Step{{Type: "job", Name: "load", Retries: new(1)}}})
		if err != nil {
			t.Fatal(err)
		}
		return res.TraceID
	}
	probe := run()
	for end, n := time.Now().Add(5*time.Second), 0; n == 0; time.Sleep(20 * time.Millisecond) {
		_ = pool.QueryRow(`SELECT COUNT(*) FROM runs WHERE workflow_run_id = ? AND status = 'queued'`, probe).Scan(&n)
		if time.Now().After(end) {
			t.Fatal("no step queued")
		}
	}
	id := run() // while the first holds the key
	waitWorkflowTerminal(t, pool, id)
	var n, steps, own int
	if err := pool.QueryRow(`SELECT COUNT(*), COUNT(DISTINCT step_node_id), SUM(id = step_node_id) FROM runs
		WHERE workflow_run_id = ? AND status = 'skipped'`, id).Scan(&n, &steps, &own); err != nil {
		t.Fatal(err)
	}
	if n != 2 || steps != 1 || own != 1 {
		t.Errorf("%d skipped attempts of %d steps, %d under the step's own id; want 2, 1, 1", n, steps, own)
	}
	eng.Cancel(context.Background(), probe)
}

// 2.7.3 item 4: the walk records the run it stopped at, and a step a person
// stopped is still no reason of the workflow's own (UN-Q24: no alert).
func TestTheWalkRecordsTheRunItStoppedAt(t *testing.T) {
	t.Parallel()
	job := func(n string) workflow.Step { return workflow.Step{Type: "job", Name: n} }
	for name, c := range map[string]struct {
		steps []workflow.Step
		fails string // a job that fails by itself
		want  string // the job whose run is recorded
	}{
		"a step":                         {[]workflow.Step{job("stopped"), job("next")}, "", "stopped"},
		"a parallel arm":                 {[]workflow.Step{{Type: "parallel", Jobs: []workflow.Step{job("next"), job("stopped")}}}, "", "stopped"},
		"one gone past, then a failure":  {[]workflow.Step{{Type: "job", Name: "stopped", ContinueOnError: new(true)}, job("breaks")}, "breaks", "breaks"},
		"one gone past, then no failure": {[]workflow.Step{{Type: "job", Name: "stopped", ContinueOnError: new(true)}, job("next")}, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := openPool(t)
			for _, n := range []string{"stopped", "next", "breaks"} {
				seedJob(t, pool, n)
			}
			res, err := workflow.New(pool, discardLog()).Trigger(context.Background(), workflow.TriggerParams{
				WorkflowName: "nightly", WorkflowID: 1, Steps: c.steps, TriggeredBy: "t@example.com"})
			if err != nil {
				t.Fatal(err)
			}
			defer stopRun(pool, res.TraceID, "stopped", "killed")()
			defer simulateJobRuns(pool, res.TraceID, "next", "success")()
			defer simulateJobRuns(pool, res.TraceID, "breaks", "failure")()
			waitWorkflowTerminal(t, pool, res.TraceID)
			var at, why string
			var own bool
			if err := pool.QueryRow(`SELECT COALESCE((SELECT r.job_name FROM runs r WHERE r.id = halted_by_run), ''), COALESCE(queued_reason, ''), `+
				workflow.StoppedSQL+` FROM workflow_runs WHERE id = ?`, res.TraceID).Scan(&at, &why, &own); err != nil {
				t.Fatal(err)
			}
			if at != c.want || why != "" || own {
				t.Errorf("stopped at %q, reason %q, its own failure %v; want %q and neither", at, why, own, c.want)
			}
		})
	}
}

package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

type run273 struct {
	TraceID            string `json:"traceId"`
	ParentWorkflowName string `json:"parentWorkflowName"`
	ParentTraceID      string `json:"parentTraceId"`
	StoppedStep        *struct {
		Kind, Name, By, InWorkflow string
		Started                    bool
	} `json:"stoppedStep"`
	Steps []struct {
		ID, StepType, StoppedBy string
		Attempt, Attempts       int
	} `json:"steps"`
	Graph []node273 `json:"graph"`
}
type node273 struct {
	ID, Type, Status string
	Jobs             []node273
}

func get273(t *testing.T, h http.Handler, path, group string, out any) {
	t.Helper()
	rec := gateReq(t, h, http.MethodGet, path, group, "")
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), out) != nil {
		t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body)
	}
}

// Item 3: the graph shows how a retried step ended and not how it began; a
// sub-workflow's box has a status; and a retry is told apart from its step.
func TestTheGraphShowsAStepsLastAttempt(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	const at = "2026-12-20T10:00:00Z" // every attempt within one second
	exec(`INSERT INTO workflow_runs (id, workflow_name, status, triggered_by, trigger_kind, created_at, agency_id, steps_snapshot) VALUES
		('wr', 'nightly', 'success', 't', 'manual', ?, 'ag:FIN', '[
			{"type":"job","name":"load","id":"n-load"},
			{"type":"parallel","jobs":[{"type":"job","name":"arm","id":"n-arm"},{"type":"job","name":"old","id":"n-old"}]},
			{"type":"workflow","name":"sub","workflow":"child","id":"n-sub"},
			{"type":"workflow","name":"never","workflow":"child","id":"n-never"}]')`, at)
	run := func(id, job, node, status string) {
		exec(`INSERT INTO runs (id, job_name, run_type, status, triggered_by, trigger_kind, workflow_run_id, step_node_id, created_at, agencies_json, owner_agency)
			VALUES (?, ?, 'bash', ?, 't', 'workflow', 'wr', NULLIF(?, ''), ?, '["FIN"]', 'ag:FIN')`, id, job, status, node, at)
	}
	// The ids are not in the order of the attempts.
	run("n-load", "load", "n-load", "failure")
	run("a-load", "load", "n-load", "failure")
	run("Z-load", "load", "n-load", "success")
	run("n-arm", "arm", "n-arm", "failure")
	run("r-arm", "arm", "n-arm", "success")
	run("n-old", "old", "", "failure") // from before 2.7.3: a retry of it is nobody's
	run("r-old", "old", "", "success")
	child := func(id, status string, cancelled int) {
		exec(`INSERT INTO workflow_runs (id, workflow_name, status, cancelled, triggered_by, trigger_kind, created_at, agency_id, parent_workflow_run_id, parent_node_id)
			VALUES (?, 'child', ?, ?, 't', 'workflow', ?, 'ag:FIN', 'wr', 'n-sub')`, id, status, cancelled, at)
	}
	child("c-1", "failure", 0)
	child("b-2", "success", 0)

	var got run273
	get273(t, h, "/api/v1/workflow-runs/wr", gFinAdmin, &got)
	var graph []string
	for _, n := range []node273{got.Graph[0], got.Graph[1].Jobs[0], got.Graph[1].Jobs[1], got.Graph[2], got.Graph[3]} {
		graph = append(graph, n.ID+" "+n.Status)
	}
	if s, want := fmt.Sprint(graph), "[Z-load success r-arm success n-old danger b-2 success n-never ]"; s != want {
		t.Errorf("graph = %s, want %s", s, want)
	}
	var steps []string
	for _, s := range got.Steps {
		steps = append(steps, fmt.Sprintf("%s %s %d/%d", s.ID, s.StepType, s.Attempt, s.Attempts))
	}
	if s, want := fmt.Sprint(steps), "[n-load job 1/3 a-load job 2/3 Z-load job 3/3 n-arm parallel 1/2 r-arm parallel 2/2 n-old parallel 0/0 r-old job 0/0]"; s != want {
		t.Errorf("steps = %s, want %s", s, want)
	}

	child("a-3", "failure", 1)
	get273(t, h, "/api/v1/workflow-runs/wr", gFinAdmin, &got)
	if got.Graph[2].ID != "a-3" || got.Graph[2].Status != "cancelled" {
		t.Errorf("a cancelled sub-workflow's box = %+v", got.Graph[2])
	}
}

// Item 4: a failed run says which step a person stopped, by whom, and whether
// it had started, down through sub-workflows; and nothing of a step that
// failed by itself, or of one this reader does not read.
func TestAFailedWorkflowSaysWhichStepAPersonStopped(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	const at = "2026-12-20T10:00:00Z"
	run := func(id, by, started, scope, agency string) {
		exec(`INSERT INTO runs (id, job_name, run_type, status, killed_by, started_at, scope, triggered_by, trigger_kind, created_at, agencies_json)
			VALUES (?1, 'job-' || ?1, 'bash', 'killed', NULLIF(?2, ''), NULLIF(?3, ''), NULLIF(?4, ''), 't', 'workflow', ?5, json_array(?6))`, id, by, started, scope, at, agency)
	}
	run("ran", "ops@example.com", at, "", "FIN")
	run("waited", "ops@example.com", "", "", "FIN")
	run("itself", "", at, "", "FIN")
	exec(`INSERT INTO scopes (id, name, source, owner_agency, created_at) VALUES ('sc-tax-273', 'tax-273', 'cronomicon', 'ag:TAX', 't')`)
	run("theirs", "ops@example.com", at, "tax-273", "TAX")
	wf := func(id, status, haltedBy, reason string, cancelled int) {
		exec(`INSERT INTO workflow_runs (id, workflow_name, status, cancelled, queued_reason, halted_by_run, triggered_by, trigger_kind, created_at, agency_id)
			VALUES (?1, 'wf-' || ?1, ?2, ?3, NULLIF(?4, ''), NULLIF(?5, ''), 't', 'manual', ?6, 'ag:FIN')`, id, status, cancelled, reason, haltedBy, at)
	}
	wf("w-ran", "failure", "ran", "", 0)
	wf("w-waited", "failure", "waited", "", 0)
	wf("w-itself", "failure", "itself", "", 0)
	wf("w-gone", "failure", "cleaned-up", "", 0)
	wf("w-none", "failure", "", "", 0)
	wf("w-theirs", "failure", "theirs", "", 0)
	wf("w-reason", "failure", "ran", "load did not start: x", 0)
	wf("w-cancelled", "failure", "ran", "", 1)
	wf("w-live", "running", "ran", "", 0)
	wf("w-parent", "failure", "w-ran", "", 0)
	wf("w-grand", "failure", "w-parent", "", 0)
	wf("w-child-cancelled", "failure", "w-cancelled", "", 0)
	wf("w-child-itself", "failure", "w-itself", "", 0)
	wf("w-loop", "failure", "w-loop", "", 0) // none is written; it must end

	const stopped = "{Kind:job Name:job-%s By:ops@example.com InWorkflow:%s Started:%v}"
	for id, want := range map[string]string{
		"w-ran":             fmt.Sprintf(stopped, "ran", "", true),
		"w-waited":          fmt.Sprintf(stopped, "waited", "", false),
		"w-parent":          fmt.Sprintf(stopped, "ran", "wf-w-ran", true),
		"w-grand":           fmt.Sprintf(stopped, "ran", "wf-w-ran", true),
		"w-child-cancelled": "{Kind:workflow Name:wf-w-cancelled By: InWorkflow: Started:true}",
		"w-itself":          "", "w-gone": "", "w-none": "", "w-theirs": "", "w-reason": "", "w-cancelled": "",
		"w-live": "", "w-child-itself": "", "w-loop": "",
	} {
		var r run273
		get273(t, h, "/api/v1/workflow-runs/"+id, gFinAdmin, &r)
		got := ""
		if r.StoppedStep != nil {
			got = fmt.Sprintf("%+v", *r.StoppedStep)
		}
		if got != want {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}
	var all run273
	get273(t, h, "/api/v1/workflow-runs/w-theirs", gAllViewer, &all)
	if all.StoppedStep == nil || all.StoppedStep.Name != "job-theirs" {
		t.Errorf("one who reads every agency: %+v", all.StoppedStep)
	}

	// A step in a sub-workflow that has another on a scope this reader does not
	// read: the sub-workflow's own page is not theirs, so nothing of it is said.
	exec(`UPDATE workflow_runs SET parent_workflow_run_id = 'w-parent', parent_node_id = 'n-sub' WHERE id = 'w-ran'`)
	exec(`UPDATE workflow_runs SET steps_snapshot = '[{"type":"workflow","name":"s","workflow":"wf-w-ran","id":"n-sub"}]' WHERE id = 'w-parent'`)
	box := func(group string) string {
		var r run273
		get273(t, h, "/api/v1/workflow-runs/w-parent", group, &r)
		return fmt.Sprintf("%s %s named:%v", r.Graph[0].ID, r.Graph[0].Status, r.StoppedStep != nil)
	}
	if s := box(gFinAdmin); s != "w-ran danger named:true" {
		t.Errorf("the box = %s", s)
	}
	exec(`UPDATE runs SET workflow_run_id = 'w-ran' WHERE id = 'theirs'`)
	if s := box(gFinAdmin); s != "n-sub danger named:false" {
		t.Errorf("the box of a run this reader may not open = %s", s)
	}
	if s := box(gAllViewer); s != "w-ran danger named:true" {
		t.Errorf("the box to one who reads every agency = %s", s)
	}
	exec(`UPDATE workflow_runs SET agency_id = 'ag:TAX' WHERE id = 'w-ran'`) // before 2.4.2 only
	if s := box(gFinAdmin); s != "n-sub  named:false" {
		t.Errorf("the box of another agency's run = %s", s)
	}
	exec(`UPDATE workflow_runs SET agency_id = 'ag:FIN' WHERE id = 'w-ran'`)
	exec(`UPDATE runs SET workflow_run_id = NULL WHERE id = 'theirs'`)

	exec(`UPDATE runs SET workflow_run_id = 'w-ran' WHERE id IN ('ran', 'itself')`)
	var r run273
	get273(t, h, "/api/v1/workflow-runs/w-ran", gFinAdmin, &r)
	if len(r.Steps) != 2 || r.Steps[0].StoppedBy != "ops@example.com" || r.Steps[1].StoppedBy != "" {
		t.Errorf("steps = %+v", r.Steps)
	}
}

// Item 6: a sub-workflow's run names the workflow whose step it was, on the
// list and the detail, and the list sorts by the words it shows.
func TestASubWorkflowsRunNamesItsParent(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	add := func(id, name, parent, agency string) {
		exec(`INSERT INTO workflow_runs (id, workflow_name, status, triggered_by, trigger_kind, created_at, agency_id, parent_workflow_run_id)
			VALUES (?, ?, 'success', 'x', CASE WHEN ?3 = '' THEN 'manual' ELSE 'workflow' END, 't', ?, NULLIF(?3, ''))`, id, name, parent, agency)
	}
	exec(`DELETE FROM workflow_runs`)
	add("p-zeta", "zeta", "", "ag:FIN")
	add("p-alpha", "alpha", "", "ag:FIN")
	add("p-tax", "tax-secret", "", "ag:TAX")
	add("c-zeta", "child", "p-zeta", "ag:FIN")
	add("c-alpha", "child", "p-alpha", "ag:FIN")
	add("c-tax", "child", "p-tax", "ag:FIN") // possible before 2.4.2 only

	var list struct{ Items []map[string]any }
	get273(t, h, "/api/v1/workflow-runs?sort=user&order=asc&triggerKind=workflow", gFinAdmin, &list)
	var order []string
	for _, it := range list.Items {
		order = append(order, it["traceId"].(string))
	}
	if s := fmt.Sprint(order); s != "[c-tax c-alpha c-zeta]" { // "Workflow step", "… of alpha", "… of zeta"
		t.Errorf("order = %s", s)
	}
	for _, it := range list.Items {
		id := it["traceId"].(string)
		want := map[string][2]any{"c-zeta": {"zeta", "p-zeta"}, "c-alpha": {"alpha", "p-alpha"}, "c-tax": {nil, nil}}[id]
		var detail map[string]any
		get273(t, h, "/api/v1/workflow-runs/"+id, gFinAdmin, &detail)
		for where, row := range map[string]map[string]any{"list": it, "detail": detail} {
			if row["parentWorkflowName"] != want[0] || row["parentTraceId"] != want[1] {
				t.Errorf("%s of %s: %v, %v; want %v", where, id, row["parentWorkflowName"], row["parentTraceId"], want)
			}
		}
	}
	var alone map[string]any
	get273(t, h, "/api/v1/workflow-runs/p-zeta", gFinAdmin, &alone)
	if _, there := alone["parentWorkflowName"]; there {
		t.Error("a run on its own names a parent")
	}
}

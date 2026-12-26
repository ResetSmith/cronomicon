package api_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/runreason"
)

// 2.7.2 (the owner, 2026-12-22): a job's run that was a workflow's step names
// the workflow wherever it is listed: the runs list, its detail, and Needs
// attention. A run on its own carries no such key.
func TestAStepsRunNamesItsWorkflow(t *testing.T) {
	h, pool := gateServer(t)
	seedSwitcher(t, pool)
	exec := mustExec(t, pool)
	seedFailedSteps(t, exec)
	const at = "2026-12-01T00:00:00Z"
	// FIN's run as a step of TAX's workflow (before 2.4.2): not named.
	exec(`INSERT INTO runs (id, job_name, job_uid, run_type, status, triggered_by, trigger_kind, workflow_run_id, created_at, agencies_json, owner_agency) VALUES
		('r-crossed', 's0-fin-job', 'j-fin', 'bash', 'failure', 'x', 'workflow', 'wr-tax-step', ?, '["FIN"]', (SELECT owner_agency FROM runs WHERE id = 'r-fin-step')),
		('r-alone', 's0-fin-job', 'j-fin', 'bash', 'failure', 'x', 'manual', NULL, ?, '["FIN"]', (SELECT owner_agency FROM runs WHERE id = 'r-fin-step'))`, at, at)
	var want string
	if err := pool.QueryRow(`SELECT workflow_name FROM workflow_runs WHERE id = 'wr-fin-past'`).Scan(&want); err != nil {
		t.Fatal(err)
	}

	get := func(path string) map[string]any {
		t.Helper()
		rec := gateReq(t, h, http.MethodGet, path, gAllViewer, "")
		var out map[string]any
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body)
		}
		return out
	}
	listed := map[string]map[string]any{}
	list := get("/api/v1/runs?pageSize=200")
	for _, it := range list["items"].([]any) {
		row := it.(map[string]any)
		listed[row["traceId"].(string)] = row
	}
	for id, name := range map[string]any{"r-fin-step": want, "r-crossed": nil, "r-alone": nil} {
		for where, row := range map[string]map[string]any{"list": listed[id], "detail": get("/api/v1/runs/" + id)} {
			got, present := row["workflowName"]
			if row == nil || got != name || present != (name != nil) {
				t.Errorf("%s of %s: workflowName = %v (present %v), want %v", where, id, got, present, name)
			}
		}
	}

	// 2.7.2 P12-5: an item says why, in words, and says nothing it does not know.
	exec(`UPDATE runs SET queued_reason = 'executor_lost' WHERE id = 'r-fin-step'`)
	exec(`UPDATE workflow_runs SET queued_reason = 'load did not start: x' WHERE status = 'failure'`)
	named, why, code := map[string]any{}, map[string]any{}, map[string]any{}
	for _, it := range get("/api/v1/overview")["attention"].([]any) {
		row := it.(map[string]any)
		named[row["kind"].(string)+" "+row["name"].(string)] = row["workflowName"]
		why[row["kind"].(string)+" "+row["name"].(string)] = row["reason"]
		code[row["kind"].(string)+" "+row["name"].(string)] = row["reasonCode"]
	}
	if got := why["job_failed s0-fin-job"]; got != runreason.Words(runreason.ExecutorLost) {
		t.Errorf("a failed job's reason = %v", got)
	}
	if got := why["workflow_failed s0-tax-flow"]; got != "load did not start: x" {
		t.Errorf("a failed workflow's reason = %v (items %v)", got, why)
	}
	// 2.7.3: the code behind the words, and none behind a sentence.
	if a, b := code["job_failed s0-fin-job"], code["workflow_failed s0-tax-flow"]; a != runreason.ExecutorLost || b != nil {
		t.Errorf("the codes = %v and %v", a, b)
	}
	if named["job_failed s0-fin-job"] != want {
		t.Errorf("needs attention: %v, want s0-fin-job in %q", named, want)
	}
	if got := named["workflow_failed s0-tax-flow"]; got != nil {
		t.Errorf("a workflow's own item names the workflow %v", got)
	}
}

// Sorting by By orders the words the column shows, the workflow's name
// included: its steps came in no order among themselves.
func TestRunsSortedByWhoStartedThemReadTheWorkflowsName(t *testing.T) {
	h, pool := gateServer(t)
	seedSwitcher(t, pool)
	exec := mustExec(t, pool)
	exec(`DELETE FROM runs`)
	exec(`INSERT INTO workflow_runs (id, workflow_name, workflow_source, status, triggered_by, trigger_kind, created_at, agency_id)
		SELECT 'wr-' || n, n, 'git', 'failure', 'x', 'manual', 't', (SELECT owner_agency FROM jobs WHERE uid = 'j-fin') FROM (SELECT 'zeta' AS n UNION SELECT 'alpha' UNION SELECT 'mid')`)
	exec(`INSERT INTO runs (id, job_name, job_uid, run_type, status, triggered_by, trigger_kind, workflow_run_id, created_at, agencies_json)
		SELECT 'r-' || workflow_name, 's0-fin-job', 'j-fin', 'bash', 'failure', 'x', 'workflow', id, 't', '["FIN"]' FROM workflow_runs WHERE id IN ('wr-zeta','wr-alpha','wr-mid')`)
	rec := gateReq(t, h, http.MethodGet, "/api/v1/runs?sort=user&order=asc", gAllViewer, "")
	var out struct {
		Items []struct {
			TraceID string `json:"traceId"`
		} `json:"items"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || len(out.Items) != 3 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if out.Items[0].TraceID != "r-alpha" || out.Items[1].TraceID != "r-mid" || out.Items[2].TraceID != "r-zeta" {
		t.Errorf("order = %+v", out.Items)
	}
}

// The link from a step's run opens its workflow's run in the agency in use,
// and does once the workflow is deleted for good: the list asked the workflow
// whose the run was, and answered nothing.
func TestADeletedWorkflowsRunsStayInItsAgency(t *testing.T) {
	h, pool := gateServer(t)
	seedSwitcher(t, pool)
	exec := mustExec(t, pool)
	var id, agency, other string
	if err := pool.QueryRow(`SELECT r.id, r.agency_id FROM workflow_runs r WHERE r.workflow_name = 's0-fin-flow' LIMIT 1`).Scan(&id, &agency); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(`SELECT agency_id FROM workflow_runs WHERE workflow_name = 's0-tax-flow' LIMIT 1`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	listed := func(in string) bool {
		t.Helper()
		rec := gateReqWithHeader(t, h, http.MethodGet, "/api/v1/workflow-runs?trace="+id, gRoot, "", "X-Cronomicon-Agency", in)
		var out struct {
			TotalItems int `json:"totalItems"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return out.TotalItems == 1
	}
	for _, when := range []string{"with its workflow", "once the workflow is gone"} {
		if !listed(agency) || listed(other) || listed("global") {
			t.Errorf("%s: listed in its agency %v, in another %v, in the built-in one %v; want its own only", when, listed(agency), listed(other), listed("global"))
		}
		exec(`DELETE FROM workflows WHERE name = 's0-fin-flow'`)
	}
}

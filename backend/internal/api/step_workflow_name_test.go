package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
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

	named := map[string]any{}
	for _, it := range get("/api/v1/overview")["attention"].([]any) {
		row := it.(map[string]any)
		named[row["kind"].(string)+" "+row["name"].(string)] = row["workflowName"]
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

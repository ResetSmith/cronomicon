package api_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
)

// 2.7.2 P12-5 (UN-Q19): the Dashboard lists the workflows an alert is sent for
// (workflow.StoppedSQL): failed, with a reason of their own, not a sub-workflow's
// run and not a cancelled one; by when they ended.
func TestTheWorkflowsNoFailedJobSpeaksFor(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	add := func(id, status, reason, parent string, cancelled int, ended, agency string) {
		exec(`INSERT INTO workflow_runs (id, workflow_name, workflow_source, status, triggered_by, trigger_kind, created_at, completed_at, agency_id, queued_reason, parent_workflow_run_id, cancelled)
			VALUES (?, 'nightly', 'git', ?, 't', 'manual', '2026-12-01T00:00:00Z', NULLIF(?,''), ?, NULLIF(?,''), NULLIF(?,''), ?)`,
			id, status, ended, agency, reason, parent, cancelled)
	}
	const day = "2026-12-10T10:00:00Z"
	add("stopped", "failure", "load did not start: x", "", 0, day, "ag:FIN") // made nine days before it ended
	add("empty", "failure", "", "", 0, day, "ag:FIN")
	add("null", "failure", "", "", 0, day, "ag:FIN")
	exec(`UPDATE workflow_runs SET queued_reason = '' WHERE id = 'empty'`)
	add("child", "failure", "load did not start: x", "stopped", 0, day, "ag:FIN")
	add("cancelled", "failure", "load did not start: x", "", 1, day, "ag:FIN")
	add("skipped", "skipped", "Skipped: frozen", "", 0, day, "ag:FIN")
	add("ok", "success", "x", "", 0, day, "ag:FIN")
	add("running", "running", "x", "", 0, "", "ag:FIN")
	add("old", "failure", "load did not start: x", "", 0, "2026-12-05T10:00:00Z", "ag:FIN")
	add("theirs", "failure", "load did not start: x", "", 0, day, "ag:TAX")

	list := func(group, query string) ([]string, int) {
		t.Helper()
		rec := gateReq(t, h, http.MethodGet, "/api/v1/workflow-runs?pageSize=100"+query, group, "")
		var page struct {
			Items      []struct{ TraceID string }
			TotalItems int
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &page); rec.Code != http.StatusOK || err != nil {
			t.Fatalf("%d %v: %s", rec.Code, err, rec.Body)
		}
		var ids []string
		for _, it := range page.Items {
			ids = append(ids, it.TraceID)
		}
		slices.Sort(ids)
		return ids, page.TotalItems
	}
	for _, c := range []struct {
		group, query string
		want         []string
	}{
		{gFinAdmin, "&ownFailure=true&endedFrom=2026-12-10T00:00:00Z", []string{"stopped"}},
		{gFinAdmin, "&ownFailure=true", []string{"old", "stopped"}},
		{gAllViewer, "&ownFailure=true&endedFrom=2026-12-10T00:00:00Z", []string{"stopped", "theirs"}},
	} {
		if ids, total := list(c.group, c.query); !slices.Equal(ids, c.want) || total != len(c.want) {
			t.Errorf("%s %s = %v (total %d), want %v", c.group, c.query, ids, total, c.want)
		}
	}
	// The runs its row stands for: those ended with it, a sub-workflow's
	// included, and neither a step that failed by itself nor another agency's.
	run := func(id, wr, reason, agency string) {
		exec(`INSERT INTO runs (id, job_name, run_type, status, triggered_by, trigger_kind, workflow_run_id, created_at, completed_at, agencies_json, owner_agency, queued_reason)
			VALUES (?, 'load', 'bash', 'failure', 't', 'workflow', ?, ?, ?, '["FIN"]', ?, NULLIF(?,''))`, id, wr, day, day, agency, reason)
	}
	run("r-cut", "stopped", "orchestrator_lost", "ag:FIN")
	run("r-nested", "child", "orchestrator_lost", "ag:FIN")
	run("r-own", "stopped", "", "ag:FIN")
	run("r-lost", "stopped", "runner_lost", "ag:FIN")
	run("r-theirs", "stopped", "orchestrator_lost", "ag:TAX")
	run("r-old", "old", "", "ag:FIN")
	// From before 2.4.2: a sub-workflow that was another agency's.
	add("their-child", "failure", "", "stopped", 0, day, "ag:TAX")
	run("r-their-child", "their-child", "orchestrator_lost", "ag:TAX")
	for query, want := range map[string][]string{"&ownFailure=true": {"r-cut", "r-nested"}, "": nil} {
		rec := gateReq(t, h, http.MethodGet, "/api/v1/workflow-runs?pageSize=100"+query, gFinAdmin, "")
		var page struct {
			Items []struct {
				TraceID   string
				EndedRuns []string
			}
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		for _, it := range page.Items {
			slices.Sort(it.EndedRuns)
			if w := want; it.TraceID == "stopped" && !slices.Equal(it.EndedRuns, w) || it.TraceID != "stopped" && it.EndedRuns != nil {
				t.Errorf("%q: %s ended with %v, want %v", query, it.TraceID, it.EndedRuns, w)
			}
		}
	}
	if ids, _ := list(gFinAdmin, ""); len(ids) != 9 {
		t.Errorf("without the filter: %v", ids)
	}
}

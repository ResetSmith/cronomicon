package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"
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

// 2.7.3: a run ended with its workflow is counted once, by the workflow's row,
// however many there are: GET /runs?endedWithWorkflow=false leaves out exactly
// the runs the listed workflows name (endedRuns), and =true is those runs.
func TestARunIsCountedOnceWithItsWorkflow(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	day := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339) // within the overview's day
	wf := func(id, status, reason, parent string, cancelled int, agency string) {
		exec(`INSERT INTO workflow_runs (id, workflow_name, workflow_source, status, triggered_by, trigger_kind, created_at, completed_at, agency_id, queued_reason, parent_workflow_run_id, cancelled)
			VALUES (?, 'nightly', 'git', ?, 't', 'manual', ?, ?, NULLIF(?,''), NULLIF(?,''), NULLIF(?,''), ?)`,
			id, status, day, day, agency, reason, parent, cancelled)
	}
	run := func(id, wr, reason, agency string) {
		exec(`INSERT INTO runs (id, job_name, run_type, status, triggered_by, trigger_kind, workflow_run_id, created_at, completed_at, agencies_json, owner_agency, queued_reason)
			VALUES (?, 'load', 'bash', 'failure', 't', 'workflow', NULLIF(?,''), ?, ?, '["FIN"]', ?, NULLIF(?,''))`, id, wr, day, day, agency, reason)
	}
	const lost = "orchestrator_lost"
	wf("cut", "failure", "Cronomicon restarted", "", 0, "ag:FIN")
	wf("cut-child", "failure", lost, "cut", 0, "ag:FIN")
	wf("cut-grandchild", "failure", lost, "cut-child", 0, "ag:FIN")
	for i := range 25 {
		run(fmt.Sprintf("in-cut-%02d", i), "cut", lost, "ag:FIN")
	}
	run("in-child", "cut-child", lost, "ag:FIN")
	run("in-grandchild", "cut-grandchild", lost, "ag:FIN")
	// Everything below is counted: nothing else tells of it.
	run("own", "cut", "", "ag:FIN")
	run("lost-runner", "cut", "runner_lost", "ag:FIN")
	run("no-workflow", "", lost, "ag:FIN")
	run("theirs", "cut", lost, "ag:TAX")
	wf("cancelled", "failure", "Cronomicon restarted", "", 1, "ag:FIN")
	run("in-cancelled", "cancelled", lost, "ag:FIN")
	wf("no-reason", "failure", "", "", 0, "ag:FIN")
	run("in-no-reason", "no-reason", lost, "ag:FIN")
	wf("running", "running", "", "", 0, "ag:FIN")
	run("in-running", "running", lost, "ag:FIN")

	get := func(group, path string) (items []struct {
		TraceID   string
		EndedRuns []string
	}, total int) {
		t.Helper()
		rec := gateReq(t, h, http.MethodGet, path, group, "")
		page := struct {
			Items *[]struct {
				TraceID   string
				EndedRuns []string
			}
			TotalItems *int
		}{&items, &total}
		if err := json.Unmarshal(rec.Body.Bytes(), &page); rec.Code != http.StatusOK || err != nil {
			t.Fatalf("%s: %d %v: %s", path, rec.Code, err, rec.Body)
		}
		return items, total
	}
	for _, group := range []string{gFinAdmin, gAllViewer} {
		named := []string{}
		stopped, _ := get(group, "/api/v1/workflow-runs?pageSize=100&ownFailure=true")
		for _, w := range stopped {
			named = append(named, w.EndedRuns...)
		}
		slices.Sort(named)
		if len(named) != 27 {
			t.Fatalf("%s: the workflows name %d runs, want 27: %v", group, len(named), named)
		}
		ids := func(query string) []string {
			t.Helper()
			items, total := get(group, "/api/v1/runs?pageSize=100&status=danger&kind=job"+query)
			out := []string{}
			for _, it := range items {
				out = append(out, it.TraceID)
			}
			if slices.Sort(out); total != len(out) {
				t.Errorf("%s %s: totalItems %d, items %d", group, query, total, len(out))
			}
			return out
		}
		with, without, all := ids("&endedWithWorkflow=true"), ids("&endedWithWorkflow=false"), ids("")
		if !slices.Equal(with, named) {
			t.Errorf("%s: endedWithWorkflow=true = %v, the workflows name %v", group, with, named)
		}
		both := append(slices.Clone(with), without...)
		slices.Sort(both)
		if !slices.Equal(both, all) {
			t.Errorf("%s: with and without are not every run: %v and %v of %v", group, with, without, all)
		}
		want := []string{"in-cancelled", "in-no-reason", "in-running", "lost-runner", "no-workflow", "own"}
		if group == gAllViewer {
			want = append(want, "theirs")
		}
		if !slices.Equal(without, want) {
			t.Errorf("%s: endedWithWorkflow=false = %v, want %v", group, without, want)
		}
	}

	// The All agencies page counts them so too, per agency: what it leaves is
	// what each agency's own Dashboard says.
	rec := gateReq(t, h, http.MethodGet, "/api/v1/overview", gAllViewer, "")
	var over struct {
		Agencies []struct {
			ID                                        string
			Runs24h                                   map[string]int
			EndedWithWorkflow24h, StoppedWorkflows24h int
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &over); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("overview: %d %v: %s", rec.Code, err, rec.Body)
	}
	got := map[string][3]int{}
	for _, a := range over.Agencies {
		got[a.ID] = [3]int{a.Runs24h["failure"] + a.Runs24h["lost"], a.EndedWithWorkflow24h, a.StoppedWorkflows24h}
	}
	if fin, tax := got["ag:FIN"], got["ag:TAX"]; fin != [3]int{33, 27, 1} || tax != [3]int{1, 0, 0} {
		t.Errorf("the overview's failed, ended with a workflow, stopped: FIN %v, want [33 27 1]; TAX %v, want [1 0 0]", fin, tax)
	}
}

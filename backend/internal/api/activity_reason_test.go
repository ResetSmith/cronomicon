package api_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
)

// 2.7.2 P12-4: the feed says which workflow a step's run belongs to and why a
// run or a workflow did not succeed, read from the runs, so rows written before
// the upgrade say it too.
func TestActivitySaysWhichWorkflowAndWhy(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO workflow_runs (id, workflow_name, workflow_source, status, triggered_by, trigger_kind, created_at, agency_id, queued_reason, cancelled) VALUES
		('wr-a', 'nightly_load', 'git', 'failure', 't', 'manual', 't', 'ag:FIN', 'extract did not start: x', 0),
		('wr-c', 'cancelled-one', 'git', 'failure', 't', 'manual', 't', 'ag:FIN', 'an old hint', 1),
		('wr-b', 'others', 'git', 'failure', 't', 'manual', 't', 'ag:TAX', NULL, 0)`)
	run := func(id, status, wf, reason, killedBy string) {
		exec(`INSERT INTO runs (id, job_name, job_source, run_type, status, triggered_by, trigger_kind, created_at, owner_agency, workflow_run_id, queued_reason, killed_by)
			VALUES (?, 'extract', 'git', 'bash', ?, 't', 'workflow', 't', 'ag:FIN', NULLIF(?,''), NULLIF(?,''), NULLIF(?,''))`, id, status, wf, reason, killedBy)
	}
	run("t-lost", "failure", "wr-a", "runner_lost", "")
	run("t-ok", "success", "wr-a", "log_not_redactable", "")
	run("t-stopped", "killed", "", "Waiting: no online runner", "alice")
	run("t-crossed", "failure", "wr-b", "", "") // another agency's workflow, from before 2.4.2
	run("t-frozen", "skipped", "", "Skipped: frozen", "")
	n := 0
	row := func(kind, outcome, job, wf, trace, summary string) {
		n++
		exec(`INSERT INTO activity (kind, outcome, actor, job_name, workflow_name, trace_id, summary, at, created_at, agency_id)
			VALUES (?, NULLIF(?,''), 'x', NULLIF(?,''), NULLIF(?,''), ?, NULLIF(?,''), ?, 't', 'ag:FIN')`,
			kind, outcome, job, wf, trace, summary, "2026-12-10T10:00:0"+string(rune('0'+n))+"Z")
	}
	row("run-start", "", "extract", "", "t-lost", "")
	row("run-end", "failure", "extract", "", "t-lost", "")
	row("run-end", "success", "extract", "", "t-ok", "")
	row("run-end", "failure", "extract", "", "t-stopped", "")
	row("run-end", "failure", "extract", "", "t-crossed", "")
	row("run-end", "warning", "extract", "", "t-frozen", "Skipped: frozen")
	row("workflow-end", "failure", "", "nightly_load", "wr-a", "")
	row("workflow-end", "failure", "", "cancelled-one", "wr-c", "")
	row("run-end", "failure", "extract", "", "t-gone", "") // past its retention

	type entry struct {
		Kind, TraceID, WorkflowName, Reason, Note, ReasonCode string
	}
	get := func(q string) map[string]entry {
		t.Helper()
		rec := gateReq(t, h, http.MethodGet, "/api/v1/activity?pageSize=100&q="+url.QueryEscape(q), gFinAdmin, "")
		var page struct{ Items []entry }
		if err := json.Unmarshal(rec.Body.Bytes(), &page); rec.Code != http.StatusOK || err != nil {
			t.Fatalf("%d %v: %s", rec.Code, err, rec.Body)
		}
		out := map[string]entry{}
		for _, e := range page.Items {
			out[e.Kind+" "+e.TraceID] = e
		}
		return out
	}
	got := get("")
	lost := "its runner stopped answering, restarted or was removed while the job was running"
	note := "the end of its log was not kept: it could not be checked for secrets"
	for key, want := range map[string][3]string{ // workflow, reason, note
		"run-start t-lost":  {"nightly_load", "", ""},
		"run-end t-lost":    {"nightly_load", lost, ""},
		"run-end t-ok":      {"nightly_load", "", note},
		"run-end t-stopped": {"", "", ""},
		"run-end t-crossed": {"", "", ""},
		"run-end t-frozen":  {"", "", ""}, // its summary says it
		"workflow-end wr-a": {"nightly_load", "extract did not start: x", ""},
		"workflow-end wr-c": {"cancelled-one", "", ""},
		"run-end t-gone":    {"", "", ""},
	} {
		if e, ok := got[key]; !ok || [3]string{e.WorkflowName, e.Reason, e.Note} != want {
			t.Errorf("%s = %+v, want %v", key, e, want)
		}
	}
	// 2.7.3: the code behind the words, where there is one.
	for key, want := range map[string]string{"run-end t-lost": "runner_lost", "run-end t-ok": "log_not_redactable", "run-start t-lost": "", "run-end t-frozen": "", "workflow-end wr-a": ""} {
		if got[key].ReasonCode != want {
			t.Errorf("%s: reasonCode = %q, want %q", key, got[key].ReasonCode, want)
		}
	}
	// The name a step's row shows finds it; another agency's does not.
	if found := get("nightly_load"); len(found) != 4 {
		t.Errorf("a search for the workflow found %v", found)
	}
	if found := get("others"); len(found) != 0 {
		t.Errorf("a search told of another agency's workflow: %v", found)
	}
}

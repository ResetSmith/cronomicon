package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

// 2.7.2 (the review of phase 10): a Run that finds the job free and loses it to
// another before its own insert is answered as if it had found it held: parked
// under Queue (202), refused under Forbid (409). Both were a 500.
func TestARunThatLosesTheJobIsParkedOrRefused(t *testing.T) {
	for _, tc := range []struct {
		policy string
		code   int
		parked int
	}{{"Queue", http.StatusAccepted, 1}, {"Forbid", http.StatusConflict, 0}} {
		t.Run(tc.policy, func(t *testing.T) {
			h, pool := gateServer(t)
			exec := mustExec(t, pool)
			exec(`INSERT INTO jobs (rowid, uid, name, source, run_type, command, scope, concurrency_policy, concurrency_key, enabled, synced_at, owner_agency)
			      VALUES (901, 'uid-raced', 'raced', 'cronomicon', 'bash', 'true', 'fin-hosts', ?, 'k', 1, 't', 'ag:FIN')`, tc.policy)
			exec(`CREATE TRIGGER race BEFORE INSERT ON runs WHEN NEW.id <> 'racer' AND NEW.status = 'queued' BEGIN
			      INSERT OR IGNORE INTO runs (id, job_name, job_source, run_type, status, concurrency_key, triggered_by, trigger_kind, created_at)
			      VALUES ('racer', 'other', 'git', 'bash', 'running', NEW.concurrency_key, 't', 'workflow', '2026-01-01T00:00:00Z'); END`)
			rec := gateReq(t, h, http.MethodPost, "/api/v1/jobs/901/run", gFinOperator, `{}`)
			if rec.Code != tc.code {
				t.Fatalf("run = %d %s, want %d", rec.Code, rec.Body, tc.code)
			}
			var parked int
			if err := pool.QueryRow(`SELECT COUNT(*) FROM pending_runs WHERE name = 'raced'`).Scan(&parked); err != nil || parked != tc.parked {
				t.Errorf("parked = %d (%v), want %d", parked, err, tc.parked)
			}
		})
	}
}

// 2.7.2: a workflow run's page is given why it stopped and why each step did
// not run. A branch's untaken arm, recorded before 2.7.2 as "an earlier step in
// the workflow failed", is told as what it was.
func TestAWorkflowRunSaysWhyItsStepsDidNotRun(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO workflow_runs (id, workflow_name, status, queued_reason, triggered_by, trigger_kind, created_at, steps_snapshot, agency_id)
	      VALUES ('wr', 'flow', 'failure', 'a did not start: a run for this job is already active', 't', 'manual', '2026-01-01T00:00:00Z', '[]', 'ag:FIN')`)
	for _, r := range [][3]string{
		{"a", "skipped", "Skipped: a run for this job is already active"},
		{"b", "skipped", "Skipped: an earlier step in the workflow failed"},
		{"c", "success", ""},
	} {
		exec(`INSERT INTO runs (id, job_name, run_type, status, queued_reason, triggered_by, trigger_kind, scope, workflow_run_id, created_at, agencies_json)
		      VALUES (?, ?, 'bash', ?, NULLIF(?, ''), 't', 'workflow', 'fin-hosts', 'wr', '2026-01-01T00:00:0'||?||'Z', '["FIN"]')`,
			"r-"+r[0], r[0], r[1], r[2], map[string]string{"a": "1", "b": "2", "c": "3"}[r[0]])
	}
	rec := gateReq(t, h, http.MethodGet, "/api/v1/workflow-runs/wr", gFinViewer, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("detail = %d %s", rec.Code, rec.Body)
	}
	var got struct {
		StatusReason *string `json:"statusReason"`
		Steps        []struct {
			StepName   string  `json:"stepName"`
			Detail     *string `json:"detail"`
			DetailCode *string `json:"detailCode"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.StatusReason == nil || *got.StatusReason != "a did not start: a run for this job is already active" {
		t.Errorf("statusReason = %v", got.StatusReason)
	}
	// The step's own run says the same.
	var run struct {
		Text *string `json:"statusReasonText"`
	}
	if rec := gateReq(t, h, http.MethodGet, "/api/v1/runs/r-b", gFinViewer, ""); json.Unmarshal(rec.Body.Bytes(), &run) != nil ||
		run.Text == nil || *run.Text != "Skipped: the workflow's branch took its other arm" {
		t.Errorf("the step's run = %d %s", rec.Code, rec.Body)
	}
	want := map[string]string{"a": "Skipped: a run for this job is already active", "b": "Skipped: the workflow's branch took its other arm", "c": ""}
	if len(got.Steps) != len(want) {
		t.Fatalf("steps = %s", rec.Body)
	}
	for _, s := range got.Steps {
		d := ""
		if s.Detail != nil {
			d = *s.Detail
		}
		if d != want[s.StepName] {
			t.Errorf("step %s: detail %q, want %q", s.StepName, d, want[s.StepName])
		}
		if s.DetailCode != nil {
			t.Errorf("step %s: a sentence has no code, got %q", s.StepName, *s.DetailCode)
		}
	}
	// 2.7.3: a stored code goes with its words, for the tooltip.
	exec(`UPDATE runs SET queued_reason = 'runner_lost' WHERE id = 'r-b'`)
	rec = gateReq(t, h, http.MethodGet, "/api/v1/workflow-runs/wr", gFinViewer, "")
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for _, s := range got.Steps {
		if s.StepName == "b" && (s.DetailCode == nil || *s.DetailCode != "runner_lost" || s.Detail == nil || *s.Detail == "runner_lost") {
			t.Errorf("a step with a code = %s", rec.Body)
		}
	}
}

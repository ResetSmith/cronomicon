package notify

import (
	"strings"
	"testing"
)

// 2.7.2 (the owner, 2026-12-22): it is apparent at a glance that a failed job
// is part of a larger workflow, in its alert too; and a workflow whose step
// never started has an alert of its own.

func seedStepRuns(e annEnv) {
	e.exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-hr', 'HR', 'now')`)
	e.exec(`INSERT INTO workflow_runs (id, workflow_name, workflow_source, status, triggered_by, trigger_kind, created_at, agency_id)
	        VALUES ('wr-pay', 'month-end', 'git', 'failure', 't', 'manual', 't', 'ag-pay'),
	               ('wr-hr', 'reviews', 'git', 'failure', 't', 'manual', 't', 'ag-hr')`)
	for run, wf := range map[string]string{"t-step": "wr-pay", "t-crossed": "wr-hr"} {
		e.exec(`INSERT INTO runs(id, job_name, job_source, job_uid, run_type, status, triggered_by, trigger_kind, created_at, owner_agency, workflow_run_id)
		        VALUES(?,'export','git','uid-export','bash','failure','t','workflow','t','ag-pay',?)`, run, wf)
	}
}

func TestAFailedStepsAlertNamesItsWorkflow(t *testing.T) {
	e := newOP2Env(t)
	seedStepRuns(e)
	send := func(ev dispatchEvent) string {
		t.Helper()
		if err := e.d.dispatch(t.Context(), ev); err != nil {
			t.Fatal(err)
		}
		return *e.body
	}
	failed := func(trace string) dispatchEvent {
		return runDispatchEvent(RunEvent{TraceID: trace, JobName: "export", Status: "failure"})
	}

	if body := send(failed("t-step")); !strings.Contains(body, "Job: export\nWorkflow: month-end\nAgency: Payroll\nStatus: failure\n") {
		t.Errorf("a step's alert:\n%s", body)
	}
	if *e.subject != "[Cronomicon] export FAILED" {
		t.Errorf("subject %q: mail filters key on it (AN-Q4)", *e.subject)
	}
	// On its own, and a step of another agency's workflow (before 2.4.2).
	for _, trace := range []string{"t-pay", "t-crossed"} {
		if body := send(failed(trace)); strings.Contains(body, "Workflow:") || strings.Contains(body, "reviews") {
			t.Errorf("%s names a workflow:\n%s", trace, body)
		}
	}
	// A step that runs late.
	e.exec(`INSERT INTO alert_config (id, target_mode, trigger, channels, recipients, enabled, created_at)
	        VALUES ('r-sla','all','sla-breach','["email"]','ops@example.com',1,'now')`)
	if body := send(alertDispatchEvent(AlertEvent{Trigger: TriggerSLABreach, JobName: "export", TraceID: "t-step"})); !strings.Contains(body, "Job:    export\nWorkflow: month-end\n") {
		t.Errorf("a late step's alert:\n%s", body)
	}
}

func TestAWorkflowWhoseStepNeverStartedSaysWhy(t *testing.T) {
	e := newOP2Env(t)
	seedStepRuns(e)
	// Another agency's workflow of the name: the run says which one it is of.
	e.exec(`INSERT INTO workflows (uid, name, source, steps, enabled, owner_agency) VALUES ('w-pay','month-end','cronomicon','[]',1,'ag-pay'), ('w-hr','month-end','cronomicon','[]',1,'ag-hr')`)
	e.exec(`UPDATE workflow_runs SET workflow_uid = 'w-pay' WHERE id = 'wr-pay'`)
	e.exec(`INSERT INTO annotations (owner_kind, owner_uid, critical, contact, notes, updated_by, updated_at) VALUES ('workflow','w-pay',1,'close desk','','t','t'), ('workflow','w-hr',0,'hr desk','','t','t')`)
	const why = "load-customers did not start: a run for this job is already active"
	if err := e.d.dispatch(t.Context(), runDispatchEvent(RunEvent{TraceID: "wr-pay", JobName: "month-end", OwnerKind: "workflow", Status: "failure", Reason: why})); err != nil {
		t.Fatal(err)
	}
	if *e.subject != "[Cronomicon] month-end FAILED" {
		t.Errorf("subject %q", *e.subject)
	}
	for _, want := range []string{"Workflow: month-end\nAgency: Payroll\nStatus: failure\nReason: " + why + "\n", "tab=workflow-runs&trace=wr-pay\n", "Critical: yes", "Contact:  close desk"} {
		if !strings.Contains(*e.body, want) {
			t.Errorf("body missing %q:\n%s", want, *e.body)
		}
	}
}

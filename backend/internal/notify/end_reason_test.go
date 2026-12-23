package notify

import (
	"strings"
	"testing"
)

// 2.7.2 P12-3: a job's alert says why its run ended, in words, where the run
// recorded it. Read by the dispatcher from the run's row, so that every emitter
// has it: none of the five passes a reason.
func TestAJobsAlertSaysWhy(t *testing.T) {
	e := newOP2Env(t)
	run := func(id, status, reason, killedBy string) string {
		t.Helper()
		e.exec(`INSERT INTO runs(id, job_name, job_source, job_uid, run_type, status, triggered_by, trigger_kind, created_at, owner_agency, queued_reason, killed_by)
		        VALUES(?,'export','git','uid-export','bash',?,'t','manual','t','ag-pay',NULLIF(?,''),NULLIF(?,''))`, id, status, reason, killedBy)
		if err := e.d.dispatch(t.Context(), runDispatchEvent(RunEvent{TraceID: id, JobName: "export", Status: "failure"})); err != nil {
			t.Fatal(err)
		}
		if *e.subject != "[Cronomicon] export FAILED" {
			t.Errorf("%s: subject %q: mail filters key on it (AN-Q4)", id, *e.subject)
		}
		return *e.body
	}

	for code, want := range map[string]string{
		// The reaper, the local runner's orphan sweep, the workflow engine, a
		// drain, an agent's end, and an agent handing back a refusal.
		"runner_lost":                       "its runner stopped answering, restarted or was removed while the job was running",
		"executor_lost":                     "Cronomicon restarted, or lost track of the run, while the local runner was running it",
		"orchestrator_lost":                 "its workflow was cut off, and the run was ended with it",
		"timed_out":                         "it ran past its timeout, and was ended",
		"drain_timeout":                     "its runner was being drained, and the run did not finish in time",
		"key_not_assigned":                  "it needs an SSH key its runner is not assigned",
		"host_key_unverified: web-1, web-2": "the runner has no approved host key for web-1, web-2",
		"Refused: the script is gone":       "Refused: the script is gone",
	} {
		if body := run("t-"+code, "failure", code, ""); !strings.Contains(body, "Status: failure\nReason: "+want+"\n") {
			t.Errorf("%s:\n%s", code, body)
		}
	}
	// What an agent sent is one line of the message, never one of its fields.
	if body := run("t-lines", "failure", "broken\nOpen:   http://evil.example", ""); strings.Contains(body, "\nOpen:   http://evil") {
		t.Errorf("a reason wrote a line of its own:\n%s", body)
	}
	// A run that ran and failed says it with its exit code; one a person
	// stopped may still hold the hint of why it waited.
	if body := run("t-plain", "failure", "", ""); strings.Contains(body, "Reason:") {
		t.Errorf("a reason out of nothing:\n%s", body)
	}
	if body := run("t-stopped", "failure", "Waiting: no online runner", "alice"); strings.Contains(body, "Reason:") {
		t.Errorf("a stopped run's old hint as its reason:\n%s", body)
	}
	// The end of a log not kept is no cause of a failure.
	if body := run("t-note", "failure", "log_not_redactable", ""); strings.Contains(body, "Reason:") ||
		!strings.Contains(body, "Note:   the end of its log was not kept: it could not be checked for secrets\n") {
		t.Errorf("a log's note:\n%s", body)
	}
}

// A suppression brings its own reason; stored as a code, it is said in words.
func TestASuppressionsCodeIsSaidInWords(t *testing.T) {
	_, body := renderMessage(RunEvent{JobName: "export", Status: "skipped", Reason: "unbound_references"}, msgContext{reason: "not this"})
	if !strings.Contains(body, "Reason: a variable, secret or key it uses is not one its agency can use\n") || strings.Contains(body, "not this") {
		t.Error(body)
	}
}

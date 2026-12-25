// Package runreason says in words why a run is in the state it is in (2.7.2
// P12-1). runs.queued_reason and workflow_runs.queued_reason hold either a
// sentence already ("Skipped: a run for this job is already active") or a short
// code ("runner_lost"), sometimes with a detail behind it
// ("host_key_unverified: web-1"). The codes are the contract: the API's
// statusReason, the Lost badge, the log route and people's scripts read them.
// Words is what a person is shown, on a screen and in an alert.
//
// It is a leaf: the engine, the notifier and the API all import it.
package runreason

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The codes this server itself stores. A runner's agent sends others: its own,
// and the refusal codes of the manifest and certificate routes, which it hands
// back as the end reason of a run it could not start (see words).
const (
	RunnerLost       = "runner_lost"
	ExecutorLost     = "executor_lost"
	OrchestratorLost = "orchestrator_lost"
	LogNotRedactable = "log_not_redactable"
	// TimedOut is stored by the local runner and sent by an agent (2.7.2 on):
	// the job's timeout_seconds passed. Only where nothing else was found to say.
	TimedOut = "timed_out"
)

// UntakenArm is the reason of a step in the arm of a branch that was not taken.
// Until 2.7.2 such a row said untakenArmBefore272, which is untrue where the
// Pass arm was taken; nothing else stored that sentence, so Words rewords it
// wherever an old row is read.
const (
	UntakenArm          = "Skipped: the workflow's branch took its other arm"
	untakenArmBefore272 = "Skipped: an earlier step in the workflow failed"
)

// words is every known code in words: a clause, so that it reads after
// "Reason: " and after "load did not start: ". %s is where a detail goes.
//
// runreason_test.go fails when the code that stores or answers one has no entry
// here.
var words = map[string]string{
	RunnerLost:                 "its runner stopped answering, restarted or was removed while the job was running",
	ExecutorLost:               "Cronomicon restarted, or lost track of the run, while the local runner was running it",
	OrchestratorLost:           "its workflow was cut off, and the run was ended with it",
	"drain_timeout":            "its runner was being drained, and the run did not finish in time",
	"log_stream_lost":          "the runner's log ended without saying how the run finished",
	LogNotRedactable:           "the end of its log was not kept: it could not be checked for secrets",
	TimedOut:                   "it ran past its timeout, and was ended",
	"output_secret_leak":       "one of its outputs contained a secret",
	"local_runner_read_failed": "the local runner could not read what the run needs",
	"host_key_unverified":      "the runner has no approved host key for %s",

	// What the manifest route refuses.
	"target_local_inventory":       "the run names its hosts, and its runner uses an inventory of its own, which cannot be limited to them",
	"invalid_target_host":          "the host it is limited to is not a valid name",
	"invalid_target_group":         "a group it is limited to is not a valid name",
	"no_inventory":                 "its scope has no inventory to run against",
	"no_checkout_sha":              "its project could not be fetched: no synced commit is recorded for it",
	"no_checkout_repo":             "its project could not be fetched: no repository is recorded for it, or its repository has no address",
	"job_gone":                     "its job no longer exists",
	"job_ambiguous":                "more than one job has its name",
	"script_gone":                  "the script its job is built on has been removed",
	"script_unreadable":            "its script could not be read",
	"repo_scope_mismatch":          "its job or script is one agency's, and its scope is not that agency's",
	"setup_run_scope_changed":      "the scope this setup run was started on was renamed, or deleted and made again",
	"setup_run_scope_switched":     "the scope this setup run was started on was switched from certificates to keys",
	"key_not_assigned":             "it needs an SSH key its runner is not assigned",
	"secret_injection_not_allowed": "its runner may not be handed secrets",
	"secrets_injection_disabled":   "it needs a password, and this installation hands no secret to any runner",
	"file_delivery_local_only":     "it is given a secret as a file, which only an Ansible or Terraform run can use",
	"reference_injection_failed":   "a variable, secret or key it uses could not be resolved",
	"unbound_references":           "a variable, secret or key it uses is not one its agency can use",
	"vault_password_required":      "it needs an Ansible Vault password that it does not name",
	"audit_failed":                 "the use of its secrets could not be recorded, so none were handed over",
	"run_not_running":              "the run had already ended when its runner asked for it",
	"conflict":                     "the server refused to hand the run to its runner (the run's log says why)",
	"not_found":                    "the server no longer had the run when its runner asked for it",
	"internal":                     "the server failed while handing the run to its runner (the server's log says why)",
	"db_error":                     "the server failed while handing the run to its runner (the server's log says why)",

	// What the agent refuses.
	"local_keys_disallowed": "it needs a key kept on its runner, and that runner may not use one",
	"storage_refused":       "its agency does not allow its secrets on a runner that writes them to disk",

	// What the certificate route refuses.
	"ssh_certificates_off":     "SSH certificates are turned off for this installation",
	"no_certificate_grant":     "its runner has no SSH certificate grant for the scope",
	"no_ssh_issuer":            "its agency has no SSH certificate issuer",
	"issuer_failed":            "its agency's SSH certificate issuer did not sign",
	"ssh_ca_retired":           "the certificate authority that would have signed was retired",
	"scope_not_certificate":    "its scope no longer uses SSH certificates",
	"run_takes_no_certificate": "a run of its type takes no SSH certificate",
	"run_past_timeout":         "the run was already past its timeout when its certificate was asked for",
	"wrong_key_type":           "its runner made an SSH key of a type its agency's certificate authority does not sign",
	"validation_failed":        "the server could not read what its runner asked for",
}

// noDetail stands where a code that wants a detail came without one.
var noDetail = map[string]string{"host_key_unverified": "one of its hosts"}

var codeForm = regexp.MustCompile(`^([a-z0-9]+(?:_[a-z0-9]+)*)(?::\s*(.*))?$`)

// maxWords bounds what is shown. Every sentence the server writes is shorter; an
// agent's reason is stored as it was sent, and this text goes into mail.
const maxWords = 600

// Words is a stored reason in words, on one line. A sentence comes back as it is
// (but for untakenArmBefore272).
// A code this table lacks (an older or a newer agent's) loses its underscores.
//
// Only a code that wants a detail is read as "code: detail". Anything else of
// that shape is a sentence whose first word is a name: a workflow stopped by its
// step load_customers stores "load_customers: importer did not start: …".
func Words(stored string) string {
	stored = oneLine(stored)
	if stored == untakenArmBefore272 {
		return UntakenArm
	}
	m := codeForm.FindStringSubmatch(stored)
	if m == nil {
		return stored
	}
	code, detail := m[1], m[2]
	w, known := words[code]
	switch takes := strings.Contains(w, "%s"); {
	case takes:
		if detail == "" {
			detail = noDetail[code]
		}
		return oneLine(strings.Replace(w, "%s", detail, 1))
	case strings.Contains(stored, ":"):
		return stored
	case known:
		return w
	}
	return strings.ReplaceAll(code, "_", " ")
}

// IsNote is true of a reason that is not why the run ended as it did: the run
// kept its own outcome, and only the end of its log is missing.
func IsNote(stored string) bool { return stored == LogNotRedactable }

// Differs is Words where it says something other than the stored text, else "":
// what the API sends beside statusReason.
func Differs(stored string) string {
	if w := Words(stored); w != stored {
		return w
	}
	return ""
}

// Code is the stored text where it is a code that Words says in words, else "":
// what the API sends beside a reason it gives in words only (2.7.3), for a
// screen's tooltip. The manuals list the problems by code.
func Code(stored string) string {
	if stored = oneLine(stored); codeForm.MatchString(stored) && Words(stored) != stored {
		return stored
	}
	return ""
}

// oneLine is s with every run of spaces and control characters made one space,
// cut at maxWords characters.
func oneLine(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	if utf8.RuneCountInString(s) > maxWords {
		s = string([]rune(s)[:maxWords-1]) + "…"
	}
	return s
}

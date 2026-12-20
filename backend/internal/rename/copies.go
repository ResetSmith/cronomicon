// Package rename renames a job or a workflow built in the app (2.7.1 NM): the
// definition keeps its uid, and with it its runs, notes, tags, bindings,
// pause, reactions and revisions, under a new name.
//
// A rename is one transaction (Apply). The definition's own row changes, and
// so does every COPY of its name that something still finds it by. A copy
// that records what was true at the time (a run's job_name, an audit row) is
// history and is left as it was written. Copies lists every column that can
// hold a definition's name and says which it is; TestEveryNameColumnIsClassified
// walks the migrated schema and fails on a column it does not list, so a new
// column that keeps a definition's name is decided on when it is added, not
// found later as a row a renamed definition no longer reaches.
package rename

// Class says what a rename does with a column.
type Class int

const (
	// Rewritten: Apply changes the copy in the rename's transaction.
	Rewritten Class = iota + 1
	// History: the name the definition had when the row was written. Left as
	// written; readers that want "this definition's rows" go by its uid.
	History
	// Unrelated: the column names something else (an agency, a runner, a
	// scope, a schedule, a reaction entry, a secret...).
	Unrelated
	// Schedule: a schedule's name. Schedules are not renamed in 2.7.1 (the
	// owner, 2026-12-18, NM-Q1); a rename of a job or workflow leaves them.
	Schedule
)

// Copies is every column of the schema whose name says it may hold a
// definition's name, with what a rename does with it.
var Copies = map[string]Class{
	// The definitions themselves.
	"jobs.name":       Rewritten,
	"workflows.name":  Rewritten,
	"workflows.steps": Rewritten, // a step pinned to the job or sub-workflow by uid carries its name beside it (NM-3)

	// Copies found again by name: rewritten (NM-2).
	"definition_schedules.owner_name": Rewritten,
	"reactions.owner_name":            Rewritten,
	"reactions.on_name":               Rewritten, // where on_uid is the definition; a plain UPDATE, so watch_from stays
	"reference_bindings.owner_name":   Rewritten,
	"paused_jobs.name":                Rewritten,
	"pending_runs.name":               Rewritten,
	"pending_runs.params_json":        Rewritten, // $.JobName of a job's parked run
	"alert_config.job_name":           Rewritten, // where job_uid is the job: a rule save re-derives the uid from it
	"entity_codes.name":               Rewritten, // the log folder's label (the folder is the code)

	// History: what the definition was called when the row was written.
	"activity.job_name":              History,
	"activity.workflow_name":         History,
	"activity.target":                History,
	"change_log.target":              History,
	"auth_events.target":             Unrelated,
	"definition_revisions.name":      History, // listed and restored by uid since 2.7.1
	"definition_former_names.name":   History, // the record of a rename itself
	"reaction_deliveries.owner_name": History, // finishDelivery matches an in-flight delivery by the name it started with
	"file_watch_sightings.job_name":  History,
	"retired_runner_pins.job_name":   History,
	"runs.job_name":                  History,
	"runs.schedule_name":             History,
	"secret_uses.job_name":           History,
	"ssh_cert_issuances.job_name":    History,
	"workflow_runs.workflow_name":    History,
	"workflow_runs.schedule_name":    History,
	"notices.subject":                History,   // a notice is reconciled from what holds now
	"pending_runs.origin_ref":        Unrelated, // the upstream run's id

	// Schedules (not renamed in 2.7.1).
	"schedules.name":                  Schedule,
	"definition_schedules.name":       Schedule,
	"definition_schedules.source_ref": Schedule,

	// Names of other things.
	"agencies.name":                      Unrelated,
	"alert_destinations.target":          Unrelated,
	"calendar_days.calendar_name":        Unrelated,
	"calendars.name":                     Unrelated,
	"carried_server_host_keys.name":      Unrelated,
	"host_key_ledger.runner_name":        Unrelated,
	"host_key_ledger.scope_name":         Unrelated,
	"host_key_ledger.host_name":          Unrelated,
	"host_key_scan_targets.target":       Unrelated,
	"host_key_scan_targets.scope_name":   Unrelated,
	"host_key_scan_targets.host_name":    Unrelated,
	"jobs.script_ref":                    Unrelated,
	"notification_config.smtp_from_name": Unrelated,
	"pending_host_keys.scope_name":       Unrelated,
	"pending_host_keys.host_name":        Unrelated,
	"reaction_deliveries.name":           Unrelated, // the reaction entry's name
	"reactions.name":                     Unrelated,
	"recent_logins.display_name":         Unrelated,
	"reference_bindings.ref_name":        Unrelated,
	"roles.name":                         Unrelated,
	"runner_cert_grants.runner_name":     Unrelated,
	"runner_keys.runner_name":            Unrelated,
	"runner_placement_history.name":      Unrelated,
	"runner_tests.runner_name":           Unrelated,
	"runner_tests.login_names":           Unrelated,
	"runners.name":                       Unrelated,
	"runs.script_ref":                    Unrelated,
	"runs.runner_name":                   Unrelated,
	"scope_group_hosts.group_name":       Unrelated,
	"scope_group_vars.group_name":        Unrelated,
	"scope_groups.name":                  Unrelated,
	"scope_host_readings.subject":        Unrelated,
	"scope_runners.runner_name":          Unrelated,
	"scopes.name":                        Unrelated,
	"scripts.name":                       Unrelated,
	"secret_uses.ref_name":               Unrelated,
	"secret_uses.runner_name":            Unrelated,
	"secrets.vault_ref":                  Unrelated,
	"service_accounts.name":              Unrelated,
	"ssh_cert_issuances.runner_name":     Unrelated,
	"ssh_cert_issuances.scope_name":      Unrelated,
	"ssh_credentials.vault_ref":          Unrelated,
	"activity.runner_name":               Unrelated,
}

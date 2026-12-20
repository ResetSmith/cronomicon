package rename

// ItemCopy says what a scope rename and a key rename do with a column (2.7.1
// SR). Unrelated means the column never holds that kind's name.
type ItemCopy struct {
	Scope Class
	Key   Class
}

// ItemCopies is every column of the schema that may hold a scope's name, an
// SSH key's label or JSON that could carry either, with what each rename does
// with it. TestEveryScopeAndKeyColumnIsClassified walks the migrated schema
// and fails on a column it does not list, so a new column that keeps a scope's
// name or a key's label is decided on when it is added.
var ItemCopies = map[string]ItemCopy{
	// The items themselves.
	"scopes.name":           {Scope: Rewritten, Key: Unrelated},
	"ssh_credentials.label": {Scope: Unrelated, Key: Rewritten},

	// Found again by name: moved by ApplyScope / ApplyKey.
	"jobs.scope":                         {Scope: Rewritten, Key: Unrelated}, // the agency's app jobs; a Git job's file is listed
	"env_vars.scope":                     {Scope: Rewritten, Key: Unrelated}, // the agency's own; a shared row is listed
	"secrets.scope":                      {Scope: Rewritten, Key: Unrelated}, // the agency's own; a shared row is listed
	"runs.scope":                         {Scope: Rewritten, Key: Unrelated}, // waiting runs; a started run keeps it (history)
	"pending_runs.scope":                 {Scope: Rewritten, Key: Unrelated},
	"pending_runs.params_json":           {Scope: Rewritten, Key: Rewritten}, // Scope, SSHCredential and the envelope inside
	"runs.override_json":                 {Scope: Rewritten, Key: Rewritten}, // waiting runs: scope, sshCredential, references
	"runs.ssh_credential":                {Scope: Unrelated, Key: Rewritten}, // waiting runs
	"jobs.ssh_credential":                {Scope: Unrelated, Key: Rewritten}, // app jobs; a Git job's file is listed
	"reference_bindings.ref_name":        {Scope: Unrelated, Key: Rewritten}, // key-file bindings: app data for every owner
	"ssh_hosts.auth_key_env_var":         {Scope: Unrelated, Key: Rewritten}, // records made by hand; an imported one is its inventory's
	"definition_revisions.snapshot_json": {Scope: Rewritten, Key: Rewritten}, // a job's scope and login key, so a restore finds them

	// History: what the item was called when the row was written.
	"activity.scope":                      {Scope: History, Key: Unrelated},
	"host_key_ledger.scope_name":          {Scope: History, Key: Unrelated},   // keyed by scope_id
	"host_key_scan_targets.scope_name":    {Scope: Rewritten, Key: Unrelated}, // by scope_id
	"pending_host_keys.scope_name":        {Scope: Rewritten, Key: Unrelated}, // undecided rows, by scope_id
	"retired_runner_pins.scope":           {Scope: History, Key: Unrelated},
	"runner_tests.scope":                  {Scope: History, Key: Unrelated},
	"runner_tests.credential_label":       {Scope: Unrelated, Key: History},
	"scope_retired_keys.credential_label": {Scope: Unrelated, Key: History},
	"secret_uses.scope":                   {Scope: History, Key: Unrelated},
	"secret_uses.ref_name":                {Scope: Unrelated, Key: History},
	"ssh_cert_issuances.scope_name":       {Scope: History, Key: Unrelated},
	"workflow_runs.scope":                 {Scope: History, Key: Unrelated}, // written by no current producer

	// Labels and JSON of other things.
	"alert_destinations.label":         {Scope: Unrelated, Key: Unrelated},
	"alert_targets.label":              {Scope: Unrelated, Key: Unrelated},
	"calendar_days.label":              {Scope: Unrelated, Key: Unrelated},
	"registration_tokens.label":        {Scope: Unrelated, Key: Unrelated},
	"agency_ssh_issuers.settings_json": {Scope: Unrelated, Key: Unrelated},
	"agency_vaults.settings_json":      {Scope: Unrelated, Key: Unrelated},
	"jobs.env_json":                    {Scope: Unrelated, Key: Unrelated},
	"jobs.prompts_json":                {Scope: Unrelated, Key: Unrelated},
	"jobs.requires_json":               {Scope: Unrelated, Key: Unrelated},
	"jobs.watch_json":                  {Scope: Unrelated, Key: Unrelated}, // paths and a stability window
	"jobs.vault_passwords_json":        {Scope: Unrelated, Key: Unrelated}, // secrets
	"pending_runs.origin_env_json":     {Scope: Unrelated, Key: Unrelated},
	"runner_tests.hosts_json":          {Scope: Unrelated, Key: Unrelated},
	"runs.env_json":                    {Scope: Unrelated, Key: Unrelated},
	"runs.outputs_json":                {Scope: Unrelated, Key: Unrelated},
	"runs.requires_json":               {Scope: Unrelated, Key: Unrelated},
	"runs.agencies_json":               {Scope: Unrelated, Key: Unrelated},
	"scopes.git_meta_json":             {Scope: Unrelated, Key: Unrelated},
	"scopes.projection_json":           {Scope: Unrelated, Key: Unrelated},
	"scripts.prompts_json":             {Scope: Unrelated, Key: Unrelated},
	"workflow_runs.env_json":           {Scope: Unrelated, Key: Unrelated},
	"workflows.layout_json":            {Scope: Unrelated, Key: Unrelated},
}

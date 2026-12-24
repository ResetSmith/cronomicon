package agencyid

// Whose a definition is, as SQL (2.4.0, §0a). Here, in a package everything
// may import, so that the engine, the reactor, dispatch and the notices ask it
// in the same words.
//
// Global's repository's id is the literal 'global' (repoid.Global); it is
// spelled out so that this package stays a leaf.

// WorkflowSQL is the agency of the row `w` of `workflows`: a Git workflow's
// repository's (Global's for a row with none), and the owner of one built in
// the app. NULL for a Git workflow whose repository is gone.
const WorkflowSQL = `(CASE WHEN w.source = 'git'
	THEN (SELECT g.agency_id FROM git_repos g WHERE g.id = COALESCE(w.repo_id, 'global'))
	ELSE w.owner_agency END)`

// JobSQL is the agency of the row `alias` of `jobs`: a Git job's repository's,
// and the owner of one built in the app (migration 1400; until then it was
// worked out from its scope's name, which cannot say which scope once names
// are per agency, I2). A Git job that records no repository (none in an
// installation since 1310, which stamped Global's; a test's) is its owner's
// too, as it is confined by nothing (runref.RepoScopeMismatch). NULL for a Git
// job whose repository is gone.
func JobSQL(alias string) string {
	return `(CASE WHEN ` + alias + `.source = 'git' AND ` + alias + `.repo_id IS NOT NULL
	THEN (SELECT g.agency_id FROM git_repos g WHERE g.id = ` + alias + `.repo_id)
	ELSE ` + alias + `.owner_agency END)`
}

// ScopeIn is "the row `alias` of `scopes` is the scope named nameExpr in the
// agency agencyExpr (an id)". A scope's name is unique within its agency (I2,
// IN-5), not across the installation: every lookup of a scope by name says
// whose. A scope's agency is its owner_agency (1410): its one agency, or
// Global's for a scope several share.
func ScopeIn(alias, nameExpr, agencyExpr string) string {
	return `(` + alias + `.name = ` + nameExpr + ` AND ` + alias + `.owner_agency = ` + agencyExpr + `)`
}

// ScopeInOrGlobal is ScopeIn with one fallback: the scope named nameExpr in
// the agency agencyExpr, else, when that agency holds none of the name, the
// built-in agency's (which owns a scope several agencies shared before 2.3.0,
// 1410). Never another agency's scope of the name. For a row that records a
// scope by name and its agency apart (a job, an activity row) and wants the
// scope's facts to show (2.7.2 B3: the badges joined by name alone and listed
// every agency holding the name).
func ScopeInOrGlobal(alias, nameExpr, agencyExpr string) string {
	return `(` + alias + `.name = ` + nameExpr + ` AND (` + alias + `.owner_agency = ` + agencyExpr +
		` OR (` + alias + `.owner_agency = '` + Global + `' AND NOT EXISTS (SELECT 1 FROM scopes own_sc WHERE own_sc.name = ` +
		nameExpr + ` AND own_sc.owner_agency = ` + agencyExpr + `))))`
}

// RunScopeOwnerSQL is the agency a run's scope is looked for in, from the run's
// agency snapshot (agenciesJSONExpr, a JSON list of agency names): its one
// agency, Global's for a run of several (a run on a scope several share, which
// is Global's, 1410) or none. execspec.RunScopeOwner is the same rule in Go.
func RunScopeOwnerSQL(agenciesJSONExpr string) string {
	return `COALESCE((SELECT CASE WHEN json_array_length(COALESCE(` + agenciesJSONExpr + `, '[]')) = 1
	                    THEN (SELECT ag.id FROM agencies ag WHERE ag.name = json_extract(` + agenciesJSONExpr + `, '$[0]')) END),
	         '` + Global + `')`
}

// RunScopeOwnerStampedSQL is RunScopeOwnerSQL for a run that has started,
// whose snapshot keeps the agency's name as it was (a rename carries waiting
// runs, not started ones): for a run of one agency, its stamped owner
// (ownerExpr, runs.owner_agency, an id a rename does not change) first, else
// the snapshot's name as RunScopeOwnerSQL reads it. Before a rename the two
// agree (execspec's test holds them equal for a job's run and a setup run);
// after one the id still finds the agency, and a later agency that takes the
// old name does not. For a running run's certificate, its manifest and its
// handover (the review of 2.5.8, item 7); the claim keeps RunScopeOwnerSQL,
// since it judges waiting runs, which a rename carries.
func RunScopeOwnerStampedSQL(agenciesJSONExpr, ownerExpr string) string {
	return `COALESCE(CASE WHEN json_array_length(COALESCE(` + agenciesJSONExpr + `, '[]')) = 1
	                    THEN (SELECT ag.id FROM agencies ag WHERE ag.id = NULLIF(` + ownerExpr + `, '')) END,
	         (SELECT CASE WHEN json_array_length(COALESCE(` + agenciesJSONExpr + `, '[]')) = 1
	                    THEN (SELECT ag.id FROM agencies ag WHERE ag.name = json_extract(` + agenciesJSONExpr + `, '$[0]')) END),
	         '` + Global + `')`
}

// Owner is the no-owner rule of the agency switcher (2.4.4): a row with no
// owner is the built-in agency's (id Global). "No owner" is NULL (a column or
// expression that may hold it: jobs.owner_agency until its AFTER INSERT
// trigger fills it, a definition that is gone, a grant or service account
// that reaches every agency) or the empty string, which the owned tables
// refuse or rewrite by trigger (1220 and its siblings for secrets, variables,
// keys, runners and host records; 1460 for jobs, workflows, schedules,
// calendars and scopes) and NULLIF keeps reading as no owner for every other
// column and expression it is given. The switcher, the overview and the
// badges must read them alike.
//
// 2.7.2 (B6): the readers that wrote this rule out by hand call it now. Kept
// as text on purpose: preflight and db/name_guard.go, which read older
// schemas. Two readers of runs.owner_agency (the claim's freeze rule,
// execspec.FreezeRuleSQL, and the freeze tick) say COALESCE(…, 'global')
// without NULLIF: the column is stamped by trigger and never empty, and they
// sit in the claim's hot path, so they are left as they are.
func Owner(expr string) string {
	return `COALESCE(NULLIF(` + expr + `, ''), '` + Global + `')`
}

// JobOwnerSQL is the owner of the row `alias` of `jobs`, by the no-owner rule:
// a Git job whose repository is gone (JobSQL's NULL) counts as Global's.
func JobOwnerSQL(alias string) string { return Owner(JobSQL(alias)) }

// WorkflowOwnerSQL is the owner of the row `w` of `workflows`, by the no-owner
// rule.
var WorkflowOwnerSQL = Owner(WorkflowSQL)

// WorkflowRunSQL is the agency of the row `alias` of `workflow_runs`: its
// workflow's, by the uid the run records, else by its source and name (a run
// from before 1010 records no uid); NULL when the workflow is gone.
func WorkflowRunSQL(alias string) string {
	return `COALESCE((SELECT ` + WorkflowSQL + ` FROM workflows w WHERE w.uid = ` + alias + `.workflow_uid),` +
		` (SELECT ` + WorkflowSQL + ` FROM workflows w WHERE w.source = COALESCE(` + alias + `.workflow_source, 'git') AND w.name = ` + alias + `.workflow_name ORDER BY w.rowid LIMIT 1))`
}

// StepWorkflowNameSQL is the name of the workflow whose step the row `alias` of
// `runs` was (2.7.2), as the workflow was called when it ran; NULL for a run on
// its own. A run from before 2.4.2 may be the step of ANOTHER agency's
// workflow, and that one is not named: whoever reads the run reads its agency,
// not the other.
func StepWorkflowNameSQL(alias string) string {
	return `(SELECT wr.workflow_name FROM workflow_runs wr WHERE wr.id = ` + alias + `.workflow_run_id` +
		` AND ` + Owner("wr.agency_id") + ` = ` + Owner(alias+".owner_agency") + `)`
}

// ParentWorkflowNameSQL is the name of the workflow whose step the row `alias`
// of `workflow_runs` was (2.7.3), under StepWorkflowNameSQL's rule; NULL for one
// that is no sub-workflow's run, or whose parent's run has been cleaned up.
func ParentWorkflowNameSQL(alias string) string {
	return `(SELECT pw.workflow_name FROM workflow_runs pw WHERE pw.id = ` + alias + `.parent_workflow_run_id` +
		` AND ` + Owner("pw.agency_id") + ` = ` + Owner(alias+".agency_id") + `)`
}

// ScriptOwnerSQL is the owner of the row `alias` of `scripts`: its
// repository's agency, by the no-owner rule.
func ScriptOwnerSQL(alias string) string {
	return Owner(`(SELECT g.agency_id FROM git_repos g WHERE g.id = ` + alias + `.repo_id)`)
}

// ColumnOwnerSQL is the owner of a row that records it in a column of its own
// (scopes, runners, schedules, secrets, variables, SSH keys and hosts,
// calendars: owner_agency; notices, repositories, grants and service
// accounts: agency_id), by the no-owner rule.
func ColumnOwnerSQL(alias, column string) string {
	if alias != "" {
		column = alias + "." + column
	}
	return Owner(column)
}

// DefinitionSQL is the agency of a definition by its uid (?1) and kind (?2):
// a job's (JobSQL), a workflow's (WorkflowSQL). NULL for no such row.
var DefinitionSQL = DefinitionOf("?1", "?2")

// DefinitionOf is DefinitionSQL over two SQL expressions, the definition's uid
// and its kind ('job' or 'workflow'), for a statement that has them as columns.
func DefinitionOf(uidExpr, kindExpr string) string {
	return `(CASE ` + kindExpr + `
	WHEN 'job' THEN (SELECT ` + JobSQL("dj") + ` FROM jobs dj WHERE dj.uid = ` + uidExpr + `)
	ELSE (SELECT ` + WorkflowSQL + ` FROM workflows w WHERE w.uid = ` + uidExpr + `)
	END)`
}

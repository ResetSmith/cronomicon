package notices

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/execspec"
)

// Where a shell job runs changed in 2.3.0 (LR-40, LR-42). Until then a shell
// job ran from the server unless it or a default said "runner"; now every run
// is written for the runner executor and whichever eligible runner asks first
// takes it — an agent, or the server as the local runner. Nothing is moved or
// bound automatically (LR-16: a warning only). The upgrade records, once, how
// each unbound scope's shell jobs were being served, and the checks below say
// where that can now differ, for as long as it can.
const (
	// KindMayRunOnAgent — a scope whose shell jobs ran from the server, where an
	// agent can now take them too. Subject: the scope's id ("no-scope" for
	// jobs with none). Filed under the scope's agency.
	KindMayRunOnAgent = "may_run_on_agent"
	// KindMixedScope — a scope some of whose shell jobs ran from the server and
	// some on agents; either can take any of them now.
	KindMixedScope = "mixed_scope"
	// KindMayRunOnServer — a scope whose shell jobs ran on agents, where the
	// local runner can now take them too.
	KindMayRunOnServer = "may_run_on_server"
	// KindAgencyPlaced — the upgrade put the local runner on an agency's serve
	// list, because the server was running that agency's shell jobs. Subject:
	// the agency's id. Filed under Global: the serve list is a global
	// administrator's.
	KindAgencyPlaced = "agency_placed"
	// KindShellJobRequires — a shell job that declares requirement tokens no
	// registered agent serving its scope advertises. The local runner
	// advertises none, and the SSH executor used to ignore them, so the job ran
	// until 2.3.0 and would now wait for ever. Subject: the job's uid.
	KindShellJobRequires = "shell_job_requires"
	// KindNoRunnerForShellJobs — an agency (Global among them) has shell jobs
	// and no registered runner that serves it can run a shell job. Until 2.3.0
	// the server ran every agency's shell jobs; it now runs those of the
	// agencies on the local runner's list. The upgrade places it where the
	// server was serving on that day; this is for everything after — a first
	// shell job in an agency, a job restored from the bin, an agent removed.
	// Subject: the agency's id. Filed under that agency.
	KindNoRunnerForShellJobs = "no_runner_for_shell_jobs"
)

// NoScopeSubject stands for "the jobs that have no scope" where a scope id is
// expected. Such a job is Global's.
const NoScopeSubject = "no-scope"

// LocalRunnerUpgradeKey is the settings row holding what the 2.3.0 upgrade
// found, as a LocalRunnerUpgrade. Its presence is also the marker that the
// pass has run.
const LocalRunnerUpgradeKey = "upgrade.2.3.0.localRunner"

// How a scope's shell jobs were served before 2.3.0.
const (
	ServedByServer = "server" // every one resolved to the SSH executor
	ServedByAgents = "agents" // every one resolved to the runner executor
	ServedByBoth   = "both"
)

// LocalRunnerUpgrade is the record the upgrade pass leaves behind.
type LocalRunnerUpgrade struct {
	// WasOn: the SSH executor was turned on when 2.3.0 first started.
	WasOn bool `json:"wasOn"`
	// Scopes: scope id (or NoScopeSubject) → how its shell jobs were served.
	// Unbound scopes with at least one shell job, and only when WasOn.
	Scopes map[string]string `json:"scopes"`
	// Placed: the agencies the pass added to the local runner's serve list.
	Placed []string `json:"placed"`
}

// ReadLocalRunnerUpgrade returns the record, or nil when the pass has not run.
func ReadLocalRunnerUpgrade(ctx context.Context, database *sql.DB) (*LocalRunnerUpgrade, error) {
	var raw string
	err := database.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, LocalRunnerUpgradeKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var u LocalRunnerUpgrade
	if err := json.Unmarshal([]byte(raw), &u); err != nil {
		return nil, fmt.Errorf("read the local runner upgrade record: %w", err)
	}
	return &u, nil
}

// shellTypesSQL lists the run types the local runner takes (LR-41).
const shellTypesSQL = `('bash','perl','powershell','python')`

// engineDifference is what an operator needs to know when a job can land on
// either engine: it is the same job, and it is not the same environment.
const engineDifference = "The two are not the same place to run: an agent connects with the keys in its own key directory " +
	"(or one delivered to it) and trusts the hosts in its own reviewed known_hosts; the server connects with the keys " +
	"stored in Cronomicon and trusts the host keys approved for the local runner. A run across several hosts where some fail ends " +
	"as a warning on the server and as a failure on an agent. "

const bindRemedy = "To decide where they run, bind the scope to the runners that should serve it (Scopes → the scope → Bind runners)."

// checkRunPlacement reconciles the three "may run somewhere else" kinds and
// agency_placed from the upgrade's record and the present state. A condition
// holds only while the scope is still unbound and both kinds of runner can
// still reach it; binding the scope, or removing the other runner, resolves it.
func checkRunPlacement(ctx context.Context, database *sql.DB) error {
	u, err := ReadLocalRunnerUpgrade(ctx, database)
	if err != nil {
		return err
	}
	found := map[string][]Finding{KindMayRunOnAgent: nil, KindMixedScope: nil, KindMayRunOnServer: nil, KindAgencyPlaced: nil}
	if u != nil && u.WasOn {
		ids := make([]string, 0, len(u.Scopes))
		for id := range u.Scopes {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			st, err := scopeServing(ctx, database, id)
			if err != nil {
				return err
			}
			if st == nil || st.bound {
				continue // gone, or the operator has decided where it runs
			}
			jobs := "its shell jobs"
			if len(st.jobs) > 0 {
				jobs = "its shell jobs (" + strings.Join(st.jobs, ", ") + ")"
			}
			switch served := u.Scopes[id]; {
			case served == ServedByServer && st.agent && st.local:
				found[KindMayRunOnAgent] = append(found[KindMayRunOnAgent], Finding{AgencyID: st.agency, Subject: id,
					Detail: fmt.Sprintf("Until 2.3.0 %s's shell jobs ran from the server. They are now taken by whichever runner "+
						"that serves %s asks first, and an agent serves it (%s) as well as the local runner, so %s may run on "+
						"that agent. %s%s", st.label, st.agencyName, st.agentNames, jobs, engineDifference, bindRemedy)})
			case served == ServedByBoth && st.agent && st.local:
				found[KindMixedScope] = append(found[KindMixedScope], Finding{AgencyID: st.agency, Subject: id,
					Detail: fmt.Sprintf("Until 2.3.0 some of %s's shell jobs ran from the server and some on agents, each as its "+
						"own executor setting said. That setting is no longer read: any of %s may now be taken by the local "+
						"runner or by an agent that serves %s (%s). %s%s", st.label, jobs, st.agencyName, st.agentNames,
						engineDifference, bindRemedy)})
			case served == ServedByAgents && st.local:
				found[KindMayRunOnServer] = append(found[KindMayRunOnServer], Finding{AgencyID: st.agency, Subject: id,
					Detail: fmt.Sprintf("Until 2.3.0 %s's shell jobs ran on agents. The local runner serves %s too, so when it "+
						"is turned on %s may run from the server instead. %s%s", st.label, st.agencyName, jobs,
						engineDifference, bindRemedy)})
			}
		}
		// KindAgencyPlaced (the 2.3.0 upgrade added an agency to the local
		// runner's serve list) is no longer raised (the review of 2.5.3 CA3): its
		// remedy, "take it off", edits a serve list that is the local runner's
		// owner alone since 2.5.3 (CA-8), and giving the local runner to one of
		// the agencies it named made it come back. Its open notices clear at the
		// next check.
	}
	for _, kind := range []string{KindMayRunOnAgent, KindMixedScope, KindMayRunOnServer, KindAgencyPlaced} {
		if err := Reconcile(ctx, database, kind, found[kind]); err != nil {
			return err
		}
	}
	return nil
}

// servingState is who can take a scope's shell runs right now.
type servingState struct {
	label      string   // "the scope dmz-web", or "the jobs with no scope"
	agency     string   // where the notice is filed
	agencyName string   // the agency whose runners serve it
	bound      bool     // the scope names its runners
	agent      bool     // an agent with a shell capability serves its agency
	agentNames string   // up to three of them
	local      bool     // the local runner serves its agency
	jobs       []string // up to five of its shell jobs, by name
}

// scopeServing reads the state for a scope id, or for NoScopeSubject. It
// returns nil for a scope that no longer exists.
func scopeServing(ctx context.Context, database *sql.DB, scopeID string) (*servingState, error) {
	st := &servingState{}
	var scopeName string
	var agencies []string
	if scopeID == NoScopeSubject {
		st.label = "the jobs with no scope"
		agencies = []string{agencyid.Global}
	} else {
		err := database.QueryRowContext(ctx, `
			SELECT sc.name, EXISTS (SELECT 1 FROM scope_runners sr WHERE sr.scope_id = sc.id)
			  FROM scopes sc WHERE sc.id = ?`, scopeID).Scan(&scopeName, &st.bound)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		st.label = "the scope " + scopeName
		rows, err := database.QueryContext(ctx,
			`SELECT agency_id FROM scope_agencies WHERE scope_id = ? ORDER BY agency_id`, scopeID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var a string
			if err := rows.Scan(&a); err != nil {
				rows.Close()
				return nil, err
			}
			agencies = append(agencies, a)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if len(agencies) == 0 {
		return nil, nil // a scope in no agency is damage; `orphaned` reports it
	}
	// One agency is the rule (LR-7); a scope still in several is a global
	// administrator's to settle, and so is this.
	st.agency = agencies[0]
	if len(agencies) > 1 {
		st.agency = agencyid.Global
	}
	agencyJSON, _ := json.Marshal(agencies)
	var names sql.NullString
	if err := database.QueryRowContext(ctx, `
		SELECT group_concat(name, ', ') FROM (SELECT name FROM agencies
		 WHERE id IN (SELECT value FROM json_each(?)) ORDER BY name)`, string(agencyJSON)).Scan(&names); err != nil {
		return nil, err
	}
	st.agencyName = names.String

	rows, err := database.QueryContext(ctx, `
		SELECT rn.name, rn.kind = 'server'
		  FROM runners rn
		 WHERE EXISTS (SELECT 1 FROM runner_agencies ra
		                WHERE ra.runner_id = rn.id AND ra.agency_id = rn.owner_agency AND ra.agency_id IN (SELECT value FROM json_each(?)))
		   AND EXISTS (SELECT 1 FROM json_each(COALESCE(rn.capabilities, '[]')) c WHERE c.value IN `+shellTypesSQL+`)
		 ORDER BY rn.name, rn.id`, string(agencyJSON))
	if err != nil {
		return nil, err
	}
	var agents []string
	for rows.Next() {
		var name string
		var local bool
		if err := rows.Scan(&name, &local); err != nil {
			rows.Close()
			return nil, err
		}
		if local {
			st.local = true
		} else {
			st.agent = true
			if len(agents) < 3 {
				agents = append(agents, name)
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	st.agentNames = strings.Join(agents, ", ")

	jrows, err := database.QueryContext(ctx, `
		SELECT name FROM jobs
		 WHERE COALESCE(scope, '') = ? AND deleted_at IS NULL AND run_type IN `+shellTypesSQL+`
		 ORDER BY name LIMIT 5`, scopeName)
	if err != nil {
		return nil, err
	}
	defer jrows.Close()
	for jrows.Next() {
		var n string
		if err := jrows.Scan(&n); err != nil {
			return nil, err
		}
		st.jobs = append(st.jobs, n)
	}
	return st, jrows.Err()
}

// checkShellJobRequires finds shell jobs whose requirement tokens no registered
// agent serving the job's scope advertises. Whether the agent is online does
// not matter here: an offline agent is an ordinary wait, and this is about a
// job that has nobody to wait for.
func checkShellJobRequires(ctx context.Context, database *sql.DB) error {
	rows, err := database.QueryContext(ctx, `
		SELECT COALESCE(NULLIF(j.uid, ''), j.source || ':' || j.name), j.name, j.source, COALESCE(j.scope, ''), j.requires_json,
		       COALESCE(`+agencyid.JobSQL("j")+`, ?) -- its owner (1400)
		  FROM jobs j
		 WHERE j.deleted_at IS NULL
		   AND j.run_type IN `+shellTypesSQL+`
		   AND json_array_length(CASE WHEN json_valid(j.requires_json) THEN j.requires_json ELSE '[]' END) > 0
		   AND NOT EXISTS (
		       SELECT 1 FROM runners rn
		        WHERE rn.kind <> 'server'
		          AND EXISTS (
		              SELECT 1 FROM runner_agencies ra
		               WHERE ra.runner_id = rn.id AND ra.agency_id = rn.owner_agency
		                 -- A job with no scope: its own agency's agents (2.5.3, CA-5;
		                 -- until CA6 Global's, which flagged nearly every one).
		                 AND ((COALESCE(j.scope, '') = '' AND ra.agency_id = COALESCE(`+agencyid.JobSQL("j")+`, ?))
		                      OR ra.agency_id IN (SELECT sa.agency_id FROM scope_agencies sa
		                                            JOIN scopes sc ON sc.id = sa.scope_id
		                                           WHERE sc.name = j.scope AND sc.owner_agency = COALESCE(`+agencyid.JobSQL("j")+`, '`+agencyid.Global+`'))))
		          AND NOT EXISTS (
		              SELECT 1 FROM json_each(CASE WHEN json_valid(j.requires_json) THEN j.requires_json ELSE '[]' END) need
		               WHERE need.value NOT IN (SELECT have.value FROM json_each(COALESCE(rn.capabilities, '[]')) have)
		                 -- a retired token (2.5.7 RK-21: vault) is asked of nobody, as in the claim
		                 AND `+execspec.RequirementCountsSQL("need.value")+`))
		 ORDER BY j.name, j.source`, agencyid.Global, agencyid.Global)
	if err != nil {
		return err
	}
	var found []Finding
	for rows.Next() {
		var subject, name, source, scope, requires, agency string
		if err := rows.Scan(&subject, &name, &source, &scope, &requires, &agency); err != nil {
			rows.Close()
			return err
		}
		var tokens []string
		_ = json.Unmarshal([]byte(requires), &tokens)
		where := "edit the job"
		if source == "git" {
			where = "change the job's file in Git"
		}
		on := "no scope (its runs are its agency's)"
		if scope != "" {
			on = "the scope " + scope
		}
		found = append(found, Finding{
			AgencyID: agency,
			Subject:  subject,
			Detail: fmt.Sprintf("The shell job %s (on %s) requires %s, and no registered agent that serves it advertises "+
				"that. Until 2.3.0 a shell job run from the server was started without its requirements being read; "+
				"they are read for every run now, the local runner advertises none, and so a run of this job waits "+
				"for a runner that does not exist. Either %s to drop the requirement, or enrol an agent that has it.",
				name, on, strings.Join(tokens, ", "), where),
		})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	return Reconcile(ctx, database, KindShellJobRequires, found)
}

// checkNoRunnerForShellJobs finds agencies whose shell jobs nobody can run: no
// registered runner — agent or local — serves the agency with a shell
// capability. Registered, not online: an agent that is merely offline is an
// ordinary wait, and its runs say so.
//
// A job with no scope is its own agency's (2.5.3, CA-5; until CA6 it was counted
// as Global's, which filed a false notice under Global and told its agency
// nothing). The built-in agency is left out: it runs nothing, what it still
// holds is central_holds_work's, and an agent cannot be enrolled for it.
func checkNoRunnerForShellJobs(ctx context.Context, database *sql.DB) error {
	rows, err := database.QueryContext(ctx, `
		WITH shell_jobs AS (
			SELECT j.name AS job,
			       CASE WHEN COALESCE(j.scope, '') = '' THEN COALESCE(`+agencyid.JobSQL("j")+`, ?1) ELSE sa.agency_id END AS agency
			  FROM jobs j
			  LEFT JOIN scopes sc ON sc.name = j.scope AND sc.owner_agency = COALESCE(`+agencyid.JobSQL("j")+`, '`+agencyid.Global+`')
			  LEFT JOIN scope_agencies sa ON sa.scope_id = sc.id
			 WHERE j.deleted_at IS NULL AND j.run_type IN `+shellTypesSQL+`
		)
		SELECT a.id, a.name, COUNT(DISTINCT sj.job),
		       (SELECT group_concat(job, ', ') FROM (
		            SELECT DISTINCT s2.job AS job FROM shell_jobs s2 WHERE s2.agency = a.id ORDER BY s2.job LIMIT 5))
		  FROM agencies a JOIN shell_jobs sj ON sj.agency = a.id
		 WHERE a.id <> ?1
		   AND NOT EXISTS (
		       SELECT 1 FROM runners rn JOIN runner_agencies ra ON ra.runner_id = rn.id AND ra.agency_id = rn.owner_agency
		        WHERE ra.agency_id = a.id
		          AND EXISTS (SELECT 1 FROM json_each(COALESCE(rn.capabilities, '[]')) c
		                       WHERE c.value IN `+shellTypesSQL+`))
		 GROUP BY a.id, a.name
		 ORDER BY a.name`, agencyid.Global)
	if err != nil {
		return err
	}
	var found []Finding
	for rows.Next() {
		var id, name string
		var n int
		var jobs sql.NullString
		if err := rows.Scan(&id, &name, &n, &jobs); err != nil {
			rows.Close()
			return err
		}
		list := jobs.String
		if n > 5 {
			list += fmt.Sprintf(", and %d more", n-5)
		}
		found = append(found, Finding{
			AgencyID: id,
			Subject:  id,
			Detail: fmt.Sprintf("%s has shell jobs (%s) and no runner that can run them: no agent of its own. "+
				"Until 2.3.0 the server ran every agency's shell jobs; since 2.5.3 the local runner runs the work "+
				"of the one agency a global administrator gives it, so a run of these jobs waits. Enrol an agent for "+
				"%s (Runners → Add Runner), or ask a global administrator for the local runner.",
				name, list, name),
		})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	return Reconcile(ctx, database, KindNoRunnerForShellJobs, found)
}

// ── The server's own host keys (2.3.0, Phase C) ──────────────────────────────

const (
	// KindHostKeyConflict — the upgrade found a host record (or bastion) whose
	// stored host key differs from the one the server now trusts for the same
	// address. The server trusts one key per address; before 2.3.0 each record
	// held its own. Subject: `host:<id>` or `bastion:<id>`. Filed under the
	// record's agency.
	KindHostKeyConflict = "host_key_conflict"
	// KindLocalRunnerHostKeys — the local runner is on and takes a scope's
	// runs, and has no approved key for some of the scope's hosts: its runs
	// fail for those hosts (host_key_unverified). Until 2.3.0 the server
	// captured a host's key on first connect; now a key is approved first.
	// Subject: the scope's id. Filed under the scope's agency.
	KindLocalRunnerHostKeys = "local_runner_host_keys"
)

// CarriedKeyConflictNote is the note the carry pass leaves on a parked key it
// did not carry because a different key was in force for the address.
const CarriedKeyConflictNote = "a different key is trusted for this address"

// CarriedByUpgradeActor is the ledger actor of a key the 2.3.0 upgrade carried
// from a record (runner.CarryServerHostKeys); a department's record carries it
// with ":agency:<id>" after it.
const CarriedByUpgradeActor = "upgrade"

// CarriedByUpgrade reports whether a ledger row's actor is the upgrade, as
// against a person who reviewed a fingerprint.
func CarriedByUpgrade(actor string) bool {
	return actor == CarriedByUpgradeActor || strings.HasPrefix(actor, CarriedByUpgradeActor+":")
}

// checkCarriedKeyConflicts reports each record whose pre-2.3.0 key lost to
// another for the same address, for as long as the record exists, the server
// still trusts a different key there, and that key is one the upgrade chose.
// Once a person has approved a key for the address the notice has done its
// work and resolves (2.3.2: until then it stayed whatever the operator did).
func checkCarriedKeyConflicts(ctx context.Context, database *sql.DB) error {
	rows, err := database.QueryContext(ctx, `
		SELECT c.kind, c.record_id, c.name, COALESCE(c.pattern, ''), COALESCE(c.fingerprint, ''),
		       c.owner_agency, COALESCE(c.scope_id, ''),
		       COALESCE((SELECT l.fingerprint FROM host_key_ledger l
		                   JOIN runners rn ON rn.id = l.runner_id AND rn.kind = 'server'
		                  WHERE l.host = c.pattern AND l.decision = 'approved' AND l.superseded_at IS NULL
		                    AND l.key_type = substr(c.host_key, 1, instr(c.host_key, ' ') - 1)
		                  ORDER BY l.id DESC LIMIT 1), ''),
		       COALESCE((SELECT l.actor FROM host_key_ledger l
		                   JOIN runners rn ON rn.id = l.runner_id AND rn.kind = 'server'
		                  WHERE l.host = c.pattern AND l.decision = 'approved' AND l.superseded_at IS NULL
		                    AND l.key_type = substr(c.host_key, 1, instr(c.host_key, ' ') - 1)
		                  ORDER BY l.id DESC LIMIT 1), '')
		  FROM carried_server_host_keys c
		 WHERE c.note = ?
		   AND ((c.kind = 'host' AND EXISTS (SELECT 1 FROM ssh_hosts h WHERE h.id = c.record_id))
		     OR (c.kind = 'bastion' AND EXISTS (SELECT 1 FROM bastions b WHERE b.id = c.record_id)))
		 ORDER BY c.id`, CarriedKeyConflictNote)
	if err != nil {
		return err
	}
	type conflict struct{ kind, id, name, pattern, had, owner, scopeID, trusted, trustedBy string }
	var all []conflict
	for rows.Next() {
		var c conflict
		if err := rows.Scan(&c.kind, &c.id, &c.name, &c.pattern, &c.had, &c.owner, &c.scopeID, &c.trusted, &c.trustedBy); err != nil {
			rows.Close()
			return err
		}
		all = append(all, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var found []Finding
	for _, c := range all {
		if c.trusted == "" || c.trusted == c.had {
			continue // the key was removed, or the record's own key is the trusted one now
		}
		if !CarriedByUpgrade(c.trustedBy) {
			// A person has approved the key in force for this address, on a
			// review screen that showed its fingerprint. The question this
			// notice asks (which of the two keys is right?) has been answered,
			// whichever key they chose (2.3.2). Until then the key in force is
			// one the upgrade picked, by being the first it found.
			continue
		}
		agency := c.owner
		if c.scopeID != "" {
			// An imported record answers to its scope's one agency.
			var a sql.NullString
			if err := database.QueryRowContext(ctx, `
				SELECT CASE WHEN COUNT(*) = 1 THEN MIN(agency_id) END FROM scope_agencies WHERE scope_id = ?`, c.scopeID).Scan(&a); err != nil {
				return err
			}
			agency = agencyid.Global
			if a.Valid && a.String != "" {
				agency = a.String
			}
		}
		what := "host record"
		if c.kind == "bastion" {
			what = "bastion"
		}
		found = append(found, Finding{
			AgencyID: agency,
			Subject:  c.kind + ":" + c.id,
			Detail: fmt.Sprintf("Before 2.3.0 the server had its own host key stored on the %s %s (%s), and it is not the key "+
				"the server now trusts for that address (%s; the server trusts %s). Each record used to hold its own key; "+
				"the server now trusts ONE key per address, and the upgrade kept the first it found. If this is the same "+
				"machine, its key changed between the two records being used: scan it (Runners → Local runner → Host "+
				"keys). A scan that shows a CHANGED key means the server holds the old one: approve the new key and this "+
				"notice clears. A scan that shows the key as already trusted means the server holds the right one and "+
				"nothing needs changing: dismiss this notice. If these are two machines that share an address in "+
				"different networks (behind different bastions), the server can serve only one of them: run the other's "+
				"scope on an agent inside that network, then dismiss this notice.",
				what, c.name, c.had, c.pattern, c.trusted),
		})
	}
	return Reconcile(ctx, database, KindHostKeyConflict, found)
}

// localRunnerHostKeysCheck is installed by the server at boot: which hosts of
// which scopes the local runner would be asked to reach and has no approved key
// for. It needs the scope's host plan and the runner's trust, which live in
// packages this leaf does not import (hostkeys → execspec).
var localRunnerHostKeysCheck func(ctx context.Context, database *sql.DB) ([]Finding, error)

// SetLocalRunnerHostKeysCheck installs it.
func SetLocalRunnerHostKeysCheck(fn func(ctx context.Context, database *sql.DB) ([]Finding, error)) {
	localRunnerHostKeysCheck = fn
}

func checkLocalRunnerHostKeys(ctx context.Context, database *sql.DB) error {
	if localRunnerHostKeysCheck == nil {
		return nil // not installed (a test of this package alone): leave the notices as they are
	}
	found, err := localRunnerHostKeysCheck(ctx, database)
	if err != nil {
		return err
	}
	return Reconcile(ctx, database, KindLocalRunnerHostKeys, found)
}

// KindLeftoverExecutorKey — Git job files (or their scripts' sidecars) that
// still say `executor:`. The key is ignored since 2.3.0, and it used to mean
// something: `ssh` kept a job on the server, `runner` kept it off. One notice
// per agency, naming the jobs, so a repository with a hundred such lines is one
// row in the inbox and not a hundred. Subject: the agency's id. It resolves
// when a sync finds the lines gone.
const KindLeftoverExecutorKey = "leftover_executor_key"

func checkLeftoverExecutorKey(ctx context.Context, database *sql.DB) error {
	rows, err := database.QueryContext(ctx, `
		WITH carrying AS (
			SELECT j.name AS job, j.executor AS executor,
			       COALESCE(`+agencyid.JobSQL("j")+`, ?) AS agency -- its owner (1400)
			  FROM jobs j
			 WHERE j.source = 'git' AND j.deleted_at IS NULL AND COALESCE(j.executor, '') <> ''
		)
		SELECT c.agency, COALESCE(a.name, c.agency), COUNT(*),
		       (SELECT group_concat(job || ' (' || executor || ')', ', ') FROM (
		            SELECT c2.job AS job, c2.executor AS executor FROM carrying c2
		             WHERE c2.agency = c.agency ORDER BY c2.job LIMIT 5))
		  FROM carrying c LEFT JOIN agencies a ON a.id = c.agency
		 GROUP BY c.agency, a.name
		 ORDER BY c.agency`, agencyid.Global)
	if err != nil {
		return err
	}
	var found []Finding
	for rows.Next() {
		var agency, name string
		var n int
		var jobs sql.NullString
		if err := rows.Scan(&agency, &name, &n, &jobs); err != nil {
			rows.Close()
			return err
		}
		list := jobs.String
		if n > 5 {
			list += fmt.Sprintf(", and %d more", n-5)
		}
		// Global's notice is for the jobs no single agency answers for: no
		// scope, a scope the catalog does not hold, or one in several agencies.
		whose := fmt.Sprintf("%d of %s's jobs in Git still declare", n, name)
		if n == 1 {
			whose = fmt.Sprintf("One of %s's jobs in Git still declares", name)
		}
		if agency == agencyid.Global {
			whose = fmt.Sprintf("%d jobs in Git that belong to no single agency still declare", n)
			if n == 1 {
				whose = "One job in Git that belongs to no single agency still declares"
			}
		}
		found = append(found, Finding{
			AgencyID: agency,
			Subject:  agency,
			Detail: whose + " an executor: " + list + ". The key is ignored since 2.3.0. " +
				"It used to decide where a job ran — ssh from the server, runner on an agent — and no longer does: every " +
				"job is taken by whichever runner that serves its scope asks first. Remove the line from each job's file, " +
				"or from its script's sidecar when the job's own file has none (the job took it from there); to decide " +
				"where these jobs run, bind their scopes to the runners that should serve them (Scopes → Runners).",
		})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	return Reconcile(ctx, database, KindLeftoverExecutorKey, found)
}

package preflight

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/workflow"
)

// The 2.6.0 section (DS1, question 280): bastions are removed. The upgrade
// drops the bastion records and each host record's bastion (`via`) and refuses
// nothing; a host record that named one is dialled directly afterwards, which
// fails as unreachable where the hop was needed. This lists, before the
// upgrade, what it drops, so each host can be given a runner inside its
// network first.

// MinSchema260 is the oldest schema the section reads: a host record imported
// for a scope is the scope's agency's, read from scopes.owner_agency, since
// 1410 (the review of DS1, finding 2: at 1230 the query failed). The local
// runner's ledger (1200, 1260) is older.
const MinSchema260 = 1410

// SchemaDropsBastions is the migration that removes them (1880). A database
// past it has no bastion to report; its names are read until db.SchemaNameIndex.
const SchemaDropsBastions = 1880

// BastionUse is one record the upgrade drops or changes.
type BastionUse struct {
	Agency, What string
}

// Report260 is the 2.6.0 section.
type Report260 struct {
	// Bastions are the bastion records; Hosts the host records that name one.
	Bastions, Hosts []BastionUse
	// SharedAddress are the host records that name a bastion and whose own
	// address is also a bastion's, or a record's dialled directly: dialled
	// directly after the upgrade, such a record reaches THAT machine rather
	// than failing as unreachable (the review of DS1, finding 1).
	SharedAddress []BastionUse
	// TrustedBastions are the bastions whose address the local runner holds
	// an approved key for. Nothing dials a bastion after the upgrade, and the
	// key would vouch for whatever a record dialled at that address reaches.
	TrustedBastions []BastionUse
	// Collisions are the names an agency holds both in the app and in a
	// repository (DS-6, question 273): 2.6.0 refuses to start until each is
	// resolved on the release that runs now (db.NameCollisions is the start's own question).
	Collisions []NameCollisionReport
	// StepsByName are the workflows built in the app with a step that names
	// its job, or its sub-workflow, by name alone (DS3a, DS-10): what the
	// first start of 2.6.0 pins to the definition the step runs today, and
	// what it leaves by name. UnreadableWorkflows are those whose stored
	// steps do not parse; they do not run, and are left as they are.
	StepsByName         []StepsByName
	UnreadableWorkflows int
	// DS4 (v260_readonly.go): Cronomicon stops writing to a repository.
	// ReadOnly is false on a database already past that upgrade (1900), where
	// the rest is not read. PublishRoles are the roles, the two built-in ones
	// apart, that hold the permission to publish; Approver what the upgrade
	// does with the built-in role of that name (question 281); Assignments
	// the records of past assignments it drops (question 278).
	ReadOnly     bool
	PublishRoles []string
	Approver     ApproverOutcome
	Assignments  int
}

// StepsByName is one workflow built in the app with steps by name.
type StepsByName struct {
	Agency, Workflow string
	Binned           bool
	// Pinned steps will be given the identity of what they run today; Left
	// references stay by name, with the reason.
	Pinned int
	Left   []workflow.LeftStep
}

// NameCollisionReport is one name held in both sources, with what refers to
// it and which of the two each reference resolves to today (the sites
// disagree: DS-6).
type NameCollisionReport struct {
	db.NameCollision
	Referrers []string
}

// dialPattern is the known_hosts host a record is verified under, as
// hostkeys.Pattern(hostkeys.Target) builds it: the address (else the name),
// bracketed with its port when that is not 22.
func dialPattern(address, name string, port int) string {
	addr := address
	if addr == "" {
		addr = name
	}
	if port == 0 || port == 22 {
		return addr
	}
	return fmt.Sprintf("[%s]:%d", addr, port)
}

// Build260 reads the section. An imported host record is its scope's agency's.
func Build260(ctx context.Context, pool *sql.DB) (Report260, error) {
	rep, err := build260(ctx, pool)
	if err != nil {
		return rep, err
	}
	if err := rep.addStepsByName(ctx, pool); err != nil {
		return rep, err
	}
	return rep, rep.addReadOnly(ctx, pool)
}

// addStepsByName reads what the first start's pass will do (DS3a), by running
// the pass without its writes (workflow.PlanStoredPins): the lookups are the
// engine's own, so the list is what the start does. They read jobs, workflows
// and git_repos as they have been since 1400.
func (rep *Report260) addStepsByName(ctx context.Context, pool *sql.DB) error {
	pins, unreadable, err := workflow.PlanStoredPins(ctx, pool, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		return fmt.Errorf("read the workflows' steps: %w", err)
	}
	rep.UnreadableWorkflows = unreadable
	names := map[string]string{}
	rows, err := pool.QueryContext(ctx, `SELECT id, name FROM agencies`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return err
		}
		names[id] = name
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, p := range pins {
		agency := names[p.Agency]
		if agency == "" {
			agency = p.Agency
		}
		rep.StepsByName = append(rep.StepsByName, StepsByName{Agency: agency, Workflow: p.Name, Binned: p.Binned, Pinned: p.Pinned, Left: p.Left})
	}
	sort.SliceStable(rep.StepsByName, func(i, j int) bool {
		a, b := rep.StepsByName[i], rep.StepsByName[j]
		if a.Agency != b.Agency {
			return a.Agency < b.Agency
		}
		return a.Workflow < b.Workflow
	})
	return nil
}

// build260 is the section but for the workflows' steps.
func build260(ctx context.Context, pool *sql.DB) (Report260, error) {
	var rep Report260
	// The bastions are read while they are there (below 1880); the names
	// until 1890 (db.NameCollisions).
	var bastionsTable int
	if err := pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'bastions'`).Scan(&bastionsTable); err != nil {
		return rep, err
	}
	if bastionsTable == 0 {
		return rep, rep.addCollisions(ctx, pool)
	}
	read := func(query string, into *[]BastionUse) error {
		rows, err := pool.QueryContext(ctx, query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var u BastionUse
			if err := rows.Scan(&u.Agency, &u.What); err != nil {
				return err
			}
			*into = append(*into, u)
		}
		return rows.Err()
	}
	if err := read(`
		SELECT COALESCE(a.name, b.owner_agency), COALESCE(NULLIF(b.name, ''), b.hostname)
		  FROM bastions b LEFT JOIN agencies a ON a.id = b.owner_agency
		 ORDER BY 1, 2`, &rep.Bastions); err != nil {
		return rep, fmt.Errorf("read bastions: %w", err)
	}
	if err := read(`
		SELECT COALESCE(a.name, COALESCE(sc.owner_agency, h.owner_agency)), h.hostname || ' (through ' || h.via || ')'
		  FROM ssh_hosts h
		  LEFT JOIN scopes sc ON sc.id = h.scope_id
		  LEFT JOIN agencies a ON a.id = COALESCE(sc.owner_agency, h.owner_agency)
		 WHERE COALESCE(h.via, '') <> ''
		 ORDER BY 1, 2`, &rep.Hosts); err != nil {
		return rep, fmt.Errorf("read host records behind a bastion: %w", err)
	}

	// Where each kind of record is dialled.
	type rec struct {
		id, agency, what, pattern string
		via                       bool
	}
	var bastions, hosts []rec
	readRecs := func(query string, into *[]rec) error {
		rows, err := pool.QueryContext(ctx, query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r rec
			var address, name string
			var port int
			if err := rows.Scan(&r.id, &r.agency, &r.what, &address, &name, &port, &r.via); err != nil {
				return err
			}
			r.pattern = dialPattern(address, name, port)
			*into = append(*into, r)
		}
		return rows.Err()
	}
	if err := readRecs(`
		SELECT b.id, COALESCE(a.name, b.owner_agency), COALESCE(NULLIF(b.name, ''), b.hostname),
		       COALESCE(b.address, ''), b.hostname, COALESCE(b.port, 22), 0
		  FROM bastions b LEFT JOIN agencies a ON a.id = b.owner_agency ORDER BY 2, 3`, &bastions); err != nil {
		return rep, fmt.Errorf("read bastions' addresses: %w", err)
	}
	if err := readRecs(`
		SELECT h.id, COALESCE(a.name, COALESCE(sc.owner_agency, h.owner_agency)), h.hostname,
		       COALESCE(h.address, ''), h.hostname, COALESCE(h.port, 22), COALESCE(h.via, '') <> ''
		  FROM ssh_hosts h
		  LEFT JOIN scopes sc ON sc.id = h.scope_id
		  LEFT JOIN agencies a ON a.id = COALESCE(sc.owner_agency, h.owner_agency)
		 ORDER BY 2, 3`, &hosts); err != nil {
		return rep, fmt.Errorf("read host records' addresses: %w", err)
	}
	for _, h := range hosts {
		if !h.via {
			continue
		}
		// Another record of the SAME host name is the same host (a scope's
		// inventory imports it without the bastion, as it could not name one;
		// found on the dev stack's real 2.5.9 database): not another machine.
		var with []string
		seen := map[string]bool{}
		add := func(s string) {
			if !seen[s] {
				seen[s] = true
				with = append(with, s)
			}
		}
		for _, b := range bastions {
			if b.pattern == h.pattern {
				add("the bastion " + b.what)
			}
		}
		for _, o := range hosts {
			if o.id != h.id && !o.via && o.pattern == h.pattern && o.what != h.what {
				add("the host record " + o.what)
			}
		}
		if len(with) > 0 {
			rep.SharedAddress = append(rep.SharedAddress, BastionUse{Agency: h.agency,
				What: fmt.Sprintf("%s (%s, also %s)", h.what, h.pattern, strings.Join(with, ", "))})
		}
	}
	for _, b := range bastions {
		var n int
		if err := pool.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM host_key_ledger l JOIN runners rn ON rn.id = l.runner_id AND rn.kind = 'server'
			 WHERE l.host = ? AND l.decision = 'approved' AND l.superseded_at IS NULL`, b.pattern).Scan(&n); err != nil {
			return rep, fmt.Errorf("read the local runner's keys for bastions: %w", err)
		}
		if n > 0 {
			rep.TrustedBastions = append(rep.TrustedBastions, BastionUse{Agency: b.agency, What: b.what + " (" + b.pattern + ")"})
		}
	}
	return rep, rep.addCollisions(ctx, pool)
}

// addCollisions reads the names held in both sources, each with what refers
// to it.
func (rep *Report260) addCollisions(ctx context.Context, pool *sql.DB) error {
	found, err := db.NameCollisions(ctx, pool)
	if err != nil {
		return err
	}
	for _, c := range found {
		refs, err := nameReferrers(ctx, pool, c)
		if err != nil {
			return fmt.Errorf("read what refers to the %s %q: %w", c.Kind, c.Name, err)
		}
		rep.Collisions = append(rep.Collisions, NameCollisionReport{NameCollision: c, Referrers: refs})
	}
	return nil
}

// refStep is the part of a workflow step (workflow.Step) a reference reads.
type refStep struct {
	Type        string    `json:"type"`
	Name        string    `json:"name"`
	JobSource   string    `json:"jobSource"`
	JobUID      string    `json:"jobUid"`
	Workflow    string    `json:"workflow"`
	WorkflowUID string    `json:"workflowUid"`
	Jobs        []refStep `json:"jobs"`
	Steps       []refStep `json:"steps"`
	Pass        *struct {
		Steps []refStep `json:"steps"`
	} `json:"pass"`
	Fail *struct {
		Steps []refStep `json:"steps"`
	} `json:"fail"`
}

// walkSteps calls f on every step of a graph, nested ones included.
func walkSteps(steps []refStep, f func(refStep)) {
	for _, st := range steps {
		f(st)
		walkSteps(st.Jobs, f)
		walkSteps(st.Steps, f)
		if st.Pass != nil {
			walkSteps(st.Pass.Steps, f)
		}
		if st.Fail != nil {
			walkSteps(st.Fail.Steps, f)
		}
	}
}

// sourceWord names a definition's source as the person sees it.
func sourceWord(src string) string {
	if src == "git" {
		return "the Git one"
	}
	return "the one built in the app"
}

// nameReferrers lists what refers to a name held in both sources and which
// of the two each reference takes today, resolved as the code resolves it:
//
//   - A workflow step resolves within its OWN workflow's agency
//     (workflow.resolveJobDef, loadChildWorkflow): the in-app definition of
//     that agency, or the Git one of that agency's repository. So only a
//     workflow of the in-app one's agency or the Git one's refers to the pair
//     at all. A pinned step takes the uid it holds (another uid: not this
//     pair); otherwise its jobSource alone, else its workflow's own source
//     first and the other second, the first that EXISTS. A job step stops at
//     a binned in-app job and refuses; a sub-workflow step passes over a
//     binned in-app workflow.
//   - A reaction takes the uid it holds (another uid: not this pair), else
//     its onSource.
//   - A schedule binding takes the schedule whose uid it holds; one with no
//     uid names the schedule by name only and follows neither
//     (schedule_binding_ambiguous).
//   - The trigger route refuses a name that two LIVE definitions of one
//     agency hold (409 ambiguous_name); a binned one is absent to it, and a
//     token of an agency sees its own agency's rows.
func nameReferrers(ctx context.Context, pool *sql.DB, c db.NameCollision) ([]string, error) {
	var out []string
	whose := func(uid string) string {
		switch uid {
		case c.AppUID:
			return sourceWord("cronomicon")
		case c.GitUID:
			return sourceWord("git")
		}
		return ""
	}
	// What a step of a workflow of `agency` and `wfSource` takes.
	takes := func(agency, wfSource, pinned, jobSource string) string {
		if pinned != "" {
			w := whose(pinned)
			if w == sourceWord("cronomicon") && c.AppBinned {
				// A pinned step finds the binned row and refuses, a job's and a
				// sub-workflow's alike.
				return "refuses (pinned to the one built in the app, which is in the recycle bin)"
			}
			return w
		}
		has := map[string]bool{
			"cronomicon": c.AppAgencyID == agency && !(c.Kind == "workflow" && c.AppBinned),
			"git":        c.GitAgencyID == agency,
		}
		order := []string{wfSource, map[string]string{"git": "cronomicon", "cronomicon": "git"}[wfSource]}
		if jobSource != "" {
			order = []string{jobSource}
		}
		for _, src := range order {
			if !has[src] {
				continue
			}
			if src == "cronomicon" && c.Kind == "job" && c.AppBinned {
				return "refuses (the one built in the app, which it finds first, is in the recycle bin)"
			}
			return "takes " + sourceWord(src)
		}
		return ""
	}
	switch c.Kind {
	case "job", "workflow":
		// The owner rule is written out here and below, not agencyid's helpers
		// (2.7.2 B6): preflight reads the PREVIOUS release's schema and keeps
		// the text it was checked against.
		rows, err := pool.QueryContext(ctx, `
			SELECT w.name, w.source, w.steps,
			       COALESCE(CASE WHEN w.source = 'git'
			         THEN (SELECT g.agency_id FROM git_repos g WHERE g.id = COALESCE(w.repo_id, 'global'))
			         ELSE NULLIF(w.owner_agency, '') END, 'global') AS agency
			  FROM workflows w
			 WHERE w.deleted_at IS NULL
			 ORDER BY w.name, w.source`)
		if err != nil {
			return nil, err
		}
		type wf struct{ name, source, steps, agency string }
		var wfs []wf
		for rows.Next() {
			var w wf
			if err := rows.Scan(&w.name, &w.source, &w.steps, &w.agency); err != nil {
				rows.Close()
				return nil, err
			}
			if w.agency == c.AppAgencyID || w.agency == c.GitAgencyID {
				wfs = append(wfs, w)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		for _, w := range wfs {
			var steps []refStep
			if json.Unmarshal([]byte(w.steps), &steps) != nil {
				continue
			}
			walkSteps(steps, func(st refStep) {
				var t string
				switch {
				case c.Kind == "job" && st.Type != "workflow" && st.Name == c.Name && st.Workflow == "":
					t = takes(w.agency, w.source, st.JobUID, st.JobSource)
				case c.Kind == "workflow" && st.Type == "workflow" && st.Workflow == c.Name:
					t = takes(w.agency, w.source, st.WorkflowUID, "")
				}
				if t == "" {
					return
				}
				if !strings.HasPrefix(t, "refuses") && !strings.HasPrefix(t, "takes") {
					t = "takes " + t
				}
				out = append(out, fmt.Sprintf("a step of the %s workflow %s %s",
					map[string]string{"git": "Git", "cronomicon": "in-app"}[w.source], w.name, t))
			})
		}
		rrows, err := pool.QueryContext(ctx, `
			SELECT r.owner_kind, r.owner_name, r.name, COALESCE(r.on_uid, ''), COALESCE(NULLIF(r.on_source, ''), 'git')
			  FROM reactions r WHERE r.on_kind = ? AND r.on_name = ? ORDER BY r.owner_name, r.name`, c.Kind, c.Name)
		if err != nil {
			return nil, err
		}
		for rrows.Next() {
			var ownerKind, ownerName, name, onUID, onSource string
			if err := rrows.Scan(&ownerKind, &ownerName, &name, &onUID, &onSource); err != nil {
				rrows.Close()
				return nil, err
			}
			listens := sourceWord(onSource)
			if onUID != "" {
				if listens = whose(onUID); listens == "" {
					continue // another agency's definition of the name: not this pair
				}
			}
			out = append(out, fmt.Sprintf("the reaction %s of the %s %s listens to %s", name, ownerKind, ownerName, listens))
		}
		rrows.Close()
		if err := rrows.Err(); err != nil {
			return nil, err
		}
		if !c.AppBinned && c.AppAgencyID == c.GitAgencyID {
			out = append(out, "the trigger route (POST /trigger/"+c.Kind+"s/"+c.Name+") refuses the name (409 ambiguous_name)")
		}
	case "schedule":
		rows, err := pool.QueryContext(ctx, `
			SELECT ds.owner_kind, ds.owner_name, COALESCE(ds.schedule_uid, '') FROM definition_schedules ds
			 WHERE ds.source_ref = ?
			   AND (ds.schedule_uid IN (?, ?)
			        OR (ds.schedule_uid IS NULL AND COALESCE(
			              (SELECT COALESCE(CASE WHEN j.source = 'git' AND j.repo_id IS NOT NULL
			                       THEN (SELECT g.agency_id FROM git_repos g WHERE g.id = j.repo_id)
			                       ELSE NULLIF(j.owner_agency, '') END, 'global')
			                 FROM jobs j WHERE ds.owner_kind = 'job' AND j.uid = ds.owner_uid),
			              (SELECT COALESCE(CASE WHEN w.source = 'git'
			                       THEN (SELECT g.agency_id FROM git_repos g WHERE g.id = COALESCE(w.repo_id, 'global'))
			                       ELSE NULLIF(w.owner_agency, '') END, 'global')
			                 FROM workflows w WHERE ds.owner_kind = 'workflow' AND w.uid = ds.owner_uid)) = ?))
			 ORDER BY ds.owner_kind, ds.owner_name`, c.Name, c.AppUID, c.GitUID, c.AppAgencyID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var kind, name, uid string
			if err := rows.Scan(&kind, &name, &uid); err != nil {
				rows.Close()
				return nil, err
			}
			if uid == "" {
				out = append(out, fmt.Sprintf("the %s %s names it by name only, tied to neither (it follows neither)", kind, name))
				continue
			}
			out = append(out, fmt.Sprintf("the %s %s follows %s", kind, name, whose(uid)))
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// binnedWord marks a workflow that is in the recycle bin.
func binnedWord(binned bool) string {
	if binned {
		return " (in the recycle bin)"
	}
	return ""
}

// Write prints the section.
func (r Report260) Write(w io.Writer) {
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format+"\n", a...) }
	p("Cronomicon 2.6.0 — one name, one definition")
	p("")
	if len(r.Collisions) == 0 {
		p("No agency holds a name both in the app and in its repository: nothing to do.")
	} else {
		p("!! 2.6.0 will REFUSE TO START on this database, and change nothing, because from 2.6.0 a name is one")
		p("   definition per agency and these names are held both by a definition built in the app and by a")
		p("   file of a repository (%d). For each pair, on the release that runs now, change the name in the", len(r.Collisions))
		p("   repository's file (or remove the file), or delete the app's definition and purge it from the")
		p("   recycle bin (one built in the app cannot be renamed), then run `cronomicon preflight` again.")
		p("   What refers to each name, and which of the two it takes today:")
		for _, c := range r.Collisions {
			binned := ""
			if c.AppBinned {
				binned = ", in the recycle bin"
			}
			p("    the %s %s: in the app %s%s; in Git %s", c.Kind, c.Name, c.AppAgencyName, binned, c.GitAgencyName)
			if len(c.Referrers) == 0 {
				p("      nothing refers to it")
			}
			for _, ref := range c.Referrers {
				p("      %s", ref)
			}
		}
	}
	p("")
	p("Cronomicon 2.6.0 — workflow steps by identity")
	p("")
	pinned, left, changed := 0, 0, 0
	for _, w := range r.StepsByName {
		pinned += w.Pinned
		left += len(w.Left)
		if w.Pinned > 0 {
			changed++
		}
	}
	if len(r.StepsByName) == 0 {
		p("No workflow built in the app names a job or a workflow by name alone: nothing to do.")
	} else {
		p("From 2.6.0 a step of a workflow built in the app names its job, and its sub-workflow, by identity as well")
		p("as by name. A step that carries a name alone was saved before the editors wrote the identity, or sent")
		p("through the API without it. Nothing is refused.")
		if pinned > 0 {
			p("")
			p("The first start gives %d step(s) in %d workflow(s) the identity of what they run today. They run what", pinned, changed)
			p("they ran. One thing changes: such a step no longer follows a job or a workflow that is deleted and made")
			p("again under its name (a job of a repository: one a sync removed and a later sync brought back). Pick it")
			p("again in the editor then, as for a step picked in the editor today.")
			for _, w := range r.StepsByName {
				if w.Pinned > 0 {
					p("    %s: the workflow %s%s: %d step(s)", w.Agency, w.Workflow, binnedWord(w.Binned), w.Pinned)
				}
			}
		}
		if left > 0 {
			p("")
			p("%d reference(s) stay by name, because the name finds nothing to pin to in the workflow's own agency.", left)
			p("They are read by name there, as today, and fail when they run until the name finds one definition, or")
			p("the step is picked again in the editor:")
			for _, w := range r.StepsByName {
				for _, l := range w.Left {
					p("    %s: the workflow %s%s: the %s %s: %s", w.Agency, w.Workflow, binnedWord(w.Binned), l.Kind, l.Names, l.Why)
				}
			}
			if len(r.Collisions) > 0 {
				p("   (A name held twice, above, reads here as more than one until it is resolved.)")
			}
		}
	}
	if r.UnreadableWorkflows > 0 {
		p("")
		p("%d workflow(s) built in the app hold steps that cannot be read; they do not run, and are left as they are.", r.UnreadableWorkflows)
	}
	r.writeReadOnly(w, p)
	p("")
	p("Cronomicon 2.6.0 — bastions removed")
	p("")
	if len(r.Bastions)+len(r.Hosts) == 0 {
		p("No bastion record, and no host record that names one: nothing to do.")
		return
	}
	p("2.6.0 removes bastions and refuses nothing: it deletes the bastion records and each host record's")
	p("bastion, and dials those hosts directly afterwards, which fails as unreachable where the hop was")
	p("needed. Give each host a runner inside its network (bind its scope to it) before upgrading.")
	if len(r.Bastions) > 0 {
		p("  Bastion records deleted (%d):", len(r.Bastions))
		for _, u := range r.Bastions {
			p("    %s: %s", u.Agency, u.What)
		}
	}
	if len(r.Hosts) > 0 {
		p("  Host records dialled directly from now on (%d):", len(r.Hosts))
		for _, u := range r.Hosts {
			p("    %s: %s", u.Agency, u.What)
		}
	}
	if len(r.SharedAddress) > 0 {
		p("!! Host records whose own address another record also uses (%d). Dialled directly, each reaches", len(r.SharedAddress))
		p("   THAT machine rather than failing; it connects if the runner trusts that machine's key and the")
		p("   login is accepted there. Give each host a runner inside its network, or change its address:")
		for _, u := range r.SharedAddress {
			p("    %s: %s", u.Agency, u.What)
		}
	}
	if len(r.TrustedBastions) > 0 {
		p("  The local runner trusts a key for these bastions' addresses (%d). Nothing dials a bastion after", len(r.TrustedBastions))
		p("  the upgrade: remove each key under Runners → Local runner → Host keys unless a host record is")
		p("  dialled there. An agent's own known_hosts may hold them too: remove them there as well.")
		for _, u := range r.TrustedBastions {
			p("    %s: %s", u.Agency, u.What)
		}
	}
}

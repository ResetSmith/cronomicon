package rename

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/execspec"
)

// NameRe is the shape of a name the editors accept (the composers' own rule).
var NameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// The refusals Apply returns. The API maps each to its answer.
var (
	ErrNotFound   = errors.New("not_found")
	ErrNotInApp   = errors.New("a definition managed in Git is renamed in its repository")
	ErrBinned     = errors.New("it is in the recycle bin: restore it before renaming it")
	ErrBadName    = errors.New("a name is lowercase letters, digits, - and _, starting with a letter or digit, at most 64 characters")
	ErrSameName   = errors.New("that is its name already")
	ErrNameInUse  = errors.New(execspec.NamePoolRefusal)
	ErrMoveMarked = errors.New("it is marked to move to its repository: withdraw the mark before renaming it")
)

// StepClash is a refusal: a workflow's graph has another step keyed by the
// old name or the new one, so rewriting the references would change what
// they mean. Workflow is its uid; Readable says whether the caller may be told
// its name (the API decides).
type StepClash struct {
	WorkflowUID  string
	WorkflowName string
	Agency       string
	Step         string
}

func (e *StepClash) Error() string {
	return "a step of workflow " + e.WorkflowName + " is keyed " + e.Step + "; give that step another name in the editor first"
}

// WorkflowMoving is a refusal: a workflow built in the app that runs the
// definition is marked to move to its repository. Its file, already written
// for the handover, names the old name: the handover would take the workflow
// over with that step broken. Withdraw the mark, or rename after the handover
// (the review of 2.7.1).
type WorkflowMoving struct {
	WorkflowUID  string
	WorkflowName string
	Agency       string
}

func (e *WorkflowMoving) Error() string {
	return "workflow " + e.WorkflowName + " runs it and is marked to move to its repository, whose file names it by its current name; withdraw that mark, or rename it after the handover"
}

// GraphUnreadable is a refusal: a workflow pinning the definition has a graph
// the rewrite could not make as the engine reads it.
type GraphUnreadable struct {
	WorkflowUID  string
	WorkflowName string
	Agency       string
	Reason       string
}

func (e *GraphUnreadable) Error() string {
	return "workflow " + e.WorkflowName + ": " + e.Reason
}

// Request is one rename.
type Request struct {
	Kind    string // "job" | "workflow"
	UID     string
	NewName string
	Actor   string
	At      string // RFC3339 UTC
}

// Ref names a definition the rename reached or found.
type Ref struct {
	UID    string `json:"uid,omitempty"`
	Name   string `json:"name"`
	Agency string `json:"agencyId"`
	Path   string `json:"path,omitempty"` // a Git file's path in its repository
	Binned bool   `json:"binned,omitempty"`
}

// Report is what a rename did, or would do (a dry run rolls back).
type Report struct {
	Kind    string `json:"kind"`
	UID     string `json:"uid"`
	OldName string `json:"oldName"`
	NewName string `json:"newName"`
	Agency  string `json:"agencyId"`

	// Updated with it.
	Workflows       []Ref `json:"workflows"`       // app workflows whose steps name it, rewritten
	ScheduleEntries int   `json:"scheduleEntries"` // its own entries
	Reactions       int   `json:"reactions"`       // its own reactions
	Watching        int   `json:"watching"`        // reactions that watch it by identity
	AlertRules      int   `json:"alertRules"`
	ParkedRuns      int   `json:"parkedRuns"`
	Bindings        int   `json:"bindings"`

	// Will stop finding it: files of its agency's repository that name it.
	GitSteps     []Ref `json:"gitSteps"`     // Git workflows with a step naming the old name
	GitReactions []Ref `json:"gitReactions"` // Git definitions with a reaction watching the old name

	// The new name would capture.
	NameOnlySteps    []Ref `json:"nameOnlySteps"`    // app workflows with a step by name only naming the new name
	UnpinnedWatchers int   `json:"unpinnedWatchers"` // reactions watching the new name with no identity

	// TakesFormerNameOf is the definitions of the agency that had the new
	// name before a rename: a trigger still calling one of them by it (refused
	// until now, a former name reaching nothing) will reach this definition.
	TakesFormerNameOf []Ref `json:"takesFormerNameOf"`
}

type def struct {
	name, source, owner string
	binned              bool
}

func load(ctx context.Context, tx *sql.Tx, kind, uid string) (def, error) {
	table := "jobs"
	if kind == "workflow" {
		table = "workflows"
	}
	var d def
	var owner sql.NullString
	var deleted sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT name, source, owner_agency, deleted_at FROM `+table+` WHERE uid = ?`, uid).
		Scan(&d.name, &d.source, &owner, &deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	d.owner = owner.String
	if d.owner == "" {
		d.owner = agencyid.Global
	}
	d.binned = deleted.Valid
	return d, err
}

// Apply renames the definition in tx and returns what it did. A refusal is an
// error of the kinds above; anything else is a failure. The caller commits, or
// rolls back for a preview. Apply writes no audit row: the caller does, after
// the commit, as the editors do.
func Apply(ctx context.Context, tx *sql.Tx, req Request) (*Report, error) {
	if req.Kind != "job" && req.Kind != "workflow" {
		return nil, fmt.Errorf("rename: unknown kind %q", req.Kind)
	}
	d, err := load(ctx, tx, req.Kind, req.UID)
	if err != nil {
		return nil, err
	}
	switch {
	case d.source != "cronomicon":
		return nil, ErrNotInApp
	case d.binned:
		return nil, ErrBinned
	case req.NewName == d.name:
		return nil, ErrSameName
	case !NameRe.MatchString(req.NewName):
		return nil, ErrBadName
	}
	var marked int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM definition_moves WHERE kind = ? AND uid = ?`, req.Kind, req.UID).Scan(&marked); err != nil {
		return nil, err
	}
	if marked > 0 {
		return nil, ErrMoveMarked
	}
	var conflict bool
	if req.Kind == "job" {
		conflict, err = execspec.NamePoolConflict(ctx, tx, "jobs", "cronomicon", req.NewName, d.owner, req.UID)
	} else {
		conflict, err = execspec.WorkflowNamePoolConflict(ctx, tx, "cronomicon", req.NewName, d.owner, req.UID)
	}
	if err != nil {
		return nil, err
	}
	if conflict {
		return nil, ErrNameInUse
	}

	rep := &Report{Kind: req.Kind, UID: req.UID, OldName: d.name, NewName: req.NewName, Agency: d.owner,
		Workflows: []Ref{}, GitSteps: []Ref{}, GitReactions: []Ref{}, NameOnlySteps: []Ref{}, TakesFormerNameOf: []Ref{}}

	// What the new name would capture and what will stop finding it are read
	// BEFORE the rewrite, against the names as they are.
	if err := findOutside(ctx, tx, req, d, rep); err != nil {
		return nil, err
	}

	table := "jobs"
	if req.Kind == "workflow" {
		table = "workflows"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET name = ?, last_modified_by = ?, last_modified_at = ? WHERE uid = ?`,
		req.NewName, req.Actor, req.At, req.UID); err != nil {
		return nil, err
	}

	count := func(n *int, q string, args ...any) error {
		res, err := tx.ExecContext(ctx, q, args...)
		if err != nil {
			return err
		}
		k, _ := res.RowsAffected()
		if n != nil {
			*n = int(k)
		}
		return nil
	}
	steps := []struct {
		n    *int
		q    string
		args []any
	}{
		{&rep.ScheduleEntries, `UPDATE definition_schedules SET owner_name = ? WHERE owner_kind = ? AND owner_uid = ?`, []any{req.NewName, req.Kind, req.UID}},
		{&rep.Reactions, `UPDATE reactions SET owner_name = ? WHERE owner_kind = ? AND owner_uid = ?`, []any{req.NewName, req.Kind, req.UID}},
		// A plain UPDATE: a reaction's watch_from is carried by its writers when
		// what it watches stays the same (reaction.WatchFrom), and it does here.
		{&rep.Watching, `UPDATE reactions SET on_name = ? WHERE on_kind = ? AND on_uid = ?`, []any{req.NewName, req.Kind, req.UID}},
		{&rep.Bindings, `UPDATE reference_bindings SET owner_name = ? WHERE owner_kind = ? AND owner_uid = ?`, []any{req.NewName, req.Kind, req.UID}},
		{nil, `UPDATE paused_jobs SET name = ? WHERE owner_kind = ? AND owner_uid = ?`, []any{req.NewName, req.Kind, req.UID}},
		{&rep.ParkedRuns, `UPDATE pending_runs SET name = ?,
		     params_json = CASE WHEN params_json IS NOT NULL AND json_valid(params_json) AND json_extract(params_json, '$.JobName') = ?
		                        THEN json_set(params_json, '$.JobName', ?) ELSE params_json END
		   WHERE kind = ? AND owner_uid = ?`, []any{req.NewName, d.name, req.NewName, req.Kind, req.UID}},
		{nil, `UPDATE entity_codes SET name = ? WHERE kind = ? AND uid = ?`, []any{req.NewName, req.Kind, req.UID}},
	}
	if req.Kind == "job" {
		steps = append(steps, struct {
			n    *int
			q    string
			args []any
		}{&rep.AlertRules, `UPDATE alert_config SET job_name = ? WHERE job_uid = ?`, []any{req.NewName, req.UID}})
	}
	for _, s := range steps {
		if err := count(s.n, s.q, s.args...); err != nil {
			return nil, err
		}
	}

	if err := rewriteGraphs(ctx, tx, req, d, rep); err != nil {
		return nil, err
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO definition_former_names (kind, uid, name, owner_agency, renamed_at, renamed_by)
		VALUES (?, ?, ?, ?, ?, ?)`, req.Kind, req.UID, d.name, d.owner, req.At, req.Actor); err != nil {
		return nil, err
	}
	return rep, nil
}

// rewriteGraphs rewrites every app workflow that pins the definition, found by
// its uid over every agency's workflows, binned ones too (a restore must read
// what the engine reads).
func rewriteGraphs(ctx context.Context, tx *sql.Tx, req Request, d def, rep *Report) error {
	// Found by the uid alone: the engine reads a key in any letter case
	// ("JobUid"), and a graph that spells it so must be found, then refused by
	// the read-back, not passed over and left disagreeing with its job.
	rows, err := tx.QueryContext(ctx, `SELECT uid, name, COALESCE(NULLIF(owner_agency, ''), 'global'), steps, deleted_at IS NOT NULL
		  FROM workflows
		 WHERE source = 'cronomicon' AND instr(steps, ?) > 0`, req.UID)
	if err != nil {
		return err
	}
	type wf struct {
		ref   Ref
		steps string
	}
	var all []wf
	for rows.Next() {
		var w wf
		if err := rows.Scan(&w.ref.UID, &w.ref.Name, &w.ref.Agency, &w.steps, &w.ref.Binned); err != nil {
			rows.Close()
			return err
		}
		all = append(all, w)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, w := range all {
		var out []byte
		var changed bool
		var err error
		if req.Kind == "job" {
			out, changed, err = rewriteJobSteps([]byte(w.steps), req.UID, d.name, req.NewName)
		} else {
			out, changed, err = rewriteWorkflowSteps([]byte(w.steps), req.UID, req.NewName)
		}
		var clash errStepClash
		switch {
		case errors.As(err, &clash):
			return &StepClash{WorkflowUID: w.ref.UID, WorkflowName: w.ref.Name, Agency: w.ref.Agency, Step: clash.step}
		case err != nil:
			return &GraphUnreadable{WorkflowUID: w.ref.UID, WorkflowName: w.ref.Name, Agency: w.ref.Agency, Reason: err.Error()}
		case !changed:
			continue
		}
		var marked int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM definition_moves WHERE kind = 'workflow' AND uid = ?`, w.ref.UID).Scan(&marked); err != nil {
			return err
		}
		// (Binning a workflow drops its mark, trigger
		// definition_moves_workflow_binned, so a binned one has none.)
		if marked > 0 {
			return &WorkflowMoving{WorkflowUID: w.ref.UID, WorkflowName: w.ref.Name, Agency: w.ref.Agency}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE workflows SET steps = ? WHERE uid = ?`, string(out), w.ref.UID); err != nil {
			return err
		}
		rep.Workflows = append(rep.Workflows, w.ref)
	}
	return nil
}

// findOutside reads what a rename cannot rewrite (files of the agency's
// repository that name the old name) and what the new name would capture.
func findOutside(ctx context.Context, tx *sql.Tx, req Request, d def, rep *Report) error {
	owner := agencyid.WorkflowOwnerSQL
	// Git workflows of the agency whose steps name it. A Git step names a job
	// by name (sync strips identities); a sub-workflow step names it in
	// "workflow". The text test is a filter; the graph decides.
	rows, err := tx.QueryContext(ctx, `SELECT w.uid, w.name, `+owner+`, COALESCE(w.source_path, ''), w.steps
		  FROM workflows w
		 WHERE w.source = 'git' AND w.deleted_at IS NULL AND `+owner+` = ? AND instr(w.steps, ?) > 0`,
		d.owner, `"`+d.name+`"`)
	if err != nil {
		return err
	}
	type cand struct {
		ref   Ref
		steps string
	}
	var git []cand
	for rows.Next() {
		var c cand
		if err := rows.Scan(&c.ref.UID, &c.ref.Name, &c.ref.Agency, &c.ref.Path, &c.steps); err != nil {
			rows.Close()
			return err
		}
		git = append(git, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range git {
		if graphNames(c.steps, req.Kind, d.name) {
			rep.GitSteps = append(rep.GitSteps, c.ref)
		}
	}

	// Git definitions of the agency with a reaction watching the old name.
	ownerOf := agencyid.DefinitionOf("r.owner_uid", "r.owner_kind")
	rows, err = tx.QueryContext(ctx, `SELECT DISTINCT r.owner_uid, r.owner_name, COALESCE(NULLIF(`+ownerOf+`, ''), 'global'),
		       COALESCE((SELECT source_path FROM jobs WHERE uid = r.owner_uid), (SELECT source_path FROM workflows WHERE uid = r.owner_uid), '')
		  FROM reactions r
		 WHERE r.owner_source = 'git' AND r.on_kind = ? AND r.on_name = ?
		   AND COALESCE(NULLIF(`+ownerOf+`, ''), 'global') = ?`, req.Kind, d.name, d.owner)
	if err != nil {
		return err
	}
	for rows.Next() {
		var ref Ref
		if err := rows.Scan(&ref.UID, &ref.Name, &ref.Agency, &ref.Path); err != nil {
			rows.Close()
			return err
		}
		rep.GitReactions = append(rep.GitReactions, ref)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	// App workflows of the agency with a step by name only that names the new
	// name: once the definition holds it, such a step finds it.
	if req.Kind == "job" {
		rows, err = tx.QueryContext(ctx, `SELECT w.uid, w.name, `+owner+`, w.steps FROM workflows w
			 WHERE w.source = 'cronomicon' AND w.deleted_at IS NULL AND `+owner+` = ? AND instr(w.steps, ?) > 0`,
			d.owner, `"`+req.NewName+`"`)
		if err != nil {
			return err
		}
		var app []cand
		for rows.Next() {
			var c cand
			if err := rows.Scan(&c.ref.UID, &c.ref.Name, &c.ref.Agency, &c.steps); err != nil {
				rows.Close()
				return err
			}
			app = append(app, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, c := range app {
			if unpinnedJobStep(c.steps, req.NewName) {
				rep.NameOnlySteps = append(rep.NameOnlySteps, c.ref)
			}
		}
	}
	// Git workflows of the agency whose steps name the new name: a Git step
	// is by name only, so once the definition holds it, the step runs it.
	rows, err = tx.QueryContext(ctx, `SELECT w.uid, w.name, `+owner+`, COALESCE(w.source_path, ''), w.steps
		  FROM workflows w
		 WHERE w.source = 'git' AND w.deleted_at IS NULL AND `+owner+` = ? AND instr(w.steps, ?) > 0`,
		d.owner, `"`+req.NewName+`"`)
	if err != nil {
		return err
	}
	var gitNew []cand
	for rows.Next() {
		var c cand
		if err := rows.Scan(&c.ref.UID, &c.ref.Name, &c.ref.Agency, &c.ref.Path, &c.steps); err != nil {
			rows.Close()
			return err
		}
		gitNew = append(gitNew, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range gitNew {
		if graphNames(c.steps, req.Kind, req.NewName) {
			rep.NameOnlySteps = append(rep.NameOnlySteps, c.ref)
		}
	}
	table := "jobs"
	defOwner := agencyid.JobOwnerSQL("d")
	alias := "d"
	if req.Kind == "workflow" {
		table, defOwner, alias = "workflows", agencyid.WorkflowOwnerSQL, "w"
	}
	rows, err = tx.QueryContext(ctx, `SELECT DISTINCT `+alias+`.uid, `+alias+`.name, `+defOwner+` FROM `+table+` `+alias+`
		  JOIN definition_former_names f ON f.kind = ? AND f.uid = `+alias+`.uid AND f.name = ?
		 WHERE `+alias+`.deleted_at IS NULL AND `+alias+`.uid <> ? AND `+defOwner+` = ?`, req.Kind, req.NewName, req.UID, d.owner)
	if err != nil {
		return err
	}
	for rows.Next() {
		var ref Ref
		if err := rows.Scan(&ref.UID, &ref.Name, &ref.Agency); err != nil {
			rows.Close()
			return err
		}
		rep.TakesFormerNameOf = append(rep.TakesFormerNameOf, ref)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	return tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM reactions r
		 WHERE r.on_kind = ? AND r.on_name = ? AND COALESCE(r.on_uid, '') = ''
		   AND COALESCE(NULLIF(`+ownerOf+`, ''), 'global') = ?`, req.Kind, req.NewName, d.owner).Scan(&rep.UnpinnedWatchers)
}

// graphNames reports whether a Git graph has a step that names name: a job
// step by its name, or a sub-workflow step by the workflow it runs.
func graphNames(raw, kind, name string) bool {
	steps, err := parse(raw)
	if err != nil {
		return false
	}
	found := false
	walkTyped(steps, func(s stepT) {
		switch {
		case kind == "job" && stepKind(s) == "job" && s.Name == name:
			found = true
		case kind == "workflow" && stepKind(s) == "workflow" && s.Workflow == name:
			found = true
		}
	})
	return found
}

// unpinnedJobStep reports whether an app graph has a job step by name only
// that names name.
func unpinnedJobStep(raw, name string) bool {
	steps, err := parse(raw)
	if err != nil {
		return false
	}
	found := false
	walkTyped(steps, func(s stepT) {
		if stepKind(s) == "job" && s.JobUID == "" && s.Name == name {
			found = true
		}
	})
	return found
}

// FormerNames lists a definition's former names, most recent first.
func FormerNames(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, kind, uid string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT name FROM definition_former_names WHERE kind = ? AND uid = ? ORDER BY renamed_at DESC, rowid DESC`, kind, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	seen := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		if !seen[strings.ToLower(n)] {
			seen[strings.ToLower(n)] = true
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/repoid"
	"github.com/ResetSmith/cronomicon/internal/runref"
	"github.com/ResetSmith/cronomicon/internal/timetext"
)

// Sub-workflows: a workflow as a step of another workflow (SW,
// the prod-features plan §6).
//
// # What the child IS
//
// A real workflow run — its own workflow_runs row, its own walk, its own
// History entry — linked to the parent by parent_workflow_run_id and the
// parent step's node id. Deliberately not an inlined expansion of the child's
// steps into the parent's graph: an inlined child would lose its own identity,
// its own snapshot, and its own cancellability, and "which workflow failed"
// would stop having an answer.
//
// # The inheritance table (PF-Q12)
//
// Every run-context dimension either crosses the boundary or does not, and each
// choice is stated rather than left to fall out of the code:
//
//	env            EXPLICIT ONLY. The step's `inputs` map parent values into the
//	               child, exactly as they map into a job step. The parent's
//	               env_json does NOT flow implicitly — ambient inheritance
//	               across a reusable component is how a sub-workflow starts
//	               behaving differently depending on who called it.
//	scope          The child resolves its own, from its own steps' jobs. A
//	               workflow has no scope of its own to inherit.
//	actor          INHERITED. The person who triggered the parent is
//	               accountable for everything it caused; a child attributed to
//	               "system" would break that chain.
//	trigger kind   'workflow' on the child, which is what 950 added.
//	concurrency    The child's own steps' jobs apply their own policies. The
//	               parent holds NO key across the boundary — a parent that held
//	               one would serialize every workflow sharing a sub-workflow,
//	               which is the opposite of reuse.
//	calendar       NOT re-evaluated. CAL's veto is a SCHEDULE concept applied
//	               before a scheduled fire; a sub-workflow step is not a fire,
//	               it is the parent already running. Vetoing mid-descent would
//	               half-run the parent, which §2.6 already rejected for a
//	               workflow's own step jobs.
//	retries        The STEP's, applied to the child run as a unit: a failed
//	               child is re-triggered whole. Its internal steps' own retries
//	               have already been exhausted inside it. Not re-triggered
//	               once a person stopped something in it (2.7.3).
//	cancel         PROPAGATES parent → child, recursively (see CancelTree).
//	reaction depth INHERITED unchanged, like a job step's — the hop was the
//	               reaction that started the parent.
//	workflow depth PARENT + 1, and never reset. The reaction-depth comment in
//	               engine.go records what resetting a depth counter on a child
//	               did last time: a cycle that ran forever.

// runWorkflowStep runs a child workflow as one step, applying the step's
// retries to the child run as a unit (the inheritance table's `retries` row).
//
// It mirrors runStep's shape deliberately: first attempt, then up to `retries`
// fresh child runs after the effective backoff, each its own workflow_runs row
// so every attempt stays visible in History. A workflow step has no jobDef to
// inherit from, so the values are the step's own.
func (e *Engine) runWorkflowStep(
	ctx context.Context,
	parentTraceID, parentName string,
	step Step,
	actor string,
	inputEnv map[string]string,
) (string, string, map[string]string) {
	retries, backoff, _ := effectiveRetry(step, jobDef{})
	status, childID := e.runChildWorkflowOnce(ctx, parentTraceID, parentName, step, actor, inputEnv)
	for attempt := 1; attempt <= retries && status == "danger" && !e.stoppedByAPerson(ctx, childID); attempt++ {
		if ctx.Err() != nil {
			break
		}
		if backoff > 0 {
			t := time.NewTimer(time.Duration(backoff) * time.Second)
			select {
			case <-ctx.Done():
				t.Stop()
				return status, childID, e.childOutputs(ctx, childID)
			case <-t.C:
			}
		}
		e.log.Info("workflow: retrying sub-workflow step",
			"parent", parentName, "child", step.Workflow, "attempt", attempt, "of", retries)
		status, childID = e.runChildWorkflowOnce(ctx, parentTraceID, parentName, step, actor, inputEnv)
	}
	return status, childID, e.childOutputs(ctx, childID)
}

// childOutputs re-exports a finished child run's outputs to the parent, so a
// sub-workflow step can feed {fromStep} inputs and output_match branches like
// any other step.
//
// The child's own step runs each capture their outputs; they are merged in
// completion order, so a later step's key wins over an earlier one's. That
// merge is the "declared names" rule in the simplest form the data supports:
// the child's outputs ARE its steps' outputs, addressed by the names the child
// already gave them. Nested grandchildren do not flow up — each boundary
// re-exports only what its own steps captured.
func (e *Engine) childOutputs(ctx context.Context, childTraceID string) map[string]string {
	if childTraceID == "" {
		return nil
	}
	rows, err := e.db.QueryContext(ctx, `
		SELECT outputs_json FROM runs
		 WHERE workflow_run_id = ? AND outputs_json IS NOT NULL AND outputs_json != ''
		 ORDER BY COALESCE(completed_at, created_at)`, childTraceID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out map[string]string
	for rows.Next() {
		var js string
		if rows.Scan(&js) != nil {
			continue
		}
		m := map[string]string{}
		if json.Unmarshal([]byte(js), &m) != nil {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		maps.Copy(out, m)
	}
	return out
}

// runChildWorkflowOnce triggers a child workflow and waits for it, returning
// the attempt's terminal status and the child's trace id.
//
// The wait is DB-polled rather than in-memory: the child may be walked by a
// different engine instance (the API's and the scheduler's are separate
// objects), which is the same reason runCancelled reads a flag instead of a
// channel.
func (e *Engine) runChildWorkflowOnce(
	ctx context.Context,
	parentTraceID, parentName string,
	step Step,
	actor string,
	inputEnv map[string]string,
) (string, string) {
	childName := strings.TrimSpace(step.Workflow)
	nodeID := step.NodeID

	depth, reactionDepth, parentSource := e.parentContext(ctx, parentTraceID)
	childDepth := depth + 1
	if DepthExceeded(childDepth) {
		// The runtime backstop. Authoring-time cycle detection catches the
		// static case, but dual-source means the graph can change between
		// authoring and fire — and a cycle closed through a workflow edited
		// after its parent was validated reaches exactly here.
		e.log.Error("workflow: sub-workflow nesting ceiling reached; refusing to descend",
			"parent", parentName, "child", childName, "depth", childDepth, "max", MaxWorkflowDepth)
		return "danger", e.recordRefusedChild(ctx, parentTraceID, nodeID, childName, actor, parentSource, childDepth,
			fmt.Sprintf("Refused: sub-workflow nesting would reach depth %d (max %d)", childDepth, MaxWorkflowDepth), true)
	}

	// The parent's home (GR-16): where a Git parent's sub-workflow is looked
	// up first, by the workflow the parent RUN was started for.
	var parentWorkflow int64
	_ = e.db.QueryRowContext(ctx, `SELECT COALESCE(workflow_id, 0) FROM workflow_runs WHERE id = ?`, parentTraceID).Scan(&parentWorkflow)
	src, steps, wfID, _, ok := e.loadChildWorkflow(ctx, WorkflowRef{Name: childName, UID: strings.TrimSpace(step.WorkflowUID)},
		parentSource, e.Home(ctx, parentWorkflow))
	if !ok {
		e.log.Error("workflow: sub-workflow not found", "parent", parentName, "child", childName)
		return "danger", e.recordRefusedChild(ctx, parentTraceID, nodeID, childName, actor, parentSource, childDepth,
			"Refused: the referenced workflow does not exist or is disabled", true)
	}
	// A workflow's sub-workflows are its agency's (§0a, IN-8). What spans at
	// an upgrade (a parent built in the app before §0a) fails this step here.
	if parentWorkflow != 0 {
		same, serr := e.sameAgency(ctx, parentWorkflow, wfID)
		if serr != nil {
			e.log.Error("workflow: compare the sub-workflow's agency with its parent's", "parent", parentName, "child", childName, "err", serr)
			return "danger", ""
		}
		if !same {
			e.log.Warn("workflow: sub-workflow is another agency's", "parent", parentName, "child", childName)
			return "danger", e.recordRefusedChild(ctx, parentTraceID, nodeID, childName, actor, parentSource, childDepth, ReasonChildOtherAgency, false)
		}
	}

	// Only the step's explicit inputs cross the boundary — see the table above.
	var envJSON string
	if len(inputEnv) > 0 {
		if b, err := json.Marshal(inputEnv); err == nil {
			envJSON = string(b)
		}
	}

	res, err := e.Trigger(ctx, TriggerParams{
		WorkflowName:        childName,
		WorkflowSource:      src,
		WorkflowID:          wfID,
		Steps:               steps,
		TriggeredBy:         actor,
		TriggerKind:         "workflow",
		EnvJSON:             envJSON,
		ReactionDepth:       reactionDepth,
		ParentWorkflowRunID: parentTraceID,
		ParentNodeID:        nodeID,
		WorkflowDepth:       childDepth,
	})
	if err != nil {
		e.log.Error("workflow: trigger sub-workflow", "parent", parentName, "child", childName, "err", err)
		return "danger", ""
	}

	status := e.waitForWorkflowRun(ctx, res.TraceID)
	return status, res.TraceID
}

// ReasonChildOtherAgency is the stored reason of a sub-workflow step whose
// child is another agency's workflow.
const ReasonChildOtherAgency = "Refused: the referenced workflow is another agency's: a workflow runs its own agency's workflows only"

// sameAgency reports whether two workflows, by rowid, are one agency's (a Git
// workflow's repository's, the owner of one built in the app). One whose
// agency cannot be told (a Git workflow whose repository is gone) is no
// agency's, and matches nothing.
func (e *Engine) sameAgency(ctx context.Context, a, b int64) (bool, error) {
	var same bool
	err := e.db.QueryRowContext(ctx, `
		SELECT COALESCE((SELECT `+runref.WorkflowAgencySQL+` FROM workflows w WHERE w.rowid = ?1)
		              = (SELECT `+runref.WorkflowAgencySQL+` FROM workflows w WHERE w.rowid = ?2), 0)`, a, b).Scan(&same)
	return same, err
}

// parentContext reads the depths and source the child inherits from.
func (e *Engine) parentContext(ctx context.Context, parentTraceID string) (workflowDepth, reactionDepth int, source string) {
	var src sql.NullString
	_ = e.db.QueryRowContext(ctx,
		`SELECT COALESCE(workflow_depth,0), COALESCE(reaction_depth,0), workflow_source
		   FROM workflow_runs WHERE id = ?`, parentTraceID).Scan(&workflowDepth, &reactionDepth, &src)
	if src.String == "" {
		return workflowDepth, reactionDepth, "git"
	}
	return workflowDepth, reactionDepth, src.String
}

// loadChildWorkflow resolves the referenced workflow. A binned or disabled
// workflow does not resolve — a sub-workflow step must not be a way to run
// something the catalog says is off — and, as for a job since FX-A1, the
// child a step names is not REPLACED by another of its name when it is off:
// the step fails (2.4.0, present defect 50; until then the lookup skipped the
// rows that were off, so binning one agency's child made its parent run
// ANOTHER agency's workflow of the name, on that agency's hosts).
//
// A step that pins its child (WorkflowRef.UID; every save of a workflow built
// in the app writes it) resolves by that identity alone.
//
// Otherwise by name. home is the PARENT's (Engine.Home). A parent with a home
// looks in its agency's two places at once (2.6.0 DS-4): its repository's
// workflow of the name (§0a, IN-8; one that is off fails the step) or its
// agency's live one built in the app; a name is one definition per agency, so
// only one can answer. A parent with no home has no agency, and keeps the
// order, the parent's source first: a child built in the app only when ONE
// workflow built in the app holds the name, as a step's job is refused when
// several do; and a Git child of Global's repository, the only one such a
// parent can have meant. childHome is where the child's own names are then
// looked up: a Git child's repository, an in-app child's agency.
//
// Whatever is found here runs only when it is the parent's agency's: the
// caller refuses a child of another agency (§0a, IN-8).
func (e *Engine) loadChildWorkflow(ctx context.Context, ref WorkflowRef, parentSource, home string) (source string, steps []Step, wfID int64, childHome string, ok bool) {
	name := ref.Name
	if ref.UID != "" {
		var raw, src, owner string
		var rowid int64
		var repo sql.NullString
		var off bool
		if err := e.db.QueryRowContext(ctx, `
			SELECT rowid, steps, source, repo_id, enabled = 0 OR deleted_at IS NOT NULL,
			       `+agencyid.Owner("owner_agency")+` FROM workflows WHERE uid = ?`,
			ref.UID).Scan(&rowid, &raw, &src, &repo, &off, &owner); err != nil || off {
			return "", nil, 0, "", false
		}
		parsed, perr := ParseSteps(raw)
		if perr != nil {
			e.log.Error("workflow: sub-workflow has unparseable steps", "child", name, "uid", ref.UID, "err", perr)
			return "", nil, 0, "", false
		}
		if src == "git" {
			childHome = repoid.Global
			if repo.Valid && repo.String != "" {
				childHome = repo.String
			}
		} else {
			childHome = AgencyHome(owner) // C11, defect 79 (Home)
		}
		return src, parsed, rowid, childHome, true
	}
	// 2.6.0 DS-4: a parent with a home looks in its agency's two places, the
	// home's repository and the workflows built in the app by its agency, with
	// no order between them: a name is one definition per agency across both
	// (DS-3), so only one of them can answer. What each place answers is as
	// before. The repository's own workflow of the name, and no other's (§0a,
	// IN-8): one that may not run fails the step, as a step whose job is
	// disabled does. The agency's workflow built in the app: a live one (one
	// in the recycle bin or disabled is passed over, as it always was here).
	// Both answering, which the start guard and every writer prevent, fails
	// the step rather than choosing.
	if home != "" {
		var gitRaw, appRaw string
		var gitRow, appRow int64
		var gitRepo, appRepo sql.NullString
		var gitOff bool
		cond, arg := homeRepoSQL(home)
		gitErr := e.db.QueryRowContext(ctx, `
			SELECT rowid, steps, repo_id, enabled = 0 OR deleted_at IS NOT NULL FROM workflows
			 WHERE name = ? AND source = 'git' AND `+cond,
			name, arg).Scan(&gitRow, &gitRaw, &gitRepo, &gitOff)
		appErr := e.db.QueryRowContext(ctx, `
			SELECT rowid, steps, repo_id FROM workflows
			 WHERE name = ? AND source = 'cronomicon' AND enabled = 1 AND deleted_at IS NULL
			   AND owner_agency = ?
			 ORDER BY rowid LIMIT 1`,
			name, e.agencyOfHome(ctx, home)).Scan(&appRow, &appRaw, &appRepo)
		// Whether the agency holds the name in the app at all, in any state: a
		// binned or disabled one is passed over here, but it holds the name
		// (question 274), so beside a file of the name it is the forbidden
		// pair and is refused like a live one.
		var appHeld int
		_ = e.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM workflows WHERE name = ? AND source = 'cronomicon' AND owner_agency = ?`,
			name, e.agencyOfHome(ctx, home)).Scan(&appHeld)
		switch {
		case gitErr == nil && appHeld > 0:
			e.log.Error("workflow: two sub-workflows of one agency hold a name; the step fails", "child", name)
			return "", nil, 0, "", false
		case gitErr == nil && gitOff:
			return "", nil, 0, "", false
		case gitErr == nil:
			return e.childFound(ctx, name, "git", gitRaw, gitRow, gitRepo)
		case appErr == nil:
			return e.childFound(ctx, name, "cronomicon", appRaw, appRow, appRepo)
		}
		return "", nil, 0, "", false
	}
	// With no home there is no agency: a name may be held by two agencies'
	// workflows, one in each source, and the order stays, as a choice between
	// agencies (DS-4 deletes the order within one agency only): the parent's
	// own source first, then Git. A parent that names no source looks in Git
	// alone, as it always did here.
	order := []string{parentSource, "git"}
	if parentSource == "git" {
		order = []string{"git", "cronomicon"}
	}
	for _, src := range order {
		var raw string
		var rowid int64
		var repo sql.NullString
		err := sql.ErrNoRows
		if src == "cronomicon" {
			// Unpinned, among the workflows built in the app: the one that
			// holds the name, in any state. Several (two agencies' of one
			// name) is ambiguous and fails the step, as a step's job does; one
			// that is binned or disabled fails it too, and is not replaced.
			var n int
			var off bool
			if qerr := e.db.QueryRowContext(ctx, `
				SELECT COUNT(*), COALESCE(MAX(enabled = 0 OR deleted_at IS NOT NULL), 0), COALESCE(MIN(rowid), 0)
				  FROM workflows WHERE name = ? AND source = 'cronomicon'`, name).Scan(&n, &off, &rowid); qerr != nil {
				err = qerr
			} else if n > 1 || (n == 1 && off) {
				return "", nil, 0, "", false
			} else if n == 1 {
				err = e.db.QueryRowContext(ctx, `SELECT steps, repo_id FROM workflows WHERE rowid = ?`, rowid).Scan(&raw, &repo)
			}
		} else {
			// Unpinned, among the Git workflows: Global's repository's, the
			// only one a parent with no home can have meant; and as above, one
			// that is off fails the step rather than being replaced.
			var off bool
			err = e.db.QueryRowContext(ctx, `
				SELECT rowid, steps, repo_id, enabled = 0 OR deleted_at IS NOT NULL FROM workflows
				 WHERE name = ? AND source = 'git' AND COALESCE(repo_id, ?) = ?`,
				name, repoid.Global, repoid.Global).Scan(&rowid, &raw, &repo, &off)
			if err == nil && off {
				return "", nil, 0, "", false
			}
		}
		if err != nil {
			continue
		}
		if source, steps, wfID, childHome, ok := e.childFound(ctx, name, src, raw, rowid, repo); ok {
			return source, steps, wfID, childHome, true
		}
	}
	return "", nil, 0, "", false
}

// childFound is a sub-workflow found by name: its parsed steps and its home (a
// Git child's repository, Global's when it records none; a child built in the
// app is at home in its owner agency, Home, C11 defect 79). Unparseable steps
// are logged and not found.
func (e *Engine) childFound(ctx context.Context, name, src, raw string, rowid int64, repo sql.NullString) (string, []Step, int64, string, bool) {
	parsed, perr := ParseSteps(raw)
	if perr != nil {
		e.log.Error("workflow: sub-workflow has unparseable steps", "child", name, "source", src, "err", perr)
		return "", nil, 0, "", false
	}
	childHome := ""
	if src == "git" {
		childHome = repoid.Global
		if repo.Valid && repo.String != "" {
			childHome = repo.String
		}
	} else {
		owner := agencyid.Global
		_ = e.db.QueryRowContext(ctx, `SELECT `+agencyid.Owner("owner_agency")+` FROM workflows WHERE rowid = ?`,
			rowid).Scan(&owner)
		childHome = AgencyHome(owner)
	}
	return src, parsed, rowid, childHome, true
}

// waitForWorkflowRun polls a child workflow run to terminal.
//
// The parent's ctx cancellation returns "danger" promptly, which is what makes
// a parent cancel stop waiting on a child it has just cancelled.
func (e *Engine) waitForWorkflowRun(ctx context.Context, traceID string) string {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return "danger"
		case <-ticker.C:
			var status string
			var cancelled int
			err := e.db.QueryRowContext(ctx,
				`SELECT status, cancelled FROM workflow_runs WHERE id = ?`, traceID).Scan(&status, &cancelled)
			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return "danger"
				}
				continue
			}
			if cancelled == 1 {
				return "danger"
			}
			switch status {
			case "success", "warning":
				return "success"
			case "failure", "killed":
				return "danger"
			case "skipped":
				return "skipped"
			}
		}
	}
}

// recordRefusedChild leaves a terminal workflow_runs row for a descent that was
// refused before it started.
//
// Without it a depth-ceiling refusal or a dangling reference would show as a
// parent that simply failed, with the reason living only in a log line — the
// invisible-failure shape this codebase keeps having to fix. The row is the
// child's, so History renders the refusal where the child would have been.
//
// A child refused for being ANOTHER agency's is recorded by its name only
// (identified false): no workflow of that agency is stamped on the parent's
// run (2.4.2, present defect 58; it was its uid by the name).
//
// It answers the row's id, by which the walk says on the parent why it stopped
// (noteHalt).
func (e *Engine) recordRefusedChild(ctx context.Context, parentTraceID, nodeID, childName, actor, source string, depth int, reason string, identified bool) string {
	if childName == "" {
		return ""
	}
	id := nodeIDOrNew(nodeID)
	lookup := childName
	if !identified {
		lookup = ""
	}
	now := timetext.Now()
	if _, err := e.db.ExecContext(ctx, `
		INSERT INTO workflow_runs
			(id, workflow_name, workflow_source, status, queued_reason, triggered_by, trigger_kind,
			 parent_workflow_run_id, parent_node_id, workflow_depth,
			 started_at, completed_at, created_at, workflow_uid, agency_id)
		VALUES (?, ?, ?, 'skipped', ?, ?, 'workflow', ?, ?, ?, ?, ?, ?,
			-- A child that was refused was not resolved to a row: the name's uid
			-- when one workflow holds it, and none when two do (present defect 34).
			(SELECT CASE WHEN COUNT(*) = 1 THEN MAX(uid) END FROM workflows WHERE name = ? AND source = ?),
			-- Its parent's agency (C1, CF-6): it may be another agency's on
			-- purpose, and is recorded by name only (present defect 58).
			(SELECT p.agency_id FROM workflow_runs p WHERE p.id = ?))`,
		id, childName, source, reason, actor,
		nullStr(parentTraceID), nullStr(nodeID), depth, now, now, now,
		lookup, source, nullStr(parentTraceID)); err != nil {
		e.log.Error("workflow: record refused sub-workflow", "child", childName, "err", err)
	}
	return id
}

// CancelTree soft-cancels a workflow run and every descendant.
//
// Cancel propagation is depth-first over parent_workflow_run_id. It has to be
// explicit: a child is its own workflow run with its own walk goroutine, so
// cancelling the parent stops the parent's WAIT but would otherwise leave the
// child running to completion, doing work nobody is waiting for any more.
func (e *Engine) CancelTree(ctx context.Context, wfTraceID string) bool {
	cancelled := e.Cancel(ctx, wfTraceID)
	for _, child := range e.childWorkflowRuns(ctx, wfTraceID) {
		// Depth-first, and unconditional: a child may still be running even when
		// the parent has already finished (it should not be, but a crashed parent
		// leaves exactly that). The recursion terminates because
		// MaxWorkflowDepth bounds the tree.
		e.CancelTree(ctx, child)
	}
	return cancelled
}

// DescendantRunAgencyScopes returns the distinct scopes of the job runs that
// belong to the sub-workflow runs UNDER a workflow run, everything CancelTree
// would stop beyond the addressed run's own children (GC-10), each with its
// owner, the agency the scope is looked for in (I2), from the run's snapshot.
// An unbound run yields an empty scope.
func (e *Engine) DescendantRunAgencyScopes(ctx context.Context, wfTraceID string) ([]AgencyScope, error) {
	rows, err := e.db.QueryContext(ctx, `
		WITH RECURSIVE tree(id) AS (
			SELECT id FROM workflow_runs WHERE parent_workflow_run_id = ?
			UNION
			SELECT w.id FROM workflow_runs w JOIN tree t ON w.parent_workflow_run_id = t.id
		)
		SELECT DISTINCT COALESCE(r.scope,''), `+agencyid.RunScopeOwnerSQL("r.agencies_json")+`
		  FROM runs r JOIN tree t ON r.workflow_run_id = t.id`,
		wfTraceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgencyScope
	for rows.Next() {
		var p AgencyScope
		if err := rows.Scan(&p.Scope, &p.Agency); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// childWorkflowRuns returns the ids of a run's direct sub-workflow runs.
func (e *Engine) childWorkflowRuns(ctx context.Context, parentTraceID string) []string {
	rows, err := e.db.QueryContext(ctx,
		`SELECT id FROM workflow_runs WHERE parent_workflow_run_id = ?`, parentTraceID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			out = append(out, id)
		}
	}
	return out
}

func nodeIDOrNew(nodeID string) string {
	if nodeID != "" {
		return nodeID
	}
	return db.NewTraceID()
}

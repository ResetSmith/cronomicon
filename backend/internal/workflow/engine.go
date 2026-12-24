// Package workflow implements the workflow execution engine.
//
// A workflow run is created by inserting a workflow_runs row, then walking the
// step graph (flattenSteps / evaluateCondition / branching from the prototype).
// Each step becomes a child runs row with workflow_run_id set (S3 FK).  B4
// transitions child runs queued→running→terminal; the engine monitors child
// run status to advance branches and compute workflow completion.
//
// Workflow-start is emitted at trigger time; workflow-end is emitted when all
// non-skipped child runs reach a terminal status.  B5 owns these emissions;
// B4 owns run-start and run-end for normally-dispatched runs.
package workflow

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/auditlog"
	"github.com/ResetSmith/cronomicon/internal/cronutil"
	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/envmerge"
	"github.com/ResetSmith/cronomicon/internal/envref"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/notify"
	"github.com/ResetSmith/cronomicon/internal/repoid"
	"github.com/ResetSmith/cronomicon/internal/runreason"
	"github.com/ResetSmith/cronomicon/internal/runref"
	"github.com/ResetSmith/cronomicon/internal/scheduler"
	"github.com/ResetSmith/cronomicon/internal/timetext"
)

// ─── Step types (mirrors prototype's workflow steps) ─────────────────────────

// Step is one element in a workflow's steps array.
type Step struct {
	Type  string `json:"type"` // job | parallel | branch | sequence | workflow
	Name  string `json:"name,omitempty"`
	Label string `json:"label,omitempty"`
	// Source is the step's jobSource, git|cronomicon: a statement that must hold
	// (2.6.0, question 276): only a job of that source answers the step; empty
	// ⇒ either. One exception, kept from before 2.6.0 (collectStepRefs): two
	// name-only steps of one graph that name the same job are one reference,
	// the last one's jobSource winning for both.
	Source string `json:"jobSource,omitempty"`
	// JobUID pins the step to ONE job by its permanent identity (R2F-2). Since
	// R2-5 a name may belong to two departments' jobs, and a name-only step whose
	// name is ambiguous REFUSES at run time — correct, but it makes a legal
	// catalog state unbuildable. Setting this resolves the step in one indexed
	// lookup, with no search by name: an explicit identity needs no
	// fallback, and a dangling one refuses rather than falling back to a
	// same-named job (the RX purge-recreate semantics — a new identity is a new
	// job on purpose).
	//
	// Name and JobUID travel TOGETHER: the name stays the human-readable identity
	// everywhere (History, the results map, {fromStep}, YAML round-trips) and the
	// uid is what resolves. Compose refuses a pair that disagrees, or the display
	// would lie about what runs. Every git-synced graph is name-only forever
	// (names are the law in git — see the yaml validator's warning). A graph
	// built in the app carries it on every step that names one job of its
	// agency: the editors write it, a save fills it in for a step sent by name,
	// and the first start of 2.6.0 did for the graphs stored before (DS3a,
	// DS-10; pin.go). A step still by name there is one whose name found no
	// job to pin to.
	JobUID    string              `json:"jobUid,omitempty"`
	Inputs    map[string]InputRef `json:"inputs,omitempty"` // A12: env KEY ← an upstream step's captured output
	Jobs      []Step              `json:"jobs,omitempty"`   // present when type=parallel: the concurrent arms (leaf jobs or sequences, PS-1)
	Steps     []Step              `json:"steps,omitempty"`  // present when type=sequence: an ordered serial chain (PS-1)
	Pass      *Branch             `json:"pass,omitempty"`
	Fail      *Branch             `json:"fail,omitempty"`
	Condition *Condition          `json:"condition,omitempty"`

	// WB-R1 per-step retry config. Each is a pointer so "unset" (nil) falls back to
	// the job-definition default, while an explicit 0/false overrides it (D3 — step
	// value wins). Retries: re-dispatch a fresh child run on failure up to N times;
	// BackoffSeconds: wait between attempts; ContinueOnError: skip-and-proceed
	// instead of halting when a step still fails after its retries.
	Retries         *int  `json:"retries,omitempty"`
	BackoffSeconds  *int  `json:"backoffSeconds,omitempty"`
	ContinueOnError *bool `json:"continueOnError,omitempty"`

	// Workflow is the referenced workflow's name, present when type=workflow (SW).
	// It is a SEPARATE field from Name rather than reusing it, because a workflow
	// step needs both: Name is its position in the parent's NAME-keyed results
	// map (what {fromStep} addresses), and this is what it runs. Collapsing them
	// would forbid two steps running the same sub-workflow with different inputs.
	Workflow string `json:"workflow,omitempty"`
	// WorkflowUID pins a workflow step to ONE workflow by its identity, as
	// JobUID pins a job step (2.4.0, present defect 50). Two agencies may each
	// hold a workflow of one name, and by the name a step ran whichever the
	// database returned, and, when the parent's own child was binned, the
	// OTHER agency's, on its hosts. A workflow built in the app has it written
	// at every save (the API stamps it among the workflows the saver may
	// compose); a pinned child that is binned, disabled or gone fails the step.
	// A Git workflow's steps carry none: sync strips it, names are the law there.
	WorkflowUID string `json:"workflowUid,omitempty"`

	// NodeID is the per-NODE child-run trace ID (runs.id PK), minted by
	// assignNodeIDs before the walk. Keying run identity by node position rather
	// than job name lets the same job name appear in multiple steps without a PK
	// collision, and gives nested-branch jobs a non-empty id (PP-H8 a/c). Empty on
	// a freshly-parsed definition (omitempty keeps it out of definition reads); the
	// per-run snapshot (WB-D1) serializes it so a run's child runs map back to their
	// graph nodes for grouped rendering (WB-O3).
	NodeID string `json:"id,omitempty"`
}

// InputRef points a step's injected env var at an upstream step's output (A12 /
// Q-F: explicit {fromStep,fromOutput} — never a flat global merge).
type InputRef struct {
	FromStep   string `json:"fromStep"`
	FromOutput string `json:"fromOutput"`
}

// Branch holds a set of steps for the taken/not-taken arm of a branch step.
type Branch struct {
	Steps []Step `json:"steps"`
}

// Condition is the predicate on a branch step.
type Condition struct {
	Type     string `json:"type"` // job_status | output_match
	JobRef   string `json:"jobRef"`
	Field    string `json:"field,omitempty"`
	Operator string `json:"operator,omitempty"`
	Value    string `json:"value,omitempty"`
}

// JobResult carries the terminal outcome of a single job in a workflow run.
type JobResult struct {
	Status  string // success | danger | skipped
	Outputs map[string]string
	TraceID string
}

// ─── Engine ──────────────────────────────────────────────────────────────────

// Engine drives workflow execution.
type Engine struct {
	db  *sql.DB
	log *slog.Logger

	// WB-S2: trace id → walk cancel func, for soft-cancelling an in-flight run.
	// Guarded by mu; entries are added at Trigger and removed when the walk ends.
	mu         sync.Mutex
	cancels    map[string]context.CancelFunc
	shutdownWG *sync.WaitGroup

	// notifier takes the one alert the engine raises: a workflow that failed
	// with no step's own alert to say so (alertStopped). Nil raises none.
	notifier notify.Notifier

	// waitGrace is how long past a job's timeout the walk waits for its step to
	// end (runJob). A field only so that a test need not wait it out.
	waitGrace time.Duration
}

// New creates an Engine.
func New(database *sql.DB, log *slog.Logger) *Engine {
	return &Engine{db: database, log: log, cancels: map[string]context.CancelFunc{}, waitGrace: 60 * time.Second}
}

// WithNotifier gives the engine where to raise its alert. Every engine that
// walks a run needs it: the API's, and the one each firer makes (firers.go).
func (e *Engine) WithNotifier(n notify.Notifier) *Engine {
	e.notifier = n
	return e
}

// TriggerParams holds the inputs for starting a workflow run.
type TriggerParams struct {
	WorkflowName   string
	WorkflowSource string // git | cronomicon (A9); empty ⇒ 'git'. Default source for step job resolution (A11).
	WorkflowID     int64
	Steps          []Step
	Scope          string
	TriggeredBy    string // user email
	TriggerKind    string // manual | scheduled | reaction (empty ⇒ "manual")
	ScheduleName   string // schedule entry that fired (empty ⇒ NULL)
	EnvJSON        string // env snapshot as a JSON string (empty ⇒ NULL); propagated to child runs
	// RX — reaction provenance, set only when a reactor produced this run.
	// ReactionDepth is the chain position (upstream + 1) and is what the depth
	// ceiling reads on the NEXT hop; ReactedToRunID is the durable because-of
	// link. Both live on workflow_runs for the same reason they live on runs:
	// the delivery log that also knows them is retention-pruned.
	ReactionDepth  int
	ReactedToRunID string
	// SW — sub-workflow provenance, set only when a parent workflow step produced
	// this run. WorkflowDepth is INHERITED-PLUS-ONE by the caller, never reset
	// here: engine.go's reaction-depth comment records what resetting a depth
	// counter on the child did last time (a cycle that ran forever).
	ParentWorkflowRunID string
	ParentNodeID        string
	WorkflowDepth       int
}

// LoadForFire finds the workflow a schedule entry or a parked run is for, and
// returns what Trigger needs to start it: its row and its steps.
//
// By uid, which is what the entry and the parked row carry. Until 2.4.0 both
// callers looked the workflow up by source and name, and two agencies may each
// hold a workflow of one name: one agency's schedule ran the other's steps, and
// its own workflow never ran on its schedule (present defect 34).
//
// With no uid (a caller that has none) the name must mean one workflow: when
// two hold it, ErrAmbiguousWorkflow, and nothing is started.
func LoadForFire(ctx context.Context, database *sql.DB, uid, source, name string) (rowid int64, steps []Step, err error) {
	var stepsJSON string
	if uid != "" {
		err = database.QueryRowContext(ctx,
			`SELECT rowid, steps FROM workflows WHERE uid = ?`, uid).Scan(&rowid, &stepsJSON)
	} else {
		var n int
		if cerr := database.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM workflows WHERE source = ? AND name = ?`, source, name).Scan(&n); cerr != nil {
			return 0, nil, cerr
		}
		if n > 1 {
			return 0, nil, ErrAmbiguousWorkflow
		}
		err = database.QueryRowContext(ctx,
			`SELECT rowid, steps FROM workflows WHERE source = ? AND name = ?`, source, name).Scan(&rowid, &stepsJSON)
	}
	if err != nil {
		return 0, nil, err
	}
	steps, err = ParseSteps(stepsJSON)
	if err != nil {
		return 0, nil, fmt.Errorf("parse steps: %w", err)
	}
	return rowid, steps, nil
}

// ErrAmbiguousWorkflow is LoadForFire's refusal to pick between two workflows
// of one name.
var ErrAmbiguousWorkflow = errors.New("two workflows are called this, and the fire does not say which one it is for")

// TriggerResult is returned by Trigger.
type TriggerResult struct {
	TraceID     string
	JobTraceIDs []string
}

// Trigger starts a workflow run:
//  1. Inserts a workflow_runs row.
//  2. Flattens the step graph and mints trace IDs for all jobs.
//  3. Enqueues the first eligible job(s) as runs rows.
//  4. Emits workflow-start activity.
//  5. Launches a monitor goroutine that advances the workflow as child runs complete.
func (e *Engine) Trigger(ctx context.Context, p TriggerParams) (*TriggerResult, error) {
	wfTraceID := db.NewTraceID()
	// Before the row exists, so the startup sweep never sees it without its walk.
	// The walk runs on a context of its own (not the request's), cancellable so
	// that the cancel endpoint (WB-S2) can stop in-flight waits and further
	// dispatch, and the 24-hour reaper with it (reconcileWorkflowOrphan).
	bgCtx, cancel := context.WithCancel(context.Background())
	liveWalks.Store(wfTraceID, cancel)
	walking := false
	defer func() {
		if !walking {
			cancel()
			liveWalks.Delete(wfTraceID)
		}
	}()
	now := timetext.Now()
	wfSource := p.WorkflowSource
	if wfSource == "" {
		wfSource = "git"
	}

	// Mint one trace ID per JOB NODE (per step position, recursing into nested
	// branches + parallel) so duplicate job names and nested-branch jobs each get
	// a unique runs.id PK (PP-H8 a/c). The results map below stays NAME-keyed —
	// branch conditions and A12 inputs address upstream steps by name.
	assignNodeIDs(p.Steps)
	nodes := flattenJobNodes(p.Steps)
	jobTraceIDs := make([]string, 0, len(nodes))
	for _, n := range nodes {
		jobTraceIDs = append(jobTraceIDs, n.NodeID)
	}

	// WB-D1 — capture the step graph as it ran (with the node IDs just minted) so
	// History can render this run's structure even after the definition is edited,
	// and the run-detail serializer can map child runs back to their graph nodes for
	// grouped parallel/branch rendering (WB-O3). steps_hash is a cheap change-detector.
	snapshot, snapshotHash := snapshotSteps(p.Steps)

	// Insert workflow_runs. trigger_kind defaults to "manual" (HTTP path); the
	// scheduler passes "scheduled" plus the entry name and env snapshot.
	triggerKind := p.TriggerKind
	if triggerKind == "" {
		triggerKind = "manual"
	}
	_, err := e.db.ExecContext(ctx, `
		INSERT INTO workflow_runs
			(id, workflow_id, workflow_name, workflow_source, status, triggered_by, trigger_kind,
			 schedule_name, env_json, steps_snapshot, steps_hash,
			 reaction_depth, reacted_to_run_id,
			 parent_workflow_run_id, parent_node_id, workflow_depth,
			 started_at, created_at, workflow_uid)
		VALUES (?, ?, ?, ?, 'running', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,
			-- The uid of the row that is being run (WorkflowID), not of whichever
			-- workflow the name finds: two agencies may each hold a workflow of one
			-- name, and until 2.4.0 a run of one could be stamped as the other's
			-- (present defect 34), which is also whose reactions it then fired. A
			-- caller that passes no row gets the name's uid when one workflow holds
			-- it, and none when two do.
			COALESCE((SELECT uid FROM workflows WHERE rowid = ?),
			         (SELECT CASE WHEN COUNT(*) = 1 THEN MAX(uid) END FROM workflows WHERE name = ? AND source = ?)))
	`, wfTraceID, p.WorkflowID, p.WorkflowName, wfSource, p.TriggeredBy, triggerKind,
		nullStr(p.ScheduleName), nullStr(p.EnvJSON), nullStr(snapshot), nullStr(snapshotHash),
		p.ReactionDepth, nullStr(p.ReactedToRunID),
		nullStr(p.ParentWorkflowRunID), nullStr(p.ParentNodeID), p.WorkflowDepth,
		now, now,
		p.WorkflowID, p.WorkflowName, wfSource)
	if err != nil {
		return nil, fmt.Errorf("insert workflow_run: %w", err)
	}

	// Emit workflow-start activity.
	if err := EmitActivity(ctx, e.db, ActivityParams{
		Kind:         "workflow-start",
		Actor:        p.TriggeredBy,
		WorkflowName: p.WorkflowName,
		WorkflowID:   p.WorkflowID,
		TraceID:      wfTraceID,
		Scope:        p.Scope,
	}); err != nil {
		e.log.Error("workflow: emit workflow-start", "err", err)
	}

	// Look up job definitions for run_type/scope/source (resolveJobDef: the
	// pinned uid, else the name in the workflow's agency).
	jobDefs, err := e.lookupJobDefs(ctx, p.Steps, wfSource, e.Home(ctx, p.WorkflowID))
	if err != nil {
		return nil, fmt.Errorf("look up job defs: %w", err)
	}

	// Start the walk in a goroutine — the trigger returns immediately. The cancel
	// func is registered for the run's lifetime and cleaned up when it ends.
	walking = true
	go func() {
		defer liveWalks.Delete(wfTraceID)
		e.registerCancel(wfTraceID, cancel)
		defer e.unregisterCancel(wfTraceID)
		defer cancel()
		e.runWorkflow(bgCtx, wfTraceID, p.WorkflowName, p.WorkflowID, p.Steps, p.Scope, p.TriggeredBy, jobDefs)
	}()

	return &TriggerResult{
		TraceID:     wfTraceID,
		JobTraceIDs: jobTraceIDs,
	}, nil
}

// ─── Step walking ─────────────────────────────────────────────────────────────

// runWorkflow walks the step graph and finalizes the workflow EXACTLY ONCE
// (PP-H8 b). The inner walkSteps never finalizes — it only returns a status — so
// a branch arm completing can't emit a second workflow-end, and a branch that
// isn't the last step doesn't terminate the workflow before later steps run.
func (e *Engine) runWorkflow(
	ctx context.Context,
	wfTraceID, wfName string,
	wfID int64,
	steps []Step,
	scope, actor string,
	jobDefs map[string]jobDef,
) {
	status := e.walkSteps(ctx, wfTraceID, wfName, wfID, steps, scope, actor, jobDefs, map[string]*JobResult{})
	final := "success"
	if status == "danger" {
		final = "danger"
	}
	// Finalize on a detached context: a soft-cancel (WB-S2) cancels the walk ctx, so
	// finishWorkflow's terminal write must not ride that cancelled context or it
	// would fail and leave the run stuck 'running'.
	e.finishWorkflow(context.WithoutCancel(ctx), wfTraceID, wfName, wfID, final, actor)
}

// walkSteps recursively walks the step graph, enqueuing jobs and waiting for
// completion before advancing. It returns "success" (all steps ran) or "danger"
// (a non-branch-ref job failed → halt). It does NOT finalize the workflow — that
// is runWorkflow's job, called once at the top level (PP-H8 b).
func (e *Engine) walkSteps(
	ctx context.Context,
	wfTraceID, wfName string,
	wfID int64,
	steps []Step,
	scope, actor string,
	jobDefs map[string]jobDef,
	results map[string]*JobResult,
) string {
	// Collect branch refs for "do not halt on failure" logic.
	branchRefs := collectBranchRefs(steps)

	for _, step := range steps {
		// WB-S2: stop dispatching further steps once the run is cancelled — via the
		// local walk ctx (fast path for the engine that holds the cancel func) OR the
		// persisted flag (so cancel also works for runs driven by another engine
		// instance, e.g. the scheduler's per-trigger engine). The ctx.Err() short-
		// circuit avoids querying on an already-cancelled context.
		if ctx.Err() != nil || e.runCancelled(ctx, wfTraceID) {
			return "danger"
		}
		switch stepKind(step) {
		case "job":
			inputEnv := e.resolveInputs(step, results) // A12: upstream outputs → injected env
			status, traceID := e.runStep(ctx, wfTraceID, wfName, wfID, step, scope, actor, jobDefs, inputEnv)
			results[step.Name] = &JobResult{Status: status, TraceID: traceID, Outputs: e.loadOutputs(ctx, traceID)}
			// WB-R1: a still-failing step halts the walk unless it is a branch ref
			// or its effective continue-on-error is set.
			if status == "danger" && !branchRefs[step.Name] && !effectiveContinueOnError(step, jobDefs[StepKey(step)]) {
				e.noteHalt(ctx, wfTraceID, step.Name, traceID)
				return "danger"
			}

		case stepKindWorkflow:
			// SW: run another workflow as a unit and wait for it. The result
			// enters the NAME-keyed results map exactly as a job step's does, so
			// {fromStep} and branch conditions address it the same way — the
			// difference is invisible to everything downstream, which is the
			// point of a reusable component.
			inputEnv := e.resolveInputs(step, results)
			status, childID, outputs := e.runWorkflowStep(ctx, wfTraceID, wfName, step, actor, inputEnv)
			results[step.Name] = &JobResult{Status: status, TraceID: childID, Outputs: outputs}
			if status == "danger" && !branchRefs[step.Name] && !effectiveContinueOnError(step, jobDefs[StepKey(step)]) {
				e.noteHalt(ctx, wfTraceID, step.Name, childID)
				return "danger"
			}

		case "sequence":
			// PS-1: an inline serial chain. Standalone (top level / branch arm) it
			// is just its steps — walked in place, sharing this walk's results.
			// Its real purpose is as a parallel ARM (below), where it gives one
			// concurrent lane a serial sub-chain.
			if e.walkSteps(ctx, wfTraceID, wfName, wfID, step.Steps, scope, actor, jobDefs, results) == "danger" {
				return "danger"
			}

		case "parallel":
			// PS-1: each element of Jobs is one concurrent ARM — a leaf job (the
			// original shape) or a sequence whose steps run serially inside the
			// arm. A sequence arm walks against its OWN CLONE of results (sibling
			// arms must not see each other mid-flight, mirroring validation's
			// scoping); its newly-produced results merge back as the arm finishes.
			type outcome struct {
				name       string
				status     string
				traceID    string
				continueOn bool
				produced   map[string]*JobResult // sequence arm: results it added
			}
			ch := make(chan outcome, len(step.Jobs))
			// WB-S4: bound the fan-out so a wide parallel block can't spawn an
			// unbounded number of concurrent child dispatches/pollers. The bound is
			// the global concurrency cap (settings.maxConcurrent), floored at 1.
			// ch is buffered to len(step.Jobs), so a goroutine never blocks writing
			// its outcome — it releases its slot as soon as runStep returns, which
			// keeps the dispatch loop making progress even before the collect loop
			// below starts draining. A sequence arm holds its slot for the whole
			// chain; a parallel nested inside it takes slots from its OWN semaphore,
			// so the two levels cannot deadlock each other.
			sem := make(chan struct{}, e.maxParallel(ctx))
			preBlock := make(map[string]bool, len(results))
			for name := range results {
				preBlock[name] = true
			}
			for _, j := range step.Jobs {
				if j.Type == "sequence" {
					armResults := make(map[string]*JobResult, len(results))
					maps.Copy(armResults, results)
					sem <- struct{}{}
					go func() {
						defer func() { <-sem }()
						st := e.walkSteps(ctx, wfTraceID, wfName, wfID, j.Steps, scope, actor, jobDefs, armResults)
						ch <- outcome{status: st, produced: armResults}
					}()
					continue
				}
				inputEnv := e.resolveInputs(j, results) // snapshot from prior steps
				sem <- struct{}{}
				go func() {
					defer func() { <-sem }()
					s, tid := e.runStep(ctx, wfTraceID, wfName, wfID, j, scope, actor, jobDefs, inputEnv)
					ch <- outcome{name: j.Name, status: s, traceID: tid, continueOn: effectiveContinueOnError(j, jobDefs[StepKey(j)])}
				}()
			}
			fatal := false
			for range step.Jobs {
				o := <-ch
				if o.produced != nil {
					// Sequence arm: merge what the arm produced (first writer wins
					// on a cross-arm name clash, which validation forbids anyway).
					for k, v := range o.produced {
						if !preBlock[k] {
							if _, exists := results[k]; !exists {
								results[k] = v
							}
						}
					}
					// The arm's internal halt/continue logic already ran inside its
					// walk; a "danger" verdict here means the chain genuinely failed.
					if o.status == "danger" {
						fatal = true
					}
					continue
				}
				results[o.name] = &JobResult{Status: o.status, TraceID: o.traceID, Outputs: e.loadOutputs(ctx, o.traceID)}
				if o.status == "danger" && !branchRefs[o.name] && !o.continueOn {
					e.noteHalt(ctx, wfTraceID, o.name, o.traceID)
					fatal = true
				}
			}
			if fatal {
				return "danger"
			}

		case "branch":
			if step.Condition == nil || step.Pass == nil || step.Fail == nil {
				e.log.Warn("workflow: branch step missing condition/pass/fail", "step", step.Name)
				continue
			}
			passed := EvaluateCondition(step.Condition, results)
			var taken, skipped *Branch
			if passed {
				taken, skipped = step.Pass, step.Fail
			} else {
				taken, skipped = step.Fail, step.Pass
			}

			// Mark every job NODE in the skipped arm — recursing into nested
			// branches/parallel (PP-H8 c) so none is silently dropped.
			for _, node := range flattenJobNodes(skipped.Steps) {
				e.markSkipped(ctx, wfTraceID, wfName, *node, actor, jobDefs)
				results[node.Name] = &JobResult{Status: "skipped", TraceID: node.NodeID}
			}

			if e.walkSteps(ctx, wfTraceID, wfName, wfID, taken.Steps, scope, actor, jobDefs, results) == "danger" {
				return "danger"
			}
		}
	}
	// A cancel that came while the last step waited (2.7.2): its run was closed as
	// skipped, which is not a workflow that succeeded.
	if ctx.Err() != nil || e.runCancelled(ctx, wfTraceID) {
		return "danger"
	}
	return "success"
}

// runStep runs one job step with WB-R1 retry: the first attempt uses the step's
// pre-minted node id; each retry (up to the effective count) is a FRESH child run
// after the effective backoff, so every attempt is its own row in the timeline.
// Returns the final terminal status and the trace id of the final attempt (used
// for the results map and A12 output reads). Backoff and the per-attempt wait both
// honor ctx, so a cancel (WB-S2) stops retries promptly.
func (e *Engine) runStep(
	ctx context.Context,
	wfTraceID, wfName string,
	wfID int64,
	step Step,
	scope, actor string,
	jobDefs map[string]jobDef,
	inputEnv map[string]string,
) (string, string) {
	retries, backoff, _ := effectiveRetry(step, jobDefs[StepKey(step)])
	traceID := step.NodeID
	if traceID == "" {
		traceID = db.NewTraceID()
	}
	status, refused := e.runJob(ctx, wfTraceID, wfName, wfID, step, traceID, scope, actor, jobDefs, inputEnv)
	// A REFUSED step is not retried. A refusal is the engine deciding the step
	// must not run as defined — the job is barred, it consumes credentials no
	// scope binds, it asks for ssh on a scope bound to runners, it binds a key
	// ssh cannot deliver — and nothing about that changes between attempts: each
	// retry would sleep the backoff and insert another identical failure row.
	// effectiveRetry already zeroes the retries for the one refusal known before
	// the step is attempted (a barred job, FX-A1); the rest are only known here.
	// Whether the WALK survives the failed step is continue_on_error's business,
	// as it is there.
	//
	// Nor is one a person stopped (2.7.3): a stop that starts the job again is no stop.
	for attempt := 1; attempt <= retries && status == "danger" && !refused && !e.stoppedByAPerson(ctx, traceID); attempt++ {
		if ctx.Err() != nil {
			break
		}
		if backoff > 0 {
			t := time.NewTimer(time.Duration(backoff) * time.Second)
			select {
			case <-ctx.Done():
				t.Stop()
				return status, traceID
			case <-t.C:
			}
		}
		e.log.Info("workflow: retrying step", "job", step.Name, "attempt", attempt, "of", retries)
		traceID = db.NewTraceID() // each attempt is its own child run
		status, refused = e.runJob(ctx, wfTraceID, wfName, wfID, step, traceID, scope, actor, jobDefs, inputEnv)
	}
	return status, traceID
}

// runJob enqueues a child run with the given trace id and polls until it reaches a
// terminal state. refused reports that the engine itself decided the step must
// not run and inserted its child row already failed, or that its run goes on
// past the walk's wait (asLeft) — as opposed to a step that ran and failed,
// or could not be enqueued at all — which runStep reads as "do not retry".
func (e *Engine) runJob(
	ctx context.Context,
	wfTraceID, wfName string,
	wfID int64,
	step Step,
	traceID string,
	scope, actor string,
	jobDefs map[string]jobDef,
	inputEnv map[string]string,
) (status string, refused bool) {
	if traceID == "" {
		// Defense-in-depth: every job node is pre-minted by assignNodeIDs, but a
		// missing id must never become an empty-string PK (PP-H8 c).
		traceID = db.NewTraceID()
	}

	// Look up the job's run type.
	jd, ok := jobDefs[StepKey(step)]
	// refusal is the reason a step is not the workflow's to run at all; its
	// child row is written failed, under the WORKFLOW's agency and with no job
	// identity (present defect 58: it was filed under the job's agency, so the
	// other agency was shown a failure of its job it never triggered, and the
	// workflow's own agency might not see its failed step).
	refusal := ""
	if !ok {
		// Not a bash job with no command (present defect 61): a step names a
		// job of its workflow's repository or agency, or it does not run.
		e.log.Warn("workflow: the job this step names is not the workflow's", "job", step.Name)
		jd = jobDef{runType: "bash"}
		refusal = runref.ReasonStepJobNotFound
	}
	effectiveScope := scope
	if jd.scope != "" {
		effectiveScope = jd.scope
	}
	wfAgency, wfAgencyName, werr := e.workflowAgencyOf(ctx, wfID)
	if werr != nil {
		e.log.Error("workflow: read the workflow's agency", "job", step.Name, "err", werr)
		return "danger", false
	}
	// The job's agency is the workflow's, asked of the job itself (present
	// defect 57): the scope check below asks only whether the workflow's
	// agency holds a scope of the NAME, which another agency's job can share.
	if refusal == "" && wfAgency != "" && jd.agency != "" && jd.agency != wfAgency {
		e.log.Warn("workflow: this step's job is another agency's", "job", step.Name, "job_agency", jd.agency, "workflow_agency", wfAgency)
		refusal = runref.ReasonStepJobOtherAgency
	}
	if refusal != "" {
		// Nothing of another agency's job goes into the refused row: not its
		// scope, its host, its connect-as identity or its environment.
		jd = jobDef{runType: jd.runType, source: jd.source}
		effectiveScope = scope
	}

	// Insert the child run directly (pre-assigned trace ID). Gap A: each child
	// inherits the parent workflow run's env snapshot so sshexec injection applies
	// uniformly to scheduled-workflow steps.
	// Every run is written for the runner executor (LR-42); where a step runs is
	// decided at claim time. The source of the job the step resolved to
	// qualifies the concurrency key (v20 Phase 4).
	jobSrc := jd.source
	if jobSrc == "" {
		jobSrc = "git"
	}
	executor := execspec.ExecutorRunner
	concKey := cronutil.ConcurrencyKey(jd.concurrencyKey, jd.agency, jd.uid, jobSrc, step.Name)
	// M3/T3.6 — snapshot the effective scope's agency SET onto the child run (hard
	// isolation). This path builds its own INSERT rather than going through
	// scheduler.EnqueueParams, which is exactly why it is easy to miss: a child run
	// left with an empty snapshot would look like general-pool work to claimRun and
	// be refused by every runner in its actual agency. TG-2 was the same class of
	// miss for target_host — the column was simply absent from the list below, so
	// every workflow step fanned out across its job's whole scope.
	// The scope is looked for in the step's job's agency (I2: a scope's name is
	// unique within an agency only).
	var stepAgencies []string
	if refusal != "" {
		stepAgencies = []string{wfAgencyName}
	} else {
		var aerr error
		stepAgencies, aerr = execspec.ScopeAgencies(ctx, e.db, jd.agency, effectiveScope)
		if aerr != nil {
			// As for an unreadable binding or executor: the step fails, recorded, and
			// no child run is written with a guessed agency set.
			e.log.Error("workflow: read the scope's agencies", "job", step.Name, "scope", effectiveScope, "err", aerr)
			return "danger", false
		}
	}
	stepAgenciesJSON := execspec.MarshalAgencies(stepAgencies)

	// RA-24 — the WORKFLOW half, and the one with no escape hatch. §13.3: a workflow
	// has no scope column and there is NO per-run scope override for one, so an
	// operator meeting this at run time cannot fix it by binding a scope the way a
	// job trigger can — the remedy is to scope the constituent JOB.
	//
	// The child run is still INSERTED, terminal, carrying the reason: the
	// orchestrator accounts for its steps by their child runs, so a silently skipped
	// step would leave the workflow waiting on a run that never existed. A failed
	// step is both true and something the walk already knows how to propagate.
	// Gated on the run actually being unbound before anything is read: jobDef carries
	// no script_ref, and widening the bulk loader to fetch one for every step of
	// every workflow would be a real cost for a check that only ever fires on the
	// unbound path.
	stepStatus, stepQueuedReason := "queued", ""
	// FX-A1 — a job the catalog bars (disabled, or in the recycle bin) fails its
	// step here, before any gate below can be reached. Terminal-and-recorded for
	// the same reason RA-24 gives: the orchestrator accounts for its steps by
	// their child runs, so a silently skipped step leaves the workflow waiting on
	// a run that never existed.
	if jd.unavailable != "" {
		stepStatus, stepQueuedReason = "failure", jd.unavailable
		e.log.Warn("workflow: step references a job that must not run",
			"job", step.Name, "source", jobSrc, "reason", jd.unavailable)
	}
	// Asked first of all: nothing below reads another agency's job's
	// bindings, keys or scope for a step that is not the workflow's.
	if refusal != "" {
		stepStatus, stepQueuedReason = "failure", refusal
	}
	// R2F-1 — jd.uid is the job resolveJobDef settled on (R2-3); read the
	// script and the bindings off THAT identity, or a same-named sibling's
	// credentials decide whether this step is allowed to run.
	var stepScriptRef, stepScriptUID sql.NullString
	_ = e.db.QueryRowContext(ctx,
		`SELECT script_ref, script_uid FROM jobs WHERE CASE WHEN ? != '' THEN uid = ? ELSE name = ? AND source = ? END`,
		jd.uid, jd.uid, step.Name, jobSrc).Scan(&stepScriptRef, &stepScriptUID)
	stepOwners := runref.RunOwners(jobSrc, step.Name, jd.uid, stepScriptRef.String, stepScriptUID.String)
	// An unbound step is Global's run (migration 1220): its agency set is
	// ["Global"], never empty, so the guard is the scope alone. (It also asked
	// for an empty set until 2.3.0, which Global being a row made never true —
	// and the refusal below silently stopped happening.)
	if stepStatus == "queued" && effectiveScope == "" {
		blocked, berr := runref.UnboundRunBlocked(ctx, e.db, stepOwners, effectiveScope, stepAgencies)
		if berr != nil {
			e.log.Error("workflow: check unbound references", "job", step.Name, "err", berr)
			return "danger", false
		}
		if len(blocked) > 0 {
			stepStatus, stepQueuedReason = "failure", runref.QueuedReasonUnboundReferences
			e.log.Warn("workflow: step consumes department-owned credentials on an unbound run",
				"job", step.Name, "reference", blocked[0].Reference, "detail", runref.UnboundRefusal(blocked))
		}
	}
	// GR-15 — a step that runs a job of an agency's repository on a scope that
	// is not that agency's fails here, recorded like the refusal above.
	if stepStatus == "queued" {
		stranded, serr := runref.RepoScopeMismatch(ctx, e.db, jd.uid, jobSrc, step.Name, effectiveScope)
		if serr != nil {
			e.log.Error("workflow: check the step's job against its scope", "job", step.Name, "err", serr)
			return "danger", false
		}
		if stranded {
			stepStatus, stepQueuedReason = "failure", runref.ReasonRepoScopeMismatch
			e.log.Warn("workflow: step's job comes from an agency's repository and its scope is not that agency's",
				"job", step.Name, "scope", effectiveScope)
		}
	}
	// And the WORKFLOW's agency: a workflow's step runs on its agency's scopes,
	// whoever's job it resolved to (§0a, IN-8). The check above asks about the
	// job's repository; this is what stops a workflow from running another
	// agency's job there, on its own schedule and with its own environment.
	// Until §0a it was asked of a workflow of an agency's repository only; a
	// workflow that spans agencies (one built in the app, saved before §0a)
	// now fails its other agencies' steps here (§0a, open point 1).
	if stepStatus == "queued" {
		outside, oerr := e.stepOutsideWorkflowAgency(ctx, wfID, effectiveScope)
		if oerr != nil {
			e.log.Error("workflow: check the step's scope against the workflow's agency", "job", step.Name, "err", oerr)
			return "danger", false
		}
		if outside {
			stepStatus, stepQueuedReason = "failure", runref.ReasonWorkflowScopeMismatch
			e.log.Warn("workflow: this step's scope is not the workflow's agency's",
				"job", step.Name, "scope", effectiveScope)
			// Filed under the workflow's agency, whose failure it is (defect 58).
			stepAgenciesJSON = execspec.MarshalAgencies([]string{wfAgencyName})
		}
	}
	// LR-47 — a key-bound shell step with no agent to deliver the key fails the
	// step here, terminal-and-recorded like the refusal above: the local runner
	// cannot deliver it, and a step left queued for a runner that does not exist
	// would hold the workflow for its whole timeout (or for ever with none).
	if stepStatus == "queued" {
		keys, kerr := runref.KeyBindingsNeedAgent(ctx, e.db, stepOwners, nil, jd.runType, jd.agency, effectiveScope)
		if kerr != nil {
			e.log.Error("workflow: check key bindings", "job", step.Name, "err", kerr)
			return "danger", false
		}
		if len(keys) > 0 {
			stepStatus, stepQueuedReason = "failure", runref.KeyBindingReason(keys)
			e.log.Warn("workflow: step binds an SSH key and no agent serves its scope",
				"job", step.Name, "reference", keys[0].Reference, "detail", runref.KeyBindingRefusal(keys))
		}
	}
	// Present defect 44 — a project step with no agent that allows checkout to
	// wait for fails here, for the same reason: left queued for an agent that
	// does not exist it would hold the workflow for its whole timeout.
	if stepStatus == "queued" {
		stuck, cerr := runref.CheckoutNeedsAgent(ctx, e.db, jd.uid, jobSrc, step.Name, effectiveScope)
		if cerr != nil {
			e.log.Error("workflow: check for an agent that allows checkout", "job", step.Name, "err", cerr)
			return "danger", false
		}
		if stuck {
			stepStatus, stepQueuedReason = "failure", runref.ReasonCheckoutNeedsAgent
			e.log.Warn("workflow: step is a project and no agent that allows checkout serves its scope",
				"job", step.Name, "scope", effectiveScope)
		}
	}

	// RR-2: one writer. This engine used to build its own child-run INSERT —
	// "the recurring reason things get missed here" — and it missed
	// requires_json and checkout_* (RR-0b/c). It now describes the
	// row and scheduler.InsertRun writes it with the same column list every
	// other producer uses. The pieces that were computed in SQL before are
	// computed here from the same sources:
	//
	// RX — a child step INHERITS its parent workflow run's reaction depth,
	// unchanged. A workflow's internal steps are not reaction hops: the hop was
	// the reaction that started the workflow, and the steps are that one unit
	// of work executing. Without this the depth ceiling has a hole exactly
	// where §2.8 says it is needed — a cycle routed reaction → workflow → step →
	// reaction would reset the counter every lap. Read from the parent ROW, not
	// threaded down the walk: the row is the truth, a carried copy can drift.
	var parentDepth int
	_ = e.db.QueryRowContext(ctx,
		`SELECT COALESCE(reaction_depth, 0) FROM workflow_runs WHERE id = ?`, wfTraceID,
	).Scan(&parentDepth)
	// A refused step has no job of the workflow's: its row carries no job's
	// environment (read by name it would be another agency's).
	childEnv := ""
	if refusal == "" {
		childEnv = e.childEnvJSON(ctx, wfTraceID, jobSrc, step.Name, jd.uid, inputEnv).String
	}
	if _, err := scheduler.InsertRun(ctx, e.db, scheduler.RunRow{
		EnqueueParams: scheduler.EnqueueParams{
			JobName:        step.Name,
			JobSource:      jobSrc,
			JobUID:         jd.uid,
			RunType:        jd.runType,
			Scope:          effectiveScope,
			TargetHost:     jd.targetHost,
			TriggerKind:    "workflow",
			TriggeredBy:    actor,
			ConcurrencyKey: concKey,
			WorkflowRunID:  wfTraceID,
			Executor:       executor,
			EnvJSON:        childEnv,
			SSHUser:        jd.sshUser,
			SSHCredential:  jd.sshCred,
			AgenciesJSON:   stepAgenciesJSON,
			ReactionDepth:  parentDepth,
		},
		TraceID:      traceID,
		StepNodeID:   step.NodeID,
		Status:       stepStatus,
		QueuedReason: stepQueuedReason,
		NoDefinition: refusal != "",
	}); err != nil {
		if scheduler.IsForbidConflict(err) {
			// 2.7.2: the job is active already (another workflow's step, a cron
			// fire), so this step cannot start. It used to leave no child run at
			// all, and the workflow read Failed with no jobs and no reason. The row
			// is `skipped`, as a suppressed cron fire's is: the job did not fail.
			// Not "refused": the next attempt may find the job free.
			e.log.Info("workflow: step not started, its job is already active", "job", step.Name, "concurrency_key", concKey)
			e.recordSkippedStep(ctx, wfTraceID, step, traceID, actor, jobDefs, reasonStepJobActive)
			return "danger", false
		}
		e.log.Error("workflow: insert child run", "job", step.Name, "err", err)
		return "danger", false
	}
	if err := execspec.SyncRunAgencies(ctx, e.db, traceID, stepAgenciesJSON); err != nil {
		// Fail the step rather than enqueue a run the claim predicate would mis-route.
		// The row is closed as scheduler.EnqueueRowWithID closes one: no runner
		// would ever claim it, and it would hold its job's concurrency key.
		e.log.Error("workflow: materialize child run agencies", "job", step.Name, "err", err)
		if _, uerr := e.db.ExecContext(context.WithoutCancel(ctx),
			`UPDATE runs SET status = 'failure', queued_reason = ?, completed_at = ? WHERE id = ? AND status = 'queued'`,
			scheduler.ReasonRunAgenciesUnwritten, timetext.Now(), traceID); uerr != nil {
			e.log.Error("workflow: close child run", "job", step.Name, "trace", traceID, "err", uerr)
		}
		return "danger", false
	}
	// RA-20(b) — same advisory hint the scheduler/trigger paths get from
	// EnqueueRunWithID. This engine builds its own INSERT (the recurring reason
	// things get missed here — see the agencies comment above), so it calls the
	// helper directly. Skipped for a step already terminal from RA-24: it has a
	// reason, and it is not queued.
	if stepStatus == "queued" {
		if reason, rerr := execspec.StampUnclaimableReason(ctx, e.db, traceID); rerr != nil {
			e.log.Warn("workflow: stamp unclaimable reason", "job", step.Name, "err", rerr)
		} else if reason != "" {
			e.log.Info("workflow: step queued with no eligible runner",
				"job", step.Name, "reason", reason)
		}
	}

	// Poll until terminal, bounded by the job's timeout (+ grace) so a hung or
	// non-emitting step can't pin the walk goroutine forever (A12/§13.2).
	var maxWait time.Duration
	if jd.timeout > 0 {
		maxWait = time.Duration(jd.timeout)*time.Second + e.waitGrace
	}
	status = e.waitForRun(ctx, traceID, maxWait)
	goesOn := false
	if status == "danger" && ctx.Err() == nil { // a walk that was ended retries nothing
		status, goesOn = e.asLeft(ctx, traceID)
	}
	return status, stepStatus != "queued" || goesOn
}

// asLeft is a step's status once the walk has stopped waiting for its run, and
// whether that run goes on. A step whose run goes on is not retried: the next
// attempt would be refused as already active (a step holds its job's key), or,
// once this one had ended, run the job again. One that succeeded just as the
// walk gave up has succeeded. A skipped one is a failed step still: the walk
// closed it itself, since no runner took it (waitMore); one still queued could not
// be closed, and goes on as a running one does. A run that cannot be read is
// taken to go on; one that is gone does not.
func (e *Engine) asLeft(ctx context.Context, traceID string) (status string, goesOn bool) {
	var stored string
	err := e.db.QueryRowContext(ctx, `SELECT status FROM runs WHERE id = ?`, traceID).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return "danger", false
	}
	if err != nil {
		e.log.Error("workflow: read a step the walk stopped waiting for", "trace", traceID, "err", err)
		return "danger", true
	}
	if stepOutcome(stored) == "success" {
		return "success", false
	}
	return "danger", stored == "running" || stored == "queued"
}

// stepOutcome is a run's stored status as its step's, "" while it has not ended.
func stepOutcome(stored string) string {
	switch stored {
	case "success", "warning":
		return "success"
	case "failure", "killed", "danger":
		return "danger"
	case "skipped":
		return "skipped"
	}
	return ""
}

// effectiveRetry resolves a step's retry config (WB-R1, D3): the per-step value
// when set, otherwise the job-definition default. Negative values are clamped to 0.
func effectiveRetry(step Step, jd jobDef) (retries, backoff int, continueOnError bool) {
	// FX-A1 — a catalog refusal is not a transient failure, so it is not retried.
	// Every attempt would re-read the same barred row and insert another identical
	// terminal child run, sleeping the backoff between. continue_on_error is left
	// to the normal resolution below: whether the WALK survives a failed step is a
	// separate decision from whether the step is worth attempting again.
	if jd.unavailable != "" {
		return 0, 0, effectiveContinueOnError(step, jd)
	}
	retries = jd.retries
	if step.Retries != nil {
		retries = *step.Retries
	}
	backoff = jd.backoffSeconds
	if step.BackoffSeconds != nil {
		backoff = *step.BackoffSeconds
	}
	continueOnError = jd.continueOnError
	if step.ContinueOnError != nil {
		continueOnError = *step.ContinueOnError
	}
	if retries < 0 {
		retries = 0
	}
	if backoff < 0 {
		backoff = 0
	}
	return
}

// effectiveContinueOnError resolves whether a still-failing step should be
// skipped-and-proceeded rather than halt the workflow (step value ?? job default).
func effectiveContinueOnError(step Step, jd jobDef) bool {
	if step.ContinueOnError != nil {
		return *step.ContinueOnError
	}
	return jd.continueOnError
}

// ─── Cancellation (WB-S2) ──────────────────────────────────────────────────────

func (e *Engine) registerCancel(traceID string, cancel context.CancelFunc) {
	e.mu.Lock()
	e.cancels[traceID] = cancel
	e.mu.Unlock()
}

func (e *Engine) unregisterCancel(traceID string) {
	e.mu.Lock()
	delete(e.cancels, traceID)
	e.mu.Unlock()
}

// runCancelled reports whether a soft-cancel was persisted for this run. Checked
// between steps so cancellation also halts a walk driven by an engine instance
// that doesn't hold the cancel func (e.g. the scheduler's per-trigger engine).
func (e *Engine) runCancelled(ctx context.Context, wfTraceID string) bool {
	var c int
	_ = e.db.QueryRowContext(ctx, `SELECT cancelled FROM workflow_runs WHERE id = ?`, wfTraceID).Scan(&c)
	return c == 1
}

// Cancel soft-cancels a running workflow (WB-S2 / D4): it flags the workflow run
// cancelled, marks not-started (still-queued) child runs skipped so they aren't
// picked up, and cancels the walk context so in-flight waits return and no further
// steps dispatch. In-flight child runs are left to finish (soft — no runner kill).
// Idempotent. Returns true when a running run was actually transitioned (so the
// endpoint can 404/409 a finished or unknown run).
func (e *Engine) Cancel(ctx context.Context, wfTraceID string) bool {
	now := timetext.Now()
	// Only a still-running, not-yet-cancelled run transitions (status stays a
	// CHECK-legal terminal; the serializers map cancelled=1 to display 'cancelled').
	res, err := e.db.ExecContext(ctx,
		`UPDATE workflow_runs SET cancelled = 1, cancelled_at = ? WHERE id = ? AND status = 'running' AND cancelled = 0`, now, wfTraceID)
	if err != nil {
		e.log.Error("workflow: flag cancel", "trace", wfTraceID, "err", err)
		return false
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false // not running / unknown / already cancelled
	}
	// Not-started children (dispatched but not yet picked up) become skipped.
	//
	// FX-D1 — with a REASON. These rows are indistinguishable in the runs table
	// from a calendar veto or a Forbid refusal, and now that a job's most recent
	// suppression is surfaced on its own (lastSkippedAt/lastSkipReason), a row
	// with no reason renders as a blank explanation next to a timestamp. The
	// operator who cancelled the workflow knows why; the job page does not,
	// unless the row says so.
	_, _ = e.db.ExecContext(ctx,
		`UPDATE runs SET status = 'skipped', completed_at = ?,
		        queued_reason = COALESCE(queued_reason, 'Skipped: the workflow was cancelled before this step started')
		  WHERE workflow_run_id = ? AND status = 'queued'`, now, wfTraceID)

	e.mu.Lock()
	cancel := e.cancels[wfTraceID]
	e.mu.Unlock()
	if cancel != nil {
		cancel() // stop in-flight waits + further dispatch
	}
	return true
}

// childEnvJSON builds a child run's env snapshot in precedence order (later wins):
// job-level env (JC10/JC11 base) → the parent workflow env → this step's resolved
// A12 inputs (inputs win). Returns NULL when every layer is empty (R2 no-op).
//
// The job's env is read by the job's uid, the one the step resolved to. By
// name and source, as it was until 2.4.0 (present defect 37), it was the env
// of WHICHEVER job of that name the query returned: with two agencies' jobs of
// one name, a step ran one agency's job with the other's environment.
func (e *Engine) childEnvJSON(ctx context.Context, wfTraceID, jobSource, jobName, jobUID string, inputEnv map[string]string) sql.NullString {
	var jobEnv sql.NullString
	_ = e.db.QueryRowContext(ctx,
		`SELECT env_json FROM jobs WHERE CASE WHEN ?1 != '' THEN uid = ?1 ELSE name = ?2 AND source = ?3 END`,
		jobUID, jobName, jobSource).Scan(&jobEnv)
	parent := e.parentEnvJSON(ctx, wfTraceID)
	merged := envmerge.Merge(envmerge.Parse(jobEnv.String), envmerge.Parse(parent.String), inputEnv)
	if merged == nil {
		return sql.NullString{}
	}
	b, err := json.Marshal(merged)
	if err != nil {
		return sql.NullString{}
	}
	return sql.NullString{String: string(b), Valid: true}
}

// resolveInputs maps a step's declared inputs to upstream captured outputs (A12 /
// Q-F). A missing/failed upstream output resolves to "" (deterministic).
func (e *Engine) resolveInputs(step Step, results map[string]*JobResult) map[string]string {
	if len(step.Inputs) == 0 {
		return nil
	}
	env := make(map[string]string, len(step.Inputs))
	for key, ref := range step.Inputs {
		if up, ok := results[ref.FromStep]; ok && up.Outputs != nil {
			env[key] = up.Outputs[ref.FromOutput]
		} else {
			env[key] = ""
		}
	}
	return env
}

// loadOutputs reads a finished child run's captured A12 outputs (nil if none).
func (e *Engine) loadOutputs(ctx context.Context, traceID string) map[string]string {
	var js sql.NullString
	_ = e.db.QueryRowContext(ctx, `SELECT outputs_json FROM runs WHERE id = ?`, traceID).Scan(&js)
	if !js.Valid || js.String == "" {
		return nil
	}
	m := map[string]string{}
	if json.Unmarshal([]byte(js.String), &m) != nil {
		return nil
	}
	return m
}

// parentEnvJSON returns the env snapshot persisted on the parent workflow run
// (NULL when the workflow carried no schedule env), copied onto each child run.
func (e *Engine) parentEnvJSON(ctx context.Context, wfTraceID string) sql.NullString {
	var env sql.NullString
	_ = e.db.QueryRowContext(ctx, `SELECT env_json FROM workflow_runs WHERE id = ?`, wfTraceID).Scan(&env)
	return env
}

// waitForRun polls the runs table until the run reaches a terminal status, or
// until maxWait elapses (0 ⇒ no engine-side bound; the executor enforces the job
// timeout). The bound is a backstop against a hung/non-emitting step (A12/§13.2).
//
// It is for the wait in the queue, and then again for the run (2.7.2): counted
// once from the enqueue, a step a runner took late was given up on while it ran,
// and the workflow failed with nothing to say why. A run still waiting at the
// bound is closed, or a runner would take it after the workflow had said that it
// did not start.
func (e *Engine) waitForRun(ctx context.Context, traceID string, maxWait time.Duration) string {
	var bound *time.Timer
	var deadline <-chan time.Time
	if maxWait > 0 {
		bound = time.NewTimer(maxWait)
		defer bound.Stop()
		deadline = bound.C
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return "danger"
		case <-deadline:
			more := e.waitMore(ctx, traceID, maxWait)
			if more <= 0 {
				e.log.Warn("workflow: step exceeded engine wait bound", "trace", traceID)
				return "danger"
			}
			bound.Reset(more)
		case <-ticker.C:
			var status string
			err := e.db.QueryRowContext(ctx,
				`SELECT status FROM runs WHERE id = ?`, traceID,
			).Scan(&status)
			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return "danger"
				}
				e.log.Error("workflow: poll run status", "trace", traceID, "err", err)
				continue
			}
			if ended := stepOutcome(status); ended != "" {
				return ended
			}
			// queued or running — keep waiting.
		}
	}
}

// waitMore is how much longer to wait for a run once the bound has passed, 0 to
// give up. One that no runner has taken is closed, with no concurrency key, as a
// step's skipped run has none.
func (e *Engine) waitMore(ctx context.Context, traceID string, maxWait time.Duration) time.Duration {
	res, err := e.db.ExecContext(ctx, `UPDATE runs SET status = 'skipped', completed_at = ?2, concurrency_key = NULL,
		       -- With the hint of why it waited, where it was given one.
		       queued_reason = ?1 || CASE WHEN COALESCE(queued_reason, '') = '' THEN '' ELSE ' (' || queued_reason || ')' END
		WHERE id = ?3 AND status = 'queued'`, "Skipped: "+haltNotTaken, timetext.Now(), traceID)
	if err != nil {
		e.log.Error("workflow: close a step no runner took", "trace", traceID, "err", err)
		return 0
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return 0
	}
	var status, startedAt string
	if err := e.db.QueryRowContext(ctx, `SELECT status, COALESCE(started_at, '') FROM runs WHERE id = ?`,
		traceID).Scan(&status, &startedAt); err != nil {
		e.log.Error("workflow: read a step at its wait bound", "trace", traceID, "err", err)
		return 0
	}
	if status != "running" {
		return maxWait // it has just ended: the next look reads how
	}
	started, err := time.Parse(time.RFC3339, startedAt)
	if err != nil {
		return 0
	}
	return time.Until(started.Add(maxWait))
}

// markSkipped records a skipped child run row, keyed by the node's pre-minted
// trace ID (PP-H8 c).
func (e *Engine) markSkipped(
	ctx context.Context,
	wfTraceID, wfName string,
	step Step,
	actor string,
	jobDefs map[string]jobDef,
) {
	// FX-D1 — a reason, for the same argument as the cancel path: this row is
	// surfaced as the job's most recent suppression, and one with no reason
	// renders as a blank next to a timestamp.
	e.recordSkippedStep(ctx, wfTraceID, step, step.NodeID, actor, jobDefs, runreason.UntakenArm)
}

// noteHalt records on the workflow run why it stopped, when the step that
// stopped it never ran (2.7.2): its job was already active, is disabled, binds
// what nothing delivers, or no runner took it in time. A step that ran and
// failed has its own log and exit code to say it, and its own alert, and leaves
// the workflow's reason empty. The step's child is a run, or a workflow run for
// a sub-workflow step. The first halt is kept.
//
// The child itself is recorded whatever the reason (2.7.3, noteHaltedBy).
func (e *Engine) noteHalt(ctx context.Context, wfTraceID, stepName, childID string) {
	ctx = context.WithoutCancel(ctx)
	if err := e.noteHaltedBy(ctx, wfTraceID, childID); err != nil {
		e.log.Error("workflow: record the step the run stopped at", "trace", wfTraceID, "step", stepName, "err", err)
	}
	why, err := e.haltReason(ctx, stepName, childID)
	if err == nil && why == "" {
		return
	}
	if err == nil {
		_, err = e.db.ExecContext(ctx, `UPDATE workflow_runs SET queued_reason = ?
			WHERE id = ? AND status = 'running' AND cancelled = 0 AND queued_reason IS NULL`, why, wfTraceID)
	}
	if err != nil {
		e.log.Error("workflow: record why the run stopped", "trace", wfTraceID, "step", stepName, "err", err)
	}
}

// noteHaltedBy records the run the walk stopped at, for the workflow run's page
// to say when a person stopped it (2.7.3). That is no reason of the workflow's
// own: StoppedSQL would raise an alert for it. The first halt is kept, except
// that a step that failed by itself takes the place of one a person stopped:
// where a parallel block had both, the workflow would have failed without the
// person, whichever ended first. Arms note their halts at once, so a write that
// finds another halt than it judged judges again.
func (e *Engine) noteHaltedBy(ctx context.Context, wfTraceID, childID string) error {
	if childID == "" {
		return nil
	}
	for {
		var prev string
		err := e.db.QueryRowContext(ctx, `SELECT COALESCE(halted_by_run, '') FROM workflow_runs
			WHERE id = ? AND status = 'running' AND cancelled = 0`, wfTraceID).Scan(&prev)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // cancelled, or ended by the restart sweep or the 24-hour reaper
		}
		if err != nil {
			return err
		}
		if prev != "" {
			for id, want := range map[string]bool{prev: true, childID: false} {
				if by, err := e.endedByAPerson(ctx, id); err != nil || by != want {
					return err
				}
			}
		}
		res, err := e.db.ExecContext(ctx, `UPDATE workflow_runs SET halted_by_run = ?
			WHERE id = ? AND status = 'running' AND cancelled = 0 AND COALESCE(halted_by_run, '') = ?`, childID, wfTraceID, prev)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n > 0 {
			return err
		}
	}
}

// stoppedByAPerson is whether a person stopped this run or, of a sub-workflow's
// run, cancelled it or stopped any run inside it: trying it again would start
// what they stopped. It asks more than endedByAPerson, which is whether the
// stop is what the failure came from. What it was recorded as makes no
// difference: past a stop recorded as a success the walk goes on, and a later
// failure would still start the stopped job again. What cannot be read is not
// tried again, as in asLeft, and a walk that was ended tries nothing again.
func (e *Engine) stoppedByAPerson(ctx context.Context, id string) bool {
	if ctx.Err() != nil {
		return true
	}
	var stopped bool
	if err := e.db.QueryRowContext(ctx, stoppedByAPersonSQL, id).Scan(&stopped); err != nil {
		e.log.Error("workflow: read whether a step was stopped", "trace", id, "err", err)
		return true
	}
	return stopped
}

// CROSS JOIN holds the order: nothing runs ANALYZE, and runs is the large table.
const stoppedByAPersonSQL = `
	WITH RECURSIVE w(id) AS (
		SELECT id FROM workflow_runs WHERE id = ?1
		UNION
		SELECT c.id FROM w CROSS JOIN workflow_runs c ON c.parent_workflow_run_id = w.id
	)
	SELECT EXISTS (SELECT 1 FROM runs WHERE id = ?1 AND COALESCE(killed_by, '') <> '')
	    OR EXISTS (SELECT 1 FROM w CROSS JOIN workflow_runs c ON c.id = w.id WHERE c.cancelled = 1)
	    OR EXISTS (SELECT 1 FROM w CROSS JOIN runs r ON r.workflow_run_id = w.id
	                WHERE COALESCE(r.killed_by, '') <> '')`

// endedByAPerson is whether a step's run failed because someone stopped it, or
// a sub-workflow's run because someone cancelled it or stopped the step it
// halted at.
func (e *Engine) endedByAPerson(ctx context.Context, id string) (bool, error) {
	for range MaxWorkflowDepth + 1 {
		var by bool
		var next string
		err := e.db.QueryRowContext(ctx, `
			SELECT COALESCE(killed_by, '') <> '', '' FROM runs WHERE id = ?1
			UNION ALL
			SELECT cancelled = 1, CASE WHEN COALESCE(queued_reason, '') = '' THEN COALESCE(halted_by_run, '') ELSE '' END
			  FROM workflow_runs WHERE id = ?1`, id).Scan(&by, &next)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil || by || next == "" {
			return by, err
		}
		id = next
	}
	return false, nil
}

const (
	haltNotRecorded = "its run could not be recorded (the server's log says why)"
	haltNotTaken    = "no runner took it before the workflow stopped waiting"
	haltStillRuns   = " was still running when the workflow stopped waiting for it"
)

// haltReason is noteHalt's sentence, "" for a step that ran to its end or that a
// person stopped.
func (e *Engine) haltReason(ctx context.Context, stepName, childID string) (string, error) {
	var status string
	var reason sql.NullString
	var taken, stopped, isWorkflow bool
	err := e.db.QueryRowContext(ctx, `
		SELECT status, queued_reason, runner_id IS NOT NULL OR runner_name IS NOT NULL, COALESCE(killed_by, '') <> '', 0 FROM runs WHERE id = ?1
		UNION ALL
		SELECT status, queued_reason, 0, 0, 1 FROM workflow_runs WHERE id = ?1`, childID).Scan(&status, &reason, &taken, &stopped, &isWorkflow)
	why := strings.TrimPrefix(strings.TrimPrefix(reason.String, "Skipped: "), "Refused: ")
	switch {
	case errors.Is(err, sql.ErrNoRows):
		why = haltNotRecorded
	case err != nil:
		return "", err
	case stopped:
		// Its queued_reason may still hold the hint of why it waited.
		return "", nil
	case status == "running" && !isWorkflow:
		return stepName + haltStillRuns, nil // past the wait's bound (waitForRun)
	case taken:
		return "", nil
	case status == "queued" && !isWorkflow:
		why = haltNotTaken // and it could not be closed (waitMore)
	case (status != "skipped" && status != "failure") || why == "":
		return "", nil
	}
	why = runreason.Words(why)             // a bare code (unbound_references) in words
	if isWorkflow && status == "failure" { // it ran, and itself stopped at such a step
		return stepName + ": " + why, nil
	}
	return stepName + " did not start: " + why, nil
}

// StoppedSQL is true of the row of workflow_runs that failed with a reason of
// its own (2.7.2): no job's run says why, so it is the workflow's to say. The
// one alert a workflow has (alertStopped) and the Dashboard's list (GET
// /workflow-runs?ownFailure=true) are both of these runs and no others. A
// sub-workflow's reason is carried up to the run that started it, and a
// cancelled run is a person's doing.
const StoppedSQL = `(status = 'failure' AND cancelled = 0
	AND parent_workflow_run_id IS NULL AND COALESCE(queued_reason, '') <> '')`

// alertStopped raises the one alert a workflow has (2.7.2): it failed
// because a step never started (noteHalt), so no job run failed, or because
// Cronomicon stopped following it (reconcileWorkflowOrphan), which ends its
// job runs without a word; nothing else tells anyone. A step that ran and
// failed has its job's own alert.
//
// A restart may send two: a job the local runner was running has its own alert
// (executor_lost, at the stop or at the next start), which says nothing of the
// steps that will not follow. A sub-workflow raises none: the run that started it carries its reason up (noteHalt) and
// raises it once, or went on past it. A cancelled run is a person's doing.
func (e *Engine) alertStopped(ctx context.Context, wfTraceID, wfName string) {
	if e.notifier == nil {
		return
	}
	var reason string
	err := e.db.QueryRowContext(ctx, `SELECT queued_reason FROM workflow_runs WHERE id = ? AND `+StoppedSQL, wfTraceID).Scan(&reason)
	if errors.Is(err, sql.ErrNoRows) {
		return
	}
	if err != nil {
		e.log.Error("workflow: read why the run stopped, for its alert", "trace", wfTraceID, "err", err)
		return
	}
	e.notifier.RunEnded(notify.RunEvent{
		TraceID: wfTraceID, JobName: wfName, OwnerKind: "workflow", Status: "failure", Reason: reason,
	})
}

// reasonStepJobActive is the reason of a step whose job was already queued or
// running when the walk reached it.
const reasonStepJobActive = "Skipped: a run for this job is already active"

// recordSkippedStep writes the terminal row of a step that did not run, as the
// run traceID ("" mints one: a retried step's attempts each have their own).
func (e *Engine) recordSkippedStep(
	ctx context.Context,
	wfTraceID string,
	step Step,
	traceID string,
	actor string,
	jobDefs map[string]jobDef,
	reason string,
) {
	jobName := step.Name
	if traceID == "" {
		traceID = db.NewTraceID()
	}
	// R2F-2: keyed like every other defs read, so a skipped step records the
	// SAME job the walk would have run — including which twin, when it pins one.
	jd := jobDefs[StepKey(step)]
	// runType fallback (PP-H8 d): an unresolved job ref has run_type='' which
	// violates the runs.run_type CHECK, so the skipped row would silently fail to
	// insert. Default to bash, mirroring runJob.
	if jd.runType == "" {
		jd.runType = "bash"
	}
	jobSrc := jd.source
	if jobSrc == "" {
		jobSrc = "git"
	}
	// TG-2: target_host is carried here purely so a skipped row DISPLAYS the pin the
	// step would have run against — a skipped run never executes, so this has no
	// blast-radius meaning.
	// RR-2: one writer. A skipped step carries what it was about and where it
	// would have pointed, not how it would have run — scope stays NULL as it
	// always has on this path, and Terminal takes no dispatch snapshot.
	if _, err := scheduler.InsertRun(ctx, e.db, scheduler.RunRow{
		EnqueueParams: scheduler.EnqueueParams{
			JobName:     jobName,
			JobSource:   jobSrc,
			JobUID:      jd.uid,
			RunType:     jd.runType,
			TargetHost:  jd.targetHost,
			TriggerKind: "workflow",
			TriggeredBy: actor,
			// No ConcurrencyKey, for standingRefusal's reason (scheduler.go): with
			// one, this row would be the latest of its key, the next cron fire's own
			// Forbid skip would be taken as recorded already, and that fire would be
			// reported as a missed run. The row holds nothing: it is over.
			WorkflowRunID: wfTraceID,
		},
		TraceID:      traceID,
		StepNodeID:   step.NodeID,
		Status:       "skipped",
		Terminal:     true,
		QueuedReason: reason,
	}); err != nil {
		e.log.Error("workflow: insert skipped run", "job", jobName, "err", err)
	}
}

// finishWorkflow updates workflow_runs to terminal and emits workflow-end.
func (e *Engine) finishWorkflow(
	ctx context.Context,
	wfTraceID, wfName string,
	wfID int64,
	finalStatus string, // "success" | "danger"
	actor string,
) {
	now := timetext.Now()

	// Compute duration_ms.
	var startedAt sql.NullString
	_ = e.db.QueryRowContext(ctx, `SELECT started_at FROM workflow_runs WHERE id = ?`, wfTraceID).Scan(&startedAt)
	var durationMs int64
	if startedAt.Valid {
		if t, err := time.Parse(time.RFC3339, startedAt.String); err == nil {
			durationMs = time.Since(t).Milliseconds()
		}
	}

	dbStatus := finalStatus
	if dbStatus == "danger" {
		dbStatus = "failure"
	}

	// Idempotency guard (PP-H8 b): only the transition out of 'running' finalizes.
	// runWorkflow already calls this exactly once, but the status-gated UPDATE +
	// RowsAffected check make a double-call (e.g. a future caller) a no-op rather
	// than a duplicate workflow-end / duration.
	res, err := e.db.ExecContext(ctx, `
		UPDATE workflow_runs SET status = ?, completed_at = ?, duration_ms = ?
		WHERE id = ? AND status = 'running'
	`, dbStatus, now, durationMs, wfTraceID)
	if err != nil {
		e.log.Error("workflow: update workflow_run terminal", "trace", wfTraceID, "err", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return // already finalized — do not double-emit workflow-end
	}

	outcome := "success"
	if finalStatus == "danger" {
		outcome = "failure"
	}
	if err := EmitActivity(ctx, e.db, ActivityParams{
		Kind:         "workflow-end",
		Outcome:      outcome,
		Actor:        actor,
		WorkflowName: wfName,
		WorkflowID:   wfID,
		TraceID:      wfTraceID,
		DurationMs:   durationMs,
	}); err != nil {
		e.log.Error("workflow: emit workflow-end", "err", err)
	}
	if finalStatus == "danger" {
		e.alertStopped(ctx, wfTraceID, wfName)
	}
}

// ─── Job definition lookup ────────────────────────────────────────────────────

type jobDef struct {
	runType string
	scope   string
	source  string // git | cronomicon — the source of the job the step resolved to
	// targetHost is the definition's single-host pin (TG-2). Empty ⇒ scope fan-out.
	// Carried here because this engine builds its own child-run INSERT rather than
	// going through scheduler.EnqueueParams, so a field the params struct delivers
	// for free on other paths has to be threaded explicitly on this one.
	targetHost string
	// sshUser/sshCred (CA-10) — the job-spec "connect as" identity, frozen onto
	// the child run like targetHost. Threaded for the same reason: this engine
	// builds its own INSERT. Folded only for ssh-family run types (the
	// ansible/terraform identity comes from inventory/toolchain).
	sshUser string
	sshCred string
	timeout int // timeout_seconds (0 ⇒ none); bounds the engine's wait (A12/§13.2)
	// uid is the resolved job's permanent identity (R2-3). It is what the child
	// run's concurrency key is built from, so a workflow step gates against the
	// same job a cron fire does — the RX-25 agreement, now keyed on identity.
	uid string
	// agency is whose the job is (agencyid.JobSQL; an in-app job's owner since
	// 1400), the agency its scope is looked for in (I2).
	agency          string
	concurrencyKey  string
	retries         int  // WB-R1 job-level default (step value overrides)
	backoffSeconds  int  // WB-R1 job-level default
	continueOnError bool // WB-R1 job-level default
	// unavailable (FX-A1) is the refusal reason when the step's job EXISTS but the
	// catalog says it must not run — disabled, or sitting in the recycle bin. It
	// cannot be expressed by simply failing to resolve: an unresolved name falls
	// back to a synthetic bash def (see runJob), so a binned job would still have
	// executed, as bash, with the workflow's scope. A def carrying this instead
	// makes the step terminal-failure with the reason on the child run, which is
	// the same shape RA-24 and the sub-workflow step's refusal already use.
	unavailable string
}

// StepRef is one distinct job reference in a step graph: the name the step
// displays, the jobSource it declares, and — since R2F-2 — the identity it
// pins, when it pins one.
type StepRef struct {
	Name   string
	Source string
	UID    string
}

// StepRefOf reads a step's job reference.
func StepRefOf(s Step) StepRef {
	return StepRef{Name: s.Name, Source: s.Source, UID: s.JobUID}
}

// Key is what a resolved jobDef is filed under, and what makes two references
// "the same job" for de-duplication: the identity when the step pins one, the
// name otherwise. The prefixes keep the two namespaces apart, so a job whose
// NAME happens to look like a uid cannot collide with a real identity.
//
// This is why the defs map is keyed by Key and not by Name: two steps pinning
// DIFFERENT twins of one name are two references, and a name-keyed map would
// collapse them — resolving both to whichever the walk reached last, which is
// the silent substitution R2F-2 exists to make impossible.
func (r StepRef) Key() string {
	if r.UID != "" {
		return "uid:" + r.UID
	}
	return "name:" + r.Name
}

// StepKey is the defs-map key for a step, the lookup half of StepRef.Key.
func StepKey(s Step) string { return StepRefOf(s).Key() }

// Home is the repository a workflow's names are looked up in first (2.4.0,
// GR-16): the repository of a GIT workflow, by the workflow's row. A workflow
// built in the app has none (""), and so does a row that is not there.
//
// A Git workflow cannot pin a step to a job's identity (sync strips `jobUid`:
// names are the law in Git), so its name-only steps need a rule for a name
// that more than one repository holds. The rule is the one every other
// reference follows: the workflow's own repository, and no other (§0a, IN-8;
// from GR-16 until §0a, then Global's). With no home the older rule stands: a
// name that one Git job holds is that job, and a name that several hold is
// refused; whatever it finds runs only on the workflow's agency's scopes
// (stepOutsideWorkflowAgency).
//
// Whoever AUTHORIZES a workflow must ask with the same home the engine runs it
// with (JobScopesAt), or the walk authorizes one job and the engine runs
// another.
//
// A workflow built in the app is at home in its owner agency (2.5.0 C11,
// defect 79): its name-only steps are that agency's jobs and workflows, a Git
// name its repository's, and no other agency's (AgencyHome). With no home they
// were counted among every agency's, so another agency's commit of a job of
// the same name made the step refuse as ambiguous.
func (e *Engine) Home(ctx context.Context, workflowID int64) string {
	var source, repo, owner string
	if err := e.db.QueryRowContext(ctx,
		`SELECT source, COALESCE(repo_id, ?), `+agencyid.Owner("owner_agency")+` FROM workflows WHERE rowid = ?`,
		repoid.Global, workflowID).Scan(&source, &repo, &owner); err != nil {
		return ""
	}
	if source == "git" {
		return repo
	}
	return AgencyHome(owner)
}

// agencyHomePrefix marks a home that is an agency, not a repository: a
// repository id never starts with a NUL.
const agencyHomePrefix = "\x00agency:"

// AgencyHome is the home of a workflow built in the app by the agency: its
// names are that agency's (Home).
func AgencyHome(agency string) string { return agencyHomePrefix + agency }

// homeAgency is the agency of a home that is an agency (AgencyHome), and
// false for a repository's home or none.
func homeAgency(home string) (string, bool) {
	if a, ok := strings.CutPrefix(home, agencyHomePrefix); ok {
		return a, true
	}
	return "", false
}

// homeRepoSQL is the condition, on the row's repo_id, that a Git row is of the
// home's repository: that repository's for a Git workflow's home, and the
// agency's repository for an agency's (AgencyHome).
func homeRepoSQL(home string) (string, any) {
	if a, ok := homeAgency(home); ok {
		return `COALESCE(repo_id, '` + repoid.Global + `') IN (SELECT g.id FROM git_repos g WHERE g.agency_id = ?)`, a
	}
	return `COALESCE(repo_id, '` + repoid.Global + `') = ?`, home
}

// stepOutsideWorkflowAgency reports whether a step of the workflow of a rowid
// would run on a scope that is not the workflow's agency's (runref
// .ScopeOutsideAgency). A workflow that is no longer there confines nothing; a
// Git workflow whose repository is gone has no agency to run for.
// workflowAgencyOf is the agency a workflow belongs to, by id and by name. A
// workflow that is not there is "" (nothing to compare); one whose agency
// cannot be told (its repository is gone) is filed under the built-in agency's
// name, read by id (2.5.2 GR: it may be renamed).
func (e *Engine) workflowAgencyOf(ctx context.Context, workflowID int64) (id, name string, err error) {
	var agency sql.NullString
	err = e.db.QueryRowContext(ctx,
		`SELECT `+runref.WorkflowAgencySQL+` FROM workflows w WHERE w.rowid = ?`, workflowID).Scan(&agency)
	if errors.Is(err, sql.ErrNoRows) {
		return "", agencyid.CurrentGlobalName(ctx, e.db), nil
	}
	if err != nil {
		return "", "", err
	}
	if !agency.Valid {
		return "", agencyid.CurrentGlobalName(ctx, e.db), nil
	}
	var n sql.NullString
	if err := e.db.QueryRowContext(ctx, `SELECT name FROM agencies WHERE id = ?`, agency.String).Scan(&n); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", err
	}
	if !n.Valid || n.String == "" {
		return agency.String, agencyid.CurrentGlobalName(ctx, e.db), nil
	}
	return agency.String, n.String, nil
}

func (e *Engine) stepOutsideWorkflowAgency(ctx context.Context, workflowID int64, scope string) (bool, error) {
	var agency sql.NullString
	err := e.db.QueryRowContext(ctx,
		`SELECT `+runref.WorkflowAgencySQL+` FROM workflows w WHERE w.rowid = ?`, workflowID).Scan(&agency)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !agency.Valid {
		return true, nil
	}
	if scope == "" {
		// 2.5.3 (CA-5): a scopeless step is its job's agency's run, which is the
		// workflow's agency (the step's job is checked to be the workflow's), so
		// it is inside; runref.StepOutsideWorkflowRepository says the same at
		// dispatch.
		return false, nil
	}
	return runref.ScopeOutsideAgency(ctx, e.db, agency.String, scope)
}

// agencyOfHome is the agency a workflow's home repository belongs to: Global
// for Global's repository (since §0a), "" for no home.
//
// A workflow of a repository is confined to its agency in what it names as
// well as in what it runs on. Its Git names are its repository's. The names it
// finds among the definitions built in the app are that agency's and nobody
// else's: the older rule, "the one in-app definition of the name", is another
// agency's job the moment that agency builds one. (Until §0a, IN-8, Global's
// repository's workflows took any agency's.)
func (e *Engine) agencyOfHome(ctx context.Context, home string) string {
	return agencyOfHomeOn(ctx, e.db, home)
}

// rowQuerier is the database, or a transaction with a save not yet committed
// in it: what a step's job is looked up on (resolveJobDefOn).
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// agencyOfHomeOn is agencyOfHome on q.
func agencyOfHomeOn(ctx context.Context, q rowQuerier, home string) string {
	if home == "" {
		return ""
	}
	if a, ok := homeAgency(home); ok {
		return a
	}
	var agency string
	if err := q.QueryRowContext(ctx, `SELECT agency_id FROM git_repos WHERE id = ?`, home).Scan(&agency); err != nil {
		// A home that cannot be read confines to nobody: nothing in-app is found.
		return "\x00no-agency"
	}
	return agency
}

// jobOfAgencySQL is "this row of `jobs` is the agency ?'s" (agencyid.JobSQL;
// an in-app job's owner since 1400), by the no-owner rule: Global's jobs built
// in the app record no owner (NULL), and by the column alone a workflow at home
// in Global found none of them (2.5.0 C11, found with defect 79).
var jobOfAgencySQL = ` AND ` + agencyid.JobOwnerSQL("jobs") + ` = ?`

// lookupJobDefs resolves each step's referenced job def (resolveJobDef): a
// step pinning a uid (R2F-2) by identity alone; otherwise by its name in the
// workflow's agency, both sources at once (2.6.0 DS-4), a jobSource narrowing
// it to that source. A ref absent from the returned map is unresolved (runJob
// warns). home: see Home.
func (e *Engine) lookupJobDefs(ctx context.Context, steps []Step, wfSource, home string) (map[string]jobDef, error) {
	if wfSource == "" {
		wfSource = "git"
	}
	refs := collectStepRefs(steps)
	m := make(map[string]jobDef, len(refs))
	for _, ref := range refs {
		src, jd, ok := e.resolveJobDef(ctx, ref, wfSource, home)
		if !ok {
			continue
		}
		jd.source = src
		m[ref.Key()] = jd
	}
	return m, nil
}

// maxParallel bounds the number of concurrent child dispatches inside a parallel
// step (WB-S4). It reads the global concurrency cap (settings.maxConcurrent,
// default 10) and floors it at 1 so a parallel block always makes progress.
func (e *Engine) maxParallel(ctx context.Context) int {
	var val sql.NullString
	_ = e.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'maxConcurrent'`).Scan(&val)
	if n, err := strconv.Atoi(val.String); err == nil && n >= 1 {
		return n
	}
	return 10
}

// AgencyScope is a job's scope and whose it is: what a grant is asked of (I2).
type AgencyScope struct{ Agency, Scope string }

// JobAgencyScopesAt is JobScopesAt with each scope's agency: the jobs' owners
// (agencyid.JobSQL), which is where each scope's name is looked for and whose
// grant covers it. Distinct pairs, own jobs first, then the sub-workflows'.
func (e *Engine) JobAgencyScopesAt(ctx context.Context, steps []Step, wfSource, home string) ([]AgencyScope, error) {
	seen := map[AgencyScope]bool{}
	var out []AgencyScope
	add := func(jd jobDef) {
		p := AgencyScope{Agency: jd.agency, Scope: jd.scope}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	defs, err := e.lookupJobDefs(ctx, steps, wfSource, home)
	if err != nil {
		return nil, err
	}
	for _, jd := range defs {
		add(jd)
	}
	if err := e.walkSubWorkflowJobs(ctx, steps, wfSource, home, add); err != nil {
		return nil, err
	}
	return out, nil
}

// SubWorkflowJobAgencyScopesAt returns the scope of every job reachable THROUGH
// the sub-workflow steps of a graph (walkSubWorkflowJobs), each with its agency
// (the job's owner, agencyid.JobSQL), for a caller that asks a grant of it
// (I2). An unscoped job yields an empty scope.
func (e *Engine) SubWorkflowJobAgencyScopesAt(ctx context.Context, steps []Step, wfSource, home string) ([]AgencyScope, error) {
	seen := map[AgencyScope]bool{}
	var out []AgencyScope
	err := e.walkSubWorkflowJobs(ctx, steps, wfSource, home, func(jd jobDef) {
		p := AgencyScope{Agency: jd.agency, Scope: jd.scope}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	})
	return out, err
}

// walkSubWorkflowJobs visits the job definitions of every workflow reachable
// through the sub-workflow steps of a graph: the jobs the engine will run on
// the caller's behalf that the graph itself never names (GC-10). home is the
// graph's own (see Home); each child is walked from ITS OWN home, so a Git
// child's steps resolve in the child's repository.
//
// Each child is resolved by loadChildWorkflow, the function the engine itself
// calls when the step runs, so the walk authorizes the workflow that would
// actually run and nothing else. Authorizing against every workflow that merely
// SHARES the name would be wrong in the other direction: names are per-agency,
// so another department could veto this one's trigger, pause and cancel by
// creating a workflow of the same name. A child that does not resolve
// contributes nothing: it will not run either.
//
// The answer is true at the moment it is given. A child that is disabled now
// and enabled before its step is reached runs on an authorization that did not
// see it; closing that window needs the run to carry the resolution it was
// authorized on, which it does not yet.
//
// Descent stops at MaxWorkflowDepth, the engine's own ceiling. A workflow is
// walked again when it is reached at a SHALLOWER depth than before: its
// subtree was cut off earlier at the ceiling, and from nearer the root more of
// it is reachable, and the engine would run that part.
func (e *Engine) walkSubWorkflowJobs(ctx context.Context, steps []Step, wfSource, home string, visit func(jobDef)) error {
	walkedAt := map[int64]int{} // workflow rowid → shallowest depth walked from
	var walk func(steps []Step, source, home string, depth int) error
	walk = func(steps []Step, source, home string, depth int) error {
		if DepthExceeded(depth) {
			return nil
		}
		if source == "" {
			source = "git"
		}
		for _, ref := range collectWorkflowRefs(steps) {
			childSource, childSteps, rowid, childHome, ok := e.loadChildWorkflow(ctx, ref, source, home)
			if !ok {
				continue
			}
			if prev, done := walkedAt[rowid]; done && prev <= depth {
				continue
			}
			walkedAt[rowid] = depth
			defs, err := e.lookupJobDefs(ctx, childSteps, childSource, childHome)
			if err != nil {
				return err
			}
			for _, jd := range defs {
				visit(jd)
			}
			if err := walk(childSteps, childSource, childHome, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	// The children of the addressed workflow run at depth 1.
	return walk(steps, wfSource, home, 1)
}

// WorkflowRef is a sub-workflow step's reference: the name, and the identity
// when the step pins one (WorkflowUID).
type WorkflowRef struct {
	Name string
	UID  string
}

// CollectWorkflowRefs exposes collectWorkflowRefs to `cronomicon validate`,
// which checks a Git workflow's sub-workflow steps against its checkout, and to
// the API, which pins them at a save.
func CollectWorkflowRefs(steps []Step) []WorkflowRef { return collectWorkflowRefs(steps) }

// collectWorkflowRefs lists the sub-workflow references a graph makes, walking
// the same containers collectStepRefs walks.
func collectWorkflowRefs(steps []Step) []WorkflowRef {
	var out []WorkflowRef
	seen := map[WorkflowRef]bool{}
	var walk func([]Step)
	walk = func(ss []Step) {
		for _, s := range ss {
			switch stepKind(s) {
			case "parallel":
				walk(s.Jobs)
			case "sequence":
				walk(s.Steps)
			case "branch":
				if s.Pass != nil {
					walk(s.Pass.Steps)
				}
				if s.Fail != nil {
					walk(s.Fail.Steps)
				}
			case stepKindWorkflow:
				ref := WorkflowRef{Name: s.Workflow, UID: s.WorkflowUID}
				if s.Workflow != "" && !seen[ref] {
					seen[ref] = true
					out = append(out, ref)
				}
			}
		}
	}
	walk(steps)
	return out
}

// resolveJobDef finds a step's job def: by identity when the step pins one
// (R2F-2); otherwise, for a workflow with a home, its agency's one job of the
// name in either source (2.6.0 DS-4); with no home, in
// SourceOrderAcrossAgencies.
func (e *Engine) resolveJobDef(ctx context.Context, ref StepRef, wfSource, home string) (string, jobDef, bool) {
	return resolveJobDefOn(ctx, e.db, ref, wfSource, home)
}

// The reasons a job that is found may not run (FX-A1). The recycle bin's is
// read by the pin of 2.6.0 DS3a (pinTarget): a job there is not pinned.
const (
	reasonJobBinned   = "Refused: the referenced job is in the recycle bin"
	reasonJobDisabled = "Refused: the referenced job is disabled"
)

// resolveJobDefOn is resolveJobDef on q: the database for a run, or the
// transaction of a save that pins the step to what a run would find (2.6.0
// DS3a, PinJobSteps). One lookup for both, so a pin can never name another job
// than the one the engine ran by the name.
func resolveJobDefOn(ctx context.Context, q rowQuerier, ref StepRef, wfSource, home string) (string, jobDef, bool) {
	name := ref.Name
	// scan runs the def query with an arbitrary WHERE and returns the row's own
	// source, so the identity arm reports where the job actually lives rather
	// than where the step guessed it would.
	scan := func(where string, args ...any) (string, jobDef, bool) {
		var rt, sc, th, su, scr, rowSrc string
		var to, retries, backoff int
		var continueOnErr bool
		var ck sql.NullString
		var disabled, binned int
		var uid, agency string
		err := q.QueryRowContext(ctx,
			`SELECT run_type, COALESCE(scope,''), COALESCE(target_host,''), COALESCE(timeout_seconds,0), concurrency_key,
			        COALESCE(retries,0), COALESCE(backoff_seconds,0), COALESCE(continue_on_error,0),
			        COALESCE(ssh_user,''), COALESCE(ssh_credential,''),
			        enabled = 0, deleted_at IS NOT NULL, COALESCE(uid,''), source, COALESCE(`+agencyid.JobSQL("jobs")+`, '`+agencyid.Global+`')
			 FROM jobs WHERE `+where,
			args...).Scan(&rt, &sc, &th, &to, &ck, &retries, &backoff, &continueOnErr, &su, &scr, &disabled, &binned, &uid, &rowSrc, &agency)
		if err != nil {
			return "", jobDef{}, false
		}
		// CA-10 — the identity fold is gated to identity-capable run types here
		// (RP-7), at the single read point, so neither INSERT below can freeze it
		// onto a run the dispatch path would 409/ignore.
		if !execspec.IdentityCapableRunType(rt) {
			su, scr = "", ""
		}
		jd := jobDef{runType: rt, scope: sc, targetHost: th, sshUser: su, sshCred: scr, timeout: to, uid: uid, agency: agency, concurrencyKey: ck.String, retries: retries, backoffSeconds: backoff, continueOnError: continueOnErr}
		// FX-A1 — the row EXISTS, so the lookup has already chosen it; whether it
		// may RUN is a separate question, answered here.
		//
		// This distinction is the whole fix. Filtering `enabled = 1 AND deleted_at
		// IS NULL` in the WHERE instead turns "the job that holds the name" into
		// "a job of the name that is runnable" — so binning a job would not refuse
		// it, it would silently substitute a SAME-NAMED job found elsewhere (before
		// 2.6.0 the other source; across agencies still another agency's): a
		// different script, run type, scope and agency snapshot, reported as
		// success. The lookup resolves on existence, and the barred row still holds
		// its name (question 274), so the search must stop at it.
		//
		// Every other field is carried through even for a barred job: the terminal
		// child run stays honest, JobScopes still authorizes against the real scope,
		// and continue_on_error still decides whether the WALK halts — a job the
		// operator marked best-effort must not become workflow-fatal by being binned.
		switch {
		case binned == 1:
			jd.unavailable = reasonJobBinned
		case disabled == 1:
			jd.unavailable = reasonJobDisabled
		}
		return rowSrc, jd, true
	}

	// R2F-2 — an explicit identity is the whole resolution: one indexed lookup,
	// no source-precedence walk. A pinned step says WHICH job, so there is no
	// fallback to make, and a uid that no longer resolves must REFUSE rather than
	// drop back to a same-named job — the RX purge-recreate semantics, where a
	// new identity is a new job on purpose. This is also what makes a twin pair
	// buildable: the ambiguity refusal below is unreachable from a pinned step.
	if ref.UID != "" {
		if src, jd, ok := scan(`uid = ?`, ref.UID); ok {
			return src, jd, true
		}
		// Dangling. Report at the step's own effective source so the terminal
		// child run still carries a legal source value.
		return SourceOrderAcrossAgencies(ref.Source, wfSource)[0], jobDef{runType: "bash",
			unavailable: "Refused: the job this step points to no longer exists"}, true
	}

	// 2.6.0 DS-4: a workflow with a home looks in its agency's two places, the
	// home's repository and the jobs built in the app by its agency, with no
	// order between them. A name is one definition per agency across both
	// (DS-3, held by the start guard and every writer), so there is no second
	// one for an order to choose against; two that are found are refused, as
	// two jobs built in the app by one agency always were (R2-5; a repository
	// holds a name once, 1320). A step's jobSource is a statement
	// that must hold (question 276): it narrows the lookup to that source, and
	// a job of the other source does not answer it. (The existence rule of
	// FX-A1 holds: a binned or disabled job is found, and refuses the step.)
	if home != "" {
		cond, arg := homeRepoSQL(home)
		where := `name = ? AND source IN ('git', 'cronomicon')
		          AND ((source = 'git' AND ` + cond + `) OR (source = 'cronomicon'` + jobOfAgencySQL + `))`
		args := []any{name, arg, agencyOfHomeOn(ctx, q, home)}
		if ref.Source != "" {
			where += ` AND source = ?`
			args = append(args, ref.Source)
		}
		var nMatches int
		var src sql.NullString
		_ = q.QueryRowContext(ctx, `SELECT COUNT(*), MIN(source) FROM jobs WHERE `+where, args...).Scan(&nMatches, &src)
		switch {
		case nMatches > 1:
			return src.String, jobDef{runType: "bash", source: src.String,
				unavailable: "Refused: this name matches more than one job; qualify the step by identity"}, true
		case nMatches == 1:
			if rowSrc, jd, ok := scan(where, args...); ok {
				return rowSrc, jd, true
			}
		}
		return "", jobDef{}, false
	}
	// With no home there is no agency, and a name may be held by two agencies'
	// jobs, one in each source: the order stays here, as a choice between
	// agencies (DS-4 deletes the order within one agency, and pinning by
	// identity is still how a step says which agency's job it means). R2-5 —
	// a name two jobs of one source hold REFUSES (fail closed, RA-17) rather
	// than running whichever row SQLite returns; R2F-2 gives the operator the
	// way out: re-pick the job in the editor and the step carries its
	// identity instead.
	for _, src := range SourceOrderAcrossAgencies(ref.Source, wfSource) {
		var nMatches int
		_ = q.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM jobs WHERE name = ? AND source = ?`, name, src).Scan(&nMatches)
		if nMatches > 1 {
			return src, jobDef{runType: "bash", source: src,
				unavailable: "Refused: this name matches more than one job; qualify the step by identity"}, true
		}
		if _, jd, ok := scan(`name = ? AND source = ?`, name, src); ok {
			return src, jd, true
		}
	}
	return "", jobDef{}, false
}

// collectStepRefs walks the step graph and returns the distinct job references
// it makes, in first-appearance order.
//
// R2F-2 turned this from a name → source map into a list of StepRefs, because a
// name is no longer enough to say which job a step means. Two refs that share a
// Key collapse with LAST write winning the value — the map's old semantics, kept
// so a graph whose two same-named steps disagree about jobSource resolves
// exactly as it did before, while the ORDER (first appearance) is what the
// compose-time checks iterate, so their messages and audit rows stay stable.
//
// PS-1b: this walk must reach EVERY job node, by exactly the same recursion
// flattenJobNodes uses. It previously stopped at a parallel arm's own name and
// had no sequence case at all, so a job inside a sequence arm never entered the
// list — and a ref absent from here is absent from lookupJobDefs, which makes
// runJob fall back to a synthetic jobDef (bash, the workflow's scope) and keeps
// the job out of Engine.JobScopes, so workflowScopesPermit authorizes the run
// without ever consulting that job's scope.
func collectStepRefs(steps []Step) []StepRef {
	var out []StepRef
	at := map[string]int{} // Key → index in out
	add := func(ref StepRef) {
		if i, ok := at[ref.Key()]; ok {
			out[i] = ref // last write wins the value, first appearance keeps the slot
			return
		}
		at[ref.Key()] = len(out)
		out = append(out, ref)
	}
	var walk func([]Step)
	walk = func(ss []Step) {
		for _, s := range ss {
			switch stepKind(s) {
			case "job":
				if s.Name != "" {
					add(StepRefOf(s))
				}
			case "parallel":
				// An arm is a leaf job or a sequence — recursing handles both.
				walk(s.Jobs)
			case "sequence":
				walk(s.Steps)
			case "branch":
				if s.Pass != nil {
					walk(s.Pass.Steps)
				}
				if s.Fail != nil {
					walk(s.Fail.Steps)
				}
			case stepKindWorkflow:
				// SW: a workflow step references no JOB of its own. Its children
				// resolve their own defs when the child run triggers, against the
				// CHILD's source — deliberately not flattened into the parent's
				// lookup, which would make a rename in one workflow able to break
				// another's job resolution.
			}
		}
	}
	walk(steps)
	return out
}

// ─── Shared helpers ───────────────────────────────────────────────────────────

// stepKind returns a step's effective type, resolving the empty type to "job".
//
// ValidateSteps legislates that an omitted type means "job" (a bare
// {name: deploy} is a legal step), but the walkers each switched on Step.Type
// raw, so an untyped step matched no case: it received no node ID, never
// entered the job-defs lookup, and was silently skipped at execution. Every
// switch over a step's type goes through here so the engine agrees with the
// validator about what a graph contains.
// stepKindWorkflow is the SW step type: a step that runs another workflow.
const stepKindWorkflow = "workflow"

func stepKind(s Step) string {
	if s.Type == "" {
		return "job"
	}
	return s.Type
}

// FlattenSteps returns an ordered list of all job names across all arms of the
// step graph, recursing into nested branches (PP-H8 c — the prior single-level
// version missed jobs in nested branches).
func FlattenSteps(steps []Step) []string {
	nodes := flattenJobNodes(steps)
	jobs := make([]string, 0, len(nodes))
	for _, n := range nodes {
		jobs = append(jobs, n.Name)
	}
	return jobs
}

// flattenJobNodes returns pointers to every job NODE in the graph in order,
// recursing into nested branches and parallel blocks. Pointers index into the
// passed slice so callers can read/assign per-node fields (e.g. nodeID).
func flattenJobNodes(steps []Step) []*Step {
	var out []*Step
	var walk func([]Step)
	walk = func(ss []Step) {
		for i := range ss {
			switch stepKind(ss[i]) {
			case "job":
				out = append(out, &ss[i])
			case "parallel":
				// PS-1: an arm is a leaf job or a sequence — walking the arm list
				// handles both (and keeps the pointer-into-slice contract).
				walk(ss[i].Jobs)
			case "sequence":
				walk(ss[i].Steps)
			case "branch":
				if ss[i].Pass != nil {
					walk(ss[i].Pass.Steps)
				}
				if ss[i].Fail != nil {
					walk(ss[i].Fail.Steps)
				}
			}
		}
	}
	walk(steps)
	return out
}

// flattenWorkflowNodes returns pointers to every SUB-WORKFLOW node (SW).
//
// Separate from flattenJobNodes rather than folded into it: a workflow step
// produces a workflow_runs row, not a runs row, so it must NOT appear in
// jobTraceIDs (which callers read as "the child job runs") — but it still needs
// a minted node id, both to key its child's parent_node_id and so the canvas can
// address it.
func flattenWorkflowNodes(steps []Step) []*Step {
	var out []*Step
	var walk func([]Step)
	walk = func(ss []Step) {
		for i := range ss {
			switch stepKind(ss[i]) {
			case stepKindWorkflow:
				out = append(out, &ss[i])
			case "parallel":
				walk(ss[i].Jobs)
			case "sequence":
				walk(ss[i].Steps)
			case "branch":
				if ss[i].Pass != nil {
					walk(ss[i].Pass.Steps)
				}
				if ss[i].Fail != nil {
					walk(ss[i].Fail.Steps)
				}
			}
		}
	}
	walk(steps)
	return out
}

// assignNodeIDs mints a fresh trace ID for every job node in the graph (PP-H8).
// Mutates the steps in place (slices/branch pointers are shared with the walk).
func assignNodeIDs(steps []Step) {
	for _, n := range flattenJobNodes(steps) {
		n.NodeID = db.NewTraceID()
	}
	// SW: sub-workflow nodes get ids too. Without one, a parent with two
	// workflow steps cannot tell its children apart and the canvas cannot place
	// either of them.
	for _, n := range flattenWorkflowNodes(steps) {
		n.NodeID = db.NewTraceID()
	}
}

// EvaluateCondition evaluates a branch condition against accumulated job
// results (matches prototype's evaluateCondition).
func EvaluateCondition(cond *Condition, results map[string]*JobResult) bool {
	if cond == nil {
		return false
	}
	ref, ok := results[cond.JobRef]
	if !ok || ref == nil {
		return false
	}
	switch cond.Type {
	case "job_status":
		return ref.Status == "success"
	case "output_match":
		actual, ok := ref.Outputs[cond.Field]
		if !ok {
			return false
		}
		switch cond.Operator {
		case "==":
			return actual == cond.Value
		case "!=":
			return actual != cond.Value
		case "contains":
			return strings.Contains(actual, cond.Value)
		}
	}
	return false
}

// collectBranchRefs returns the set of job names referenced by branch
// conditions (failures in those jobs shouldn't halt the workflow).
func collectBranchRefs(steps []Step) map[string]bool {
	refs := map[string]bool{}
	var collect func([]Step)
	collect = func(ss []Step) {
		for _, s := range ss {
			switch s.Type {
			case "branch":
				if s.Condition != nil {
					refs[s.Condition.JobRef] = true
				}
				if s.Pass != nil {
					collect(s.Pass.Steps)
				}
				if s.Fail != nil {
					collect(s.Fail.Steps)
				}
			case "parallel": // PS-1: arms may hold sequences holding branches
				collect(s.Jobs)
			case "sequence":
				collect(s.Steps)
			}
		}
	}
	collect(steps)
	return refs
}

// snapshotSteps serializes a step graph (with its minted node IDs) to JSON plus a
// sha256 hash, for the per-run reproducibility snapshot (WB-D1). Returns ("","")
// for an empty graph so the columns stay NULL.
func snapshotSteps(steps []Step) (string, string) {
	if len(steps) == 0 {
		return "", ""
	}
	b, err := json.Marshal(steps)
	if err != nil {
		return "", ""
	}
	sum := sha256.Sum256(b)
	return string(b), hex.EncodeToString(sum[:])
}

// ParseSteps unmarshals the JSON steps column from the workflows table.
func ParseSteps(raw string) ([]Step, error) {
	if raw == "" || raw == "[]" {
		return nil, nil
	}
	var steps []Step
	if err := json.Unmarshal([]byte(raw), &steps); err != nil {
		return nil, fmt.Errorf("parse workflow steps: %w", err)
	}
	return steps, nil
}

// ─── Structural validation (WB-S5) ─────────────────────────────────────────────

// ValidationError is one structural/enum problem found in a step graph. Step
// names the offending step (or its parent for shape errors); Field narrows it to
// a property where useful. Serialized into the dry-run (WB-A1) response and the
// write-path 422 details.
type ValidationError struct {
	Step    string `json:"step,omitempty"`
	Field   string `json:"field,omitempty"`
	Message string `json:"message"`
}

// ValidateSteps checks a step graph's structure and enums (WB-S5) without
// touching the DB — referential checks (job-existence, same-path duplicate) live
// at the call site. It recurses into branch arms so a nested git-authored graph
// is validated to the same standard as an in-app one. An empty graph is valid.
//
// Checks:
//   - Step.Type ∈ {job, parallel, branch, sequence} (empty defaults to job).
//   - a job step has a Name and no jobs[]/steps[]/branch fields.
//   - a parallel step has ≥1 arm; each arm is a named leaf job OR a sequence
//     (PS-1 — a serial chain running concurrently with its sibling arms).
//   - a sequence step has ≥1 step; its steps validate as an ordered sub-walk.
//   - a branch step has Condition + Pass + Fail; Condition.Type ∈
//     {job_status, output_match}; for output_match, Operator ∈ {==,!=,contains}
//     and Field is set; Condition.JobRef is set.
//   - every Inputs[].FromStep references a step name produced upstream.
//     Concurrent parallel arms cannot see each other's producers; a sequence
//     arm's own steps see earlier steps of the same arm.
func ValidateSteps(steps []Step) []ValidationError {
	errs := []ValidationError{}
	upstream := map[string]bool{}
	validateStepSeq(steps, upstream, &errs)
	return errs
}

// validateStepSeq validates one ordered sequence of steps. `upstream` holds the
// names of steps produced before this sequence; it is extended in place as each
// step's outputs become available to its successors (so A12 input refs resolve to
// real upstream producers, and siblings in a parallel block can't see each other).
func validateStepSeq(steps []Step, upstream map[string]bool, errs *[]ValidationError) {
	for i := range steps {
		step := steps[i]
		typ := step.Type
		if typ == "" {
			typ = "job"
		}
		switch typ {
		case "job":
			if step.Name == "" {
				addStepErr(errs, step, "name", "job step requires a name")
			}
			if len(step.Jobs) > 0 {
				addStepErr(errs, step, "jobs", "jobs[] is only valid on a parallel step")
			}
			if len(step.Steps) > 0 {
				addStepErr(errs, step, "steps", "steps[] is only valid on a sequence step")
			}
			if step.Pass != nil || step.Fail != nil || step.Condition != nil {
				addStepErr(errs, step, "type", "condition/pass/fail are only valid on a branch step")
			}
			validateInputs(step, upstream, errs)
			validateRetry(step, errs)
			validateJobSource(step, errs)
			if step.Name != "" {
				upstream[step.Name] = true
			}

		case "sequence":
			if len(step.Steps) == 0 {
				addStepErr(errs, step, "steps", "sequence step requires at least one step")
			}
			// A standalone sequence is an inline serial chain: its steps extend
			// upstream in place, exactly as if they were written at this level.
			validateStepSeq(step.Steps, upstream, errs)

		case "parallel":
			if len(step.Jobs) == 0 {
				addStepErr(errs, step, "jobs", "parallel step requires at least one arm")
			}
			// Validate each arm against the upstream set as it stood BEFORE the
			// block — concurrent siblings can't consume each other's outputs. A
			// sequence arm's steps see earlier steps of the SAME arm (serial), so
			// each arm walks its own copy; every arm's producers become upstream
			// only after the whole block (PS-1).
			produced := map[string]bool{}
			for j := range step.Jobs {
				pj := step.Jobs[j]
				switch pj.Type {
				case "sequence":
					if len(pj.Steps) == 0 {
						addStepErr(errs, pj, "steps", "sequence arm requires at least one step")
					}
					armUp := copyBoolSet(upstream)
					validateStepSeq(pj.Steps, armUp, errs)
					for name := range armUp {
						if !upstream[name] {
							produced[name] = true
						}
					}
				case "", "job":
					if pj.Name == "" {
						addStepErr(errs, pj, "name", "parallel job requires a name")
					}
					if len(pj.Jobs) > 0 || len(pj.Steps) > 0 || pj.Pass != nil || pj.Fail != nil || pj.Condition != nil {
						addStepErr(errs, pj, "jobs", "a parallel arm must be a plain job or a sequence")
					}
					validateInputs(pj, upstream, errs)
					validateRetry(pj, errs)
					validateJobSource(pj, errs)
					if pj.Name != "" {
						produced[pj.Name] = true
					}
				default:
					// SW is deliberately NOT allowed as a bare parallel arm in v1.
					// walkSteps' arm loop distinguishes exactly two shapes (leaf job
					// vs sequence), and widening it is a separate change; wrapping
					// the sub-workflow in a one-step sequence gives the same result
					// today with no new concurrency semantics to reason about.
					addStepErr(errs, pj, "type", "a parallel arm must be a plain job or a sequence "+
						"(wrap a workflow step in a sequence to run it as an arm)")
				}
			}
			for name := range produced {
				upstream[name] = true
			}

		case "branch":
			validateBranch(step, upstream, errs)
			// Both arms' producers are visible downstream (the skipped arm is
			// recorded with status=skipped, so its names exist in results). Walk
			// each arm with its own copy of upstream (arms are independent paths),
			// then merge what they produced back so successor steps can ref them.
			if step.Pass != nil {
				armUp := copyBoolSet(upstream)
				validateStepSeq(step.Pass.Steps, armUp, errs)
				mergeBoolSet(upstream, armUp)
			}
			if step.Fail != nil {
				armUp := copyBoolSet(upstream)
				validateStepSeq(step.Fail.Steps, armUp, errs)
				mergeBoolSet(upstream, armUp)
			}

		case stepKindWorkflow:
			// SW. A sub-workflow step needs BOTH a name (its position in the
			// parent's results map, which {fromStep} addresses) and a workflow to
			// run. Referential checks — does that workflow exist, and does the
			// reference close a cycle — live at the call site with the DB, like
			// the job-existence check.
			if step.Name == "" {
				addStepErr(errs, step, "name", "workflow step requires a name")
			}
			if strings.TrimSpace(step.Workflow) == "" {
				addStepErr(errs, step, "workflow", "workflow step requires a workflow to run")
			}
			if len(step.Jobs) > 0 || len(step.Steps) > 0 || step.Pass != nil || step.Fail != nil || step.Condition != nil {
				addStepErr(errs, step, "type", "jobs/steps/condition/pass/fail are not valid on a workflow step")
			}
			validateInputs(step, upstream, errs)
			validateRetry(step, errs)
			if step.Name != "" {
				upstream[step.Name] = true
			}

		default:
			addStepErr(errs, step, "type", "unknown step type "+strconv.Quote(step.Type)+" (want job|parallel|branch|sequence|workflow)")
		}
	}
}

// validateBranch checks a branch step's required arms and condition shape.
func validateBranch(step Step, upstream map[string]bool, errs *[]ValidationError) {
	if step.Condition == nil {
		addStepErr(errs, step, "condition", "branch step requires a condition")
	} else {
		c := step.Condition
		switch c.Type {
		case "job_status":
			// JobRef required; no field/operator/value.
		case "output_match":
			if c.Field == "" {
				addStepErr(errs, step, "condition.field", "output_match condition requires a field")
			}
			switch c.Operator {
			case "==", "!=", "contains":
			default:
				addStepErr(errs, step, "condition.operator", "output_match operator must be one of ==, !=, contains")
			}
		case "":
			addStepErr(errs, step, "condition.type", "condition requires a type (job_status|output_match)")
		default:
			addStepErr(errs, step, "condition.type", "unknown condition type "+strconv.Quote(c.Type)+" (want job_status|output_match)")
		}
		if c.JobRef == "" {
			addStepErr(errs, step, "condition.jobRef", "condition requires a jobRef")
		}
	}
	if step.Pass == nil {
		addStepErr(errs, step, "pass", "branch step requires a pass arm")
	}
	if step.Fail == nil {
		addStepErr(errs, step, "fail", "branch step requires a fail arm")
	}
}

// validateInputs checks each declared A12 input's FromStep resolves to a producer
// seen upstream of the consuming step.
func validateInputs(step Step, upstream map[string]bool, errs *[]ValidationError) {
	for key, ref := range step.Inputs {
		// Reserved-namespace guard (W4, N-D1): a step input's KEY is the env var it
		// injects into the child run, so it may not be an CRONOMICON_* name — those are
		// injector-owned references, not operator-set values.
		if envref.HasCronomiconPrefix(key) {
			addStepErr(errs, step, "inputs."+key, "input key is reserved: a workflow step may not define an CRONOMICON_* env key (these are references Cronomicon injects into runs, not values you set)")
		}
		if ref.FromStep == "" {
			addStepErr(errs, step, "inputs."+key, "input must name an upstream step (fromStep)")
			continue
		}
		if !upstream[ref.FromStep] {
			addStepErr(errs, step, "inputs."+key, "input references unknown upstream step: "+ref.FromStep)
		}
	}
}

// validateRetry rejects negative per-step retry config (WB-R1).
// validateJobSource refuses a jobSource that names no source (2.6.0, the
// review of DS3, finding 4). A jobSource is a statement that must hold
// (question 276): only a job of that source answers the step, so a value that
// is neither source can never be answered, and before 2.6.0 the composer and
// the engine read such a value differently. Empty is "either".
func validateJobSource(step Step, errs *[]ValidationError) {
	switch step.Source {
	case "", "git", "cronomicon":
	default:
		addStepErr(errs, step, "jobSource", "jobSource "+strconv.Quote(step.Source)+" names no source (want git or cronomicon, or none)")
	}
}

func validateRetry(step Step, errs *[]ValidationError) {
	if step.Retries != nil && *step.Retries < 0 {
		addStepErr(errs, step, "retries", "retries must be ≥ 0")
	}
	if step.BackoffSeconds != nil && *step.BackoffSeconds < 0 {
		addStepErr(errs, step, "backoffSeconds", "backoffSeconds must be ≥ 0")
	}
}

func addStepErr(errs *[]ValidationError, step Step, field, msg string) {
	name := step.Name
	if name == "" {
		name = step.Label
	}
	*errs = append(*errs, ValidationError{Step: name, Field: field, Message: msg})
}

func copyBoolSet(m map[string]bool) map[string]bool {
	out := make(map[string]bool, len(m))
	maps.Copy(out, m)
	return out
}

func mergeBoolSet(dst, src map[string]bool) {
	for k, v := range src {
		if v {
			dst[k] = true
		}
	}
}

// ─── Activity emission ────────────────────────────────────────────────────────

// ActivityParams is the activity-row payload; it now lives in the shared auditlog
// package (CC.13). Aliased here so existing workflow.ActivityParams{…} call sites
// (the engine and the execution-mount handlers) keep compiling.
type ActivityParams = auditlog.ActivityParams

// EmitActivity inserts an activity row via the single shared auditlog writer
// (CC.13). Used by both the workflow engine and the execution mount (handlers).
func EmitActivity(ctx context.Context, database *sql.DB, p ActivityParams) error {
	return auditlog.WriteActivity(ctx, database, p)
}

// InsertChangeLog writes a change_log row via the single shared auditlog writer
// (CC.13). Optional columns (target, details) are now stored as empty strings
// (CC-D2), where this writer previously wrote NULLs. agency is the object's
// (2.5.0 C1, question 74).
func InsertChangeLog(ctx context.Context, database *sql.DB, agency, actor, category, action, target, details string) error {
	return auditlog.WriteChangeLog(ctx, database, agency, actor, category, action, target, details)
}

// ─── SQL helpers ─────────────────────────────────────────────────────────────

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ─── Orphan Workflow Reaper ──────────────────────────────────────────────────

// WithShutdownWG registers a WaitGroup the background reaper joins (PP-L15).
func (e *Engine) WithShutdownWG(wg *sync.WaitGroup) *Engine {
	e.shutdownWG = wg
	return e
}

// Start runs the startup orphan sweep and starts the periodic safety-net reaper.
func (e *Engine) Start(ctx context.Context) {
	e.sweepOrphansOnStartup(ctx)

	if e.shutdownWG != nil {
		e.shutdownWG.Add(1)
	}
	go func() {
		if e.shutdownWG != nil {
			defer e.shutdownWG.Done()
		}
		e.reapOrphansLoop(ctx)
	}()
}

// liveWalks holds the workflow runs this process is walking, whichever engine
// started them, each with its walk's cancel func. The scheduler starts before the API's engine, and promotes the
// deferred starts that came due while the server was down at once, so a run that
// is 'running' at the startup sweep may be this process's own (2.7.2): it was
// marked failed under its walk.
var liveWalks sync.Map

// Why the orphan reaper ended a workflow run, as its page and its alert say it.
// The child runs it ends with it keep the code orchestrator_lost.
const (
	orphanedByRestart = "Cronomicon restarted while the workflow was running, and a workflow does not resume"
	orphanedByAge     = "it had been running for more than 24 hours, the longest a workflow is followed"
	orphanedWithIts   = "the workflow that started it had been running for more than 24 hours, the longest one is followed"
)

// sweepOrphansOnStartup reconciles every workflow run still 'running' at process
// start that this process is not walking itself.
func (e *Engine) sweepOrphansOnStartup(ctx context.Context) {
	// Query all workflow runs still 'running'
	rows, err := e.db.QueryContext(ctx, `
		SELECT id, workflow_name, workflow_id, COALESCE(started_at,''), triggered_by
		FROM workflow_runs
		WHERE status='running'`)
	if err != nil {
		e.log.Error("workflow: query running workflows at startup failed", "error", err)
		return
	}
	defer rows.Close()

	type wfOrphan struct {
		id           string
		workflowName string
		workflowID   int64
		startedAt    string
		triggeredBy  string
	}
	var orphans []wfOrphan
	for rows.Next() {
		var o wfOrphan
		if err := rows.Scan(&o.id, &o.workflowName, &o.workflowID, &o.startedAt, &o.triggeredBy); err != nil {
			e.log.Error("workflow: scan running workflow row failed", "error", err)
			continue
		}
		if _, live := liveWalks.Load(o.id); live {
			continue
		}
		orphans = append(orphans, o)
	}

	n := 0
	for _, o := range orphans {
		e.reconcileWorkflowOrphan(ctx, o, runreason.OrchestratorLost, orphanedByRestart)
		n++
	}
	if n > 0 {
		e.log.Warn("workflow: reconciled orphaned workflow runs at startup (orchestrator_lost)", "count", n)
	}
}

// reapOrphansLoop runs the periodic safety-net reaper.
func (e *Engine) reapOrphansLoop(ctx context.Context) {
	staleAfter := 24 * time.Hour
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.reapOrphansOnce(ctx, staleAfter)
		}
	}
}

// reapOrphansOnce reconciles workflow runs running past the stale window.
func (e *Engine) reapOrphansOnce(ctx context.Context, staleAfter time.Duration) int {
	cutoff := time.Now().UTC().Add(-staleAfter).Format(time.RFC3339)
	rows, err := e.db.QueryContext(ctx, `
		SELECT id, workflow_name, workflow_id, COALESCE(started_at,''), triggered_by
		FROM workflow_runs
		WHERE status='running' AND started_at IS NOT NULL AND started_at < ?`, cutoff)
	if err != nil {
		e.log.Error("workflow: periodic query running workflows failed", "error", err)
		return 0
	}
	defer rows.Close()

	type wfOrphan struct {
		id           string
		workflowName string
		workflowID   int64
		startedAt    string
		triggeredBy  string
	}
	var orphans []wfOrphan
	for rows.Next() {
		var o wfOrphan
		if err := rows.Scan(&o.id, &o.workflowName, &o.workflowID, &o.startedAt, &o.triggeredBy); err != nil {
			e.log.Error("workflow: scan running workflow row failed", "error", err)
			continue
		}
		orphans = append(orphans, o)
	}

	n := 0
	for _, o := range orphans {
		e.reconcileWorkflowOrphan(ctx, o, runreason.OrchestratorLost, orphanedByAge)
		n++
	}
	return n
}

// reconcileWorkflowOrphan transitions a workflow run and its child runs to
// failure: reason is the code its child runs carry, why the words on the
// workflow's own page. It raises the workflow's one alert (2.7.2, the owner):
// the child runs it ends raise none, and a run ended here told nobody. The
// 24-hour reaper may end a run whose walk is alive, here: it is stopped, and
// the sub-workflows under it are ended with it, or they would go on starting
// jobs for a workflow that had said it was over.
func (e *Engine) reconcileWorkflowOrphan(ctx context.Context, o struct {
	id           string
	workflowName string
	workflowID   int64
	startedAt    string
	triggeredBy  string
}, reason, why string) {
	now := timetext.Now()
	var durationMs int64
	if o.startedAt != "" {
		if t, err := time.Parse(time.RFC3339, o.startedAt); err == nil {
			durationMs = max(time.Since(t).Milliseconds(), 0)
		}
	}

	// Idempotently update status to failure.
	res, err := e.db.ExecContext(ctx, `
		UPDATE workflow_runs SET status = 'failure', completed_at = ?, duration_ms = ?,
		       -- After what noteHalt had already recorded; a cancelled run says it was cancelled.
		       queued_reason = CASE WHEN cancelled = 1 THEN queued_reason
		                            WHEN COALESCE(queued_reason, '') = '' THEN ?
		                            ELSE queued_reason || '; ' || ? END
		WHERE id = ? AND status = 'running'
	`, now, durationMs, why, why, o.id)
	if err != nil {
		e.log.Error("workflow: reconcile update failed", "id", o.id, "error", err)
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return // already reconciled or finished
	}

	if walk, live := liveWalks.Load(o.id); live {
		walk.(context.CancelFunc)()
	}
	e.log.Warn("workflow: reconciled orphaned workflow run", "id", o.id, "name", o.workflowName)

	// Emit workflow-end activity.
	if err := EmitActivity(ctx, e.db, ActivityParams{
		Kind:         "workflow-end",
		Outcome:      "failure",
		Actor:        o.triggeredBy,
		WorkflowName: o.workflowName,
		WorkflowID:   o.workflowID,
		TraceID:      o.id,
		DurationMs:   durationMs,
		Details:      reason,
	}); err != nil {
		e.log.Error("workflow: emit activity for orphaned workflow failed", "error", err)
	}

	// Also mark all non-terminal child runs of this workflow run as failed/skipped,
	// so they don't hang in queued/running forever.
	_, err = e.db.ExecContext(ctx, `
		UPDATE runs
		SET status = 'failure', queued_reason = ?, completed_at = ?, duration_ms = 0
		WHERE workflow_run_id = ? AND status IN ('queued', 'running')
	`, reason, now, o.id)
	if err != nil {
		e.log.Error("workflow: reconcile child runs failed", "workflow_run_id", o.id, "error", err)
	}
	if why == orphanedByAge {
		why = orphanedWithIts
	}
	for _, id := range e.childWorkflowRuns(ctx, o.id) {
		child := o
		child.id = id
		err := e.db.QueryRowContext(ctx, `SELECT workflow_name, COALESCE(workflow_id, 0), COALESCE(started_at, ''), triggered_by
			FROM workflow_runs WHERE id = ? AND status = 'running'`, id).Scan(&child.workflowName, &child.workflowID, &child.startedAt, &child.triggeredBy)
		if err == nil {
			e.reconcileWorkflowOrphan(ctx, child, reason, why)
		} else if !errors.Is(err, sql.ErrNoRows) {
			e.log.Error("workflow: read a sub-workflow of an orphan", "id", id, "error", err)
		}
	}
	e.alertStopped(ctx, o.id, o.workflowName)
}

// ─── SW: the sub-workflow nesting ceiling ───────────────────────────────────

// MaxWorkflowDepth is the nesting ceiling (PF-Q13).
//
// A Go constant rather than a setting, for the reason the reaction depth
// ceiling gives verbatim: this is a safety backstop, not a tuning knob, and
// exposing it invites raising it to 50 — which converts a contained runaway
// into an uncontained one.
//
// It composes with reaction.MaxDepth rather than sharing it. A sub-workflow
// inside a reaction chain consumes BOTH budgets independently, because they
// count different things: how deep the nesting goes, and how many times work
// has triggered more work. Collapsing them would make either ceiling
// unpredictable from the other's vantage point.
const MaxWorkflowDepth = 3

// DepthExceeded reports whether a child at this depth would breach the ceiling.
func DepthExceeded(childDepth int) bool { return childDepth > MaxWorkflowDepth }

// SourceOrderAcrossAgencies is the order in which a step's name is looked for
// where no agency is known (a workflow with no home; the composer's look
// among every agency's jobs): an explicit per-step jobSource alone, otherwise
// the workflow's own source first and the other second.
//
// Within ONE agency there is no order since 2.6.0 (DS-4): a name is one
// definition per agency across both sources (DS-3), and a workflow with a
// home looks in its agency's two places at once (resolveJobDef,
// loadChildWorkflow). Across agencies a name may still be held twice, one
// agency's job built in the app and another's file, and where nothing says
// which agency is meant this order is what chooses, as it did before 2.6.0;
// changing it would change what such a step runs (DS-5). It was A11's step
// precedence, and the compose-time checks share it so that AUTHORIZATION ASKS
// THE SAME QUESTION EXECUTION WILL ANSWER (R2-3).
func SourceOrderAcrossAgencies(override, wfSource string) []string {
	if override != "" {
		return []string{override}
	}
	other := "cronomicon"
	if wfSource == "cronomicon" {
		other = "git"
	}
	return []string{wfSource, other}
}

// CollectStepRefs exposes the graph's distinct job references to the
// compose-time authorization checks (R2-3, widened by R2F-2), so they resolve
// each step exactly as the engine will. Without the source override a step
// carrying `jobSource: git` would be authorized against the cronomicon job of the
// same name and then execute the git one; without the uid, a pinned step would
// be authorized against whichever twin the name-precedence walk reached — the
// same failure with the ambiguity moved one level down.
func CollectStepRefs(steps []Step) []StepRef { return collectStepRefs(steps) }

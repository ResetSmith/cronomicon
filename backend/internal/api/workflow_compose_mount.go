package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/calendar"
	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/entitycode"
	"github.com/ResetSmith/cronomicon/internal/envref"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/notices"
	"github.com/ResetSmith/cronomicon/internal/timetext"
	"github.com/ResetSmith/cronomicon/internal/workflow"
)

// mountWorkflowCompose owns the in-app Workflow composition write surface (A11 /
// v20 Phase 4). An cronomicon-source Workflow is a DB-authored step graph over jobs;
// git-source workflows are read-only here (409). Coexists with the existing
// PATCH /workflows/{id} (disabled toggle) and POST /workflows/{id}/trigger.
//
// Routes (behind requireCompose):
//
//	POST   /api/v1/workflows               create an cronomicon-source workflow
//	POST   /api/v1/workflows/validate      dry-run validate a step graph (WB-A1; no write)
//	PUT    /api/v1/workflows/{workflowId}   edit an cronomicon-source workflow (409 on git)
//	DELETE /api/v1/workflows/{workflowId}   delete an cronomicon-source workflow (409 on git)
func (s *Server) mountWorkflowCompose(mux *http.ServeMux) {
	mux.Handle("POST /api/v1/workflows", s.requireCompose(http.HandlerFunc(s.createWorkflow)))
	mux.Handle("POST /api/v1/workflows/validate", s.requireCompose(http.HandlerFunc(s.validateWorkflow)))
	mux.Handle("PUT /api/v1/workflows/{workflowId}", s.requireCompose(http.HandlerFunc(s.updateWorkflow)))
	mux.Handle("DELETE /api/v1/workflows/{workflowId}", s.requireCompose(http.HandlerFunc(s.deleteWorkflow)))
}

type workflowComposeInput struct {
	Name         string                 `json:"name"`
	Description  string                 `json:"description"`
	Enabled      *bool                  `json:"enabled"`
	Steps        json.RawMessage        `json:"steps"`
	ScheduleRefs []string               `json:"scheduleRefs"`
	Schedules    []composeScheduleEntry `json:"schedules"`
	// Layout is the advisory canvas node-position map (WC-P7): {"<nodeId>":{"x":n,
	// "y":n}, …}. Stored verbatim in workflows.layout_json; NEVER affects steps or
	// steps_hash. The graph editor sends it; the linear editor omits it (and an
	// omitted layout preserves any existing one — see writeComposedWorkflow).
	Layout json.RawMessage `json:"layout"`
	// OwnerAgency is whose a workflow being CREATED is while it has no jobs
	// (question 52): read on a create only, as a job's and a schedule's are.
	// A workflow's agency follows its jobs once it has any (GR-6).
	OwnerAgency string `json:"ownerAgency,omitempty"`
	// ForbidCalendars and AllowCalendars are the workflow's own calendars
	// (2.5.3, CA-30): they decide whether it starts; its steps' jobs' do not
	// (CA-33).
	ForbidCalendars []string `json:"forbidCalendars,omitempty"`
	AllowCalendars  []string `json:"allowCalendars,omitempty"`
}

// validateWorkflow is the dry-run endpoint (WB-A1): it runs the same structural,
// duplicate, and job-existence checks as the write path but persists nothing and
// always returns 200 {ok, errors[]} so the editor can surface inline feedback
// before committing (WB-E6). A malformed body is the one hard 422. Behind
// requireCompose like the rest of the compose surface.
func (s *Server) validateWorkflow(w http.ResponseWriter, r *http.Request) {
	var in workflowComposeInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid request body")
		return
	}
	r = withComposeAgency(r, creationComposeAgency(r, in.OwnerAgency)) // 2.5.0 C11 (compose_home.go)
	errs := []workflow.ValidationError{}
	if name := strings.TrimSpace(in.Name); name != "" && !composeNameRe.MatchString(name) {
		errs = append(errs, workflow.ValidationError{Field: "name", Message: "invalid workflow name (want " + composeNameRe.String() + ")"})
	}
	steps, err := workflow.ParseSteps(string(in.Steps))
	if err != nil {
		errs = append(errs, workflow.ValidationError{Field: "steps", Message: "invalid steps: " + err.Error()})
	} else {
		errs = append(errs, s.validateComposedWorkflowSteps(r.Context(), strings.TrimSpace(in.Name), steps)...)
		// AF-2 — the dry run reports on the same graph the write would accept, so
		// it answers for jobs the caller may author and no others. Reported as a
		// validation error rather than a 403: this endpoint always returns 200
		// {ok,errors} by contract (WB-E6), and the editor renders the list inline.
		// It also keeps the dry run from becoming an existence oracle for another
		// department's jobs — the answer is the same shape either way.
		actorID, _ := auth.IdentityFrom(r.Context())
		for _, name := range unauthoredStepJobs(r, s, actorID, steps) {
			errs = append(errs, workflow.ValidationError{
				Step:    name,
				Message: "you may not compose jobs in this job's scope: " + name,
			})
		}
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": len(errs) == 0, "errors": errs})
}

func (s *Server) createWorkflow(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.IdentityFrom(r.Context())
	var in workflowComposeInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid request body")
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if !composeNameRe.MatchString(in.Name) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid workflow name (want "+composeNameRe.String()+")")
		return
	}
	r = withComposeAgency(r, creationComposeAgency(r, in.OwnerAgency)) // 2.5.0 C11 (compose_home.go)
	// RH: a binned workflow still holds its name — see createJob.
	// R2-5 — per-agency uniqueness, derived from the graph's jobs (a workflow
	// has no scope of its own). Same generic-refusal rule as jobs.
	steps, perr := workflow.ParseSteps(string(in.Steps))
	if perr == nil {
		owner, _, ok := s.workflowSaveOwner(w, r, id, steps, in.OwnerAgency, "")
		if !ok {
			return
		}
		conflict, cerr := execspec.WorkflowNamePoolConflict(r.Context(), s.db, "cronomicon", in.Name, owner, "")
		if cerr != nil {
			httpx.Fail500(w, s.log, "db_error", cerr)
			return
		}
		if conflict {
			httpx.Fail(w, http.StatusConflict, "conflict", execspec.NamePoolRefusal)
			return
		}
	}
	s.writeComposedWorkflow(w, r, in, id.Email, true, db.NewID(), repairInput{})
}

func (s *Server) updateWorkflow(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.IdentityFrom(r.Context())
	wfID := r.PathValue("workflowId")
	existing := s.fetchWorkflowByID(r, wfID)
	if existing == nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "workflow not found")
		return
	}
	r = withComposeAgency(r, existing.OwnerAgency) // at home in its agency (2.5.0 C11, compose_home.go)
	if existing.Source != "cronomicon" {
		httpx.Fail(w, http.StatusConflict, "conflict", "only cronomicon-source workflows are editable in-app")
		return
	}
	if existing.DeletedAt != nil {
		httpx.Fail(w, http.StatusConflict, "conflict", "this workflow is in the recycle bin — restore it before editing")
		return
	}
	// AF-2 — the graph being REPLACED. writeComposedWorkflow checks the incoming
	// one; both must pass, or a departmental composer could take over a workflow
	// driving out-of-reach jobs simply by sending a graph of their own jobs.
	if !s.requireComposeStepScopes(w, asStoredGraph(r), id, existing.Steps, workflow.New(s.db, s.log).Home(r.Context(), existing.ID)) {
		return
	}
	if !s.requireJoblessWorkflowOwner(w, asStoredGraph(r), id, existing) {
		return
	}
	// The input, and beside it a repair's fields (question 46): an edit that
	// makes the workflow another agency's is a repair. Kept out of the input
	// itself, which the revision snapshot records whole.
	var in struct {
		workflowComposeInput
		repairInput
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid request body")
		return
	}
	in.Name = existing.Name // identity is immutable on edit
	// The name pool, as createWorkflow asks it (R2-5), with this workflow's own
	// row left out (present defect 35). A workflow's agency follows its steps,
	// so an edit can move it to an agency that already has a workflow of the
	// name: that agency then had two, which creating either would have refused,
	// and whatever finds a workflow by its name could not tell them apart.
	if steps, perr := workflow.ParseSteps(string(in.Steps)); perr == nil {
		owner, _, ok := s.workflowSaveOwner(w, r, id, steps, "", existing.OwnerAgency)
		if !ok {
			return
		}
		conflict, cerr := execspec.WorkflowNamePoolConflict(r.Context(), s.db, "cronomicon", in.Name, owner, existing.UID)
		if cerr != nil {
			httpx.Fail500(w, s.log, "db_error", cerr)
			return
		}
		if conflict {
			httpx.Fail(w, http.StatusConflict, "conflict", execspec.NamePoolRefusal)
			return
		}
	}
	s.writeComposedWorkflow(w, r, in.workflowComposeInput, id.Email, false, existing.UID, in.repairInput)
}

func (s *Server) deleteWorkflow(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.IdentityFrom(r.Context())
	wfID := r.PathValue("workflowId")
	existing := s.fetchWorkflowByID(r, wfID)
	if existing == nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "workflow not found")
		return
	}
	r = withComposeAgency(r, existing.OwnerAgency) // at home in its agency (2.5.0 C11, compose_home.go)
	if existing.Source != "cronomicon" {
		httpx.Fail(w, http.StatusConflict, "conflict", "only cronomicon-source workflows are deletable in-app")
		return
	}
	// AF-2 — deleting is authoring: same per-job authority as editing the graph.
	if !s.requireComposeStepScopes(w, asStoredGraph(r), id, existing.Steps, workflow.New(s.db, s.log).Home(r.Context(), existing.ID)) {
		return
	}
	if !s.requireJoblessWorkflowOwner(w, asStoredGraph(r), id, existing) {
		return
	}
	// RX-24 — refuse while reactions WATCH this workflow, unless forced. Its own
	// code, not "conflict": the git-source refusal above is also a 409, and only
	// this one is clearable with ?force=true.
	if msg, err := s.reactionDeleteGuard(r, "workflow", existing.Source, existing.Name); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	} else if msg != "" {
		httpx.Fail(w, http.StatusConflict, ErrCodeReactionsWatching, msg)
		return
	}
	// RH — SOFT delete; see deleteJob for the full rationale. The row is stamped
	// rather than removed so an undelete is one lossless UPDATE, and the entity
	// code retires at purge time rather than here.
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	defer tx.Rollback()
	now := timetext.Now()
	res, err := tx.ExecContext(r.Context(),
		`UPDATE workflows SET deleted_at=?, deleted_by=?
		  WHERE (uid = ? OR (? = '' AND source='cronomicon' AND name = ?)) AND deleted_at IS NULL`,
		now, id.Email, existing.UID, existing.UID, existing.Name)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusConflict, "conflict", "this workflow is already in the recycle bin")
		return
	}
	if err := snapshotRevision(r.Context(), tx, revKindWorkflow, "cronomicon", existing.Name, existing.UID, id.Email, revActionDeleted,
		map[string]any{"deletedAt": now, "deletedBy": id.Email}); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	s.auditDefinitionDelete(r.Context(), s.workflowAgency(r.Context(), existing.UID), id.Email, "workflow", "Workflows", existing.Name, nil)
	s.forceScheduleReload(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

// unauthoredStepJobs lists the jobs in a graph whose scope this actor may NOT
// author in — the reporting counterpart of requireComposeStepScopes, for the
// dry-run endpoint that must answer 200 with a list rather than 403 (WB-E6).
// Writes no audit rows: nothing was attempted, and a keystroke-driven validator
// would flood the log.
func unauthoredStepJobs(r *http.Request, s *Server, id auth.Identity, steps []workflow.Step) []string {
	var out []string
	// R2F-2: one entry per distinct REFERENCE, not per name — two steps pinning
	// different twins of one name are two jobs, and reporting one would hide the
	// other's authorization failure behind a name that looked already-checked.
	for _, ref := range workflow.CollectStepRefs(steps) {
		if ref.Name == "" {
			continue
		}
		scope, found := s.stepJobScope(r, ref)
		if !found {
			continue // unknown job: the existence validator already reported it
		}
		// Whose scope it is (I2). Not known (the job went between the two
		// reads, or the read failed) is not authored: an empty agency would
		// be judged by the name alone.
		stepAgency, known := s.stepJobAgency(r, ref)
		// AllScopes for the All pool, mirroring requireComposeScope — Can(perm, "")
		// is the permissive Q-F7 reading and would report every departmental
		// composer as authorized for an unscoped job.
		ok := false
		if strings.TrimSpace(scope.String) == "" {
			ok = id.Can(auth.PermCompose, auth.AllScopes)
		} else {
			ok = known && id.CanIn(auth.PermCompose, stepAgency, scope.String)
		}
		if !ok {
			out = append(out, ref.Name)
		}
	}
	return out
}

// requireComposeStepScopes checks the caller may author every job a step graph
// names (AF-2). A workflow carries no scope, so this IS its scope check: the
// agencies a workflow belongs to are derived from its jobs (RB-23/RF-17), and
// authoring a graph over a job is authority over that job — a scheduled workflow
// fires it. An All-scoped job therefore keeps workflows admin-only too, via
// requireComposeScope's CanUnbound branch.
//
// A job the graph names but that does not exist is left to the existence
// validator, which has already run and produced a precise 422; skipping it here
// avoids answering "does a job by this name exist in another agency?" with a 403.
//
// home is where the graph's unpinned sub-workflows are looked up, as the engine
// runs them (workflow.Engine.Home; 2.5.0 C11, defect 79): the existing
// workflow's, for the graph being replaced; "" for the incoming graph, whose
// sub-workflow steps the save has just pinned.
func (s *Server) requireComposeStepScopes(w http.ResponseWriter, r *http.Request, id auth.Identity, steps []workflow.Step, home string) bool {
	seenScope := map[string]bool{}
	for _, ref := range workflow.CollectStepRefs(steps) {
		if ref.Name == "" {
			continue
		}
		scope, ok := s.stepJobScope(r, ref)
		if !ok {
			continue // unknown job: the existence validator owns that message
		}
		// One check per distinct scope, not per job: a ten-step graph in one scope
		// should not write ten identical denial audit rows.
		stepAgency, known := s.stepJobAgency(r, ref)
		if !known {
			// The job went between the two reads, or the read failed: not an
			// empty agency, which the grant check would judge by the name alone.
			httpx.Fail500(w, s.log, "db_error", fmt.Errorf("the agency of the job %s could not be read", ref.Name))
			return false
		}
		if seenScope[stepAgency+"\x00"+scope.String] {
			continue
		}
		seenScope[stepAgency+"\x00"+scope.String] = true
		if !s.requireComposeScope(w, r, id, stepAgency, scope.String) {
			return false
		}
	}
	// GC-10: a sub-workflow step names no job, so the loop above never saw the
	// jobs it will run. Composing a workflow that reaches another agency's jobs
	// through a child is authoring over those jobs, and takes the same
	// per-scope compose check. Composed workflows are cronomicon-source.
	nested, err := workflow.New(s.db, s.log).SubWorkflowJobAgencyScopesAt(r.Context(), steps, "cronomicon", home)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return false
	}
	for _, pair := range nested {
		if seenScope[pair.Agency+"\x00"+pair.Scope] {
			continue
		}
		seenScope[pair.Agency+"\x00"+pair.Scope] = true
		if !s.requireComposeScope(w, r, id, pair.Agency, pair.Scope) {
			return false
		}
	}
	return true
}

func (s *Server) writeComposedWorkflow(w http.ResponseWriter, r *http.Request, in workflowComposeInput, actor string, isCreate bool, uid string, rep repairInput) {
	// Validate the step graph parses, and that each referenced job resolves to an
	// existing job (in either source: within the workflow's agency a name is one
	// definition, 2.6.0 DS-3, and the engine looks in both places at once).
	steps, err := workflow.ParseSteps(string(in.Steps))
	if err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid steps: "+err.Error())
		return
	}
	// WB-S5 — structural/enum shape, the same-path duplicate-name guard (PP-H8 a),
	// and job-existence, all via the shared validator the dry-run endpoint reuses.
	// Return the first error as the human message plus the full list under details.
	if verrs := s.validateComposedWorkflowSteps(r.Context(), in.Name, steps); len(verrs) > 0 {
		httpx.FailDetails(w, http.StatusUnprocessableEntity, "validation_failed", verrs[0].Message, map[string]any{"errors": verrs})
		return
	}
	// Each sub-workflow step is pinned to the workflow it runs (present defect
	// 50), before anything below walks the graph, so that what is authorized
	// and owned is what will run.
	saver, _ := auth.IdentityFrom(r.Context())
	pinned, why, perr := s.pinChildWorkflows(r.Context(), in.Steps, saver, s.graphHome(r.Context(), steps))
	if perr != nil {
		httpx.Fail500(w, s.log, "db_error", perr)
		return
	}
	if why != "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", why)
		return
	}
	in.Steps = pinned
	if steps, err = workflow.ParseSteps(string(in.Steps)); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid steps: "+err.Error())
		return
	}
	// AF-2 — a workflow has no scope of its own; its authority comes from the jobs
	// it drives, because triggering it triggers them. So every job the incoming
	// graph names must be one this actor could author. updateWorkflow separately
	// checks the graph being REPLACED, for the same both-sides reason job edits do.
	actorID, _ := auth.IdentityFrom(r.Context())
	// Question 283: a sub-workflow step the pin left by name is walked in the
	// workflow's own agency (incomingHome), not into another agency's workflow
	// of the name. With no home there is no agency to walk it in, and one
	// left by name there is unknown, as the validator would have said.
	if reach := composeReachOf(r.Context()); !reach.everywhere && composeAgencyOf(r.Context()) == "" {
		for _, ref := range workflow.CollectWorkflowRefs(steps) {
			if ref.UID == "" && strings.TrimSpace(ref.Name) != "" {
				msg := "step references unknown workflow: " + ref.Name
				httpx.FailDetails(w, http.StatusUnprocessableEntity, "validation_failed", msg, map[string]any{"errors": []workflow.ValidationError{
					{Step: ref.Name, Field: "workflow", Message: msg}}})
				return
			}
		}
	}
	// (The job steps are asked of the whole graph; only the walk into
	// sub-workflows takes the home.)
	if !s.requireComposeStepScopes(w, r, actorID, steps, incomingHome(r.Context())) {
		return
	}
	// GR-7 — whose the workflow is: the one agency its jobs belong to. One whose
	// jobs are several agencies' is refused, for everyone (§0a, IN-8: a
	// workflow's jobs are its agency's). Until §0a it was Global's, and saving
	// it a global administrator's.
	var storedOwner, storedSteps string
	if !isCreate {
		if err := s.db.QueryRowContext(r.Context(), `SELECT owner_agency, COALESCE(steps, '[]') FROM workflows WHERE uid = ?`, uid).
			Scan(&storedOwner, &storedSteps); err != nil && !errors.Is(err, sql.ErrNoRows) {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
	}
	owner, spans, ok := s.workflowSaveOwner(w, r, actorID, steps, in.OwnerAgency, storedOwner)
	if !ok {
		return
	}
	if spans {
		httpx.Fail(w, http.StatusConflict, CodeWorkflowSpansAgencies, MsgWorkflowSpansAgencies)
		return
	}
	// A save that changes a workflow's agency — an edit, or a revision
	// restored, whose jobs are another agency's than the ones it ran — moves a
	// definition between agencies: a global administrator's repair (§0a,
	// IN-7; the owner's answer to question 46). Until then an editor who could
	// compose both agencies' jobs made it the other agency's with no word.
	//
	// Asked whatever the stored graph's jobs are now (present defect 52): it
	// was asked only when they still resolved, so binning a workflow's jobs
	// first made the change free. A workflow whose stored graph holds no step
	// at all is still being built, and takes its first jobs' agency.
	repaired := false
	if storedOwner != "" && storedOwner != owner {
		prev, perr := workflow.ParseSteps(storedSteps)
		if perr != nil || len(prev) > 0 {
			if !s.requireRepair(w, r, actorID, rep, "this workflow (its jobs are another agency's than the ones it ran)") {
				return
			}
			repaired = true
		}
	}
	entries, verr := s.resolveComposeSchedules(r.Context(), jobComposeInput{ScheduleRefs: in.ScheduleRefs, Schedules: in.Schedules},
		ownerOrGlobal(owner))
	if verr != "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", verr)
		return
	}
	// The workflow's own calendars, as its entries' are (2.5.3, CA-30).
	if in.ForbidCalendars, in.AllowCalendars, verr = s.validateDefinitionCalendars(r.Context(), ownerOrGlobal(owner), in.ForbidCalendars, in.AllowCalendars); verr != "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", verr)
		return
	}
	// Reserved-namespace guard (W4, N-D1): no CRONOMICON_* key in any (inline or
	// reusable) schedule env bound to this workflow.
	for _, e := range entries {
		if err := envref.ValidateOperatorEnv(e.Env); err != nil {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", err.Error())
			return
		}
	}

	enabled := 1
	if in.Enabled != nil && !*in.Enabled {
		enabled = 0
	}
	legacyMirror := ""
	if len(entries) > 0 {
		legacyMirror = entries[0].Cron
	}
	stepsJSON := string(in.Steps)
	if strings.TrimSpace(stepsJSON) == "" {
		stepsJSON = "[]"
	}
	// WC-P7 advisory canvas layout — stored verbatim, bound as NULL when the caller
	// omits it or sends malformed/`null` JSON. The COALESCE in the upsert then
	// preserves any existing layout (so a linear-editor save doesn't wipe positions
	// hand-arranged in the graph editor). Advisory only: never touches steps_hash.
	var layoutJSON any
	if len(in.Layout) > 0 && json.Valid(in.Layout) && string(in.Layout) != "null" {
		layoutJSON = string(in.Layout)
	}
	now := timetext.Now()
	if composeDryRun(r.Context()) {
		w.WriteHeader(http.StatusNoContent) // every check of the input passed; nothing is written
		return
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	defer tx.Rollback()
	spanned, ok := s.spanningBefore(w, r, tx, actorID)
	if !ok {
		return
	}
	// The name, asked again INSIDE the write transaction, which holds the
	// write lock from BEGIN (_txlock=immediate): a sync, or another save,
	// cannot take the name between the question asked above and this write
	// (2.6.0, the review of DS2, finding 3).
	if conflict, cerr := execspec.NamePoolConflict(r.Context(), tx, "workflows", "cronomicon", in.Name, owner, uid); cerr != nil {
		httpx.Fail500(w, s.log, "db_error", cerr)
		return
	} else if conflict {
		httpx.Fail(w, http.StatusConflict, "conflict", execspec.NamePoolRefusal)
		return
	}
	// 2.6.0 DS3a (DS-10): a job step sent by name is given the identity of the
	// job the engine would run for it, in the agency this save has decided the
	// workflow is (workflow.AgencyHome, as Engine.Home reads it back), as a
	// sub-workflow step was above. Read inside the write transaction, so the
	// pin and the write are one moment. What the name does not find in that
	// agency stays by name, and is read there by the engine and by the check
	// alike. A revision restored comes through here and is pinned again.
	if pinnedJobs, _, perr := workflow.PinJobSteps(r.Context(), tx, in.Steps, workflow.AgencyHome(ownerOrGlobal(owner))); perr != nil {
		httpx.Fail500(w, s.log, "db_error", perr)
		return
	} else if len(bytes.TrimSpace(pinnedJobs)) > 0 {
		in.Steps = pinnedJobs
		stepsJSON = string(pinnedJobs)
	}

	_, err = tx.ExecContext(r.Context(), `
		INSERT INTO workflows(name, source, description, steps, schedule, enabled,
		                      created_by, created_at, last_modified_by, last_modified_at, layout_json, uid, owner_agency,
		                      forbid_calendars, allow_calendars)
		VALUES(?, 'cronomicon', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(uid) DO UPDATE SET
			description=excluded.description, steps=excluded.steps, schedule=excluded.schedule,
			enabled=excluded.enabled, last_modified_by=excluded.last_modified_by, last_modified_at=excluded.last_modified_at,
			layout_json=COALESCE(excluded.layout_json, workflows.layout_json),
			owner_agency=excluded.owner_agency,
			forbid_calendars=excluded.forbid_calendars, allow_calendars=excluded.allow_calendars`,
		in.Name, nullStrIf(in.Description), stepsJSON, nullStrIf(legacyMirror), enabled, actor, now, actor, now, layoutJSON,
		// R2-5 — the identity IS the conflict target: create inserts fresh,
		// edit collides on the existing uid and lands in DO UPDATE.
		uid,
		// GR-6 — the owner follows the steps, so it is written at every save.
		owner,
		nullStrIf(calendar.MarshalNames(in.ForbidCalendars)), nullStrIf(calendar.MarshalNames(in.AllowCalendars)))
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}

	// LU-6: allocate inside the transaction — see writeComposedJob for why this
	// must not sit beside the post-commit changelog block.
	if _, err := entitycode.Allocate(r.Context(), tx, entitycode.KindWorkflow, "cronomicon", in.Name, uid); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}

	if _, err := tx.ExecContext(r.Context(),
		`DELETE FROM definition_schedules WHERE owner_kind='workflow' AND owner_uid=?`, uid); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if err := clearReturnCheck(r.Context(), tx, "workflow", uid); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	for i, e := range entries {
		var envJSON any
		if len(e.Env) > 0 {
			b, _ := json.Marshal(e.Env)
			envJSON = string(b)
		}
		if _, err := tx.ExecContext(r.Context(), `
			INSERT INTO definition_schedules(owner_source, owner_kind, owner_name, name, cron, env, position, source_ref, start_at, end_at, interval, skip_calendars, only_calendars,
				owner_uid, schedule_uid)
			VALUES('cronomicon','workflow',?,?,?,?,?,?,?,?,?,?,?,
				?,
				-- The schedule the entry was expanded from, by uid (1300), as in
				-- writeComposedJob.
				?)`,
			in.Name, e.Name, e.Cron, envJSON, i, nullStrIf(e.SourceRef),
			windowArg(e.StartAt), windowArg(e.EndAt), windowArg(e.Interval),
			nullStrIf(calendar.MarshalNames(e.SkipCalendars)), nullStrIf(calendar.MarshalNames(e.OnlyCalendars)),
			uid, nullStrIf(e.SourceUID)); err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
	}
	// RH — the snapshot commits with the write it describes (see writeComposedJob).
	revAction := revActionUpdated
	if isCreate {
		revAction = revActionCreated
	}
	if err := snapshotRevision(r.Context(), tx, revKindWorkflow, "cronomicon", in.Name, uid, actor, revAction, in); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	// GR-7 after the save: this workflow's own jobs were asked above; a
	// workflow that runs THIS one as a step is asked here.
	if !s.refuseNewSpan(w, r, tx, actorID, spanned, uid) {
		return
	}

	if err := tx.Commit(); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}

	auditAction := "Created"
	if !isCreate {
		auditAction = "Updated"
	}
	_ = workflow.InsertChangeLog(r.Context(), s.db, s.workflowAgency(r.Context(), uid), actor, "Workflows", auditAction, in.Name, "Cronomicon workflow "+strings.ToLower(auditAction))
	_ = workflow.EmitActivity(r.Context(), s.db, workflow.ActivityParams{
		Kind: "config", Actor: actor, Category: "Workflows", Action: auditAction, Target: in.Name, WorkflowUID: uid,
	})
	if repaired {
		s.auditRepair(r.Context(), s.workflowAgency(r.Context(), uid), actor, "workflow "+uid, "owner set to "+owner, rep)
	}
	s.forceScheduleReload(r.Context())

	var rowid int64
	// The workflow this save wrote, by its uid (present defect 49), not the
	// first of its name, which may be another agency's.
	_ = s.db.QueryRowContext(r.Context(), `SELECT rowid FROM workflows WHERE uid = ?`, uid).Scan(&rowid)
	wr := s.fetchWorkflowByID(r, strconv.FormatInt(rowid, 10))
	status := http.StatusOK
	if isCreate {
		status = http.StatusCreated
	}
	httpx.JSON(w, status, wr)
}

// validateComposedWorkflowSteps runs the full validation for an cronomicon workflow's
// step graph and returns the combined error list (empty ⇒ valid): WB-S5 structural
// /enum shape (workflow.ValidateSteps), the same-path duplicate-name guard
// (PP-H8 a), then job-existence for every referenced job. Shared by the write path
// (422 on any error) and the dry-run endpoint (WB-A1, 200 {ok,errors}).
func (s *Server) validateComposedWorkflowSteps(ctx context.Context, selfName string, steps []workflow.Step) []workflow.ValidationError {
	errs := workflow.ValidateSteps(steps)
	// PP-H8 a: the engine mints per-node trace IDs (no PK collision), but the
	// name-keyed results map can't disambiguate two same-named nodes on one path,
	// so a branch condition / A12 input referencing that name is ambiguous.
	// Mutually-exclusive branch arms (Pass vs Fail) are independent paths, so the
	// same name may appear once in each. (Git-sourced YAML bypasses this guard.)
	if dup := firstSamePathDuplicate(steps, map[string]bool{}); dup != "" {
		errs = append(errs, workflow.ValidationError{Step: dup, Message: "duplicate job reference on one execution path: " + dup})
	}
	for _, ref := range workflow.CollectStepRefs(steps) {
		if ref.Name == "" {
			continue
		}
		// R2F-2 — a pinned step is checked against its IDENTITY, and the pair must
		// agree: a uid pointing at a differently-named job means the graph displays
		// one job and runs another. The name and the uid travel together or the
		// display lies, so a mismatch is a 422 rather than a silent preference for
		// either half.
		if ref.UID != "" {
			var pinned string
			err := s.db.QueryRowContext(ctx,
				`SELECT name FROM jobs WHERE uid = ? AND deleted_at IS NULL`, ref.UID).Scan(&pinned)
			switch {
			case err != nil:
				errs = append(errs, workflow.ValidationError{Step: ref.Name, Field: "jobUid",
					Message: "step references unknown job: " + ref.Name})
			case pinned != ref.Name:
				errs = append(errs, workflow.ValidationError{Step: ref.Name, Field: "jobUid",
					Message: "step name and job identity disagree: the pinned job is named " + pinned + ", not " + ref.Name})
			}
			continue
		}
		if _, _, found := s.stepJobRow(ctx, ref); !found {
			errs = append(errs, workflow.ValidationError{Step: ref.Name, Message: "step references unknown job: " + ref.Name})
		}
	}
	errs = append(errs, s.validateWorkflowRefs(ctx, selfName, steps)...)
	return errs
}

// validateWorkflowRefs is the SW referential half: does every referenced
// sub-workflow exist, and does any reference close a cycle?
//
// The cycle walk is a DFS over the STORED graph plus the graph being written,
// modelled on detectReactionCycle (RX) — including its two hard-won details:
//
//   - the proposed graph must REPLACE the stored one for this workflow, or a
//     write that removes a cycle is judged against the cycle it just removed;
//   - the error names the whole path, because "cycle detected" without the path
//     is unactionable in a graph of any size.
//
// A depth ceiling still guards at run time (workflow.MaxWorkflowDepth). Both
// exist deliberately: dual-source means the graph can change between authoring
// and fire, so a cycle can be closed by editing a DIFFERENT workflow that this
// check never saw.
func (s *Server) validateWorkflowRefs(ctx context.Context, selfName string, steps []workflow.Step) []workflow.ValidationError {
	var errs []workflow.ValidationError
	refs := workflow.CollectWorkflowRefs(steps)
	if len(refs) == 0 {
		return nil
	}
	// A step that names its workflow with no identity is looked for where the
	// save may look (composeReach; 2.6.0, question 283): until then a
	// workflow of the name in ANY agency made it known, and the save went on
	// to refuse it by the scope of a job inside the other agency's workflow.
	//
	// A step that pins its workflow is judged by the identity ALONE, as a job
	// step is: an identity that names no workflow is unknown. Until the
	// review of DS4 a pinned step's NAME was counted in every agency, so any
	// workflowUid at all, a made-up one included, turned the step into a
	// question of whether some agency holds the name (a dry run's "ok", or
	// the save's "names no workflow", against "unknown workflow" for a name
	// nobody holds). What the pin then says of an identity that exists (its
	// workflow's name, the recycle bin) is childToPin's, and is said to
	// whoever holds the identity.
	reach := composeReachOf(ctx)
	seen := map[workflow.WorkflowRef]bool{}
	selfSaid, unknownSaid := false, map[string]bool{}
	for _, ref := range refs {
		name := strings.TrimSpace(ref.Name)
		if name == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		if selfName != "" && name == selfName {
			if !selfSaid {
				selfSaid = true
				errs = append(errs, workflow.ValidationError{
					Step: name, Field: "workflow",
					Message: "a workflow cannot run itself: " + name,
				})
			}
			continue
		}
		var n int
		switch {
		case ref.UID != "":
			_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM workflows WHERE uid = ?`, ref.UID).Scan(&n)
		case !reach.everywhere:
			list, args := agencyPlaceholders(reach.agencies)
			_ = s.db.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM workflows w WHERE w.name = ? AND w.deleted_at IS NULL AND `+agencyid.WorkflowOwnerSQL+` IN (`+list+`)`,
				append([]any{name}, args...)...).Scan(&n)
		default:
			_ = s.db.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM workflows WHERE name = ? AND deleted_at IS NULL`, name).Scan(&n)
		}
		if n == 0 && !unknownSaid[name] {
			unknownSaid[name] = true
			errs = append(errs, workflow.ValidationError{
				Step: name, Field: "workflow",
				Message: "step references unknown workflow: " + name,
			})
		}
	}
	if len(errs) > 0 {
		return errs // don't walk a graph with known-bad edges
	}

	graph, err := s.workflowRefGraph(ctx)
	if err != nil {
		// Fail OPEN with a loud log, matching the calendar gate's stance: a
		// transient DB error must not block authoring, and the runtime ceiling is
		// the backstop that makes that safe.
		s.log.Error("workflow: could not load sub-workflow edges; skipping cycle check", "err", err)
		return nil
	}
	// The workflow being saved is judged in its own agency. With no home
	// (composeReach) it is judged in each agency it could become, and a cycle
	// in any of them refuses.
	// No home: the workflow becomes its jobs' agency (graphHome), so that is
	// where it is judged. Only one with no job that resolves, or with jobs of
	// several agencies (refused as a span later), is judged in every agency
	// it could become: the caller's own, and every agency for a global
	// administrator. (Until the review of DS4 it was judged in all of them
	// whatever its jobs: with TAX holding b → a, a global administrator
	// creating FIN's a → b was refused a cycle.)
	candidates := reach.agencies
	if reach.everywhere {
		candidates = graph.agencies
	}
	if home := s.graphHome(ctx, steps); home != "" {
		candidates = []string{home}
	}
	for _, agency := range candidates {
		if path := graph.cycleFrom(agency, selfName, refs); path != "" {
			errs = append(errs, workflow.ValidationError{
				Field:   "workflow",
				Message: "sub-workflow reference would create a cycle: " + path,
			})
			break
		}
	}
	return errs
}

// wfNode is a workflow in the reference graph: a name in an agency. A name is
// one definition per agency across both sources (2.6.0 DS-3), and a step by
// name runs its own agency's workflow of the name (§0a, IN-8).
type wfNode struct{ agency, name string }

// workflowRefGraph is every workflow's sub-workflow references, across both
// sources (a cycle can close through a Git workflow just as easily), each
// read in its own agency.
//
// Until 2.6.0 the edges were joined by NAME alone, across every agency. Names
// are per agency (R2), so another agency's workflows closed cycles that were
// not there: with TAX holding b → a, FIN's own a → b was refused "would create
// a cycle: a → b → a", over edges FIN cannot see (found planning question
// 283).
type workflowRefGraph struct {
	edges    map[wfNode][]wfNode
	byUID    map[string]wfNode
	agencies []string
}

func (s *Server) workflowRefGraph(ctx context.Context) (*workflowRefGraph, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT COALESCE(w.uid, ''), w.name, `+agencyid.WorkflowOwnerSQL+`, COALESCE(w.steps, '[]')
		   FROM workflows w WHERE w.deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type row struct {
		node wfNode
		refs []workflow.WorkflowRef
	}
	g := &workflowRefGraph{edges: map[wfNode][]wfNode{}, byUID: map[string]wfNode{}}
	seenAgency := map[string]bool{}
	var all []row
	for rows.Next() {
		var uid, name, agency, raw string
		if err := rows.Scan(&uid, &name, &agency, &raw); err != nil {
			return nil, err
		}
		node := wfNode{agency, name}
		if uid != "" {
			g.byUID[uid] = node
		}
		if !seenAgency[agency] {
			seenAgency[agency] = true
			g.agencies = append(g.agencies, agency)
		}
		parsed, perr := workflow.ParseSteps(raw)
		if perr != nil {
			continue // an unparseable stored graph is the sync's problem to report
		}
		if refs := workflow.CollectWorkflowRefs(parsed); len(refs) > 0 {
			all = append(all, row{node, refs})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, r := range all {
		g.edges[r.node] = append(g.edges[r.node], g.children(r.node.agency, r.refs)...)
	}
	return g, nil
}

// children is what a workflow of the agency runs for its references: the
// workflow a step pins, else its own agency's of the name.
func (g *workflowRefGraph) children(agency string, refs []workflow.WorkflowRef) []wfNode {
	var out []wfNode
	for _, ref := range refs {
		if ref.UID != "" {
			if node, ok := g.byUID[ref.UID]; ok {
				out = append(out, node)
			}
			continue // a pin that names no live workflow runs nothing
		}
		if name := strings.TrimSpace(ref.Name); name != "" {
			out = append(out, wfNode{agency, name})
		}
	}
	return out
}

// cycleFrom returns a human-readable path when the workflow `name` of the
// agency, given `refs` for its references, can reach itself. The proposed
// references REPLACE the stored ones of that workflow, or a write that
// removes a cycle is judged against the cycle it just removed.
func (g *workflowRefGraph) cycleFrom(agency, name string, refs []workflow.WorkflowRef) string {
	if name == "" {
		return ""
	}
	start := wfNode{agency, name}
	stored, had := g.edges[start]
	g.edges[start] = g.children(agency, refs)
	defer func() {
		if had {
			g.edges[start] = stored
		} else {
			delete(g.edges, start)
		}
	}()
	var path []string
	onPath := map[wfNode]bool{}
	var walk func(node wfNode) string
	walk = func(node wfNode) string {
		if onPath[node] {
			return strings.Join(append(path, node.name), " → ")
		}
		onPath[node] = true
		path = append(path, node.name)
		for _, next := range g.edges[node] {
			if p := walk(next); p != "" {
				return p
			}
		}
		path = path[:len(path)-1]
		onPath[node] = false
		return ""
	}
	return walk(start)
}

// firstSamePathDuplicate returns a job name that appears more than once on a
// single execution path (which the engine's name-keyed results map can't
// disambiguate), or "" if none. A branch's Pass and Fail arms are mutually
// exclusive, so each is walked with its OWN copy of the seen-set — a name may
// appear once per arm without conflict.
func firstSamePathDuplicate(steps []workflow.Step, seen map[string]bool) string {
	mark := func(name string) bool {
		if name == "" {
			return false
		}
		if seen[name] {
			return true
		}
		seen[name] = true
		return false
	}
	for _, s := range steps {
		switch s.Type {
		case "job":
			if mark(s.Name) {
				return s.Name
			}
		case "parallel":
			// PS-1: every arm runs, so all arms share ONE path (and one seen-set);
			// an arm is a leaf job or a sequence of further steps.
			for _, j := range s.Jobs {
				if j.Type == "sequence" {
					if dup := firstSamePathDuplicate(j.Steps, seen); dup != "" {
						return dup
					}
					continue
				}
				if mark(j.Name) {
					return j.Name
				}
			}
		case "sequence":
			if dup := firstSamePathDuplicate(s.Steps, seen); dup != "" {
				return dup
			}
		case "branch":
			if s.Pass != nil {
				if dup := firstSamePathDuplicate(s.Pass.Steps, copySeen(seen)); dup != "" {
					return dup
				}
			}
			if s.Fail != nil {
				if dup := firstSamePathDuplicate(s.Fail.Steps, copySeen(seen)); dup != "" {
					return dup
				}
			}
		}
	}
	return ""
}

func copySeen(m map[string]bool) map[string]bool {
	out := make(map[string]bool, len(m))
	maps.Copy(out, m)
	return out
}

// stepJobScope resolves ONE step's job the way the engine will, and returns its
// scope (R2-3).
//
// The `ok` return distinguishes "no such job" from "a job with an empty scope"
// — the two are opposite answers for authorization (the second is the All pool,
// which is admin-only) and a bare sql.NullString conflates them.
//
// The composed workflow's source is 'cronomicon': these endpoints only write
// cronomicon-source workflows, so that is the wfSource the engine will resolve
// with. Asking as the engine asks is the point — an earlier implementation
// asked `ORDER BY source LIMIT 1`, which authorized against whichever source
// sorted first rather than the one that will actually run.
func (s *Server) stepJobScope(r *http.Request, ref workflow.StepRef) (sql.NullString, bool) {
	// R2F-2 — a pinned step resolves by identity alone, exactly as the engine's
	// resolveJobDef does; a name-only one in the workflow's agency, as the
	// engine looks it up (stepJobRow; 2.5.0 C11).
	scope, _, ok := s.stepJobRow(r.Context(), ref)
	return scope, ok
}

// workflowOwner works out whose a workflow built in the app is, from the jobs
// its steps run, sub-workflows followed (GR-6, GR-7): the one agency they all
// belong to, and Global when there is none to say or more than one. spans is
// the second case, which is a global administrator's to save.
//
// Whose each job is is its owner (agencyid.JobSQL; an in-app job's since
// 1400): until I2 it was worked out from the job's scope's name, which cannot
// say whose once a scope's name is unique within an agency only. A job whose
// owner cannot be read is Global's, as its runs are.
func (s *Server) workflowOwner(r *http.Request, steps []workflow.Step) (owner string, spans bool, err error) {
	agencies, err := s.workflowJobAgencies(r, steps)
	if err != nil {
		return "", false, err
	}
	switch len(agencies) {
	case 0:
		return "", false, nil
	case 1:
		for id := range agencies {
			return id, false, nil
		}
	}
	return agencyid.Global, true, nil
}

// workflowSaveOwner is whose a workflow being saved is (GR-6; the owner's
// answer to question 52). With jobs, the one agency they belong to (spans when
// several: owner Global, and the caller refuses). With none, the workflow keeps
// the agency it has (stored, on an edit); a new one is the agency the request
// names (ownerAgency), else its creator's one agency to compose in, else
// Global's for a global administrator. Until 2.4.2 a workflow with no jobs was
// Global's whoever built it: its creator's agency could not empty it again
// (the change was a repair), and any agency's composer could edit it. false
// after a refusal is written.
func (s *Server) workflowSaveOwner(w http.ResponseWriter, r *http.Request, id auth.Identity, steps []workflow.Step, named, stored string) (owner string, spans bool, ok bool) {
	owner, spans, ok = s.workflowSaveOwnerInContext(w, r, id, steps, named, stored)
	// 2.5.3 (CA-4): a workflow is never MADE Central's, new or by an edit. One
	// that already is (an upgrade's leftover) may be edited, and moved out by
	// pointing it at an agency's jobs. A spanning save is refused by the caller.
	if ok && !spans && owner == agencyid.Global && stored != agencyid.Global {
		failCentralRunsNothing(w, "workflow")
		return "", false, false
	}
	return owner, spans, ok
}

// workflowSaveOwnerInContext is workflowSaveOwner before the 2.5.3 refusal.
func (s *Server) workflowSaveOwnerInContext(w http.ResponseWriter, r *http.Request, id auth.Identity, steps []workflow.Step, named, stored string) (owner string, spans bool, ok bool) {
	// 2.4.4 S3: a workflow being created in an agency context is that agency's:
	// a jobless one takes it, and one whose jobs are another agency's is
	// refused. An edit keeps the owner it has.
	if stored == "" {
		if named, ok = s.ownerInContext(w, r, named, "workflow"); !ok {
			return "", false, false
		}
		owner, spans, ok = s.workflowSaveOwnerResolved(w, r, id, steps, named, stored)
		if ok && !spans && !s.ownerMatchesContext(w, r, owner, "workflow") {
			return "", false, false
		}
		return owner, spans, ok
	}
	return s.workflowSaveOwnerResolved(w, r, id, steps, named, stored)
}

// workflowSaveOwnerResolved is workflowSaveOwner before the agency context.
func (s *Server) workflowSaveOwnerResolved(w http.ResponseWriter, r *http.Request, id auth.Identity, steps []workflow.Step, named, stored string) (owner string, spans bool, ok bool) {
	owner, spans, err := s.workflowOwner(r, steps)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return "", false, false
	}
	if owner != "" {
		return owner, spans, true
	}
	if stored != "" {
		return stored, false, true
	}
	if a := strings.TrimSpace(named); a != "" {
		var n int
		if err := s.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM agencies WHERE id = ?`, a).Scan(&n); err != nil || n == 0 {
			httpx.Fail(w, http.StatusUnprocessableEntity, "unknown_agency", "the referenced agency does not exist")
			return "", false, false
		}
		if !id.CanAgency(auth.PermCompose, a) {
			s.denyEntityAgency(w, r, id, auth.PermCompose, a, "you do not have "+auth.PermCompose+" on the agency named for this workflow")
			return "", false, false
		}
		return a, false, true
	}
	if id.GlobalAdmin(auth.PermCompose) {
		return agencyid.Global, false, true
	}
	switch mine := id.AgenciesFor(auth.PermCompose); len(mine) {
	case 1:
		return mine[0], false, true
	case 0:
		return agencyid.Global, false, true
	default:
		httpx.Fail(w, http.StatusUnprocessableEntity, "ambiguous_owner",
			"you compose in more than one agency and this workflow has no jobs yet; say whose with ownerAgency")
		return "", false, false
	}
}

// requireJoblessWorkflowOwner is the authority over a workflow that has no
// jobs (question 52): requireComposeStepScopes asks about its jobs, so with
// none it asked nothing, and any agency's composer could edit or bin it. Such
// a workflow is its owner agency's to change.
func (s *Server) requireJoblessWorkflowOwner(w http.ResponseWriter, r *http.Request, id auth.Identity, wf *workflowRow) bool {
	agencies, err := s.workflowJobAgencies(r, wf.Steps)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return false
	}
	if len(agencies) > 0 || id.CanAgency(auth.PermCompose, wf.OwnerAgency) {
		return true
	}
	s.denyEntityAgency(w, r, id, auth.PermCompose, wf.OwnerAgency, "you do not have "+auth.PermCompose+" on the agency that owns this workflow")
	return false
}

// workflowJobAgencies is the set of agencies the jobs a step graph runs
// belong to, sub-workflows followed: workflowOwner's question, and the one a
// save that would change a workflow's agency asks of the graph it replaces
// (empty: the workflow had no jobs, and its agency was only the default).
func (s *Server) workflowJobAgencies(r *http.Request, steps []workflow.Step) (map[string]bool, error) {
	// A sub-workflow step by name is walked where the engine would run it:
	// in the workflow's own agency for a stored graph (asStoredGraph) and for
	// a save by anyone but a global administrator (question 283). Until 2.6.0
	// it was walked across agencies, so another agency's workflow of a name
	// answered for a step that runs nothing.
	walked, home := s.incomingWalk(r.Context(), steps)
	if storedGraphOf(r.Context()) && composeAgencyOf(r.Context()) != "" {
		walked, home = steps, workflow.AgencyHome(composeAgencyOf(r.Context()))
	}
	nested, err := workflow.New(s.db, s.log).SubWorkflowJobAgencyScopesAt(r.Context(), walked, "cronomicon", home)
	if err != nil {
		return nil, err
	}
	agencies := map[string]bool{}
	for _, a := range nested {
		agencies[a.Agency] = true
	}
	for _, ref := range workflow.CollectStepRefs(steps) {
		if ref.Name == "" {
			continue
		}
		if a, ok := s.stepJobAgency(r, ref); ok {
			agencies[a] = true
		}
	}
	return agencies, nil
}

// pinChildWorkflows writes into a workflow's steps, as it is saved, the
// identity of the workflow each sub-workflow step runs (workflowUid; 2.4.0,
// present defect 50, the owner's yes to question 25). By its name alone a step
// ran whichever workflow of the name the database returned, another agency's
// among them, and when its own was binned, the other agency's on that agency's
// hosts. A pinned step runs its child or fails.
//
// A step that already carries an identity keeps it, if it names a workflow of
// that name that is not in the recycle bin (the authorization below walks what
// it runs). Otherwise its child is the workflow of the name of the parent's
// OWN agency (home: the agency the request works in or names, else the one
// its jobs make it; 2.6.0, question 283 and the review of DS4), which is what
// a step by name runs. Only where there is no such agency to say, or for a
// global administrator whose home holds none (a repair), is it chosen among
// the workflows of the name the
// saver may compose: one built in the app of an agency they hold compose on
// (any, for a global administrator), else a Git one of such an agency's
// repository (Global's included, for one who holds compose on Global; until
// §0a, Global's for anybody). A child of another agency than the parent's is
// then refused as a span (refuseNewSpan). One is pinned; several are refused, naming the step, for
// the saver to give the identity; none leaves the step by name (validation has
// said the name exists, and the authorization below refuses a child whose jobs
// the saver may not compose).
//
// The steps are rewritten as JSON maps, so every other field of a step, the
// editor's included, is kept as it was sent.
func (s *Server) pinChildWorkflows(ctx context.Context, raw json.RawMessage, id auth.Identity, home string) (json.RawMessage, string, error) {
	var steps []any
	if len(raw) == 0 || json.Unmarshal(raw, &steps) != nil {
		return raw, "", nil // parse errors were the validator's to report
	}
	var why string
	var ferr error
	var walk func([]any)
	walk = func(ss []any) {
		for _, x := range ss {
			m, ok := x.(map[string]any)
			if !ok || why != "" || ferr != nil {
				continue
			}
			if t, _ := m["type"].(string); t == "workflow" {
				name, _ := m["workflow"].(string)
				given, _ := m["workflowUid"].(string)
				if name = strings.TrimSpace(name); name != "" {
					step, _ := m["name"].(string)
					uid, msg, err := s.childToPin(ctx, step, name, strings.TrimSpace(given), id, home)
					switch {
					case err != nil:
						ferr = err
					case msg != "":
						why = msg
					case uid != "":
						m["workflowUid"] = uid
					default:
						delete(m, "workflowUid")
					}
				}
			}
			for _, key := range []string{"jobs", "steps"} {
				if nested, ok := m[key].([]any); ok {
					walk(nested)
				}
			}
			for _, key := range []string{"pass", "fail"} {
				if arm, ok := m[key].(map[string]any); ok {
					if nested, ok := arm["steps"].([]any); ok {
						walk(nested)
					}
				}
			}
		}
	}
	walk(steps)
	if ferr != nil || why != "" {
		return raw, why, ferr
	}
	out, err := json.Marshal(steps)
	return out, "", err
}

// childToPin is pinChildWorkflows' choice for one step: the identity to pin,
// or the reason the save is refused, or neither (left by name).
func (s *Server) childToPin(ctx context.Context, step, name, given string, id auth.Identity, home string) (string, string, error) {
	if given != "" {
		var have string
		var binned bool
		err := s.db.QueryRowContext(ctx, `SELECT name, deleted_at IS NOT NULL FROM workflows WHERE uid = ?`, given).Scan(&have, &binned)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return "", fmt.Sprintf("step %q: workflowUid %q names no workflow", step, given), nil
		case err != nil:
			return "", "", err
		case have != name:
			return "", fmt.Sprintf("step %q: workflowUid %q is the workflow %q, not %q", step, given, have, name), nil
		case binned:
			return "", fmt.Sprintf("step %q: the workflow %q it names is in the recycle bin", step, name), nil
		}
		return given, "", nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT w.uid, w.source, COALESCE(w.owner_agency, ''), COALESCE(w.repo_id, ''), COALESCE(g.agency_id, '')
		  FROM workflows w LEFT JOIN git_repos g ON g.id = w.repo_id
		 WHERE w.name = ? AND w.deleted_at IS NULL AND COALESCE(w.uid, '') <> ''
		 ORDER BY w.rowid`, name)
	if err != nil {
		return "", "", err
	}
	defer rows.Close()
	everywhere := id.GlobalAdmin(auth.PermCompose)
	// The workflow's own agency first (question 283; the review of DS4): a
	// step by name runs its own agency's workflow of the name, so that is the
	// one to pin, whoever else the saver composes for. Until then a composer
	// of FIN and TAX saving FIN's workflow with a step `b` both hold was told
	// "more than one workflow you may use is named b".
	// (home: graphHome, the agency the request says or its jobs make it.)
	var inApp, fromGit, atHome []string
	for rows.Next() {
		var uid, source, owner, repo, repoAgency string
		if err := rows.Scan(&uid, &source, &owner, &repo, &repoAgency); err != nil {
			return "", "", err
		}
		if source == "cronomicon" {
			if everywhere || (owner != "" && id.CanAgency(auth.PermCompose, owner)) {
				inApp = append(inApp, uid)
				if home != "" && owner == home {
					atHome = append(atHome, uid)
				}
			}
			continue
		}
		// A Git row with no repository is Global's repository's. Global's is
		// one agency's like the others (§0a, IN-3): until then anybody might
		// choose its workflows.
		if repo == "" {
			repoAgency = agencyid.Global
		}
		if everywhere || (repoAgency != "" && id.CanAgency(auth.PermCompose, repoAgency)) {
			fromGit = append(fromGit, uid)
			if home != "" && repoAgency == home {
				atHome = append(atHome, uid)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return "", "", err
	}
	if home != "" {
		switch len(atHome) {
		case 1:
			return atHome[0], "", nil
		case 0:
			if !everywhere && composeAgencyOf(ctx) != "" {
				return "", "", nil // not its agency's: nothing to pin by name
			}
			// A global administrator's repair names another agency's, and a
			// caller with no agency in use is read among their own: below.
		default:
			return "", fmt.Sprintf("step %q: more than one workflow of this workflow's agency is named %q; "+
				"set the step's workflowUid to the one it should run", step, name), nil
		}
	}
	// The workflows built in the app before the files: the caller's pools reach
	// across agencies (every agency the caller composes on), where two may hold
	// the name, one in each source. Within one agency a name is one definition
	// since 2.6.0 (DS-3), so this order is a choice between agencies and stays
	// (DS-4 deletes the order within an agency; DS-5).
	for _, pool := range [][]string{inApp, fromGit} {
		switch len(pool) {
		case 0:
			continue
		case 1:
			return pool[0], "", nil
		default:
			return "", fmt.Sprintf("step %q: more than one workflow you may use is named %q; "+
				"set the step's workflowUid to the one it should run", step, name), nil
		}
	}
	return "", "", nil
}

// CodeWorkflowSpansAgencies (409, `crosses_agencies`: a code that names no
// workflow, for the saver who may not be told of one) refuses a save that would make a workflow
// run jobs of more than one agency (§0a, IN-8), whoever asks.
const CodeWorkflowSpansAgencies = "crosses_agencies"

// MsgWorkflowSpansAgencies is its message for the workflow being saved.
const MsgWorkflowSpansAgencies = "this workflow runs jobs of more than one agency: a workflow runs its own agency's jobs " +
	"and workflows only. Copy what it needs into this agency"

// spanningBefore and refuseNewSpan are GR-7 held AFTER a save (2.4.0; the
// owner's decision on R4's question 9, built when question 21 was answered).
//
// A workflow whose jobs are several agencies' is refused
// (writeComposedWorkflow). That asks about the workflow being saved. The same
// graph is reached two other ways: by saving a CHILD workflow, or a JOB, that
// a workflow already saved runs, so that the parent comes to span.
//
// So a save reads which workflows span before it writes (spanningBefore) and
// again before it commits (refuseNewSpan), in its own transaction, and is
// refused and rolled back when a workflow spans that did not. The reading is
// the notice's (notices.SpanningWorkflows): sub-workflows followed to the
// depth the engine follows them, so the walk is bounded as the engine's is.
// Until §0a (IN-8) a global administrator's save was not asked, and the
// workflow it made was Global's; now nobody's is exempt.
//
// The other way a workflow came to span, a scope given to another agency, is
// a global administrator's alone since bee2b35 (and a repair from I4).
func (s *Server) spanningBefore(w http.ResponseWriter, r *http.Request, tx *sql.Tx, _ auth.Identity) (map[string]bool, bool) {
	spanning, err := notices.SpanningWorkflows(r.Context(), tx)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return nil, false
	}
	before := make(map[string]bool, len(spanning))
	for _, wf := range spanning {
		before[wf.UID] = true
	}
	return before, true
}

// refuseNewSpan reports whether the save in tx may be committed: false, with
// the refusal written, when it makes a workflow span agencies that did not
// (see spanningBefore). self is the uid of a workflow the save itself writes,
// which has been asked on its own account; "" for a job's save.
//
// The refusal names the workflow only to somebody who holds compose on the
// agency it belongs to, who may read it. That is the usual saver: the job or
// the child being saved was among the parent's, all of one agency's. Not
// always: a composer of ANOTHER agency may save a workflow, or change a job,
// that the parent pins by identity (a child with no jobs yet, given its first
// ones; a job a repair moved). Such a saver is given words that say neither
// which workflow nor that there is one; that the save was refused at all
// still tells them something holds what they saved, which is one bit, and is
// left so.
//
// Until 2.6.0 DS3a the commonest such saver had done nothing of the kind:
// they created a job of a NAME that a step of the parent names (found by the
// review of R7), in their own agency, and were refused over a workflow that
// would never have run it. A name is read in its workflow's own agency now
// (notices.SpanningWorkflows), as the engine reads it, so another agency's
// definition of a name is nothing to the parent.
func (s *Server) refuseNewSpan(w http.ResponseWriter, r *http.Request, tx *sql.Tx, id auth.Identity, before map[string]bool, self string) bool {
	spanning, err := notices.SpanningWorkflows(r.Context(), tx)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return false
	}
	var named []string
	newly := 0
	for _, wf := range spanning {
		if before[wf.UID] || wf.UID == self {
			continue
		}
		newly++
		var owner sql.NullString
		if err := tx.QueryRowContext(r.Context(), `SELECT owner_agency FROM workflows WHERE uid = ?`, wf.UID).Scan(&owner); err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return false
		}
		if owner.String != "" && id.CanAgency(auth.PermCompose, owner.String) {
			named = append(named, wf.Name)
		}
	}
	if newly == 0 {
		return true
	}
	// Words that say neither which workflow nor that there is one (see above).
	msg := "this change is refused: it would take a definition across agencies"
	if len(named) == newly {
		msg = "this change would make the workflow " + strings.Join(named, ", ") + " run jobs of more than one agency, " +
			"which is refused: a workflow runs its own agency's jobs and workflows only"
	}
	_ = tx.Rollback()
	httpx.Fail(w, http.StatusConflict, CodeWorkflowSpansAgencies, msg)
	return false
}

// stepJobAgency is stepJobScope for the step job's agency (agencyid.JobSQL).
func (s *Server) stepJobAgency(r *http.Request, ref workflow.StepRef) (string, bool) {
	_, agency, ok := s.stepJobRow(r.Context(), ref)
	return agency, ok
}

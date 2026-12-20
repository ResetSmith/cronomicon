package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/entitycode"
	"github.com/ResetSmith/cronomicon/internal/gitlab"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/rename"
	"github.com/ResetSmith/cronomicon/internal/runner"
	"github.com/ResetSmith/cronomicon/internal/workflow"
)

// mountRename owns the rename of a job or a workflow built in the app (2.7.1
// NM). A rename keeps the definition's uid, and so its runs, notes, tags,
// bindings, pause, reactions and revisions; the store is internal/rename.
//
// Routes (behind requireCompose, and the definition's own edit gates):
//
//	POST /api/v1/jobs/{jobId}/rename                 {name}; ?dryRun=1 previews
//	POST /api/v1/workflows/{workflowId}/rename       {name}; ?dryRun=1 previews
//
// The preview IS the rename, in a transaction that is rolled back, so what it
// says cannot drift from what the rename does.
func (s *Server) mountRename(mux *http.ServeMux) {
	mux.Handle("POST /api/v1/jobs/{jobId}/rename", s.requireCompose(http.HandlerFunc(s.renameJob)))
	mux.Handle("POST /api/v1/workflows/{workflowId}/rename", s.requireCompose(http.HandlerFunc(s.renameWorkflow)))
}

type renameInput struct {
	Name string `json:"name"`
	// GitFilesChanged is the person's word that they will change the files of
	// the agency's repository that name the definition (NM-Q4): a rename that
	// leaves such files is refused without it (409 git_files_named).
	GitFilesChanged bool `json:"gitFilesChanged"`
}

func (s *Server) renameJob(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.IdentityFrom(r.Context())
	existing := s.fetchJobByID(r, r.PathValue("jobId"))
	if existing == nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "job not found")
		return
	}
	if existing.Source != "cronomicon" {
		httpx.Fail(w, http.StatusConflict, "conflict", rename.ErrNotInApp.Error())
		return
	}
	if existing.DeletedAt != nil {
		httpx.Fail(w, http.StatusConflict, "conflict", "this job is in the recycle bin — restore it before renaming it")
		return
	}
	// A rename is an edit: the same authority over the job as it is now.
	if !s.requireComposeJobLeaving(w, r, id, existing.OwnerAgency, deref(existing.Scope)) {
		return
	}
	s.doRename(w, r, id, rename.Request{Kind: "job", UID: existing.UID}, "")
}

func (s *Server) renameWorkflow(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.IdentityFrom(r.Context())
	existing := s.fetchWorkflowByID(r, r.PathValue("workflowId"))
	if existing == nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "workflow not found")
		return
	}
	r = withComposeAgency(r, existing.OwnerAgency)
	if existing.Source != "cronomicon" {
		httpx.Fail(w, http.StatusConflict, "conflict", rename.ErrNotInApp.Error())
		return
	}
	if existing.DeletedAt != nil {
		httpx.Fail(w, http.StatusConflict, "conflict", "this workflow is in the recycle bin — restore it before renaming it")
		return
	}
	if !s.requireComposeStepScopes(w, asStoredGraph(r), id, existing.Steps, workflow.New(s.db, s.log).Home(r.Context(), existing.ID)) {
		return
	}
	if !s.requireJoblessWorkflowOwner(w, asStoredGraph(r), id, existing) {
		return
	}
	s.doRename(w, r, id, rename.Request{Kind: "workflow", UID: existing.UID}, existing.UID)
}

// renameResponse is the report, with what the caller may not read counted
// and not named: a workflow of another agency that pins the definition is
// rewritten all the same (its step's name is a copy), and only counted.
type renameResponse struct {
	*rename.Report
	DryRun bool `json:"dryRun"`
	// OtherWorkflows counts the rewritten workflows of agencies the caller
	// does not compose in.
	OtherWorkflows int `json:"otherWorkflows"`
}

func (s *Server) doRename(w http.ResponseWriter, r *http.Request, id auth.Identity, req rename.Request, self string) {
	ctx := r.Context()
	var in renameInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid request body")
		return
	}
	req.NewName = strings.TrimSpace(in.Name)
	req.Actor = id.Email
	req.At = time.Now().UTC().Format(time.RFC3339)
	dryRun := r.URL.Query().Get("dryRun") == "1" || r.URL.Query().Get("dryRun") == "true"

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	spanned, ok := s.spanningBefore(w, r, tx, id)
	if !ok {
		return
	}
	rep, err := rename.Apply(ctx, tx, req)
	if err != nil {
		s.failRename(w, id, err)
		return
	}
	// A new name can be one a workflow's step was waiting for (a step by name
	// only): it must not make that workflow span agencies (GR-7), as a save
	// that gives a job that name may not.
	if !s.refuseNewSpan(w, r, tx, id, spanned, self) {
		return
	}
	// The definition's history says when its name changed: the state it has
	// now, under the new name, as a revision of its own.
	if input, refusal, ierr := gitlab.ComposeInputOf(ctx, tx, req.Kind, req.UID); ierr != nil {
		httpx.Fail500(w, s.log, "db_error", ierr)
		return
	} else if refusal == "" && input != nil {
		input["name"] = req.NewName
		if err := snapshotRevision(ctx, tx, req.Kind, "cronomicon", req.NewName, req.UID, req.Actor, revActionRenamed, input); err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
	}

	out := renameResponse{Report: rep, DryRun: dryRun}
	kept := rep.Workflows[:0:0]
	for _, ref := range rep.Workflows {
		if id.CanAgency(auth.PermCompose, ref.Agency) {
			kept = append(kept, ref)
		} else {
			out.OtherWorkflows++
		}
	}
	out.Workflows = kept

	if dryRun {
		_ = tx.Rollback()
		httpx.JSON(w, http.StatusOK, out)
		return
	}
	if n := len(rep.GitSteps) + len(rep.GitReactions); n > 0 && !in.GitFilesChanged {
		_ = tx.Rollback()
		httpx.Fail(w, http.StatusConflict, "git_files_named", fmt.Sprintf(
			"%d file(s) of its agency's repository name it as %q and Cronomicon does not change files: "+
				"send gitFilesChanged: true to rename it anyway, and change them", n, rep.OldName))
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}

	category, label, agency := "Jobs", "job", s.jobAgency(ctx, req.UID)
	activity := workflow.ActivityParams{Kind: "config", Actor: req.Actor, Category: category, Action: "Renamed", Target: req.NewName, JobUID: req.UID}
	if req.Kind == "workflow" {
		category, label, agency = "Workflows", "workflow", s.workflowAgency(ctx, req.UID)
		activity = workflow.ActivityParams{Kind: "config", Actor: req.Actor, Category: category, Action: "Renamed", Target: req.NewName, WorkflowUID: req.UID}
	}
	_ = workflow.InsertChangeLog(ctx, s.db, agency, req.Actor, category, "Renamed", req.NewName,
		"Cronomicon "+label+" renamed from "+rep.OldName)
	_ = workflow.EmitActivity(ctx, s.db, activity)
	s.forceScheduleReload(ctx)
	s.refreshRenamedLogFolder(ctx, req.Kind, req.UID)
	httpx.JSON(w, http.StatusOK, out)
}

// refreshRenamedLogFolder rewrites the log folder's description file, which
// names the definition, so a person reading the folder sees its new name.
func (s *Server) refreshRenamedLogFolder(ctx context.Context, kind, uid string) {
	ec := entitycode.KindJob
	if kind == "workflow" {
		ec = entitycode.KindWorkflow
	}
	code, err := entitycode.Lookup(ctx, s.db, ec, uid)
	if err != nil || code == "" {
		return
	}
	runner.RefreshEntityMeta(ctx, s.db, s.logDirValue(ctx), code)
}

// failRename answers a refusal. A workflow of an agency the caller does not
// compose in is not named.
func (s *Server) failRename(w http.ResponseWriter, id auth.Identity, err error) {
	var clash *rename.StepClash
	var bad *rename.GraphUnreadable
	var moving *rename.WorkflowMoving
	switch {
	case errors.Is(err, rename.ErrNotFound):
		httpx.Fail(w, http.StatusNotFound, "not_found", "not found")
	case errors.Is(err, rename.ErrBadName):
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", err.Error())
	case errors.Is(err, rename.ErrSameName):
		httpx.Fail(w, http.StatusUnprocessableEntity, "same_name", err.Error())
	case errors.Is(err, rename.ErrNameInUse):
		httpx.Fail(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, rename.ErrMoveMarked):
		httpx.Fail(w, http.StatusConflict, "move_marked", err.Error())
	case errors.Is(err, rename.ErrNotInApp), errors.Is(err, rename.ErrBinned):
		httpx.Fail(w, http.StatusConflict, "conflict", err.Error())
	case errors.As(err, &clash):
		msg := clash.Error()
		if !id.CanAgency(auth.PermCompose, clash.Agency) {
			msg = "a workflow of another agency that runs it has a step keyed " + clash.Step + "; that agency must rename that step first"
		}
		httpx.Fail(w, http.StatusConflict, "step_clash", msg)
	case errors.As(err, &bad):
		msg := bad.Error()
		if !id.CanAgency(auth.PermCompose, bad.Agency) {
			msg = "a workflow of another agency that runs it cannot be rewritten; its agency must open it in the editor and save it first"
		}
		httpx.Fail(w, http.StatusConflict, "graph_unreadable", msg)
	case errors.As(err, &moving):
		msg := moving.Error()
		if !id.CanAgency(auth.PermCompose, moving.Agency) {
			msg = "a workflow of another agency that runs it is marked to move to that agency's repository; rename it after the handover"
		}
		httpx.Fail(w, http.StatusConflict, "workflow_moving", msg)
	default:
		httpx.Fail500(w, s.log, "db_error", err)
	}
}

// formerNamesOf is a definition's former names, most recent first; none when
// they cannot be read.
func formerNamesOf(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, kind, uid string) []string {
	if uid == "" {
		return nil
	}
	names, err := rename.FormerNames(ctx, q, kind, uid)
	if err != nil {
		return nil
	}
	return names
}

// byNameOrIdentity is a run filter by name that a rename does not split: the
// runs made under the name, and every run of a definition called it now or
// before. Three arguments, each the name.
func byNameOrIdentity(nameCol, uidCol, table, kind string) string {
	return `(` + nameCol + ` = ?
	      OR ` + uidCol + ` IN (SELECT uid FROM ` + table + ` WHERE name = ? AND COALESCE(uid, '') <> '')
	      OR ` + uidCol + ` IN (SELECT uid FROM definition_former_names WHERE kind = '` + kind + `' AND name = ?))`
}

// workflowNamesByUID is each workflow's name now, by uid, in one query; none
// when it cannot be read (a row then shows only the name it ran under).
func (s *Server) workflowNamesByUID(ctx context.Context, uids []string) map[string]string {
	out := map[string]string{}
	if len(uids) == 0 {
		return out
	}
	args := make([]any, len(uids))
	for i, u := range uids {
		args[i] = u
	}
	rows, err := s.db.QueryContext(ctx, `SELECT uid, name FROM workflows WHERE uid IN (`+strings.Repeat(",?", len(uids))[1:]+`)`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var uid, name string
		if rows.Scan(&uid, &name) == nil {
			out[uid] = name
		}
	}
	return out
}

// resolveFormerName finds the definition that had name before a rename, for
// a trigger that still calls it so (2.7.1 NM-Q3). It answers only while no
// definition of the agency holds the name (live or in the recycle bin, of
// either source): once one does, the name is that one's and the old caller
// reaches it, which is why the rename tells people to move callers to the
// trigger by identity. Every use is logged.
func (s *Server) resolveFormerName(r *http.Request, table, alias, owner, name, source string, everywhere bool) (int64, string, bool, error) {
	kind := "job"
	if table == "workflows" {
		kind = "workflow"
	}
	ctx := r.Context()
	q := `SELECT ` + alias + `.rowid, ` + alias + `.source, ` + owner + `, ` + alias + `.name FROM ` + table + ` ` + alias + `
		 WHERE ` + alias + `.deleted_at IS NULL
		   AND ` + alias + `.uid IN (SELECT f.uid FROM definition_former_names f WHERE f.kind = ? AND f.name = ?)
		   AND NOT EXISTS (SELECT 1 FROM ` + table + ` held WHERE held.name = ?
		                     AND ` + agencyHeldSQL(table) + ` = ` + owner + `)`
	args := []any{kind, name, name}
	if source != "" {
		q += ` AND ` + alias + `.source = ?`
		args = append(args, source)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return 0, "", false, err
	}
	defer rows.Close()
	type hit struct {
		id            int64
		src, ag, name string
	}
	var hits []hit
	for rows.Next() {
		var h hit
		if err := rows.Scan(&h.id, &h.src, &h.ag, &h.name); err != nil {
			return 0, "", false, err
		}
		if everywhere || readsAgency(r, h.ag) {
			hits = append(hits, h)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, "", false, err
	}
	if len(hits) != 1 {
		return 0, "", false, nil
	}
	who := ""
	if id, ok := auth.IdentityFrom(ctx); ok {
		who = id.Email
	}
	s.log.Warn("a trigger called a "+kind+" by a former name; move the caller to the name it has now or to the trigger by identity",
		"called", name, "now", hits[0].name, "caller", who)
	return hits[0].id, hits[0].src, true, nil
}

// agencyHeldSQL is the owner of the row `held` of table, by the no-owner rule.
func agencyHeldSQL(table string) string {
	if table == "workflows" {
		return `COALESCE(NULLIF(held.owner_agency, ''), (SELECT g.agency_id FROM git_repos g WHERE g.id = held.repo_id), 'global')`
	}
	return agencyid.JobOwnerSQL("held")
}

// resolveDefinitionByUID maps a definition's uid to its rowid and name, among
// the definitions the token reads; a binned or unreadable one is absent.
func (s *Server) resolveDefinitionByUID(w http.ResponseWriter, r *http.Request, table, uid string) (int64, string, bool) {
	alias := "d"
	owner := agencyid.JobOwnerSQL("d")
	if table == "workflows" {
		alias, owner = "w", agencyid.WorkflowOwnerSQL
	}
	var rowid int64
	var name, ag string
	err := s.db.QueryRowContext(r.Context(), `SELECT `+alias+`.rowid, `+alias+`.name, `+owner+` FROM `+table+` `+alias+`
		 WHERE `+alias+`.uid = ? AND `+alias+`.deleted_at IS NULL`, uid).Scan(&rowid, &name, &ag)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "no such definition")
		return 0, "", false
	}
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return 0, "", false
	}
	everywhere := false
	if id, ok := auth.IdentityFrom(r.Context()); ok {
		everywhere, _ = id.AgenciesRead()
	}
	if !everywhere && !readsAgency(r, ag) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "no such definition")
		return 0, "", false
	}
	return rowid, name, true
}

package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/auditlog"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/gitlab"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/workflow"
)

// A definition changes owner and stays itself (2.6.1, HO; gitlab/handover.go).
//
//	GET    /api/v1/moves/{kind}/{uid}   the definition's mark, and what a handover of it means
//	PUT    /api/v1/moves/{kind}/{uid}   mark it ({"direction": "handover"} or {"direction": "return"})
//	DELETE /api/v1/moves/{kind}/{uid}   withdraw the mark
//
// A MARK is the app's half of a move (HO-2): a composer's statement that a
// definition built in the app is to be handed over to its agency's
// repository, or that one managed in Git is to be kept in the app when its
// file is removed (the return, HO-9, question 288). The repository's half is
// its file, added or removed; the sync that finds it makes the move and the
// mark is spent. A mark lasts until it is taken up or withdrawn (question
// 285).
//
// The return's mark is refused for a definition the app's editor would not
// accept as its file says it (question 295): the editor's own checks are run
// on the definition's input built from its row (gitlab.ComposeInputOf), as a
// save of it unchanged, and write nothing (withComposeDryRun). What was judged
// is kept with the mark (judged_digest, gitlab.ReturnDigest); a file changed
// after the mark is kept in the app all the same, and the sync says that the
// editor was not asked about what it says now (the owner, 2026-12-13).
//
// Who may mark and withdraw: whoever may delete the definition (question 291:
// compose on its agency, as for its edit and its delete, through the same
// gates). The mark is refused for a definition managed in Git (it is already
// its repository's), one in the recycle bin (HO-11: restore it first), and
// one of an agency with no repository to hand it to (HO-3; the built-in agency
// has none). A definition the caller may not read is 404, as its detail is.
//
// The GET is the dialog's question (HO-5, HO-8): whether the definition may be
// marked and why not; what it uses that is built in the app (each is marked
// and taken over on its own); and what states its source in the repository's
// files, which a handover makes false and which must change in the same
// commit. One more statement Cronomicon cannot see: a caller of the trigger
// route that sends ?source=cronomicon (a service account's script, CI), which
// must change with the move (`callers`).
func (s *Server) mountMoves(mux *http.ServeMux) {
	requireSession := s.auth.RequireSession
	mux.Handle("GET /api/v1/moves/{kind}/{uid}", requireSession(http.HandlerFunc(s.getMove)))
	mux.Handle("PUT /api/v1/moves/{kind}/{uid}", s.requireCompose(http.HandlerFunc(s.putMove)))
	mux.Handle("DELETE /api/v1/moves/{kind}/{uid}", s.requireCompose(http.HandlerFunc(s.deleteMove)))
}

// moveDef is a definition a mark is about.
type moveDef struct {
	kind, uid, name, source, agency, scope string
	rowid                                  int64
	binned                                 bool
}

var moveTables = map[string]string{"job": "jobs", "workflow": "workflows", "schedule": "schedules"}

// moveAgencySQL is the agency of a definition row aliased d, by its kind.
func moveAgencySQL(kind string) string {
	switch kind {
	case "job":
		return `COALESCE(` + agencyid.JobSQL("d") + `, '` + agencyid.Global + `')`
	case "workflow":
		return `COALESCE((SELECT ` + agencyid.WorkflowSQL + ` FROM workflows w WHERE w.uid = d.uid), '` + agencyid.Global + `')`
	default:
		return `COALESCE(NULLIF(d.owner_agency, ''), '` + agencyid.Global + `')`
	}
}

func (s *Server) loadMoveDef(ctx context.Context, kind, uid string) (*moveDef, error) {
	table, ok := moveTables[kind]
	if !ok {
		return nil, nil
	}
	scope := `''`
	if kind == "job" {
		scope = `COALESCE(d.scope, '')`
	}
	d := &moveDef{kind: kind}
	//nolint:gosec // the table is one of three literals
	err := s.db.QueryRowContext(ctx, `
		SELECT d.rowid, d.uid, d.name, d.source, `+moveAgencySQL(kind)+`, `+scope+`, d.deleted_at IS NOT NULL
		  FROM `+table+` d WHERE d.uid = ?`, uid).
		Scan(&d.rowid, &d.uid, &d.name, &d.source, &d.agency, &d.scope, &d.binned)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return d, err
}

// moveRead answers what the caller may read of a definition: nil with the
// answer written when it is absent to them (404, as its detail is).
func (s *Server) moveRead(w http.ResponseWriter, r *http.Request) *moveDef {
	kind := r.PathValue("kind")
	if _, ok := moveTables[kind]; !ok {
		httpx.Fail(w, http.StatusBadRequest, "validation", "kind must be job, workflow or schedule")
		return nil
	}
	d, err := s.loadMoveDef(r.Context(), kind, r.PathValue("uid"))
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return nil
	}
	notFound := func() *moveDef {
		httpx.Fail(w, http.StatusNotFound, "not_found", kind+" not found")
		return nil
	}
	if d == nil || !readsAgency(r, d.agency) {
		return notFound()
	}
	if kind == "job" {
		// A job is read by its scope as well (requireReadableJob), as its
		// detail is; a binned one is read here so that its refusal can say so.
		jr := s.fetchJobByID(r, strconv.FormatInt(d.rowid, 10))
		if jr == nil {
			return notFound()
		}
		if id, ok := auth.IdentityFrom(r.Context()); ok && !id.Unrestricted() &&
			(!id.ReadsAgency(agencyOrGlobal(jr.OwnerAgency)) || !auth.ScopeReadableIn(id, jr.OwnerAgency, deref(jr.Scope))) {
			return notFound()
		}
	}
	if kind == "workflow" {
		wr := s.fetchWorkflowByID(r, strconv.FormatInt(d.rowid, 10))
		if wr == nil || !s.workflowReadable(r, wr) {
			return notFound()
		}
	}
	return d
}

// moveGate is the definition's delete gate (question 291), answering 403 with
// the gate's own words when the caller may not.
func (s *Server) moveGate(w http.ResponseWriter, r *http.Request, d *moveDef) bool {
	id, _ := auth.IdentityFrom(r.Context())
	switch d.kind {
	case "job":
		return s.requireComposeJobLeaving(w, r, id, d.agency, d.scope)
	case "workflow":
		wr := s.fetchWorkflowByID(r, strconv.FormatInt(d.rowid, 10))
		if wr == nil {
			httpx.Fail(w, http.StatusNotFound, "not_found", "workflow not found")
			return false
		}
		r = withComposeAgency(r, wr.OwnerAgency)
		return s.requireComposeStepScopes(w, asStoredGraph(r), id, wr.Steps, workflow.New(s.db, s.log).Home(r.Context(), wr.ID)) &&
			s.requireJoblessWorkflowOwner(w, asStoredGraph(r), id, wr)
	default:
		return s.requireScheduleOwner(w, r, d.agency)
	}
}

// moveRefusal is why a definition may not be marked to be handed over, or nil.
type moveRefusal struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (s *Server) handoverRefusal(ctx context.Context, d *moveDef) (*moveRefusal, error) {
	switch {
	case d.source != "cronomicon":
		return &moveRefusal{http.StatusConflict, "managed_in_git",
			fmt.Sprintf("the %s %s is managed in Git already: it is its repository's", d.kind, d.name)}, nil
	case d.binned:
		return &moveRefusal{http.StatusConflict, "in_recycle_bin",
			fmt.Sprintf("the %s %s is in the recycle bin: restore it first", d.kind, d.name)}, nil
	case d.agency == agencyid.Global:
		return &moveRefusal{http.StatusUnprocessableEntity, "no_repository",
			"the built-in agency has no repository to hand a definition to: it runs nothing"}, nil
	}
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM git_repos WHERE agency_id = ? AND id <> ? LIMIT 1`, d.agency, agencyid.Global).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return &moveRefusal{http.StatusUnprocessableEntity, "no_repository",
			fmt.Sprintf("the %s %s's agency has no repository to hand it to: connect one (Settings → Repositories) first", d.kind, d.name)}, nil
	}
	if err != nil {
		return nil, err
	}
	return nil, nil
}

// returnJudgement is whether a definition may be marked to be kept in the app
// when its file is removed (HO-9, question 295), and on what: nil and the
// digest of what was judged, or why not. The editor's checks are asked as the
// caller, of the definition as its file says it, saved unchanged.
func (s *Server) returnJudgement(r *http.Request, d *moveDef) (*moveRefusal, string, error) {
	switch {
	case d.source != "git":
		return &moveRefusal{http.StatusConflict, "built_in_app",
			fmt.Sprintf("the %s %s is built in the app already", d.kind, d.name)}, "", nil
	case d.agency == agencyid.Global:
		return &moveRefusal{http.StatusUnprocessableEntity, "no_repository",
			"the built-in agency's repository does not sync, so the removal of a file there is never seen: it runs nothing"}, "", nil
	}
	in, why, err := gitlab.ComposeInputOf(r.Context(), s.db, d.kind, d.uid)
	if err != nil {
		return nil, "", err
	}
	cannot := func(msg string) *moveRefusal {
		return &moveRefusal{http.StatusUnprocessableEntity, "cannot_keep_in_app", fmt.Sprintf(
			"the %s %s cannot be kept in the app as its file says it: %s. Change the file, sync it, and mark it again",
			d.kind, d.name, strings.TrimSuffix(msg, "."))}
	}
	if why != "" {
		return cannot(why), "", nil
	}
	var runType string
	if d.kind == "job" {
		if runType, err = gitlab.ScriptRunTypeOf(r.Context(), s.db, d.uid); err != nil {
			return nil, "", err
		}
	}
	digest, err := gitlab.ReturnDigest(in, runType)
	if err != nil {
		return nil, "", err
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, "", err
	}
	id, _ := auth.IdentityFrom(r.Context())
	cw := &captureWriter{header: http.Header{}}
	dr := withComposeDryRun(withComposeAgency(r, d.agency))
	switch d.kind {
	case "job":
		var ji jobComposeInput
		if err := json.Unmarshal(raw, &ji); err != nil {
			return nil, "", err
		}
		s.writeComposedJob(cw, dr, ji, id.Email, false, d.uid, d.agency)
	case "workflow":
		var wi workflowComposeInput
		if err := json.Unmarshal(raw, &wi); err != nil {
			return nil, "", err
		}
		s.writeComposedWorkflow(cw, dr, wi, id.Email, false, d.uid, repairInput{})
	default:
		var si scheduleInput
		if err := json.Unmarshal(raw, &si); err != nil {
			return nil, "", err
		}
		si.OwnerAgency = d.agency
		s.writeComposedSchedule(cw, dr, si, id.Email, false)
	}
	switch {
	case cw.status == http.StatusNoContent:
		return nil, digest, nil
	case cw.status >= 500 || cw.status == 0:
		return nil, "", fmt.Errorf("the editor's checks of the %s %s answered %d: %s", d.kind, d.name, cw.status, cw.body.String())
	}
	var e httpx.Error
	_ = json.Unmarshal(cw.body.Bytes(), &e)
	refusal := cannot(e.Message)
	if cw.status == http.StatusForbidden {
		// The editor's permission question, not the definition's: it is
		// answered as the editor answers it.
		refusal = &moveRefusal{http.StatusForbidden, "forbidden", e.Message}
	}
	return refusal, "", nil
}

// captureWriter takes a composer's answer to a dry run.
type captureWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (c *captureWriter) Header() http.Header { return c.header }
func (c *captureWriter) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.body.Write(b)
}
func (c *captureWriter) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
}

// moveMark is a definition's mark on the wire.
type moveMark struct {
	Direction string `json:"direction"`
	MarkedBy  string `json:"markedBy"`
	MarkedAt  string `json:"markedAt"`
}

func (s *Server) markOf(ctx context.Context, d *moveDef) (*moveMark, error) {
	var m moveMark
	err := s.db.QueryRowContext(ctx, `SELECT direction, marked_by, marked_at FROM definition_moves WHERE kind = ? AND uid = ?`,
		d.kind, d.uid).Scan(&m.Direction, &m.MarkedBy, &m.MarkedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// moveDefRef is a definition named in a move's answer.
type moveDefRef struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	UID  string `json:"uid,omitempty"`
	// What is a sentence about it: what in it states the source, for statedBy.
	What string `json:"what,omitempty"`
	// Marked: for a definition it uses (uses), whether that one is marked to
	// be handed over already.
	Marked bool `json:"marked,omitempty"`
}

type moveView struct {
	Kind     string        `json:"kind"`
	UID      string        `json:"uid"`
	Name     string        `json:"name"`
	Source   string        `json:"source"`
	AgencyID string        `json:"agencyId"`
	Mark     *moveMark     `json:"mark"`
	// CanMark: the caller may set and withdraw this definition's mark (the
	// mark's own gate, asked without writing a denial to the audit stream).
	CanMark bool `json:"canMark"`
	// ToCheck: for a definition kept in the app by a return with something
	// the editor was not asked about (HO5), what to check, until it is saved
	// in the editor.
	ToCheck  []string      `json:"toCheck"`
	Handover *moveHandover `json:"handover"`
	// Return: for a definition managed in Git, whether it may be marked to be
	// kept in the app when its file is removed (HO-9), and why not.
	Return *moveReturn `json:"return"`
}

type moveReturn struct {
	Allowed bool         `json:"allowed"`
	Refusal *moveRefusal `json:"refusal,omitempty"`
	// StatedBy: what in the agency's repository states this definition's
	// source as the repository's (a reaction's onSource: git, a step's
	// jobSource: git). A return makes each false: a file whose reaction says
	// it is refused at the sync that removes this one's file, which then
	// waits; a step fails when its workflow runs. Change them in the same
	// commit. Read from what the last syncs stored, so a file not synced since
	// 2.6.1 may be listed for a reaction that states nothing.
	StatedBy []moveDefRef `json:"statedBy"`
	Callers  string       `json:"callers"`
}

const moveReturnCallersNote = "A caller of the trigger route that names this definition's source " +
	"(?source=git: a service account's script, an agency's CI) must change with the move: " +
	"Cronomicon cannot see those callers."

type moveHandover struct {
	Allowed bool         `json:"allowed"`
	Refusal *moveRefusal `json:"refusal,omitempty"`
	// Uses: the definitions built in the app this one uses (HO-8). Each is
	// marked and taken over on its own; one left in the app goes on being
	// used (a file may name a job's or a schedule's definition built in the
	// app), and the repository's problems say the file refers to something it
	// does not hold.
	Uses []moveDefRef `json:"uses"`
	// StatedBy: what states this definition's source in its agency's
	// repository's files (HO-5): a reaction that says onSource: cronomicon,
	// a step that says jobSource: cronomicon. A handover makes each false;
	// change them in the commit that adds the file, or the sync refuses the
	// file that states it (a reaction) or the step fails (a step).
	StatedBy []moveDefRef `json:"statedBy"`
	Callers  string       `json:"callers"`
}

const moveCallersNote = "A caller of the trigger route that names this definition's source " +
	"(?source=cronomicon: a service account's script, an agency's CI) must change with the move: " +
	"Cronomicon cannot see those callers."

func (s *Server) getMove(w http.ResponseWriter, r *http.Request) {
	d := s.moveRead(w, r)
	if d == nil {
		return
	}
	v, err := s.moveViewOf(r, d)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	httpx.JSON(w, http.StatusOK, v)
}

func (s *Server) moveViewOf(r *http.Request, d *moveDef) (*moveView, error) {
	ctx := r.Context()
	mark, err := s.markOf(ctx, d)
	if err != nil {
		return nil, err
	}
	v := &moveView{Kind: d.kind, UID: d.uid, Name: d.name, Source: d.source, AgencyID: d.agency, Mark: mark,
		CanMark: s.mayMark(r, d), ToCheck: []string{}}
	if d.source != "cronomicon" {
		// The editor's checks are asked as the caller, so only of one who
		// may mark it: anyone else is told so, and no refusal of theirs is
		// written to the audit stream by a read.
		ret := &moveReturn{Callers: moveReturnCallersNote}
		if !v.CanMark {
			ret.Refusal = &moveRefusal{http.StatusForbidden, "forbidden",
				"marking it needs Create jobs & workflows on its agency, as deleting it would"}
		} else if ret.Refusal, _, err = s.returnJudgement(r.WithContext(auth.WithQuietDenials(ctx)), d); err != nil {
			// Asked quietly, as mayMark is: a read asks the editor's checks,
			// it does not try a save (the review of HO5).
			return nil, err
		}
		ret.Allowed = ret.Refusal == nil
		if ret.StatedBy, err = s.moveStatedByGit(ctx, d); err != nil {
			return nil, err
		}
		v.Return = ret
		return v, nil
	}
	var notes string
	switch err := s.db.QueryRowContext(ctx, `SELECT notes FROM definition_return_checks WHERE kind = ? AND uid = ?`, d.kind, d.uid).Scan(&notes); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return nil, err
	default:
		_ = json.Unmarshal([]byte(notes), &v.ToCheck)
	}
	refusal, err := s.handoverRefusal(ctx, d)
	if err != nil {
		return nil, err
	}
	h := &moveHandover{Allowed: refusal == nil, Refusal: refusal, Callers: moveCallersNote}
	if h.Uses, err = s.moveUses(ctx, d); err != nil {
		return nil, err
	}
	for i := range h.Uses {
		var one int
		if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM definition_moves WHERE kind = ? AND uid = ? AND direction = 'handover'`,
			h.Uses[i].Kind, h.Uses[i].UID).Scan(&one); err == nil {
			h.Uses[i].Marked = true
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	if h.StatedBy, err = s.moveStatedBy(ctx, d); err != nil {
		return nil, err
	}
	v.Handover = h
	return v, nil
}

func (s *Server) putMove(w http.ResponseWriter, r *http.Request) {
	d := s.moveRead(w, r)
	if d == nil {
		return
	}
	var body struct {
		Direction string `json:"direction"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if body.Direction != "handover" && body.Direction != "return" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", `direction must be "handover" or "return"`)
		return
	}
	if !s.moveGate(w, r, d) {
		return
	}
	var refusal *moveRefusal
	var digest any // NULL for a handover: nothing is judged
	var err error
	if body.Direction == "handover" {
		refusal, err = s.handoverRefusal(r.Context(), d)
	} else {
		var judged string
		refusal, judged, err = s.returnJudgement(r, d)
		digest = judged
	}
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if refusal != nil {
		httpx.Fail(w, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	id, _ := auth.IdentityFrom(r.Context())
	now := time.Now().UTC().Format(time.RFC3339)
	// Marking again is the same mark, and records nothing, unless a return's
	// is judged on another state of the file than before: then it is judged
	// anew, and that is recorded.
	res, err := s.db.ExecContext(r.Context(), `
		INSERT INTO definition_moves (kind, uid, direction, marked_by, marked_at, judged_digest) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (kind, uid) DO UPDATE SET direction = excluded.direction, marked_by = excluded.marked_by,
		       marked_at = excluded.marked_at, judged_digest = excluded.judged_digest
		 WHERE definition_moves.direction <> excluded.direction
		    OR COALESCE(definition_moves.judged_digest, '') <> COALESCE(excluded.judged_digest, '')`,
		d.kind, d.uid, body.Direction, id.Email, now, digest)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		if body.Direction == "handover" {
			s.recordMove(r, d, "Marked for handover",
				"Marked to be handed over to its agency's repository: the sync that finds its file there takes it over, keeping its identity")
		} else {
			s.recordMove(r, d, "Marked to keep in the app",
				"Marked to be kept in the app when its file is removed from its agency's repository: the sync that finds the file gone "+
					"keeps it, built in the app, with its identity, as its file said it when it was marked")
		}
	}
	v, err := s.moveViewOf(r, d)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	httpx.JSON(w, http.StatusOK, v)
}

func (s *Server) deleteMove(w http.ResponseWriter, r *http.Request) {
	d := s.moveRead(w, r)
	if d == nil {
		return
	}
	if !s.moveGate(w, r, d) {
		return
	}
	var direction string
	err := s.db.QueryRowContext(r.Context(), `DELETE FROM definition_moves WHERE kind = ? AND uid = ? RETURNING direction`, d.kind, d.uid).
		Scan(&direction)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "not_marked", fmt.Sprintf("the %s %s is not marked", d.kind, d.name))
		return
	}
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if direction == "return" {
		s.recordMove(r, d, "Keep in the app withdrawn",
			"The mark to keep it in the app when its file is removed was withdrawn: it stays managed in Git, and is deleted if its file goes")
	} else {
		s.recordMove(r, d, "Handover withdrawn", "The mark to hand it over to its agency's repository was withdrawn: it stays built in the app")
	}
	w.WriteHeader(http.StatusNoContent)
}

// recordMove writes a mark or its withdrawal to the change log and the
// activity stream, under the definition's agency (HO-10).
func (s *Server) recordMove(r *http.Request, d *moveDef, action, detail string) {
	id, _ := auth.IdentityFrom(r.Context())
	category := map[string]string{"job": "Jobs", "workflow": "Workflows", "schedule": "Schedules"}[d.kind]
	_ = auditlog.WriteChangeLog(r.Context(), s.db, d.agency, id.Email, category, action, d.name, detail)
	p := auditlog.ActivityParams{Kind: "config", Outcome: "success", Actor: id.Email, Category: category,
		Action: strings.ToLower(action), Target: d.name, Summary: fmt.Sprintf("%s: the %s %s", action, d.kind, d.name),
		AgencyID: d.agency}
	switch d.kind {
	case "job":
		p.JobName, p.JobUID = d.name, d.uid
	case "workflow":
		p.WorkflowName, p.WorkflowUID = d.name, d.uid
	}
	_ = auditlog.WriteActivity(r.Context(), s.db, p)
}

// moveUses is what a definition built in the app uses that is built in the
// app too (HO-8): a job's schedules; a workflow's jobs and sub-workflows,
// through every step, and theirs. Each once, in the order found.
func (s *Server) moveUses(ctx context.Context, d *moveDef) ([]moveDefRef, error) {
	out := []moveDefRef{}
	seen := map[string]bool{d.kind + "/" + d.uid: true}
	add := func(kind, name, uid string) bool {
		if seen[kind+"/"+uid] {
			return false
		}
		seen[kind+"/"+uid] = true
		out = append(out, moveDefRef{Kind: kind, Name: name, UID: uid})
		return true
	}
	schedulesOf := func(kind, uid string) error {
		rows, err := s.db.QueryContext(ctx, `
			SELECT DISTINCT sc.uid, sc.name FROM definition_schedules ds JOIN schedules sc ON sc.uid = ds.schedule_uid
			 WHERE ds.owner_kind = ? AND ds.owner_uid = ? AND sc.source = 'cronomicon' AND sc.deleted_at IS NULL
			 ORDER BY sc.name`, kind, uid)
		if err != nil {
			return err
		}
		type ref struct{ uid, name string }
		var found []ref
		for rows.Next() {
			var f ref
			if err := rows.Scan(&f.uid, &f.name); err != nil {
				rows.Close()
				return err
			}
			found = append(found, f)
		}
		rows.Close()
		for _, f := range found {
			add("schedule", f.name, f.uid)
		}
		return rows.Err()
	}
	// appDef finds the agency's definition built in the app that a step means:
	// by its identity when the step pins one, else by its name in the agency.
	appDef := func(table, uid, name string) (string, string, error) {
		q, args := `SELECT uid, name FROM `+table+` d WHERE d.source = 'cronomicon' AND d.deleted_at IS NULL AND `, []any{}
		if uid != "" {
			q += `d.uid = ?`
			args = append(args, uid)
		} else {
			q += `d.name = ? AND ` + moveAgencySQL(map[string]string{"jobs": "job", "workflows": "workflow"}[table]) + ` = ?`
			args = append(args, name, d.agency)
		}
		var u, n string
		err := s.db.QueryRowContext(ctx, q, args...).Scan(&u, &n)
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", nil
		}
		return u, n, err
	}
	var walkWorkflow func(uid string, depth int) error
	walkWorkflow = func(uid string, depth int) error {
		if depth > 8 {
			return nil // a cycle the editor refuses; nothing more to find
		}
		var raw string
		if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(steps, '[]') FROM workflows WHERE uid = ?`, uid).Scan(&raw); err != nil {
			return err
		}
		var steps []workflow.Step
		if json.Unmarshal([]byte(raw), &steps) != nil {
			return nil
		}
		var jobs, wfs [][2]string // uid, name
		var walk func([]workflow.Step)
		walk = func(ss []workflow.Step) {
			for _, st := range ss {
				switch {
				case st.Type == "workflow":
					wfs = append(wfs, [2]string{st.WorkflowUID, st.Workflow})
				case strings.TrimSpace(st.Name) != "" && (st.Type == "job" || st.Type == "" || st.Type == "branch"):
					jobs = append(jobs, [2]string{st.JobUID, st.Name})
				}
				walk(st.Jobs)
				walk(st.Steps)
				if st.Pass != nil {
					walk(st.Pass.Steps)
				}
				if st.Fail != nil {
					walk(st.Fail.Steps)
				}
			}
		}
		walk(steps)
		for _, j := range jobs {
			u, n, err := appDef("jobs", j[0], j[1])
			if err != nil {
				return err
			}
			if u != "" && add("job", n, u) {
				if err := schedulesOf("job", u); err != nil {
					return err
				}
			}
		}
		for _, wf := range wfs {
			u, n, err := appDef("workflows", wf[0], wf[1])
			if err != nil {
				return err
			}
			if u != "" && add("workflow", n, u) {
				if err := schedulesOf("workflow", u); err != nil {
					return err
				}
				if err := walkWorkflow(u, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	switch d.kind {
	case "job":
		if err := schedulesOf("job", d.uid); err != nil {
			return nil, err
		}
	case "workflow":
		if err := schedulesOf("workflow", d.uid); err != nil {
			return nil, err
		}
		if err := walkWorkflow(d.uid, 0); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// mayMark is whether the caller may set and withdraw the definition's mark:
// the mark's own gate (moveGate), asked without writing a denial to the audit
// stream (a read asks; it does not try).
func (s *Server) mayMark(r *http.Request, d *moveDef) bool {
	cw := &captureWriter{header: http.Header{}}
	return s.moveGate(cw, r.WithContext(auth.WithQuietDenials(r.Context())), d)
}

// moveStatedByGit is what in the agency's repository's other files states a
// Git definition's source as the repository's (HO-9's return): a Git
// definition's reaction that says onSource: git of it, and a step of a Git
// workflow that names the job with jobSource: git. The return makes each
// false.
func (s *Server) moveStatedByGit(ctx context.Context, d *moveDef) ([]moveDefRef, error) {
	out := []moveDefRef{}
	if d.kind == "schedule" {
		return out, nil // nothing states a schedule's source
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT owner_kind, owner_name, name FROM reactions
		 WHERE owner_source = 'git' AND on_source = 'git' AND on_source_stated = 1 AND on_kind = ? AND on_uid = ?
		   AND NOT (owner_kind = ? AND COALESCE(owner_uid, '') = ?)
		 ORDER BY owner_kind, owner_name, name`, d.kind, d.uid, d.kind, d.uid)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var kind, name, reaction string
		if err := rows.Scan(&kind, &name, &reaction); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, moveDefRef{Kind: kind, Name: name,
			What: fmt.Sprintf("its reaction %s says onSource: git", reaction)})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if d.kind != "job" {
		return out, nil
	}
	rows, err = s.db.QueryContext(ctx, `
		SELECT w.name, COALESCE(w.steps, '[]') FROM workflows w JOIN git_repos g ON g.id = w.repo_id
		 WHERE w.source = 'git' AND g.agency_id = ? AND w.deleted_at IS NULL AND w.steps LIKE '%jobSource%'
		 ORDER BY w.name`, d.agency)
	if err != nil {
		return nil, err
	}
	type wf struct{ name, steps string }
	var wfs []wf
	for rows.Next() {
		var x wf
		if err := rows.Scan(&x.name, &x.steps); err != nil {
			rows.Close()
			return nil, err
		}
		wfs = append(wfs, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, x := range wfs {
		var steps []workflow.Step
		if json.Unmarshal([]byte(x.steps), &steps) != nil {
			continue
		}
		n := 0
		for _, ref := range workflow.CollectStepRefs(steps) {
			if ref.Name == d.name && ref.Source == "git" {
				n++
			}
		}
		if n > 0 {
			what := "a step says jobSource: git"
			if n > 1 {
				what = fmt.Sprintf("%d steps say jobSource: git", n)
			}
			out = append(out, moveDefRef{Kind: "workflow", Name: x.name, What: what})
		}
	}
	return out, nil
}

// moveStatedBy is what in the agency's repository's files states this
// definition's source as the app's (HO-5): a Git definition's reaction that
// watches it with onSource: cronomicon, and a step of a Git workflow that names
// the job with jobSource: cronomicon.
func (s *Server) moveStatedBy(ctx context.Context, d *moveDef) ([]moveDefRef, error) {
	out := []moveDefRef{}
	if d.kind == "schedule" {
		return out, nil // nothing states a schedule's source
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT owner_kind, owner_name, name FROM reactions
		 WHERE owner_source = 'git' AND on_source = 'cronomicon' AND on_source_stated = 1 AND on_kind = ? AND on_uid = ?
		 ORDER BY owner_kind, owner_name, name`, d.kind, d.uid)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var kind, name, reaction string
		if err := rows.Scan(&kind, &name, &reaction); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, moveDefRef{Kind: kind, Name: name,
			What: fmt.Sprintf("its reaction %s says onSource: cronomicon", reaction)})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if d.kind != "job" {
		return out, nil
	}
	rows, err = s.db.QueryContext(ctx, `
		SELECT w.name, COALESCE(w.steps, '[]') FROM workflows w JOIN git_repos g ON g.id = w.repo_id
		 WHERE w.source = 'git' AND g.agency_id = ? AND w.deleted_at IS NULL AND w.steps LIKE '%cronomicon%'
		 ORDER BY w.name`, d.agency)
	if err != nil {
		return nil, err
	}
	type wf struct{ name, steps string }
	var wfs []wf
	for rows.Next() {
		var x wf
		if err := rows.Scan(&x.name, &x.steps); err != nil {
			rows.Close()
			return nil, err
		}
		wfs = append(wfs, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, x := range wfs {
		var steps []workflow.Step
		if json.Unmarshal([]byte(x.steps), &steps) != nil {
			continue
		}
		n := 0
		for _, ref := range workflow.CollectStepRefs(steps) {
			if ref.Name == d.name && ref.Source == "cronomicon" {
				n++
			}
		}
		if n > 0 {
			what := "a step says jobSource: cronomicon"
			if n > 1 {
				what = fmt.Sprintf("%d steps say jobSource: cronomicon", n)
			}
			out = append(out, moveDefRef{Kind: "workflow", Name: x.name, What: what})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Kind+out[i].Name < out[j].Kind+out[j].Name })
	return out, nil
}

// clearReturnCheck forgets what a definition kept in the app had to check
// (definition_return_checks, 2.6.1 HO5) when it is saved in the editor, in the
// save's transaction: the save ran every check the editor has, which is what
// the return could not. A revision restored is a save and clears it too; the
// editor's dry run (the return's mark) stops before the transaction and does
// not.
func clearReturnCheck(ctx context.Context, tx *sql.Tx, kind, uid string) error {
	if uid == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM definition_return_checks WHERE kind = ? AND uid = ?`, kind, uid)
	return err
}

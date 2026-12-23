package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/agencyctx"
	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/envref"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/gitlab"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/runref"
	"github.com/ResetSmith/cronomicon/internal/settings"
)

// mountBindings wires the reference-binding surface (vault-integration.md P1.1):
// a job or script declares which Env Vars references it consumes, so the
// dispatch-time resolver (internal/runref, P1.2) injects ONLY the declared
// references (D2 = 2B explicit binding). Reads are session-gated; writes require
// ManageEnvVars (+ CSRF) — a binding is a least-privilege access control over
// secrets, so it lives behind the same gate as secret management, not the
// any-user tags gate. The body scan is a read (GET) that suggests bindings.
func (s *Server) mountBindings(mux *http.ServeMux) {
	requireSession := s.auth.RequireSession
	manageEnvVars := s.requirePerm("manageEnvVars", permManageEnvVars)

	mux.Handle("GET /api/v1/job-reference-bindings/{jobId}",
		requireSession(http.HandlerFunc(s.getJobBindings)))
	mux.Handle("PUT /api/v1/job-reference-bindings/{jobId}",
		manageEnvVars(http.HandlerFunc(s.putJobBindings)))

	// Trailing wildcard {name...} so a sub-folder script name (a repo path)
	// resolves — same shape as /scripts/{name...} and /script-tags/{name...}.
	mux.Handle("GET /api/v1/script-reference-bindings/{name...}",
		requireSession(http.HandlerFunc(s.getScriptBindings)))
	mux.Handle("PUT /api/v1/script-reference-bindings/{name...}",
		manageEnvVars(http.HandlerFunc(s.putScriptBindings)))
	mux.Handle("GET /api/v1/script-reference-scan/{name...}",
		requireSession(http.HandlerFunc(s.scanScriptBindings)))

	// Run-detail injected references (P1.8): the reference NAMES a run injects,
	// derived from its job's (+ referenced script's) declared bindings. Names + kind
	// only, NEVER values. Scope-guarded like the run detail (FR-H2 IDOR).
	mux.Handle("GET /api/v1/runs/{traceId}/references",
		requireSession(http.HandlerFunc(s.getRunReferences)))

	// Authoring-time validation (agencies plan T1.1, AG-Q4): would these bindings
	// resolve for a run in this scope? Session-gated, not ManageEnvVars — the
	// answer is bounded by the CALLER's own row visibility (runref.Validate), so it
	// reveals nothing their Env Vars / Secrets list does not already show, and the
	// chips must render for the read-only operators who look at job detail. It is a
	// POST because the payload is a binding SET (a job resolves every chip in one
	// round-trip, and the Run dialog re-resolves the set on every scope override) —
	// CSRF-gated anyway so a cross-origin page cannot probe names on a live session.
	mux.Handle("POST /api/v1/references/validate",
		requireSession(s.auth.RequireCSRF(http.HandlerFunc(s.validateReferences))))

	// Reference usage (T1.9): how many jobs/scripts BIND each reference, so an
	// admin can see what an Env Vars row is actually wired into before editing its
	// scope. Counts only — never values, never which job.
	mux.Handle("GET /api/v1/reference-usage",
		requireSession(http.HandlerFunc(s.getReferenceUsage)))
}

// previewAgency is whose run a preview that names no agency is for: the agency
// in use, for no scope, a scope of its own or one nobody holds; else the agency of the one
// scope of that name (execspec.ScopeOwnerByName), as before 2.7.2. By name
// alone, no scope (what the Scripts page asks) and a scope two agencies both
// have were the built-in agency's, which holds neither's rows: a reference
// that resolves read "missing".
func (s *Server) previewAgency(r *http.Request, scope string) (string, error) {
	if a, named := agencyctx.From(r); named && agencyctx.Readable(a) {
		if scope == "" {
			return a, nil
		}
		// A scope nobody holds is free text on a job, and its run is the
		// job's agency's (execspec.ScopeAgencies).
		var held, own int
		if err := s.db.QueryRowContext(r.Context(), `SELECT COUNT(*), COUNT(CASE WHEN owner_agency = ? THEN 1 END) FROM scopes WHERE name = ?`, a, scope).Scan(&held, &own); err != nil {
			return "", err
		}
		if own > 0 || held == 0 {
			return a, nil
		}
	}
	return execspec.ScopeOwnerByName(r.Context(), s.db, scope)
}

// validateReferences answers the authoring-time question dispatch answers vaguely:
// would each declared reference resolve for a run in `scope`? See runref/validate.go
// for the oracle-safety contract — precision is bounded ROW BY ROW by the caller's
// own scope grants, which is what keeps AG-Q4(a) from becoming the back-door oracle
// M2 forbids on the run surface.
func (s *Server) validateReferences(w http.ResponseWriter, r *http.Request) {
	actor, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	var body struct {
		Scope string `json:"scope"`
		// AgencyID is whose run the preview is for: a scope's name is unique
		// within an agency only (I2). Absent, see previewAgency.
		AgencyID   string `json:"agencyId"`
		References []struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
			As   string `json:"as"`
			// Declared: the job or its script declares it already, so the caller
			// attaches nothing and only whether it resolves is asked (2.7.2).
			Declared bool `json:"declared"`
		} `json:"references"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", "request body is not valid JSON")
		return
	}
	// Whose run the preview is for (I2).
	agency := strings.TrimSpace(body.AgencyID)
	if agency == "" {
		a, aerr := s.previewAgency(r, body.Scope)
		if aerr != nil {
			httpx.Fail500(w, s.log, "db_error", aerr)
			return
		}
		agency = a
	}
	// The scope being previewed must itself be readable: a restricted actor may not
	// ask "what would resolve in prod?" about a scope they cannot see, or the
	// per-row filter below would be answering a question they may not pose.
	if !auth.ScopeReadableIn(actor, agency, body.Scope) {
		s.denyScope(w, r, body.Scope, "scope access denied")
		return
	}
	if len(body.References) > maxValidateReferences {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed",
			"too many references in one request")
		return
	}
	in := make([]runref.Binding, 0, len(body.References))
	for _, b := range body.References {
		in = append(in, runref.Binding{Kind: runref.Kind(b.Kind), Name: b.Name, As: strings.TrimSpace(b.As)})
	}
	results, err := runref.ValidateAll(r.Context(), s.db, in, agency, body.Scope, auth.ReaderIn(actor, agency),
		func(a string) bool { return readsAgency(r, a) })
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if results == nil {
		results = []runref.Validation{}
	}
	// RF-4/M6: this endpoint is the Run dialog's pre-check, so it must answer the
	// same question the trigger will. Resolution alone is no longer sufficient —
	// runJob additionally requires manageEnvVars on the agency that owns the row —
	// and a preview that says "resolves ✓" for a reference the trigger then 403s is
	// the discover-the-rule-via-a-403 shape RB-29 exists to eliminate.
	//
	// Downgraded rather than dropped: the operator still sees the row and is told
	// why it will be refused, which is what makes the dialog actionable.
	//
	// Not a reference the job or script declares already: the trigger asks this
	// of the run's own references only, and whoever may run the job receives the
	// declared ones. Until 2.7.2 an operator read each of them as a failure.
	runAgencies, aerr := execspec.ScopeAgencies(r.Context(), s.db, agency, body.Scope)
	if aerr != nil {
		httpx.Fail500(w, s.log, "db_error", aerr)
		return
	}
	for i := range results {
		if !results[i].OK || body.References[i].Declared {
			continue
		}
		// Entitlement is judged on the ROW (kind+name), never the alias — the alias is
		// a destination and must not be able to select or widen anything (§2.2).
		permitted, err := s.refEntityPermitted(r.Context(), actor,
			runref.Binding{Kind: results[i].Kind, Name: results[i].Name}, body.Scope, runAgencies)
		if err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		if !permitted {
			results[i].OK = false
			results[i].Outcome = runref.OutcomeOutOfScope
			results[i].Reason = "adding it to a run takes the Manage variables & secrets permission on its agency"
		}
	}

	// RA-24, authoring half: with no scope, the question the trigger asks
	// (runref.UnboundRunBlocked), with the same agencies. A run with no scope is
	// its agency's (2.5.3, CA-5) and resolves that agency's agency-wide rows;
	// until 2.7.2 this asked with no agency at all, and refused every one.
	//
	// Only for references that otherwise passed: a verdict already downgraded
	// has a more specific reason worth keeping.
	if body.Scope == "" {
		for i := range results {
			if !results[i].OK {
				continue
			}
			_, found, err := runref.LookupEntityID(r.Context(), s.db,
				results[i].Kind, results[i].Name, "", runAgencies)
			if err != nil && !errors.Is(err, runref.ErrAmbiguousReference) {
				httpx.Fail500(w, s.log, "db_error", err)
				return
			}
			if err != nil || !found {
				results[i].OK = false
				results[i].Outcome = runref.OutcomeOutOfScope
				results[i].Reason = "does not resolve on a run with no scope; bind a scope to use it"
			}
		}
	}

	httpx.JSON(w, http.StatusOK, map[string]any{"results": results})
}

// maxValidateReferences bounds one validation request. A job's binding set is a
// handful of rows; a large body is either a mistake or an attempt to turn one
// request into a bulk name-probe. The per-row scope filter already makes probing
// useless, so this is a cost bound, not the security control.
const maxValidateReferences = 200

// getReferenceUsage returns, per reference (kind + bare name), how many jobs and
// scripts declare a binding to it (T1.9). Job counts are SCOPE-FILTERED to the
// caller's grants — an unfiltered count would let a restricted actor infer that an
// out-of-scope job binds a given name. Every binding is its owner's agency's
// (CF-1), a script's included. The job is found by its uid: by name, a binding of
// one agency's job was told to whoever reads another agency's job of that name
// (2.7.2).
func (s *Server) getReferenceUsage(w http.ResponseWriter, r *http.Request) {
	actor, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	// One flat query joined to jobs for the owner's scope — never a nested iterator
	// (pool deadlock, see db.maxOpenConns).
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT rb.ref_kind, rb.ref_name, rb.owner_kind, COALESCE(j.scope,''),
		       COALESCE(CASE rb.owner_kind WHEN 'job' THEN `+agencyid.JobSQL("j")+`
		                ELSE (SELECT `+agencyid.ScriptOwnerSQL("sx")+` FROM scripts sx WHERE sx.uid = rb.owner_uid) END, '')
		FROM reference_bindings rb
		LEFT JOIN jobs j
		  ON rb.owner_kind = 'job' AND j.uid = rb.owner_uid`)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	defer rows.Close()
	type usage struct {
		Kind    string `json:"kind"`
		Name    string `json:"name"`
		Jobs    int    `json:"jobs"`
		Scripts int    `json:"scripts"`
	}
	agg := map[string]*usage{}
	for rows.Next() {
		var refKind, refName, ownerKind, jobScope, jobOwner string
		if err := rows.Scan(&refKind, &refName, &ownerKind, &jobScope, &jobOwner); err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		// Whose the binding's owner is (2.5.0 C2, CF-1): a script's, and a
		// no-scope job's, had been counted for everyone.
		if !readsAgency(r, jobOwner) {
			continue
		}
		if ownerKind == "job" && !auth.ScopeReadableIn(actor, jobOwner, jobScope) {
			continue
		}
		k := refKind + "\x00" + refName
		u := agg[k]
		if u == nil {
			u = &usage{Kind: refKind, Name: refName}
			agg[k] = u
		}
		if ownerKind == "job" {
			u.Jobs++
		} else {
			u.Scripts++
		}
	}
	if err := rows.Err(); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	out := make([]usage, 0, len(agg))
	for _, u := range agg {
		out = append(out, *u)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Name < out[j].Name
	})
	httpx.JSON(w, http.StatusOK, map[string]any{"usage": out})
}

// getRunReferences returns the reference bindings a run ACTUALLY injected at
// dispatch (P1.8) — names + kind + derived reference only, never values — so run
// detail can show WHICH references a run received. It reads the authoritative P1.6
// dispatch-injection audit (change_log) rather than re-deriving from live bindings:
// the audit is the dispatch-time snapshot (immune to later binding edits), it
// already excludes SSH-skipped keys, and a refused/kill-switched run has no audit
// row → an honest empty result. Empty (nothing injected, or not yet dispatched) is
// a valid 200.
func (s *Server) getRunReferences(w http.ResponseWriter, r *http.Request) {
	traceID := r.PathValue("traceId")
	var scope, runOwner, owner string // runOwner: the agency the run's scope is looked for in (I2); owner: whose the run is (1480)
	err := s.db.QueryRowContext(r.Context(),
		`SELECT COALESCE(scope,''), `+agencyid.RunScopeOwnerSQL("agencies_json")+`, `+agencyid.ColumnOwnerSQL("runs", "owner_agency")+`
		   FROM runs WHERE id = ?`, traceID).Scan(&scope, &runOwner, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "run not found")
		return
	}
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	// Whose the run is, then its scope, mirroring getRun (FR-H2; 2.5.0 C2, CF-1):
	// refused as absent (question 72).
	if id, ok := auth.IdentityFrom(r.Context()); ok && (!id.ReadsAgency(owner) || !auth.ScopeReadableIn(id, runOwner, scope)) {
		s.notReadable(w, r, scope, "run")
		return
	}

	// The dispatch-injection audit row for this run (P1.6, AuditInjectionOnce writes
	// it once). Absent ⇒ the run injected nothing (or hasn't dispatched) ⇒ empty.
	var details string
	aerr := s.db.QueryRowContext(r.Context(),
		`SELECT details FROM change_log WHERE category = 'Secrets' AND action = 'injected' AND target = ?
		 ORDER BY at DESC LIMIT 1`, traceID).Scan(&details)
	if aerr != nil && !errors.Is(aerr, sql.ErrNoRows) {
		httpx.Fail500(w, s.log, "db_error", aerr)
		return
	}
	refs := runref.ParseAuditReferences(details)
	if refs == nil {
		refs = []runref.Binding{}
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"references": refs})
}

// bindingsBody is the PUT payload: a full-replace set of {kind, name, as} entries.
// reference is server-derived and ignored on write; `as` is the optional RA-1
// alias — the bare destination name the value is injected under, empty ⇒ the row's
// own name.
type bindingsBody struct {
	Bindings []struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
		As   string `json:"as"`
		// Delivery "file" (2.5.7 RK-12): a secret delivered as a 0600 file on
		// the runner. Ansible and Terraform only; absent or "env" is a value.
		Delivery string `json:"delivery"`
	} `json:"bindings"`
}

func decodeBindings(w http.ResponseWriter, r *http.Request) ([]runref.Binding, bool) {
	var body bindingsBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", "request body is not valid JSON")
		return nil, false
	}
	out := make([]runref.Binding, 0, len(body.Bindings))
	for _, b := range body.Bindings {
		file, ok := runref.ParseDelivery(b.Delivery)
		if !ok {
			httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_binding", "delivery must be env or file")
			return nil, false
		}
		out = append(out, runref.Binding{Kind: runref.Kind(b.Kind), Name: b.Name, As: strings.TrimSpace(b.As), File: file})
	}
	return out, true
}

// refuseFileOnShell answers 422 when a shell job's or script's binding set
// asks for a secret file (2.5.7 RK-12, question 232): the file is written on
// the runner, and a shell script runs on its target.
func refuseFileOnShell(w http.ResponseWriter, runType string, in []runref.Binding) bool {
	if !execspec.SupportedRunType(runType) {
		return false
	}
	for _, b := range in {
		if b.File {
			httpx.Fail(w, http.StatusUnprocessableEntity, runref.CodeFileDeliveryLocalOnly, runref.FileDeliveryRefusal(b))
			return true
		}
	}
	return false
}

// writeBindings maps ReplaceBindings' validation errors (*envref.Error → 422),
// re-reads the stored set, and responds. Returns false having written the
// response on any failure.
func (s *Server) writeBindings(w http.ResponseWriter, r *http.Request, owner runref.Owner, in []runref.Binding, actor, category, target string) bool {
	if err := runref.ReplaceBindings(r.Context(), s.db, owner, in, actor); err != nil {
		if ve, ok := errors.AsType[*envref.Error](err); ok {
			httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_binding", ve.Error())
			return false
		}
		httpx.Fail500(w, s.log, "db_error", err)
		return false
	}
	bs, err := runref.ListBindings(r.Context(), s.db, owner)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return false
	}
	// M7: record the RESULTING binding set (kinds + bare names, never values) so a
	// stale full-replace that silently revokes/resurrects a binding is visible in the
	// audit — not an empty "updated" row indistinguishable from a tag edit.
	// The job's agency, or the script's repository's (C1).
	agency := s.jobAgency(r.Context(), owner.UID)
	if owner.Kind == "script" {
		agency = s.ownerBy(r.Context(), `SELECT `+agencyid.ScriptOwnerSQL("sx")+` FROM scripts sx WHERE sx.uid = ?`, owner.UID)
	}
	_ = settings.WriteChangeLog(r.Context(), s.db, agency, actor, category, "updated", target, runref.AuditBindingSet(bs))
	httpx.JSON(w, http.StatusOK, map[string]any{"bindings": bs})
	return true
}

func (s *Server) getJobBindings(w http.ResponseWriter, r *http.Request) {
	jr := s.fetchJobByID(r, r.PathValue("jobId"))
	if jr == nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "job not found")
		return
	}
	// M3(b): the binding set enumerates a job's declared reference NAMES — a
	// scope-restricted operator must not read those for an out-of-scope job. Mirror
	// getRunReferences' guard (403 on out-of-scope). (Job DETAIL is now scope-gated
	// too — getJob returns 404 out-of-scope, SU-2.)
	// Whose the job is first (2.5.0 C2, CF-1: a no-scope job of another agency
	// passed), then its scope; refused as absent (question 72).
	if id, ok := auth.IdentityFrom(r.Context()); ok && (!id.ReadsAgency(agencyOrGlobal(jr.OwnerAgency)) ||
		(jr.Scope != nil && !auth.ScopeReadableIn(id, jr.OwnerAgency, *jr.Scope))) {
		scope := ""
		if jr.Scope != nil {
			scope = *jr.Scope
		}
		s.notReadable(w, r, scope, "job")
		return
	}
	bs, err := runref.ListBindings(r.Context(), s.db, runref.Owner{Kind: "job", Source: jr.Source, Name: jr.Name, UID: jr.UID})
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"bindings": bs})
}

func (s *Server) putJobBindings(w http.ResponseWriter, r *http.Request) {
	actor, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	jr := s.fetchJobByID(r, r.PathValue("jobId"))
	if jr == nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "job not found")
		return
	}
	// M1: a binding is an access-control write over the run's injected references, so
	// it must be scope-gated on the OWNER job's scope — not left ManageEnvVars-only.
	// A restricted manager could otherwise add a bogus binding to a prod job (every
	// prod dispatch fails closed) or empty its set (prod runs execute WITHOUT their
	// declared secrets). Mirror loadSecretWritable: 404 when the job is out of read
	// scope (no existence oracle), 403 on a global job a restricted actor may not
	// write.
	jobScope := ""
	if jr.Scope != nil {
		jobScope = *jr.Scope
	}
	if !auth.ScopeReadableIn(actor, jr.OwnerAgency, jobScope) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "job not found")
		return
	}
	if !auth.ScopeWritableIn(actor, jr.OwnerAgency, jobScope) {
		s.denyScope(w, r, jobScope, "cannot modify bindings on a job outside your access")
		return
	}
	// GC follow-up (v2.2.3) — ONE grant must carry both halves. The route's
	// requirePerm is "manageEnvVars held somewhere" and ScopeWritable is reach,
	// the union of every grant's scopes: an administrator of Finance who is only
	// a viewer of Tax passed both, and could empty the bindings of Tax's job so
	// its next run executed without its declared secrets. Ask the question the
	// grants can answer: does a grant that carries manageEnvVars cover THIS
	// job's scope (or every scope, for a job that has none)?
	holds := actor.CanIn(auth.PermManageEnvVars, jr.OwnerAgency, jobScope)
	if jobScope == "" {
		holds = actor.CanUnbound(auth.PermManageEnvVars)
	}
	if !holds {
		s.denyScope(w, r, jobScope, "you may read this job, but you do not hold manageEnvVars on its scope, "+
			"so you cannot change which secrets and keys it injects")
		return
	}
	in, ok := decodeBindings(w, r)
	if !ok {
		return
	}
	if refuseFileOnShell(w, jr.Type, in) {
		return
	}
	// R2F-1 — the owner is the job's IDENTITY, not its name: this full replace
	// deletes the owner's rows first, and keyed by name it would take a same-named
	// sibling department's bindings with it.
	s.writeBindings(w, r, runref.Owner{Kind: "job", Source: jr.Source, Name: jr.Name, UID: jr.UID}, in, actor.Email, "Jobs", jr.Name)
}

// A script's reference bindings are filed under its uid (migration 1290), so
// both handlers below resolve the name first (Server.namedScript: in the
// repository the request means) and hand the store an owner that carries the
// uid. An owner with the name alone reads nothing and cannot write.
// owner_source stays "" for a script: it has no source dimension.

func (s *Server) getScriptBindings(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	uid, ok := s.namedScript(w, r, name)
	if !ok {
		return
	}
	bs, err := runref.ListBindings(r.Context(), s.db, runref.Owner{Kind: "script", Name: name, UID: uid})
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"bindings": bs})
}

func (s *Server) putScriptBindings(w http.ResponseWriter, r *http.Request) {
	actor, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	name := r.PathValue("name")
	uid, ok := s.namedScript(w, r, name)
	if !ok {
		return
	}
	// The permission on the script's agency, on one grant (2.7.2). A script is
	// its repository's agency's, only that agency's jobs run it (GR-14), and a
	// run resolves its own agency's rows: what the script declares reaches
	// nothing the grant does not. Until then scripts were shared by every
	// agency, and this was a global administrator's (M1/DEC-3), as it still is
	// for a script of the built-in agency (CanAgency).
	agency := s.ownerBy(r.Context(), `SELECT `+agencyid.ScriptOwnerSQL("sx")+` FROM scripts sx WHERE sx.uid = ?`, uid)
	if !actor.CanAgency(auth.PermManageEnvVars, agency) {
		s.denyEntityAgency(w, r, actor, auth.PermManageEnvVars, agency,
			"changing what a script declares takes "+auth.PermManageEnvVars+" on the script's agency")
		return
	}
	in, ok := decodeBindings(w, r)
	if !ok {
		return
	}
	var scriptType string
	if err := s.db.QueryRowContext(r.Context(), `SELECT run_type FROM scripts WHERE uid = ?`, uid).Scan(&scriptType); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if refuseFileOnShell(w, scriptType, in) {
		return
	}
	s.writeBindings(w, r, runref.Owner{Kind: "script", Name: name, UID: uid}, in, actor.Email, "Scripts", name)
}

// scanScriptBindings scans a script's body and returns the reference bindings it
// declares in derived form (suggested), plus a bare-name lint (reference sites
// still on the legacy fallback chain that match a known Env Vars row). The
// suggestions prefill a script's binding set (W5 → D2 handoff).
func (s *Server) scanScriptBindings(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	body, agency, ok := s.loadScriptBody(w, r, name)
	if !ok {
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{
		"suggested":      runref.ScanBody(body),
		"bareReferences": runref.LintBareNames(body, s.knownReferenceNames(r, agency)),
	})
}

// loadScriptBody resolves a script's executable body (inline command/script, or a
// repo file read from the synced clone). Mirrors getScriptContent's resolution;
// writes the response and returns ok=false on a missing/unreadable script. agency
// is whose script it is.
func (s *Server) loadScriptBody(w http.ResponseWriter, r *http.Request, name string) (body, agency string, ok bool) {
	repo, ok := s.scriptRepo(w, r)
	if !ok {
		return "", "", false
	}
	var command, script, scriptPath sql.NullString
	err := s.db.QueryRowContext(r.Context(),
		`SELECT command, script, script_path, `+agencyid.ScriptOwnerSQL("scripts")+` FROM scripts WHERE repo_id = ? AND name = ?`, repo, name).
		Scan(&command, &script, &scriptPath, &agency)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "script not found")
		return "", "", false
	}
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return "", "", false
	}
	switch {
	case command.Valid && command.String != "":
		return command.String, agency, true
	case script.Valid && script.String != "":
		return script.String, agency, true
	case scriptPath.Valid && scriptPath.String != "":
		data, _, rerr := execspec.ReadSyncedFile(r.Context(), s.db, gitlab.CloneDirFor, repo, scriptPath.String, scriptBodyDisplayCap)
		if rerr != nil {
			httpx.Fail(w, http.StatusConflict, "script_unreadable",
				"script file could not be read from the synced repository")
			return "", "", false
		}
		return string(data), agency, true
	default:
		return "", agency, true // empty body — nothing to scan
	}
}

// knownReferenceNames maps the names a script of this agency could reference to
// their kinds, for the bare-name migration lint: its own agency's rows, in the
// scopes the caller reads. Three small standalone queries (never nested
// iterators — pool deadlock, see db.maxOpenConns).
//
// The scan echoes matches back (LintBareNames), so a name of another agency
// would confirm its existence to anyone who can commit a script (M3(a)); a run
// of the script could not resolve it either. Until 2.7.2 every agency's
// agency-wide names and every key label were in the map. The caller reads the
// agency: scriptRepo has asked.
func (s *Server) knownReferenceNames(r *http.Request, agency string) map[string]runref.Kind {
	id, _ := auth.IdentityFrom(r.Context())
	known := map[string]runref.Kind{}
	load := func(query string, kind runref.Kind) {
		rows, err := s.db.QueryContext(r.Context(), query, agency)
		if err != nil {
			return
		}
		defer rows.Close()
		for rows.Next() {
			var name, scope string
			if rows.Scan(&name, &scope) == nil && name != "" && auth.ScopeReadableIn(id, agency, scope) {
				known[name] = kind
			}
		}
	}
	own := ` WHERE ` + agencyid.Owner("owner_agency") + ` = ?`
	load(`SELECT key, COALESCE(scope,'') FROM secrets`+own, runref.KindSecret)
	load(`SELECT key, COALESCE(scope,'') FROM env_vars`+own, runref.KindVar)
	load(`SELECT label, '' FROM ssh_credentials`+own, runref.KindKey)
	return known
}

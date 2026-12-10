package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/notify"
	"github.com/ResetSmith/cronomicon/internal/settings"
)

// Keys by runner (2.5.7 RK1). Which runners a key may be handed is the key's
// owner agency's to say (RK-4: configureApp there, and on every agency a key
// from before 2.3.0 is still shared with); settings.SetKeyRunners writes it and
// execspec.RunnerMayHoldKey enforces it where the material leaves.
func (s *Server) mountRunnerKeys(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/ssh/credentials/{credentialId}/runners",
		s.auth.RequireSession(http.HandlerFunc(s.handleGetKeyRunners)))
	mux.Handle("PUT /api/v1/ssh/credentials/{credentialId}/runners",
		s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(s.handlePutKeyRunners)))
	// RK-14: revoke, one act that closes a key to every runner and says what it
	// cannot do. The assignment's gate (RK-4).
	mux.Handle("POST /api/v1/ssh/credentials/{credentialId}/revoke",
		s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(s.handleRevokeKey)))
	// A runner's assigned keys: its owner's administrators', as its host-key
	// ledger is (the list names keys of its agency). Not agentOnly: the local
	// runner holds assignments too.
	mux.Handle("GET /api/v1/runners/{id}/keys",
		s.requirePerm("configureApp", permConfigureApp)(s.requireRunnerAgency("id", http.HandlerFunc(s.handleGetRunnerKeys))))
}

// keyRunnersAnswer is both routes' answer for a key.
type keyRunnersAnswer struct {
	CredentialID string               `json:"credentialId"`
	Restricted   bool                 `json:"restricted"`
	Runners      []settings.KeyRunner `json:"runners"`
	CanAssign    bool                 `json:"canAssign"`
	Added        []string             `json:"added,omitempty"`
	Removed      []string             `json:"removed,omitempty"`
}

// canAssignKey is RK-4's gate as a yes/no, for the row flag and the answer:
// configureApp on the key's owner and on every agency it is still shared with
// (a key from before 2.3.0 may be; restricting it takes it from each of them),
// and never for a key the administration holds (RK-3).
func (s *Server) canAssignKey(ctx context.Context, id auth.Identity, credentialID string) (bool, error) {
	owner, err := s.rowOwnerAgency(ctx, "ssh_credentials", credentialID)
	if err != nil {
		return false, err
	}
	if settings.HeldByAdministration(owner) || !id.CanAgency(auth.PermConfigureApp, owner) {
		return false, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT agency_id FROM ssh_credential_agencies WHERE credential_id = ?`, credentialID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return false, err
		}
		if !id.CanAgency(auth.PermConfigureApp, a) {
			return false, nil
		}
	}
	return true, rows.Err()
}

func (s *Server) handleGetKeyRunners(w http.ResponseWriter, r *http.Request) {
	cid := r.PathValue("credentialId")
	// Whose it is (CF-1), as the key's own GET: absent to anyone else.
	if !readsAgency(r, settings.RowAgency(r.Context(), s.db, "ssh_credentials", "owner_agency", cid)) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "ssh credential not found")
		return
	}
	s.answerKeyRunners(w, r, cid, nil)
}

func (s *Server) answerKeyRunners(w http.ResponseWriter, r *http.Request, cid string, ch *settings.KeyRunnersChange) {
	restricted, list, err := settings.KeyRunners(r.Context(), s.db, cid)
	if errors.Is(err, settings.ErrKeyNotFound) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "ssh credential not found")
		return
	}
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	id, _ := auth.IdentityFrom(r.Context())
	can, err := s.canAssignKey(r.Context(), id, cid)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	out := keyRunnersAnswer{CredentialID: cid, Restricted: restricted, Runners: list, CanAssign: can}
	if ch != nil {
		out.Added, out.Removed = ch.Added, ch.Removed
	}
	httpx.JSON(w, http.StatusOK, out)
}

func (s *Server) handlePutKeyRunners(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	cid := r.PathValue("credentialId")
	// The key's owner first (404 to a non-reader, the owner's refusal to the
	// rest), then every agency it is shared with.
	if !s.requireRowOwner(w, r, id, auth.PermConfigureApp, "ssh_credentials", cid, "SSH key") {
		return
	}
	owner, err := s.rowOwnerAgency(r.Context(), "ssh_credentials", cid)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if settings.HeldByAdministration(owner) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "key_held_by_administration",
			"this key belongs to the built-in agency, which runs nothing: it has no runners to assign. Move the key to the agency whose runners use it")
		return
	}
	can, err := s.canAssignKey(r.Context(), id, cid)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if !can {
		s.denyEntityAgency(w, r, id, auth.PermConfigureApp, owner,
			"this key is shared with an agency you do not administer: restricting it to runners takes it from that agency too")
		return
	}
	// A replacing route requires its list (the gotcha on list-replacing
	// routes): an absent runnerIds is a mistake, never "clear it".
	var body struct {
		RunnerIDs *[]string `json:"runnerIds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	if body.RunnerIDs == nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "runnerIds is required ([] assigns none)")
		return
	}
	ch, err := settings.SetKeyRunners(r.Context(), s.db, cid, *body.RunnerIDs, id.Email)
	if !s.failKeyRunners(w, err) {
		return
	}
	s.answerKeyRunners(w, r, cid, ch)
}

// failKeyRunners answers SetKeyRunners' and CheckKeyRunners' refusals; true
// when err is nil.
func (s *Server) failKeyRunners(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, settings.ErrKeyNotFound):
		httpx.Fail(w, http.StatusNotFound, "not_found", "ssh credential not found")
	case errors.Is(err, settings.ErrKeyHeldByAdministration):
		httpx.Fail(w, http.StatusUnprocessableEntity, "key_held_by_administration",
			"this key belongs to the built-in agency, which runs nothing: it has no runners to assign")
	case errors.Is(err, settings.ErrRunnerNotAssignable):
		httpx.Fail(w, http.StatusUnprocessableEntity, "runner_other_agency",
			"a key may be assigned only to runners of the agency that owns it")
	default:
		httpx.Fail500(w, s.log, "db_error", err)
	}
	return false
}

func (s *Server) handleGetRunnerKeys(w http.ResponseWriter, r *http.Request) {
	list, err := settings.RunnerKeys(r.Context(), s.db, r.PathValue("id"))
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"runnerId": r.PathValue("id"), "keys": list})
}

// revokedRun is a run in flight that was handed the key before the revoke.
type revokedRun struct {
	TraceID    string `json:"traceId"`
	JobName    string `json:"jobName"`
	Scope      string `json:"scope,omitempty"`
	RunnerName string `json:"runnerName,omitempty"`
	Stopped    bool   `json:"stopped"`
	// NotStopped says why a run asked to be stopped was not: the caller may not
	// stop runs there, or it had finished.
	NotStopped string `json:"notStopped,omitempty"`
}

// keyRevocationAnswer is the revoke's answer: what it did, and what it leaves
// to a person (RK-14).
type keyRevocationAnswer struct {
	CredentialID  string               `json:"credentialId"`
	Label         string               `json:"label"`
	WasRestricted bool                 `json:"wasRestricted"`
	Removed       []settings.KeyRunner `json:"removed"`
	RunsInFlight  []revokedRun         `json:"runsInFlight"`
	PublicKey     string               `json:"publicKey,omitempty"`
	Fingerprint   string               `json:"fingerprint,omitempty"`
	UsedInScopes  []string             `json:"usedInScopes"`
	Note          string               `json:"note"`
}

// revokeNote is the part of a revoke a person must do: what Cronomicon cannot.
const revokeNote = "No runner is handed this key any more. A revoke cannot take back a copy a runner was already handed, " +
	"or stop a run already using it unless you asked to, and it does not remove the public key from any host: remove that line " +
	"from authorized_keys on every host it was put on, or replace the key (a new private key and public key) to end access. " +
	"The scopes listed are those its recorded uses name, not every host it is on: a use carries its scope only since 2.5.7, " +
	"and older records are deleted after the retention window."

// handleRevokeKey closes a key to every runner (RK-14). The assignment's gate:
// configureApp on the key's owner and on every agency it is still shared with;
// the administration's key has no runners. With "stopRuns": true it also stops
// the runs in flight that were handed the key, each as a person's stop does
// and only where the caller may stop runs; either way it lists them.
// POST /api/v1/ssh/credentials/{credentialId}/revoke
func (s *Server) handleRevokeKey(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	cid := r.PathValue("credentialId")
	if !s.requireRowOwner(w, r, id, auth.PermConfigureApp, "ssh_credentials", cid, "SSH key") {
		return
	}
	owner, err := s.rowOwnerAgency(r.Context(), "ssh_credentials", cid)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if settings.HeldByAdministration(owner) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "key_held_by_administration",
			"this key belongs to the built-in agency, which runs nothing: no runner is handed it")
		return
	}
	if can, err := s.canAssignKey(r.Context(), id, cid); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	} else if !can {
		s.denyEntityAgency(w, r, id, auth.PermConfigureApp, owner,
			"this key is shared with an agency you do not administer: revoking it takes it from that agency too")
		return
	}
	var body struct {
		StopRuns bool `json:"stopRuns"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}

	// The runs in flight that were handed it: its uses, joined to running runs.
	type inFlight struct {
		revokedRun
		uid, started, agency string
	}
	var runs []inFlight
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT DISTINCT r.id, r.job_name, COALESCE(r.job_uid, ''), COALESCE(r.scope, ''), COALESCE(r.runner_name, ''),
		       COALESCE(r.started_at, ''), COALESCE(r.owner_agency, '')
		  FROM secret_uses su JOIN runs r ON r.id = su.trace_id
		 WHERE su.kind = 'key' AND su.row_id = ? AND r.status = 'running'
		 ORDER BY r.started_at, r.id`, cid)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	for rows.Next() {
		var f inFlight
		if err := rows.Scan(&f.TraceID, &f.JobName, &f.uid, &f.Scope, &f.RunnerName, &f.started, &f.agency); err != nil {
			rows.Close()
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		runs = append(runs, f)
	}
	rows.Close()

	rev, err := settings.RevokeKey(r.Context(), s.db, cid, id.Email)
	if !s.failKeyRunners(w, err) {
		return
	}
	out := keyRevocationAnswer{
		CredentialID: cid, Label: rev.Label, WasRestricted: rev.WasRestricted, Removed: rev.Removed,
		RunsInFlight: []revokedRun{}, PublicKey: rev.PublicKey, Fingerprint: rev.Fingerprint,
		UsedInScopes: rev.Scopes, Note: revokeNote,
	}
	if out.UsedInScopes == nil {
		out.UsedInScopes = []string{}
	}
	for _, f := range runs {
		run := f.revokedRun
		if body.StopRuns {
			may := id.CanIn(auth.PermKillJobs, f.agency, f.Scope)
			if f.Scope == "" {
				may = id.CanUnbound(auth.PermKillJobs)
			}
			switch {
			case !may:
				run.NotStopped = "you may not stop runs there (" + auth.PermKillJobs + ")"
			default:
				stopped, serr := s.stopRun(r.Context(), runStop{
					TraceID: f.TraceID, StartedAt: f.started, RunnerName: f.RunnerName, JobName: f.JobName,
					Scope: f.Scope, Agency: f.agency, Actor: id.Email, Disposition: "killed",
					Why: "the SSH key " + rev.Label + " was revoked",
				})
				switch {
				case serr != nil:
					run.NotStopped = "it could not be stopped: " + serr.Error()
				case !stopped:
					run.NotStopped = "it had already finished"
				default:
					run.Stopped = true
				}
			}
		}
		out.RunsInFlight = append(out.RunsInFlight, run)
	}
	s.raiseSecretAlert(r, notify.TriggerSecretChanged, "SSH key", rev.Label, owner, "revoked")
	httpx.JSON(w, http.StatusOK, out)
}

// keyRunnerNames is every key's assigned runners by name, in one read for the
// keys list (a runner that has gone keeps its row, RK-1, and says so).
func keyRunnerNames(ctx context.Context, db *sql.DB) (map[string][]string, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT rk.credential_id, COALESCE(rn.name, NULLIF(rk.runner_name, ''), rk.runner_id) || CASE WHEN rn.id IS NULL THEN ' (gone)' ELSE '' END
		  FROM runner_keys rk LEFT JOIN runners rn ON rn.id = rk.runner_id
		 ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = append(out[id], name)
	}
	return out, rows.Err()
}

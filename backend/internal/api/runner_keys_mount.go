package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/httpx"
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

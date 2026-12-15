package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/settings"
)

// A runner's certificate grants and source addresses (2.5.8 SC-9, SC-15,
// SC-25): its owner's administrators', as its assigned keys are
// (requireRunnerAgency, configureApp on the runner's owner).
//
//	GET /api/v1/runners/{id}/cert-grants             the grants and the source addresses
//	PUT /api/v1/runners/{id}/cert-grants             replace the grants (a removal revokes, SC-15)
//	PUT /api/v1/runners/{id}/cert-source-addresses   replace the source addresses
func (s *Server) mountCertGrants(mux *http.ServeMux) {
	configure := s.requirePerm("configureApp", permConfigureApp)
	mux.Handle("GET /api/v1/runners/{id}/cert-grants",
		configure(s.requireRunnerAgency("id", http.HandlerFunc(s.handleGetCertGrants))))
	mux.Handle("PUT /api/v1/runners/{id}/cert-grants",
		configure(s.requireRunnerAgency("id", http.HandlerFunc(s.handlePutCertGrants))))
	mux.Handle("PUT /api/v1/runners/{id}/cert-source-addresses",
		configure(s.requireRunnerAgency("id", http.HandlerFunc(s.handlePutCertSourceAddresses))))
}

type certGrantsAnswer struct {
	RunnerID            string               `json:"runnerId"`
	Grants              []settings.CertGrant `json:"grants"`
	CertSourceAddresses []string             `json:"certSourceAddresses"`
	// CertSourceAddressesUnreadable: the stored list does not parse, so
	// CertSourceAddresses is empty and no certificate is signed for the
	// runner until the list is replaced (PUT …/cert-source-addresses).
	CertSourceAddressesUnreadable bool                      `json:"certSourceAddressesUnreadable,omitempty"`
	Added                         []settings.CertGrantInput `json:"added,omitempty"`
	Removed                       []settings.CertGrantInput `json:"removed,omitempty"`
	Revoked                       int                       `json:"revoked,omitempty"`
}

func (s *Server) answerCertGrants(w http.ResponseWriter, r *http.Request, runnerID string, ch *settings.CertGrantsChange) {
	grants, err := settings.ListRunnerCertGrants(r.Context(), s.db, runnerID)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	addrs, err := settings.RunnerCertSourceAddresses(r.Context(), s.db, runnerID)
	unreadable := errors.Is(err, settings.ErrCertSourceAddressesUnreadable)
	if errors.Is(err, settings.ErrRunnerNotFound) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "runner not found")
		return
	}
	if err != nil && !unreadable {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if unreadable {
		addrs = []string{} // shown as unreadable, never as "none"
	}
	out := certGrantsAnswer{RunnerID: runnerID, Grants: grants, CertSourceAddresses: addrs, CertSourceAddressesUnreadable: unreadable}
	if ch != nil {
		out.Added, out.Removed, out.Revoked = ch.Added, ch.Removed, ch.Revoked
	}
	httpx.JSON(w, http.StatusOK, out)
}

func (s *Server) handleGetCertGrants(w http.ResponseWriter, r *http.Request) {
	s.answerCertGrants(w, r, r.PathValue("id"), nil)
}

func (s *Server) handlePutCertGrants(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.IdentityFrom(r.Context())
	runnerID := r.PathValue("id")
	var in struct {
		// A pointer: the route REPLACES the list, so an absent field must not
		// read as "clear it" (AGENTS.md, Vault paths).
		Grants *[]settings.CertGrantInput `json:"grants"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Grants == nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "the body names `grants` (an empty list removes every grant)")
		return
	}
	// The owner the caller is authorized on, read here and held to in the
	// write's transaction (the review of 2.5.8, item 13): the gate read it
	// before this handler, and a change of owner since must not carry the
	// grants to the new agency's scopes.
	owner, found, err := s.runnerOwner(r.Context(), runnerID)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if !found {
		httpx.Fail(w, http.StatusNotFound, "not_found", "runner not found")
		return
	}
	if !s.requireRunnerOwnedBy(w, r, id, owner) {
		return
	}
	ch, err := settings.SetRunnerCertGrantsOwnedBy(r.Context(), s.db, runnerID, owner, *in.Grants, id.Email)
	if err != nil {
		s.failCertGrants(w, err)
		return
	}
	s.answerCertGrants(w, r, runnerID, ch)
}

func (s *Server) handlePutCertSourceAddresses(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.IdentityFrom(r.Context())
	runnerID := r.PathValue("id")
	var in struct {
		Addresses *[]string `json:"addresses"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Addresses == nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "the body names `addresses` (an empty list removes them)")
		return
	}
	if _, err := settings.SetRunnerCertSourceAddresses(r.Context(), s.db, runnerID, *in.Addresses, id.Email); err != nil {
		s.failCertGrants(w, err)
		return
	}
	s.answerCertGrants(w, r, runnerID, nil)
}

func (s *Server) failCertGrants(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, settings.ErrRunnerNotFound):
		httpx.Fail(w, http.StatusNotFound, "not_found", "runner not found")
	case errors.Is(err, settings.ErrRunnerOwnerChanged):
		httpx.Fail(w, http.StatusConflict, "runner_owner_changed", err.Error())
	case errors.Is(err, settings.ErrValidation):
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", err.Error())
	default:
		httpx.Fail500(w, s.log, "cert_grants_error", err)
	}
}

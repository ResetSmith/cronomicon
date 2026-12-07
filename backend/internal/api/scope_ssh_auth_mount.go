package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/settings"
)

// A scope's choice between keys and certificates (2.5.8 SC-8): configureApp
// on the scope's agency, as its tags and runners (requireScopeAgency).
//
//	PUT /api/v1/scopes/{scopeId}/ssh-auth   {"sshAuth": "key" | "certificate"}
func (s *Server) mountScopeSSHAuth(mux *http.ServeMux) {
	mux.Handle("PUT /api/v1/scopes/{scopeId}/ssh-auth",
		s.requirePerm("configureApp", permConfigureApp)(s.requireScopeAgency("scopeId", http.HandlerFunc(s.handleSetScopeSSHAuth))))
}

func (s *Server) handleSetScopeSSHAuth(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.IdentityFrom(r.Context())
	var in struct {
		SSHAuth string `json:"sshAuth"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid request body")
		return
	}
	sc, err := settings.SetScopeSSHAuth(r.Context(), s.db, r.PathValue("scopeId"), in.SSHAuth, id.Email)
	var bastion *settings.ErrBastionHostNeedsKey
	var ungranted *settings.ErrBoundRunnerWithoutGrant
	switch {
	case err == nil && sc == nil:
		httpx.Fail(w, http.StatusNotFound, "not_found", "scope not found")
	case err == nil:
		httpx.JSON(w, http.StatusOK, sc)
	case errors.As(err, &bastion):
		httpx.JSON(w, http.StatusUnprocessableEntity, map[string]any{"code": "bastion_host_needs_key", "message": err.Error(), "hosts": bastion.Hosts})
	case errors.As(err, &ungranted):
		httpx.JSON(w, http.StatusUnprocessableEntity, map[string]any{"code": "bound_runner_without_grant", "message": err.Error(), "runners": ungranted.Runners})
	case errors.Is(err, settings.ErrScopeListsNoHosts):
		httpx.Fail(w, http.StatusUnprocessableEntity, "scope_lists_no_hosts", err.Error())
	case errors.Is(err, settings.ErrSSHCertificatesOff):
		httpx.Fail(w, http.StatusConflict, "ssh_certificates_off", err.Error())
	case errors.Is(err, settings.ErrNoSSHIssuer):
		httpx.Fail(w, http.StatusConflict, "no_ssh_issuer", "the scope's agency has no SSH certificate issuer: make one in Settings → SSH certificates")
	case errors.Is(err, settings.ErrValidation):
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", err.Error())
	default:
		httpx.Fail500(w, s.log, "update_failed", err)
	}
}

package api

import (
	"database/sql"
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
	// SC5 (SC-19, SC-21): the scope's break-glass key and its readiness table.
	mux.Handle("PUT /api/v1/scopes/{scopeId}/break-glass",
		s.requirePerm("configureApp", permConfigureApp)(s.requireScopeAgency("scopeId", http.HandlerFunc(s.handleSetScopeBreakGlass))))
	mux.Handle("GET /api/v1/scopes/{scopeId}/certificate-readiness",
		s.requirePerm("configureApp", permConfigureApp)(s.requireScopeAgency("scopeId", http.HandlerFunc(s.handleScopeReadiness))))
}

func (s *Server) handleSetScopeBreakGlass(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.IdentityFrom(r.Context())
	var in struct {
		PublicKey string `json:"publicKey"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid request body")
		return
	}
	k, err := settings.RecordScopeBreakGlass(r.Context(), s.db, r.PathValue("scopeId"), in.PublicKey, id.Email)
	switch {
	case err == nil && k == nil:
		httpx.Fail(w, http.StatusNotFound, "not_found", "scope not found")
	case err == nil:
		httpx.JSON(w, http.StatusOK, k)
	case errors.Is(err, settings.ErrValidation):
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", err.Error())
	default:
		httpx.Fail500(w, s.log, "update_failed", err)
	}
}

// handleScopeReadiness is the scope's readiness table (SC-19) for the
// agency's CA in a slot (?slot=active, the default, or next), with its
// break-glass key and the keys it retired.
func (s *Server) handleScopeReadiness(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scopeID := r.PathValue("scopeId")
	slot := r.URL.Query().Get("slot")
	if slot == "" {
		slot = "active"
	}
	if slot != "active" && slot != "next" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "slot is active or next")
		return
	}
	var owner, sshAuth, scopeName string
	if err := s.db.QueryRowContext(ctx, `SELECT owner_agency, ssh_auth, name FROM scopes WHERE id = ?`, scopeID).Scan(&owner, &sshAuth, &scopeName); err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "scope not found")
		return
	}
	var fp, alg string
	err := s.db.QueryRowContext(ctx, `SELECT c.fingerprint, c.algorithm FROM agency_ssh_issuers i JOIN agency_ssh_cas c ON c.id = i.ca_id
		WHERE i.agency_id = ? AND i.slot = ?`, owner, slot).Scan(&fp, &alg)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	on, err := settings.SSHCertificatesEnabled(ctx, s.db)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	// certificatesOff: the installation's switch, which an agency's
	// administrator may not read from the settings, so the panel can disable
	// the setup actions the route refuses ("Answers" row 32).
	out := map[string]any{"scopeId": scopeID, "sshAuth": sshAuth, "slot": slot, "hosts": []settings.HostReadiness{}, "certificatesOff": !on}
	// The hosts with their readings and notes, whether or not the slot holds
	// a CA (the review of 2.5.8, item 3): after an emergency retirement of the
	// agency's only CA the panel must still name the hosts that trust the
	// retired one, and offer the run that takes its line off them. With no CA
	// each host is untested against none; nothing is ready.
	hosts, err := settings.ScopeReadiness(ctx, s.db, scopeID, fp, alg)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	out["hosts"] = hosts
	if fp != "" {
		out["caFingerprint"], out["caAlgorithm"] = fp, alg
		ready := len(hosts) > 0
		for _, h := range hosts {
			if h.State != settings.ReadyReady {
				ready = false
			}
		}
		out["allReady"] = ready
	}
	bg, _, err := settings.ScopeBreakGlass(ctx, s.db, scopeID)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if bg != nil {
		out["breakGlass"] = bg
	}
	retired, err := settings.ScopeRetiredKeys(ctx, s.db, scopeID)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	out["retiredKeys"] = retired
	// The setup run holding the scope's one slot, which the panel offers to
	// stop (2.5.9 FOa).
	active, err := settings.ScopeActiveSetupRun(ctx, s.db, scopeID, scopeName, owner)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if active != nil {
		out["activeSetupRun"] = active
	}
	httpx.JSON(w, http.StatusOK, out)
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
	var notReady *settings.ErrHostsNotReady
	switch {
	case err == nil && sc == nil:
		httpx.Fail(w, http.StatusNotFound, "not_found", "scope not found")
	case err == nil:
		httpx.JSON(w, http.StatusOK, sc)
	case errors.As(err, &bastion):
		httpx.JSON(w, http.StatusUnprocessableEntity, map[string]any{"code": "bastion_host_needs_key", "message": err.Error(), "hosts": bastion.Hosts})
	case errors.As(err, &notReady):
		httpx.JSON(w, http.StatusUnprocessableEntity, map[string]any{"code": "hosts_not_ready", "message": err.Error(), "hosts": notReady.Hosts})
	case errors.As(err, &ungranted):
		httpx.JSON(w, http.StatusUnprocessableEntity, map[string]any{"code": "bound_runner_without_grant", "message": err.Error(), "runners": ungranted.Runners})
	case errors.Is(err, settings.ErrScopeListsNoHosts):
		httpx.Fail(w, http.StatusUnprocessableEntity, "scope_lists_no_hosts", err.Error())
	case errors.Is(err, settings.ErrSetupRunBusy):
		httpx.Fail(w, http.StatusConflict, "setup_run_busy", err.Error())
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

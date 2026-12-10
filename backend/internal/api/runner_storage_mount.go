package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/settings"
)

// "Refuse runners without memory-backed storage" (2.5.7 RK-10, question 233):
// an agency's switch, set by its administrators (or a global administrator),
// and the installation's override, set by a global administrator to refuse for
// every agency. The claim reads both (execspec.RunRefusesDiskSQL).
func (s *Server) mountRunnerStorage(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/agencies/{agencyId}/runner-storage", s.auth.RequireSession(http.HandlerFunc(s.handleGetAgencyRunnerStorage)))
	mux.Handle("PUT /api/v1/agencies/{agencyId}/runner-storage", s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(s.handleSetAgencyRunnerStorage)))
	mux.Handle("GET /api/v1/settings/runner-storage", s.requireGlobal(auth.PermConfigureApp)(http.HandlerFunc(s.handleGetInstallationRunnerStorage)))
	mux.Handle("PUT /api/v1/settings/runner-storage", s.requireGlobal(auth.PermConfigureApp)(http.HandlerFunc(s.handleSetInstallationRunnerStorage)))
}

// runnerStorageBody is both PUTs' body. The field is required: a replacing
// route that read a missing field as false would turn the refusal off.
type runnerStorageBody struct {
	RefuseDiskStorage *bool `json:"refuseDiskStorage"`
}

func decodeRunnerStorage(w http.ResponseWriter, r *http.Request) (bool, bool) {
	var body runnerStorageBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return false, false
	}
	if body.RefuseDiskStorage == nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "refuseDiskStorage is required: true or false")
		return false, false
	}
	return *body.RefuseDiskStorage, true
}

// handleGetAgencyRunnerStorage: the agency's switch and the override, read by
// the agency's people and by those who read every agency (CF-1); 404 to
// anyone else.
func (s *Server) handleGetAgencyRunnerStorage(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	agencyID := r.PathValue("agencyId")
	if !id.ReadsAgency(agencyID) {
		s.notReadable(w, r, "", "agency")
		return
	}
	st, err := settings.AgencyRunnerStorage(r.Context(), s.db, agencyID)
	switch {
	case errors.Is(err, settings.ErrUnknownAgency):
		httpx.Fail(w, http.StatusNotFound, "not_found", "agency not found")
	case err != nil:
		httpx.Fail500(w, s.log, "db_error", err)
	default:
		httpx.JSON(w, http.StatusOK, st)
	}
}

// handleSetAgencyRunnerStorage: configureApp on the agency, or a global
// administrator. The built-in agency runs nothing and has no switch.
func (s *Server) handleSetAgencyRunnerStorage(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	agencyID := r.PathValue("agencyId")
	if !id.GlobalAdmin(auth.PermConfigureApp) && (agencyID == agencyid.Global || !id.CanAgency(auth.PermConfigureApp, agencyID)) {
		s.denyEntityAgency(w, r, id, auth.PermConfigureApp, agencyID,
			"an agency's runner storage rule is set by its administrators or a global administrator")
		return
	}
	refuse, ok := decodeRunnerStorage(w, r)
	if !ok {
		return
	}
	if agencyID == agencyid.Global {
		failCentralRunsNothing(w, "runner storage rule")
		return
	}
	st, err := settings.SetAgencyRunnerStorage(r.Context(), s.db, agencyID, refuse, id.Email)
	switch {
	case errors.Is(err, settings.ErrUnknownAgency):
		httpx.Fail(w, http.StatusNotFound, "not_found", "agency not found")
	case errors.Is(err, settings.ErrValidation):
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", err.Error())
	case err != nil:
		httpx.Fail500(w, s.log, "update_failed", err)
	default:
		httpx.JSON(w, http.StatusOK, st)
	}
}

// installationRunnerStorage is the override's answer.
type installationRunnerStorage struct {
	RefuseDiskStorage bool `json:"refuseDiskStorage"`
}

func (s *Server) handleGetInstallationRunnerStorage(w http.ResponseWriter, r *http.Request) {
	v, err := settings.InstallationRefusesDiskStorage(r.Context(), s.db)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	httpx.JSON(w, http.StatusOK, installationRunnerStorage{RefuseDiskStorage: v})
}

func (s *Server) handleSetInstallationRunnerStorage(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.IdentityFrom(r.Context())
	refuse, ok := decodeRunnerStorage(w, r)
	if !ok {
		return
	}
	if err := settings.SetInstallationRefusesDiskStorage(r.Context(), s.db, refuse, id.Email); err != nil {
		httpx.Fail500(w, s.log, "update_failed", err)
		return
	}
	httpx.JSON(w, http.StatusOK, installationRunnerStorage{RefuseDiskStorage: refuse})
}

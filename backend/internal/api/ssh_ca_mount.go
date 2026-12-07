package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/settings"
	"github.com/ResetSmith/cronomicon/internal/sshca/builtin"
)

// An agency's SSH certificate issuer (2.5.8 SC-1 to SC-6, SC-18; the routes
// are SC3's, "Answers" row 24). configureApp on the agency, as for its own
// secret store (requireRepoAgency); the administration has no CA (O6).
//
//	GET  /api/v1/agencies/{agencyId}/ssh-ca               the issuers, the CAs, the maximum validity
//	POST /api/v1/agencies/{agencyId}/ssh-ca/builtin       make a Cronomicon-managed CA in a slot
//	POST /api/v1/agencies/{agencyId}/ssh-ca/store/test    Test signing with a Vault / OpenBao mount and role
//	PUT  /api/v1/agencies/{agencyId}/ssh-ca/store         save a Vault / OpenBao issuer in a slot (through Test signing)
//	PUT  /api/v1/agencies/{agencyId}/ssh-ca/max-validity  the agency's maximum validity
func (s *Server) mountAgencySSHCA(mux *http.ServeMux) {
	configure := s.requirePerm("configureApp", permConfigureApp)
	mux.Handle("GET /api/v1/agencies/{agencyId}/ssh-ca", configure(http.HandlerFunc(s.handleGetAgencySSHCA)))
	mux.Handle("POST /api/v1/agencies/{agencyId}/ssh-ca/builtin", configure(http.HandlerFunc(s.handleCreateBuiltinSSHCA)))
	mux.Handle("POST /api/v1/agencies/{agencyId}/ssh-ca/store/test", configure(http.HandlerFunc(s.handleTestStoreSSHIssuer)))
	mux.Handle("PUT /api/v1/agencies/{agencyId}/ssh-ca/store", configure(http.HandlerFunc(s.handleSaveStoreSSHIssuer)))
	mux.Handle("PUT /api/v1/agencies/{agencyId}/ssh-ca/max-validity", configure(http.HandlerFunc(s.handleSetSSHMaxValidity)))
}

// sshCAAgency gates the route on configureApp on the agency and refuses the
// administration. False: answered.
func (s *Server) sshCAAgency(w http.ResponseWriter, r *http.Request) (string, auth.Identity, bool) {
	agency := r.PathValue("agencyId")
	id, ok := s.requireRepoAgency(w, r, agency)
	if !ok {
		return "", id, false
	}
	if agency == agencyid.Global {
		httpx.Fail(w, http.StatusUnprocessableEntity, "no_installation_ca",
			agencyid.CurrentGlobalName(r.Context(), s.db)+" has no SSH CA: each agency has its own")
		return "", id, false
	}
	return agency, id, true
}

type sshIssuerJSON struct {
	settings.SSHIssuerSlot
	MaxValiditySeconds int64 `json:"maxValiditySeconds,omitempty"`
}

func (s *Server) handleGetAgencySSHCA(w http.ResponseWriter, r *http.Request) {
	agency, _, ok := s.sshCAAgency(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	slots, err := settings.ListAgencySSHIssuers(ctx, s.db, agency)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	cas, err := settings.ListAgencySSHCAs(ctx, s.db, agency)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	enabled, err := settings.SSHCertificatesEnabled(ctx, s.db)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	recipients, err := settings.BackupRecipients(ctx, s.db)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	ownStore, err := settings.AgencyHasOwnHashicorpStore(ctx, s.db, agency)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	issuers := make([]sshIssuerJSON, 0, len(slots))
	var maxSecs int64
	for _, sl := range slots {
		j := sshIssuerJSON{SSHIssuerSlot: sl}
		if sl.MaxValidity > 0 {
			j.MaxValiditySeconds = int64(sl.MaxValidity / time.Second)
			maxSecs = j.MaxValiditySeconds
		}
		issuers = append(issuers, j)
	}
	out := map[string]any{
		"agencyId":             agency,
		"enabled":              enabled,
		"backupsEncrypted":     len(recipients) > 0,
		"ownHashicorpStore":    ownStore,
		"issuers":              issuers,
		"cas":                  cas,
		"builtinAlgorithms":    builtin.Algorithms,
		"maxValidityBoundsSec": []int64{int64(settings.MinSSHMaxValidity / time.Second), int64(settings.MaxSSHMaxValidity / time.Second)},
	}
	if maxSecs > 0 {
		out["maxValiditySeconds"] = maxSecs
	}
	httpx.JSON(w, http.StatusOK, out)
}

type createBuiltinSSHCABody struct {
	Slot               string `json:"slot"`
	Algorithm          string `json:"algorithm"`
	AcknowledgeCustody bool   `json:"acknowledgeCustody"`
}

func (s *Server) handleCreateBuiltinSSHCA(w http.ResponseWriter, r *http.Request) {
	agency, id, ok := s.sshCAAgency(w, r)
	if !ok {
		return
	}
	var in createBuiltinSSHCABody
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid request body")
		return
	}
	ca, err := settings.CreateBuiltinSSHCA(r.Context(), s.db, s.cfg, agency,
		settings.BuiltinSSHCAInput{Slot: in.Slot, Algorithm: in.Algorithm, AcknowledgeCustody: in.AcknowledgeCustody}, id.Email)
	if err != nil {
		s.failSSHCA(w, err, nil)
		return
	}
	httpx.JSON(w, http.StatusCreated, ca)
}

func (s *Server) decodeStoreIssuer(w http.ResponseWriter, r *http.Request) (settings.StoreSSHIssuerInput, bool) {
	var in settings.StoreSSHIssuerInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid request body")
		return in, false
	}
	return in, true
}

func (s *Server) handleTestStoreSSHIssuer(w http.ResponseWriter, r *http.Request) {
	agency, _, ok := s.sshCAAgency(w, r)
	if !ok {
		return
	}
	in, ok := s.decodeStoreIssuer(w, r)
	if !ok {
		return
	}
	res, err := settings.TestStoreSSHIssuer(r.Context(), s.db, s.cfg, agency, in)
	if err != nil {
		s.failSSHCA(w, err, nil)
		return
	}
	httpx.JSON(w, http.StatusOK, res)
}

func (s *Server) handleSaveStoreSSHIssuer(w http.ResponseWriter, r *http.Request) {
	agency, id, ok := s.sshCAAgency(w, r)
	if !ok {
		return
	}
	in, ok := s.decodeStoreIssuer(w, r)
	if !ok {
		return
	}
	res, sl, err := settings.SaveStoreSSHIssuer(r.Context(), s.db, s.cfg, agency, in, id.Email)
	if err != nil {
		s.failSSHCA(w, err, res)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"test": res, "issuer": sl})
}

type sshMaxValidityBody struct {
	Seconds int64 `json:"seconds"`
	// Principal is a login the Vault / OpenBao roles allow, for the Test
	// signing a raise runs again.
	Principal string `json:"principal"`
}

func (s *Server) handleSetSSHMaxValidity(w http.ResponseWriter, r *http.Request) {
	agency, id, ok := s.sshCAAgency(w, r)
	if !ok {
		return
	}
	var in sshMaxValidityBody
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid request body")
		return
	}
	// Bounded as an integer before it becomes a Duration: a large count of
	// seconds would wrap (the review of SC3a, finding 2).
	minS, maxS := int64(settings.MinSSHMaxValidity/time.Second), int64(settings.MaxSSHMaxValidity/time.Second)
	if in.Seconds < minS || in.Seconds > maxS {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed",
			"the maximum validity is from 300 seconds (5 minutes) to 86400 seconds (24 hours)")
		return
	}
	res, err := settings.SetSSHMaxValidity(r.Context(), s.db, s.cfg, agency, time.Duration(in.Seconds)*time.Second, in.Principal, id.Email)
	if err != nil {
		s.failSSHCA(w, err, res)
		return
	}
	stored, err := settings.AgencySSHMaxValidity(r.Context(), s.db, agency)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"maxValiditySeconds": int64(stored / time.Second)})
}

// failSSHCA answers a refusal of the SSH certificate settings, with Test
// signing's findings where there are any.
func (s *Server) failSSHCA(w http.ResponseWriter, err error, test *settings.SSHIssuerTest) {
	switch {
	case errors.Is(err, settings.ErrSSHIssuerTestFailed):
		findings := []string{}
		if test != nil {
			findings = test.Findings
		}
		httpx.JSON(w, http.StatusUnprocessableEntity, map[string]any{"code": "issuer_test_failed", "message": err.Error(),
			"findings": findings, "test": test})
	case errors.Is(err, settings.ErrSSHCACustody):
		httpx.Fail(w, http.StatusUnprocessableEntity, "acknowledgement_required", err.Error())
	case errors.Is(err, settings.ErrSSHIssuerCAChange):
		httpx.Fail(w, http.StatusConflict, "ssh_ca_change_unconfirmed", err.Error())
	case errors.Is(err, settings.ErrSSHIssuerSlotTaken):
		httpx.Fail(w, http.StatusConflict, "ssh_issuer_slot_taken", err.Error())
	case errors.Is(err, settings.ErrSSHCertificatesOff):
		httpx.Fail(w, http.StatusConflict, "ssh_certificates_off", err.Error())
	case errors.Is(err, settings.ErrIssuerNeedsOwnVault):
		httpx.Fail(w, http.StatusUnprocessableEntity, "issuer_needs_own_vault", err.Error())
	case errors.Is(err, settings.ErrNoSSHIssuer):
		httpx.Fail(w, http.StatusConflict, "no_ssh_issuer", err.Error())
	case errors.Is(err, settings.ErrValidation):
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", err.Error())
	default:
		httpx.Fail500(w, s.log, "ssh_ca_error", err)
	}
}

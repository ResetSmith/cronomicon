package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/secrets"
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
//	POST /api/v1/agencies/{agencyId}/ssh-ca/switch        the next issuer becomes the active one (SC-16)
//	DELETE /api/v1/agencies/{agencyId}/ssh-ca/next        drop the next issuer (its CA retired)
//	POST /api/v1/agencies/{agencyId}/ssh-ca/cas/{caId}/return            a retired built-in CA back in the next slot (SC-3)
//	POST /api/v1/agencies/{agencyId}/ssh-ca/cas/{caId}/emergency-retire  wipe and revoke at once (SC-3)
//	GET  /api/v1/agencies/{agencyId}/ssh-ca/trusted-user-ca-keys  the published TrustedUserCAKeys file (SC-16)
//	GET  /api/v1/agencies/{agencyId}/ssh-ca/revoked-keys          the RevokedKeys file (SC-15)
func (s *Server) mountAgencySSHCA(mux *http.ServeMux) {
	configure := s.requirePerm("configureApp", permConfigureApp)
	mux.Handle("GET /api/v1/agencies/{agencyId}/ssh-ca", configure(http.HandlerFunc(s.handleGetAgencySSHCA)))
	mux.Handle("POST /api/v1/agencies/{agencyId}/ssh-ca/builtin", configure(http.HandlerFunc(s.handleCreateBuiltinSSHCA)))
	mux.Handle("POST /api/v1/agencies/{agencyId}/ssh-ca/store/test", configure(http.HandlerFunc(s.handleTestStoreSSHIssuer)))
	mux.Handle("PUT /api/v1/agencies/{agencyId}/ssh-ca/store", configure(http.HandlerFunc(s.handleSaveStoreSSHIssuer)))
	mux.Handle("PUT /api/v1/agencies/{agencyId}/ssh-ca/max-validity", configure(http.HandlerFunc(s.handleSetSSHMaxValidity)))
	// SC5 (SC-3, SC-15, SC-16): a CA's life after it is made.
	mux.Handle("POST /api/v1/agencies/{agencyId}/ssh-ca/switch", configure(http.HandlerFunc(s.handleSwitchSSHIssuer)))
	mux.Handle("DELETE /api/v1/agencies/{agencyId}/ssh-ca/next", configure(http.HandlerFunc(s.handleDropSSHNext)))
	mux.Handle("POST /api/v1/agencies/{agencyId}/ssh-ca/cas/{caId}/return", configure(http.HandlerFunc(s.handleReturnSSHCA)))
	mux.Handle("POST /api/v1/agencies/{agencyId}/ssh-ca/cas/{caId}/emergency-retire", configure(http.HandlerFunc(s.handleEmergencyRetireSSHCA)))
	mux.Handle("GET /api/v1/agencies/{agencyId}/ssh-ca/trusted-user-ca-keys", configure(http.HandlerFunc(s.handleTrustedUserCAKeys)))
	mux.Handle("GET /api/v1/agencies/{agencyId}/ssh-ca/revoked-keys", configure(http.HandlerFunc(s.handleRevokedSSHKeys)))
}

func (s *Server) handleSwitchSSHIssuer(w http.ResponseWriter, r *http.Request) {
	agency, id, ok := s.sshCAAgency(w, r)
	if !ok {
		return
	}
	sl, err := settings.SwitchSSHIssuer(r.Context(), s.db, agency, id.Email)
	if err != nil {
		s.failSSHCA(w, err, nil)
		return
	}
	httpx.JSON(w, http.StatusOK, sl)
}

func (s *Server) handleDropSSHNext(w http.ResponseWriter, r *http.Request) {
	agency, id, ok := s.sshCAAgency(w, r)
	if !ok {
		return
	}
	if err := settings.DropSSHNext(r.Context(), s.db, agency, id.Email); err != nil {
		s.failSSHCA(w, err, nil)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleReturnSSHCA(w http.ResponseWriter, r *http.Request) {
	agency, id, ok := s.sshCAAgency(w, r)
	if !ok {
		return
	}
	if err := settings.ReturnSSHCA(r.Context(), s.db, agency, r.PathValue("caId"), id.Email); err != nil {
		s.failSSHCA(w, err, nil)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleEmergencyRetireSSHCA asks for {"confirm": true}: it cuts off every
// certificate the CA signed and wipes its key at once (SC-3).
func (s *Server) handleEmergencyRetireSSHCA(w http.ResponseWriter, r *http.Request) {
	agency, id, ok := s.sshCAAgency(w, r)
	if !ok {
		return
	}
	var body struct {
		Confirm bool `json:"confirm"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil || !body.Confirm {
		httpx.Fail(w, http.StatusUnprocessableEntity, "confirmation_required",
			"an emergency retirement wipes the CA's key at once, revokes every certificate it signed, and has the next setup run "+
				"remove its line from the hosts, cutting off what it signed: send {\"confirm\": true}")
		return
	}
	if err := settings.EmergencyRetireSSHCA(r.Context(), s.db, agency, r.PathValue("caId"), id.Email); err != nil {
		s.failSSHCA(w, err, nil)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleTrustedUserCAKeys serves the file sshd's TrustedUserCAKeys reads, in
// the published order (SC-16). Public keys only.
func (s *Server) handleTrustedUserCAKeys(w http.ResponseWriter, r *http.Request) {
	agency, _, ok := s.sshCAAgency(w, r)
	if !ok {
		return
	}
	body, err := settings.TrustedUserCAKeysFile(r.Context(), s.db, agency)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(body))
}

// handleRevokedSSHKeys serves the public keys of the agency's revoked,
// unexpired certificates, the form sshd's RevokedKeys reads (SC-15).
func (s *Server) handleRevokedSSHKeys(w http.ResponseWriter, r *http.Request) {
	agency, _, ok := s.sshCAAgency(w, r)
	if !ok {
		return
	}
	body, err := settings.RevokedSSHKeysFile(r.Context(), s.db, agency)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(body))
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
	trusted, wiped, err := settings.TrustedSSHCAs(ctx, s.db, agency)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	out := map[string]any{
		"trusted":              trusted, // SC-16: the published file's lines, in order
		"wipedFingerprints":    wiped,   // SC-3: lines setup runs remove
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
	} else {
		// No active issuer: what the next one starts from (the default, or
		// what an emergency retirement kept or was set since; SC5g).
		next, err := settings.FirstActiveSSHMaxValidity(ctx, s.db, agency)
		if err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		out["nextIssuerMaxValiditySeconds"] = int64(next / time.Second)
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
	if errors.Is(err, sql.ErrNoRows) {
		stored, err = settings.FirstActiveSSHMaxValidity(r.Context(), s.db, agency)
	}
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
	case errors.Is(err, secrets.ErrNoKEK):
		// SC6 (found on screen): a Cronomicon-managed CA's key is sealed under
		// the KEK; an installation with none cannot keep one. Said, not a 500.
		httpx.Fail(w, http.StatusConflict, "kek_not_configured",
			"a Cronomicon-managed CA's private key is sealed under the installation's key (KEK), and this installation has none: "+
				"a global administrator sets CRONOMICON_KEK_FILE, or the agency uses its own Vault / OpenBao issuer")
	case errors.Is(err, settings.ErrSSHIssuerWipedCA):
		httpx.Fail(w, http.StatusConflict, "ssh_ca_wiped_unconfirmed", err.Error())
	case errors.Is(err, settings.ErrSSHIssuerSlotTaken):
		httpx.Fail(w, http.StatusConflict, "ssh_issuer_slot_taken", err.Error())
	case errors.Is(err, settings.ErrSSHCertificatesOff):
		httpx.Fail(w, http.StatusConflict, "ssh_certificates_off", err.Error())
	case errors.Is(err, settings.ErrIssuerNeedsOwnVault):
		httpx.Fail(w, http.StatusUnprocessableEntity, "issuer_needs_own_vault", err.Error())
	case errors.Is(err, settings.ErrNoSSHIssuer):
		httpx.Fail(w, http.StatusConflict, "no_ssh_issuer", err.Error())
	case errors.Is(err, settings.ErrNoSSHNext):
		httpx.Fail(w, http.StatusConflict, "no_next_issuer", err.Error())
	case errors.Is(err, settings.ErrSSHCANotReturnable):
		httpx.Fail(w, http.StatusConflict, "ca_not_returnable", err.Error())
	case errors.Is(err, settings.ErrSSHActiveHasNext):
		httpx.Fail(w, http.StatusConflict, "active_has_next", err.Error())
	case errors.Is(err, settings.ErrSSHCAUnknown):
		httpx.Fail(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, settings.ErrValidation):
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", err.Error())
	default:
		httpx.Fail500(w, s.log, "ssh_ca_error", err)
	}
}

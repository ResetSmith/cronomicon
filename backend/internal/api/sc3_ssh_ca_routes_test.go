package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// 2.5.8 SC3: an agency's SSH certificate issuer routes ("Answers" row 24).
// configureApp on the agency, never another's; the built-in agency has no CA;
// SC-18's switch stops a first issuer; the custody acknowledgement is asked
// while backups are not encrypted; the maximum validity's bounds hold.
func TestSC3_TheIssuerRoutes(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	const fin = "/api/v1/agencies/ag:FIN/ssh-ca"

	// The gate: TAX's administrator, FIN's viewer and operator are refused;
	// the built-in agency has no CA.
	for who, g := range map[string]string{"TAX's administrator": gTaxAdmin, "FIN's viewer": gFinViewer, "FIN's operator": gFinOperator} {
		if rec := gateReq(t, h, http.MethodGet, fin, g, ""); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Errorf("%s reading FIN's CAs = %d", who, rec.Code)
		}
		if rec := gateReq(t, h, http.MethodPost, fin+"/builtin", g, `{"slot":"active","acknowledgeCustody":true}`); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Errorf("%s making FIN's CA = %d", who, rec.Code)
		}
	}
	if rec := gateReq(t, h, http.MethodGet, "/api/v1/agencies/global/ssh-ca", gRoot, ""); rec.Code != http.StatusUnprocessableEntity || errCode(rec.Body.Bytes()) != "no_installation_ca" {
		t.Errorf("the built-in agency's CAs = %d %s", rec.Code, rec.Body)
	}

	// An upgraded installation: off. A first issuer is refused.
	if rec := gateReq(t, h, http.MethodPost, fin+"/builtin", gFinAdmin, `{"slot":"active","acknowledgeCustody":true}`); rec.Code != http.StatusConflict || errCode(rec.Body.Bytes()) != "ssh_certificates_off" {
		t.Fatalf("a first issuer while off = %d %s", rec.Code, rec.Body)
	}
	exec(`INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES ('sshCertificatesEnabled', 'true', 't', 't')`)

	// Backups unencrypted: the acknowledgement is asked.
	if rec := gateReq(t, h, http.MethodPost, fin+"/builtin", gFinAdmin, `{"slot":"active"}`); rec.Code != http.StatusUnprocessableEntity || errCode(rec.Body.Bytes()) != "acknowledgement_required" {
		t.Fatalf("no acknowledgement = %d %s", rec.Code, rec.Body)
	}
	rec := gateReq(t, h, http.MethodPost, fin+"/builtin", gFinAdmin, `{"slot":"active","algorithm":"ecdsa-p256","acknowledgeCustody":true}`)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"algorithm":"ecdsa-p256"`) {
		t.Fatalf("FIN's administrator making FIN's CA = %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "ciphertext") || strings.Contains(rec.Body.String(), "PRIVATE") {
		t.Errorf("the answer carries the private key: %s", rec.Body)
	}
	if rec := gateReq(t, h, http.MethodPost, fin+"/builtin", gFinAdmin, `{"slot":"active","acknowledgeCustody":true}`); rec.Code != http.StatusConflict || errCode(rec.Body.Bytes()) != "ssh_issuer_slot_taken" {
		t.Errorf("a second active = %d %s", rec.Code, rec.Body)
	}

	rec = gateReq(t, h, http.MethodGet, fin, gFinAdmin, "")
	var state struct {
		Enabled            bool `json:"enabled"`
		MaxValiditySeconds int  `json:"maxValiditySeconds"`
		Issuers            []struct {
			Slot, Issuer string
		} `json:"issuers"`
		CAs []struct {
			Fingerprint, PublicKey string
		} `json:"cas"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body)
	}
	if !state.Enabled || state.MaxValiditySeconds != 3600 || len(state.Issuers) != 1 || state.Issuers[0].Issuer != "builtin" ||
		len(state.CAs) != 1 || !strings.HasPrefix(state.CAs[0].PublicKey, "ecdsa-sha2-nistp256 ") {
		t.Errorf("state %+v", state)
	}

	// The maximum validity: 5 minutes to 24 hours.
	for _, secs := range []string{"299", "86401"} {
		if rec := gateReq(t, h, http.MethodPut, fin+"/max-validity", gFinAdmin, `{"seconds":`+secs+`}`); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s seconds = %d", secs, rec.Code)
		}
	}
	if rec := gateReq(t, h, http.MethodPut, fin+"/max-validity", gFinAdmin, `{"seconds":7200}`); rec.Code != http.StatusOK {
		t.Errorf("two hours = %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/agencies/ag:TAX/ssh-ca/max-validity", gTaxAdmin, `{"seconds":7200}`); rec.Code != http.StatusConflict || errCode(rec.Body.Bytes()) != "no_ssh_issuer" {
		t.Errorf("TAX with no issuer = %d %s", rec.Code, rec.Body)
	}

	// The Vault / OpenBao issuer needs the agency's own connection.
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/agencies/ag:TAX/ssh-ca/store/test", gTaxAdmin,
		`{"slot":"active","mount":"ssh","role":"r","principal":"deploy"}`); rec.Code != http.StatusUnprocessableEntity || errCode(rec.Body.Bytes()) != "issuer_needs_own_vault" {
		t.Errorf("TAX on the installation's Vault = %d %s", rec.Code, rec.Body)
	}

	// SC-18's switch is the installation's: a global administrator's.
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/settings/general", gFinAdmin, `{"sshCertificatesEnabled":false}`); rec.Code != http.StatusForbidden {
		t.Errorf("FIN's administrator turning certificates off = %d", rec.Code)
	}
}

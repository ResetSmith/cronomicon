package api_test

import (
	"net/http"
	"testing"
)

// 2.5.8 SC3c: a scope's switch is configureApp on its agency; the switch's
// refusals answer with their codes.
func TestSC3_TheScopeSwitchRoute(t *testing.T) {
	h, pool := gateServer(t)
	var sid string
	if err := pool.QueryRow(`SELECT id FROM scopes WHERE name = 'fin-hosts' AND owner_agency = 'ag:FIN'`).Scan(&sid); err != nil {
		t.Fatalf("FIN's scope: %v", err)
	}
	path := "/api/v1/scopes/" + sid + "/ssh-auth"
	for who, g := range map[string]string{"TAX's administrator": gTaxAdmin, "FIN's viewer": gFinViewer, "FIN's operator": gFinOperator} {
		if rec := gateReq(t, h, http.MethodPut, path, g, `{"sshAuth":"certificate"}`); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d", who, rec.Code)
		}
	}
	// An upgraded installation: off.
	if rec := gateReq(t, h, http.MethodPut, path, gFinAdmin, `{"sshAuth":"certificate"}`); rec.Code != http.StatusConflict || errCode(rec.Body.Bytes()) != "ssh_certificates_off" {
		t.Errorf("while off = %d %s", rec.Code, rec.Body)
	}
	mustExec(t, pool)(`INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES ('sshCertificatesEnabled', 'true', 't', 't')`)
	if rec := gateReq(t, h, http.MethodPut, path, gFinAdmin, `{"sshAuth":"certificate"}`); rec.Code != http.StatusConflict || errCode(rec.Body.Bytes()) != "no_ssh_issuer" {
		t.Errorf("no issuer = %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodPut, path, gFinAdmin, `{"sshAuth":"key"}`); rec.Code != http.StatusOK {
		t.Errorf("keys = %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodPut, path, gFinAdmin, `{"sshAuth":"other"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("another value = %d", rec.Code)
	}
}

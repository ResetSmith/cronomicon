package api_test

import (
	"net/http"
	"strings"
	"testing"
)

// 2.5.8 SC5 (SC-3, SC-15, SC-16): the CA's life after it is made. The same
// gate as the issuer routes; the switch; the emergency retirement's
// confirmation; the published files.
func TestSC5_TheCALifecycleRoutes(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES ('sshCertificatesEnabled', 'true', 't', 't')`)
	const fin = "/api/v1/agencies/ag:FIN/ssh-ca"
	for who, g := range map[string]string{"TAX's administrator": gTaxAdmin, "FIN's operator": gFinOperator} {
		for _, w := range []struct{ method, path, body string }{
			{http.MethodPost, fin + "/switch", ``},
			{http.MethodDelete, fin + "/next", ``},
			{http.MethodPost, fin + "/cas/x/return", ``},
			{http.MethodPost, fin + "/cas/x/emergency-retire", `{"confirm":true}`},
			{http.MethodGet, fin + "/trusted-user-ca-keys", ``},
			{http.MethodGet, fin + "/revoked-keys", ``},
		} {
			if rec := gateReq(t, h, w.method, w.path, g, w.body); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
				t.Errorf("%s: %s %s = %d", who, w.method, w.path, rec.Code)
			}
		}
	}
	if rec := gateReq(t, h, http.MethodPost, fin+"/builtin", gFinAdmin, `{"slot":"active","algorithm":"ecdsa-p256","acknowledgeCustody":true}`); rec.Code != http.StatusCreated {
		t.Fatalf("active: %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodPost, fin+"/switch", gFinAdmin, ``); rec.Code != http.StatusConflict || errCode(rec.Body.Bytes()) != "no_next_issuer" {
		t.Errorf("switch with no next = %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodPost, fin+"/builtin", gFinAdmin, `{"slot":"next","algorithm":"ed25519","acknowledgeCustody":true}`); rec.Code != http.StatusCreated {
		t.Fatalf("next: %d %s", rec.Code, rec.Body)
	}
	rec := gateReq(t, h, http.MethodGet, fin+"/trusted-user-ca-keys", gFinAdmin, "")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") ||
		strings.Index(body, "ecdsa-sha2-nistp256 ") > strings.Index(body, "ssh-ed25519 ") || !strings.Contains(body, " cronomicon:ag:FIN:SHA256:") {
		t.Errorf("published file = %d %s\n%s", rec.Code, rec.Header().Get("Content-Type"), body)
	}
	if rec := gateReq(t, h, http.MethodPost, fin+"/switch", gFinAdmin, ``); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"issuer":"builtin"`) {
		t.Errorf("switch = %d %s", rec.Code, rec.Body)
	}
	var retired string
	_ = pool.QueryRow(`SELECT id FROM agency_ssh_cas WHERE agency_id = 'ag:FIN' AND state = 'retired'`).Scan(&retired)
	if rec := gateReq(t, h, http.MethodPost, fin+"/cas/"+retired+"/emergency-retire", gFinAdmin, `{}`); rec.Code != http.StatusUnprocessableEntity || errCode(rec.Body.Bytes()) != "confirmation_required" {
		t.Errorf("emergency without confirming = %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodPost, fin+"/cas/"+retired+"/emergency-retire", gFinAdmin, `{"confirm":true}`); rec.Code != http.StatusNoContent {
		t.Errorf("emergency = %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodPost, fin+"/cas/"+retired+"/return", gFinAdmin, ``); rec.Code != http.StatusConflict || errCode(rec.Body.Bytes()) != "ca_not_returnable" {
		t.Errorf("return a wiped CA = %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodGet, fin+"/trusted-user-ca-keys", gFinAdmin, ""); strings.Contains(rec.Body.String(), "ecdsa-sha2-nistp256 ") {
		t.Errorf("the wiped CA is still published:\n%s", rec.Body)
	}
	if rec := gateReq(t, h, http.MethodGet, fin+"/revoked-keys", gFinAdmin, ""); rec.Code != http.StatusOK {
		t.Errorf("revoked keys = %d", rec.Code)
	}
}

package api_test

import (
	"net/http"
	"strings"
	"testing"
)

// 2.5.8 SC5 (SC-19, SC-21): a scope's break-glass key and readiness table.
func TestSC5_TheBreakGlassKeyAndReadiness(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES ('sshCertificatesEnabled', 'true', 't', 't')`)
	exec(`INSERT INTO scope_hosts (scope_id, host) VALUES ('sc:fin', 'fin01'), ('sc:fin', 'fin02')`)
	const bg = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHLhyJDwmLtsSaQxBkwQa/t4X3zd5AP0SgaF8KAGO6kM break-glass@fin"
	path := "/api/v1/scopes/sc:fin/break-glass"
	if rec := gateReq(t, h, http.MethodPut, path, gTaxAdmin, `{"publicKey":"`+bg+`"}`); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Errorf("TAX's administrator = %d", rec.Code)
	}
	for name, body := range map[string]string{
		"a private key": `{"publicKey":"-----BEGIN OPENSSH PRIVATE KEY-----"}`,
		"options":       `{"publicKey":"from=\"10.0.0.1\" ` + bg + `"}`,
		"not a key":     `{"publicKey":"hello"}`,
	} {
		if rec := gateReq(t, h, http.MethodPut, path, gFinAdmin, body); rec.Code != http.StatusUnprocessableEntity || strings.Contains(rec.Body.String(), "invalid request body") {
			t.Errorf("%s = %d %s", name, rec.Code, rec.Body)
		}
	}
	rec := gateReq(t, h, http.MethodPut, path, gFinAdmin, `{"publicKey":"`+bg+`"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"fingerprint":"SHA256:`) {
		t.Fatalf("record = %d %s", rec.Code, rec.Body)
	}
	// No CA yet: no hosts judged. With one, every host not tested.
	if rec := gateReq(t, h, http.MethodGet, "/api/v1/scopes/sc:fin/certificate-readiness", gFinAdmin, ""); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"breakGlass":{`) {
		t.Errorf("readiness, no CA = %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/agencies/ag:FIN/ssh-ca/builtin", gFinAdmin, `{"slot":"active","acknowledgeCustody":true}`); rec.Code != http.StatusCreated {
		t.Fatalf("CA = %d %s", rec.Code, rec.Body)
	}
	rec = gateReq(t, h, http.MethodGet, "/api/v1/scopes/sc:fin/certificate-readiness", gFinAdmin, "")
	if rec.Code != http.StatusOK || strings.Count(rec.Body.String(), `"state":"not_tested"`) != 2 || !strings.Contains(rec.Body.String(), `"allReady":false`) {
		t.Errorf("readiness = %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodGet, "/api/v1/scopes/sc:fin/certificate-readiness", gTaxAdmin, ""); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Errorf("TAX reading FIN's readiness = %d", rec.Code)
	}
}

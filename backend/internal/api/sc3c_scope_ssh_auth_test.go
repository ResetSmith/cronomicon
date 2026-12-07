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

// 2.5.8 SC-23: on a certificate scope a run names a login, never a key: a
// connect-as key in the Run request is refused; without one the run goes on.
func TestSC3_ACertificateScopesRunTakesNoKey(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO scope_hosts (scope_id, host) VALUES ('sc:fin','fin01')`)
	exec(`INSERT INTO jobs (uid,name,source,run_type,scope,command,target_host,enabled,created_at) VALUES
	      ('uid-fin-job','fin-job','cronomicon','bash','fin-hosts','true','fin01',1,'2026-01-01T00:00:00Z')`)
	exec(`INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES ('k-fin', 'fin_key', 'stored', 't', 'ag:FIN')`)
	exec(`UPDATE scopes SET ssh_auth = 'certificate' WHERE id = 'sc:fin'`)
	id := rowID(t, pool, `SELECT rowid FROM jobs WHERE name=?`, "fin-job")
	rec := gateReq(t, h, http.MethodPost, "/api/v1/jobs/"+id+"/run", gFinAdmin, `{"sshCredential":"fin_key"}`)
	if rec.Code != http.StatusUnprocessableEntity || errCode(rec.Body.Bytes()) != "certificate_scope_takes_no_key" {
		t.Errorf("a connect-as key on a certificate scope = %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/jobs/"+id+"/run", gFinAdmin, `{"sshUser":"deploy"}`); rec.Code/100 != 2 {
		t.Errorf("a login on a certificate scope = %d %s", rec.Code, rec.Body)
	}
}

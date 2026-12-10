package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// The review of 2.5.8 (SC7f): what the scope's setup runs and the
// installation's switch do now.
func TestSC7f_SetupRunsAndTheSwitches(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES ('sshCertificatesEnabled', 'true', 't', 't')`)
	exec(`INSERT INTO scope_hosts (scope_id, host) VALUES ('sc:fin', 'fin01')`)
	exec(`INSERT INTO ssh_credentials (id,label,source,owner_agency,public_key,created_by,created_at,last_modified_by,last_modified_at)
	      VALUES ('k-fin','fin_deploy','stored','ag:FIN','ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIP8sZIXJEbEPgFZddGQw9JkdfghnLumCiUaAc7CmzX5l','seed','t','seed','t')`)
	exec(`INSERT INTO ssh_credential_agencies (credential_id, agency_id) VALUES ('k-fin','ag:FIN')`)
	exec(`INSERT INTO runners (id, name, status, capabilities, registered_at, created_at, owner_agency, features, allow_secret_injection)
	      VALUES ('rn-fin', 'fin-agent', 'online', '["bash","ansible"]', 't', 't', 'ag:FIN', '["ssh-certificates"]', 1)`)
	exec(`INSERT INTO runner_cert_grants (runner_id, scope_id, principal, agency_id, granted_by, granted_at) VALUES ('rn-fin', 'sc:fin', 'deploy', 'ag:FIN', 't', 't')`)
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/agencies/ag:FIN/ssh-ca/builtin", gFinAdmin, `{"slot":"active","acknowledgeCustody":true}`); rec.Code != http.StatusCreated {
		t.Fatalf("CA = %d %s", rec.Code, rec.Body)
	}
	readiness := func() map[string]any {
		t.Helper()
		rec := gateReq(t, h, http.MethodGet, "/api/v1/scopes/sc:fin/certificate-readiness", gFinAdmin, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("readiness = %d %s", rec.Code, rec.Body)
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	setupRun := func(id, action, status, cred string) {
		t.Helper()
		exec(`INSERT INTO runs (id, job_name, job_source, run_type, scope, agencies_json, owner_agency, status, triggered_by, trigger_kind, executor, created_at,
		                        setup_action, ssh_user, ssh_credential)
		      VALUES (?, ?, 'cronomicon', 'ansible', 'fin-hosts', '["FIN"]', 'ag:FIN', ?, 't', 'manual', 'runner', 't', ?, 'deploy', NULLIF(?, ''))`,
			id, "cronomicon:setup:"+action, status, action, cred)
	}
	switchTo := func(auth string) (int, string) {
		t.Helper()
		rec := gateReq(t, h, http.MethodPut, "/api/v1/scopes/sc:fin/ssh-auth", gFinAdmin, `{"sshAuth":"`+auth+`"}`)
		return rec.Code, rec.Body.String()
	}

	// Item 1: no switch, either way, while a setup run waits or runs.
	exec(`UPDATE scopes SET ssh_auth = 'certificate' WHERE id = 'sc:fin'`)
	for _, status := range []string{"queued", "running"} {
		exec(`DELETE FROM runs`)
		setupRun("r-retire", "retire", status, "")
		if code, body := switchTo("key"); code != http.StatusConflict || !strings.Contains(body, "setup_run_busy") {
			t.Errorf("to keys with a %s Retire = %d %s", status, code, body)
		}
		exec(`UPDATE scopes SET ssh_auth = 'key' WHERE id = 'sc:fin'`)
		if code, body := switchTo("certificate"); code != http.StatusConflict || !strings.Contains(body, "setup_run_busy") {
			t.Errorf("to certificates with a %s setup run = %d %s", status, code, body)
		}
		exec(`UPDATE scopes SET ssh_auth = 'certificate' WHERE id = 'sc:fin'`)
	}
	exec(`DELETE FROM runs`)
	if code, body := switchTo("key"); code != http.StatusOK {
		t.Errorf("to keys with none = %d %s", code, body)
	}
	exec(`UPDATE scopes SET ssh_auth = 'certificate' WHERE id = 'sc:fin'`)

	// Item 3: the hosts are named with no CA in the slot.
	if r := readiness(); r["certificatesOff"] != false || len(r["hosts"].([]any)) != 1 {
		t.Errorf("readiness with a CA: %v", r)
	}
	var caID string
	if err := pool.QueryRow(`SELECT id FROM agency_ssh_cas WHERE agency_id = 'ag:FIN'`).Scan(&caID); err != nil {
		t.Fatal(err)
	}
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/agencies/ag:FIN/ssh-ca/cas/"+caID+"/emergency-retire", gFinAdmin, `{"confirm":true}`); rec.Code/100 != 2 {
		t.Fatalf("emergency retirement = %d %s", rec.Code, rec.Body)
	}
	if r := readiness(); len(r["hosts"].([]any)) != 1 || r["caFingerprint"] != nil {
		t.Errorf("readiness with no CA: %v", r)
	}
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/agencies/ag:FIN/ssh-ca/builtin", gFinAdmin, `{"slot":"active","acknowledgeCustody":true}`); rec.Code != http.StatusCreated {
		t.Fatalf("a new CA = %d %s", rec.Code, rec.Body)
	}

	// "Answers" row 32: with certificates off, a setup run that logs in with
	// a certificate is refused when started; Prepare new hosts is not.
	exec(`UPDATE settings SET value = 'false' WHERE key = 'sshCertificatesEnabled'`)
	if r := readiness(); r["certificatesOff"] != true {
		t.Errorf("readiness while off: %v", r["certificatesOff"])
	}
	post := func(body string) (int, string) {
		t.Helper()
		rec := gateReq(t, h, http.MethodPost, "/api/v1/scopes/sc:fin/setup-runs", gFinAdmin, body)
		return rec.Code, rec.Body.String()
	}
	for _, body := range []string{`{"action":"prepare","login":"deploy"}`, `{"action":"retire","login":"deploy","retireKeys":["fin_deploy"]}`,
		`{"action":"break_glass","login":"deploy"}`, `{"action":"publish_next","login":"deploy"}`} {
		if code, out := post(body); code != http.StatusConflict || !strings.Contains(out, "ssh_certificates_off") {
			t.Errorf("%s while off = %d %s", body, code, out)
		}
	}
	if code, out := post(`{"action":"prepare_new","login":"deploy","sshCredential":"fin_deploy"}`); strings.Contains(out, "ssh_certificates_off") {
		t.Errorf("Prepare new hosts while off = %d %s", code, out)
	}
	exec(`DELETE FROM runs`)
	exec(`UPDATE settings SET value = 'true' WHERE key = 'sshCertificatesEnabled'`)
	if code, out := post(`{"action":"prepare","login":"deploy"}`); code != http.StatusAccepted {
		t.Errorf("prepare while on = %d %s", code, out)
	}

	// Turning certificates off cancels the certificate setup runs still
	// waiting, and nothing else.
	exec(`DELETE FROM runs`)
	setupRun("w-retire", "retire", "queued", "")
	setupRun("w-prepare", "prepare", "queued", "")
	setupRun("w-bg", "break_glass", "queued", "")
	setupRun("w-prepnew", "prepare_new", "queued", "fin_deploy")
	setupRun("w-running", "prepare", "running", "")
	exec(`INSERT INTO scopes (id, name, source, created_at, owner_agency) VALUES ('sc:fin-keys', 'fin-keys', 'cronomicon', 't', 'ag:FIN')`)
	exec(`INSERT OR IGNORE INTO scope_agencies (scope_id, agency_id) VALUES ('sc:fin-keys', 'ag:FIN')`)
	exec(`INSERT INTO runs (id, job_name, job_source, run_type, scope, agencies_json, owner_agency, status, triggered_by, trigger_kind, executor, created_at,
	                        setup_action, ssh_user, ssh_credential)
	      VALUES ('w-keyscope', 'cronomicon:setup:prepare', 'cronomicon', 'ansible', 'fin-keys', '["FIN"]', 'ag:FIN', 'queued', 't', 'manual', 'runner', 't', 'prepare', 'deploy', 'fin_deploy')`)
	exec(`INSERT INTO runs (id, job_name, job_source, run_type, scope, agencies_json, owner_agency, status, triggered_by, trigger_kind, executor, created_at)
	      VALUES ('w-job', 'deploy', 'cronomicon', 'bash', 'fin-hosts', '["FIN"]', 'ag:FIN', 'queued', 't', 'manual', 'runner', 't')`)
	rec := gateReq(t, h, http.MethodPut, "/api/v1/settings/general", gRoot, `{"sshCertificatesEnabled":false}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"cancelledSetupRuns":3`) {
		t.Fatalf("turning off = %d %s", rec.Code, rec.Body)
	}
	want := map[string]string{"w-retire": "killed", "w-prepare": "killed", "w-bg": "killed", "w-prepnew": "queued", "w-running": "running", "w-keyscope": "queued", "w-job": "queued"}
	for id, st := range want {
		var got string
		_ = pool.QueryRow(`SELECT status FROM runs WHERE id = ?`, id).Scan(&got)
		if got != st {
			t.Errorf("%s: %s, want %s", id, got, st)
		}
	}
	var reason, by string
	_ = pool.QueryRow(`SELECT COALESCE(queued_reason, ''), COALESCE(killed_by, '') FROM runs WHERE id = 'w-retire'`).Scan(&reason, &by)
	if !strings.Contains(reason, "SSH certificates were turned off") || by != "root-admins@example.com" {
		t.Errorf("the cancelled run: reason %q, by %q", reason, by)
	}
	// Off again cancels nothing more, and says nothing.
	rec = gateReq(t, h, http.MethodPut, "/api/v1/settings/general", gRoot, `{"sshCertificatesEnabled":false}`)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "cancelledSetupRuns") {
		t.Errorf("off when off = %d %s", rec.Code, rec.Body)
	}
}

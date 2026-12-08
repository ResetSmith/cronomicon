package api_test

import (
	"net/http"
	"strings"
	"testing"
)

// 2.5.8 SC5 (SC-19, SC-20): a scope's setup runs. How the run connects
// follows where the scope stands; one at a time; an Ansible agent needed;
// Retire's preconditions.
func TestSC5_SetupRuns(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES ('sshCertificatesEnabled', 'true', 't', 't')`)
	exec(`INSERT INTO scope_hosts (scope_id, host) VALUES ('sc:fin', 'fin01'), ('sc:fin', 'fin02')`)
	exec(`INSERT INTO ssh_credentials (id,label,source,owner_agency,public_key,created_by,created_at,last_modified_by,last_modified_at)
	      VALUES ('k-fin','fin_deploy','stored','ag:FIN','ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIP8sZIXJEbEPgFZddGQw9JkdfghnLumCiUaAc7CmzX5l','seed','t','seed','t')`)
	exec(`INSERT INTO ssh_credential_agencies (credential_id, agency_id) VALUES ('k-fin','ag:FIN')`)
	path := "/api/v1/scopes/sc:fin/setup-runs"
	post := func(g, body string) (int, string) {
		t.Helper()
		rec := gateReq(t, h, http.MethodPost, path, g, body)
		return rec.Code, rec.Body.String()
	}
	if code, _ := post(gTaxAdmin, `{"action":"prepare","login":"deploy","sshCredential":"fin_deploy"}`); code != http.StatusForbidden && code != http.StatusNotFound {
		t.Errorf("TAX's administrator = %d", code)
	}
	if code, body := post(gFinAdmin, `{"action":"prepare","login":"deploy","sshCredential":"fin_deploy"}`); code != http.StatusConflict || !strings.Contains(body, "no_ssh_issuer") {
		t.Errorf("no CA = %d %s", code, body)
	}
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/agencies/ag:FIN/ssh-ca/builtin", gFinAdmin, `{"slot":"active","acknowledgeCustody":true}`); rec.Code != http.StatusCreated {
		t.Fatalf("CA = %d %s", rec.Code, rec.Body)
	}
	for name, c := range map[string]struct{ body, code string }{
		"no key on a key scope":   {`{"action":"prepare","login":"deploy"}`, "validation_failed"},
		"Retire on a key scope":   {`{"action":"retire","login":"deploy","retireKeys":["fin_deploy"]}`, "scope_not_certificate"},
		"a key not the agency's":  {`{"action":"prepare","login":"deploy","sshCredential":"tax_key"}`, "validation_failed"},
		"no Ansible agent":        {`{"action":"prepare","login":"deploy","sshCredential":"fin_deploy"}`, "no_ansible_runner"},
	} {
		if code, body := post(gFinAdmin, c.body); code < 400 || !strings.Contains(body, c.code) {
			t.Errorf("%s = %d %s", name, code, body)
		}
	}
	exec(`INSERT INTO runners (id, name, status, capabilities, registered_at, created_at, owner_agency) VALUES ('rn-fin', 'fin-agent', 'online', '["bash","ansible"]', 't', 't', 'ag:FIN')`)
	code, body := post(gFinAdmin, `{"action":"prepare","login":"deploy","sshCredential":"fin_deploy","principalsFiles":true}`)
	if code != http.StatusAccepted || !strings.Contains(body, `"traceId":`) {
		t.Fatalf("prepare = %d %s", code, body)
	}
	var action, job, user, cred, kind string
	if err := pool.QueryRow(`SELECT setup_action, job_name, ssh_user, ssh_credential, trigger_kind FROM runs WHERE setup_action IS NOT NULL`).
		Scan(&action, &job, &user, &cred, &kind); err != nil {
		t.Fatal(err)
	}
	if action != "prepare" || job != "cronomicon:setup:prepare" || user != "deploy" || cred != "fin_deploy" || kind != "manual" {
		t.Errorf("the run: %s %s %s %s %s", action, job, user, cred, kind)
	}
	if code, body := post(gFinAdmin, `{"action":"prepare","login":"deploy","sshCredential":"fin_deploy"}`); code != http.StatusConflict || !strings.Contains(body, "setup_run_busy") {
		t.Errorf("a second = %d %s", code, body)
	}
	// History filters it.
	if rec := gateReq(t, h, http.MethodGet, "/api/v1/runs?triggerKind=setup", gFinAdmin, ""); !strings.Contains(rec.Body.String(), `"setupAction":"prepare"`) {
		t.Errorf("History setup = %s", rec.Body)
	}
	if rec := gateReq(t, h, http.MethodGet, "/api/v1/runs?triggerKind=manual", gFinAdmin, ""); strings.Contains(rec.Body.String(), `"setupAction"`) {
		t.Errorf("History manual = %s", rec.Body)
	}

	// After the switch: a login a grant covers, no key; Retire needs every
	// host ready and the break-glass key present.
	exec(`UPDATE runs SET status = 'success' WHERE setup_action IS NOT NULL`)
	exec(`UPDATE scopes SET ssh_auth = 'certificate' WHERE id = 'sc:fin'`)
	if code, body := post(gFinAdmin, `{"action":"prepare","login":"deploy","sshCredential":"fin_deploy"}`); code != http.StatusUnprocessableEntity || !strings.Contains(body, "validation_failed") {
		t.Errorf("a key after the switch = %d %s", code, body)
	}
	if code, body := post(gFinAdmin, `{"action":"prepare","login":"deploy"}`); code != http.StatusUnprocessableEntity || !strings.Contains(body, "login_not_granted") {
		t.Errorf("no grant = %d %s", code, body)
	}
	exec(`INSERT INTO runner_cert_grants (runner_id, scope_id, principal, agency_id, granted_by, granted_at) VALUES ('rn-fin', 'sc:fin', 'deploy', 'ag:FIN', 't', 't')`)
	if code, body := post(gFinAdmin, `{"action":"retire","login":"deploy","retireKeys":["fin_deploy"]}`); code != http.StatusConflict || !strings.Contains(body, "hosts_not_ready") {
		t.Errorf("Retire before ready = %d %s", code, body)
	}
	exec(`INSERT INTO scope_readiness (scope_id, host, ca_fingerprint, state, at)
	      SELECT 'sc:fin', h.host, c.fingerprint, 'ready', 't' FROM scope_hosts h, agency_ssh_cas c WHERE h.scope_id = 'sc:fin' AND c.agency_id = 'ag:FIN'`)
	if code, body := post(gFinAdmin, `{"action":"retire","login":"deploy","retireKeys":["fin_deploy"]}`); code != http.StatusConflict || !strings.Contains(body, "break_glass_not_present") {
		t.Errorf("Retire with no break-glass = %d %s", code, body)
	}
	// Prepare new hosts: only the hosts not ready, with a key.
	exec(`UPDATE scope_readiness SET state = 'does_not_trust' WHERE host = 'fin02'`)
	code, body = post(gFinAdmin, `{"action":"prepare_new","login":"deploy","sshCredential":"fin_deploy"}`)
	if code != http.StatusAccepted || !strings.Contains(body, `"hosts":["fin02"]`) {
		t.Errorf("prepare new = %d %s", code, body)
	}
}

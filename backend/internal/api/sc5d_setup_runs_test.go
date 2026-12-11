package api_test

import (
	"net/http"
	"strings"
	"testing"
	"time"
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
		"no key on a key scope":  {`{"action":"prepare","login":"deploy"}`, "validation_failed"},
		"Retire on a key scope":  {`{"action":"retire","login":"deploy","retireKeys":["fin_deploy"]}`, "scope_not_certificate"},
		"a key not the agency's": {`{"action":"prepare","login":"deploy","sshCredential":"tax_key"}`, "validation_failed"},
		"no Ansible agent":       {`{"action":"prepare","login":"deploy","sshCredential":"fin_deploy"}`, "no_ansible_runner"},
	} {
		if code, body := post(gFinAdmin, c.body); code < 400 || !strings.Contains(body, c.code) {
			t.Errorf("%s = %d %s", name, code, body)
		}
	}
	// An agent on its own inventory cannot take a setup run (its manifest
	// refuses a run's login there): it is not counted (the review of SC5e).
	exec(`INSERT INTO runners (id, name, status, capabilities, registered_at, created_at, owner_agency, inventory) VALUES ('rn-fin-local', 'fin-local', 'online', '["bash","ansible"]', 't', 't', 'ag:FIN', 'local')`)
	if code, body := post(gFinAdmin, `{"action":"prepare","login":"deploy","sshCredential":"fin_deploy"}`); code < 400 || !strings.Contains(body, "no_ansible_runner") {
		t.Errorf("only a local-inventory agent = %d %s", code, body)
	}
	exec(`INSERT INTO runners (id, name, status, capabilities, registered_at, created_at, owner_agency) VALUES ('rn-fin', 'fin-agent', 'online', '["bash","ansible"]', 't', 't', 'ag:FIN')`)
	// A keyed setup run delivers its key: the runner that takes it accepts
	// secrets, as the claim asks (the route asks the claim's question first,
	// the review of 2.5.8, item 6).
	if code, body := post(gFinAdmin, `{"action":"prepare","login":"deploy","sshCredential":"fin_deploy"}`); code != http.StatusUnprocessableEntity || !strings.Contains(body, "no_runner_for_setup_run") {
		t.Errorf("an agent that does not accept secrets = %d %s", code, body)
	}
	exec(`UPDATE runners SET allow_secret_injection = 1 WHERE id = 'rn-fin'`)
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
	// The grant is on an agent that does not declare certificates: no runner
	// could take the run (the review of 2.5.8, item 6).
	if code, body := post(gFinAdmin, `{"action":"prepare","login":"deploy"}`); code != http.StatusUnprocessableEntity || !strings.Contains(body, "no_runner_for_setup_run") {
		t.Errorf("a grant on an agent without the feature = %d %s", code, body)
	}
	exec(`UPDATE runners SET features = '["ssh-certificates"]' WHERE id = 'rn-fin'`)
	if code, body := post(gFinAdmin, `{"action":"retire","login":"deploy","retireKeys":["fin_deploy"]}`); code != http.StatusConflict || !strings.Contains(body, "hosts_not_ready") {
		t.Errorf("Retire before ready = %d %s", code, body)
	}
	exec(`INSERT INTO scope_readiness (scope_id, host, ca_fingerprint, state, at)
	      SELECT 'sc:fin', h.host, c.fingerprint, 'ready', 't' FROM scope_hosts h, agency_ssh_cas c WHERE h.scope_id = 'sc:fin' AND c.agency_id = 'ag:FIN'`)
	if code, body := post(gFinAdmin, `{"action":"retire","login":"deploy","retireKeys":["fin_deploy"]}`); code != http.StatusConflict || !strings.Contains(body, "break_glass_not_present") {
		t.Errorf("Retire with no break-glass = %d %s", code, body)
	}
	// The review of SC5, finding 9: a Retire through the route. The
	// break-glass key is never a key to retire; a host another key scope of
	// the agency reaches (by its address) is skipped; the hosts are frozen.
	exec(`INSERT INTO ssh_credentials (id,label,source,owner_agency,public_key,created_by,created_at,last_modified_by,last_modified_at)
	      VALUES ('k-bg','fin_bg','stored','ag:FIN','ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAINRKljGbEvb7/wzKtp7WOkbHwuE0HewOS2yv3RxbUF9h','seed','t','seed','t')`)
	exec(`INSERT INTO ssh_credential_agencies (credential_id, agency_id) VALUES ('k-bg','ag:FIN')`)
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/scopes/sc:fin/break-glass", gFinAdmin, `{"publicKey":"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAINRKljGbEvb7/wzKtp7WOkbHwuE0HewOS2yv3RxbUF9h"}`); rec.Code != http.StatusOK {
		t.Fatalf("break-glass = %d %s", rec.Code, rec.Body)
	}
	exec(`INSERT INTO scope_host_readings (scope_id, host, kind, subject, state, at)
	      SELECT 'sc:fin', h.host, 'break_glass', b.fingerprint, 'present', 't' FROM scope_hosts h, scope_break_glass b WHERE h.scope_id = 'sc:fin' AND b.scope_id = 'sc:fin'`)
	if code, body := post(gFinAdmin, `{"action":"retire","login":"deploy","retireKeys":["fin_bg"]}`); code != http.StatusUnprocessableEntity || !strings.Contains(body, "never removes the break-glass key") {
		t.Errorf("retiring the break-glass key = %d %s", code, body)
	}
	exec(`INSERT INTO ssh_hosts (id, hostname, address, port, username, scope_id, owner_agency, created_at) VALUES ('h-fin01', 'fin01', '10.9.9.1', 22, 'u', 'sc:fin', 'ag:FIN', 't')`)
	exec(`INSERT INTO scopes (id, name, source, created_at, owner_agency) VALUES ('sc:fin-keys', 'fin-keys', 'cronomicon', 't', 'ag:FIN')`)
	exec(`INSERT OR IGNORE INTO scope_agencies (scope_id, agency_id) VALUES ('sc:fin-keys', 'ag:FIN')`)
	exec(`INSERT INTO scope_hosts (scope_id, host) VALUES ('sc:fin-keys', 'other01')`)
	exec(`INSERT INTO ssh_hosts (id, hostname, address, port, username, scope_id, owner_agency, created_at) VALUES ('h-other01', 'other01', '10.9.9.1', 22, 'u', 'sc:fin-keys', 'ag:FIN', 't')`)
	code, body = post(gFinAdmin, `{"action":"retire","login":"deploy","retireKeys":["fin_deploy"]}`)
	if code != http.StatusAccepted || !strings.Contains(body, `"hosts":["fin02"]`) || !strings.Contains(body, "still used by another scope: fin-keys") {
		t.Fatalf("Retire = %d %s", code, body)
	}
	var ov string
	_ = pool.QueryRow(`SELECT override_json FROM runs WHERE setup_action = 'retire'`).Scan(&ov)
	if !strings.Contains(ov, `"hosts":["fin02"]`) || !strings.Contains(ov, `"credentialLabel":"fin_deploy"`) ||
		strings.Contains(ov, "notRevoked") || !strings.Contains(ov, `"scopeId":"sc:fin"`) {
		t.Errorf("override %s", ov)
	}
	exec(`UPDATE runs SET status = 'success' WHERE setup_action IS NOT NULL`)
	// The review of 2.5.8, item 5: a key still shared with TAX (from before
	// 2.3.0) is one FIN's administrator could not revoke (POST …/revoke): the
	// Retire still takes its line off the scope's hosts, and keeps the key.
	exec(`INSERT INTO ssh_credential_agencies (credential_id, agency_id) VALUES ('k-fin','ag:TAX')`)
	if code, body := post(gFinAdmin, `{"action":"retire","login":"deploy","retireKeys":["fin_deploy"]}`); code != http.StatusAccepted {
		t.Fatalf("Retire of a shared key = %d %s", code, body)
	}
	ov = ""
	_ = pool.QueryRow(`SELECT override_json FROM runs WHERE setup_action = 'retire' AND status = 'queued'`).Scan(&ov)
	if !strings.Contains(ov, `"notRevoked":`) {
		t.Errorf("a shared key's Retire: override %s", ov)
	}
	exec(`DELETE FROM ssh_credential_agencies WHERE credential_id = 'k-fin' AND agency_id = 'ag:TAX'`)
	exec(`UPDATE runs SET status = 'success' WHERE setup_action IS NOT NULL`)
	// A freeze stops a setup run (OriginSetup, judged with the scope's agency).
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/settings/freeze", gRoot, `{"on":true,"reason":"change freeze"}`); rec.Code/100 != 2 {
		t.Fatalf("freeze = %d %s", rec.Code, rec.Body)
	}
	if code, body := post(gFinAdmin, `{"action":"prepare","login":"deploy"}`); code != http.StatusConflict || !strings.Contains(body, "suppressed_by_calendar") ||
		!strings.Contains(body, `"overridable":false`) || !strings.Contains(body, `"kind":"installation"`) {
		t.Errorf("under a freeze = %d %s", code, body)
	}
	// 2.5.9 FO-3: a setup run may be started through a freeze by someone who
	// could lift it. The installation freeze is the installation's: FIN's
	// administrator may not; a global administrator may, recorded.
	if code, body := post(gFinAdmin, `{"action":"prepare","login":"deploy","freezeOverride":{"reason":"rebuilt host"}}`); code != http.StatusForbidden ||
		!strings.Contains(body, "freeze_override_not_allowed") {
		t.Errorf("FIN's administrator overriding the installation freeze = %d %s", code, body)
	}
	if code, body := post(gRoot, `{"action":"prepare","login":"deploy","freezeOverride":{"reason":"rebuilt host"}}`); code != http.StatusAccepted {
		t.Fatalf("a global administrator's setup run through the freeze = %d %s", code, body)
	}
	var fo string
	_ = pool.QueryRow(`SELECT COALESCE(freeze_override, '') FROM runs WHERE setup_action = 'prepare' AND status = 'queued'`).Scan(&fo)
	var foLogged int
	_ = pool.QueryRow(`SELECT COUNT(*) FROM change_log WHERE category = 'Runs' AND action = 'Started during a freeze' AND agency_id = 'ag:FIN'`).Scan(&foLogged)
	if !strings.Contains(fo, "rebuilt host") || !strings.Contains(fo, `"kind":"installation"`) || foLogged != 1 {
		t.Errorf("the setup run's override: %s, change log %d", fo, foLogged)
	}
	exec(`UPDATE runs SET status = 'success' WHERE setup_action IS NOT NULL`)
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/settings/freeze", gRoot, `{"on":false}`); rec.Code/100 != 2 {
		t.Fatalf("lift = %d %s", rec.Code, rec.Body)
	}
	// FIN's own freeze calendar: FIN's administrator (configureApp and Manage
	// freezes on FIN, one grant) may.
	exec(`INSERT INTO calendars (source, name, global, record_suppressed, created_at, owner_agency, uid) VALUES ('cronomicon', 'fin-freeze', 1, 0, 't', 'ag:FIN', 'uid-ffz')`)
	exec(`INSERT INTO calendar_days (calendar_owner, calendar_source, calendar_name, day, label) VALUES ('ag:FIN', 'cronomicon', 'fin-freeze', ?, 'audit')`,
		time.Now().UTC().Format("2006-01-02"))
	if code, body := post(gFinAdmin, `{"action":"prepare","login":"deploy","freezeOverride":{"reason":"leaked key"}}`); code != http.StatusAccepted {
		t.Errorf("FIN's administrator through FIN's freeze = %d %s", code, body)
	}
	exec(`UPDATE runs SET status = 'success' WHERE setup_action IS NOT NULL`)
	exec(`DELETE FROM calendar_days WHERE calendar_name = 'fin-freeze'`)
	// The agency's own cap counts against the scope's agency, never the
	// administration (GateRequest.Agency).
	exec(`UPDATE agencies SET max_concurrent = 1 WHERE id = 'ag:FIN'`)
	exec(`INSERT INTO runs (id, job_name, run_type, scope, status, triggered_by, trigger_kind, executor, agencies_json, owner_agency, created_at)
	      VALUES ('busy-fin', 'x', 'bash', 'other', 'running', 't', 'manual', 'runner', '["FIN"]', 'ag:FIN', 't')`)
	if code, body := post(gFinAdmin, `{"action":"prepare","login":"deploy"}`); code != http.StatusConflict || !strings.Contains(body, "concurrency_cap") {
		t.Errorf("at FIN's cap = %d %s", code, body)
	}
	exec(`UPDATE agencies SET max_concurrent = NULL WHERE id = 'ag:FIN'`)
	exec(`UPDATE runs SET status = 'success' WHERE id = 'busy-fin'`)

	// Prepare new hosts: only the hosts not ready, with a key.
	exec(`UPDATE scope_readiness SET state = 'does_not_trust' WHERE host = 'fin02'`)
	code, body = post(gFinAdmin, `{"action":"prepare_new","login":"deploy","sshCredential":"fin_deploy"}`)
	if code != http.StatusAccepted || !strings.Contains(body, `"hosts":["fin02"]`) {
		t.Errorf("prepare new = %d %s", code, body)
	}
}

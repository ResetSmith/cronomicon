package api_test

import (
	"encoding/json"
	"time"

	"github.com/ResetSmith/cronomicon/internal/execspec"
	"net/http"
	"strings"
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
	rec = gateReq(t, h, http.MethodPost, "/api/v1/jobs/"+id+"/run", gFinAdmin, `{"references":[{"kind":"key","name":"fin_key"}]}`)
	if rec.Code != http.StatusUnprocessableEntity || errCode(rec.Body.Bytes()) != "certificate_scope_takes_no_key" {
		t.Errorf("a per-run key reference on a certificate scope = %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/jobs/"+id+"/run", gFinAdmin, `{"sshUser":"deploy"}`); rec.Code/100 != 2 {
		t.Errorf("a login on a certificate scope = %d %s", rec.Code, rec.Body)
	}
}

// The review of SC3c: the switch's 422 bodies name the hosts and runners
// (finding 7), the switch passes over HTTP, a write that leaves a certificate
// scope where it is answers 200 (finding 1), and a move is refused as
// certificate_scope_fixed before any repair reason is asked (finding 4).
func TestSC3_TheScopeSwitchOverHTTP(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES ('sshCertificatesEnabled', 'true', 't', 't')`)
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/agencies/ag:FIN/ssh-ca/builtin", gFinAdmin, `{"slot":"active","acknowledgeCustody":true}`); rec.Code != http.StatusCreated {
		t.Fatalf("FIN's CA = %d %s", rec.Code, rec.Body)
	}
	exec(`INSERT INTO scope_hosts (scope_id, host) VALUES ('sc:fin', 'fin01'), ('sc:fin', 'fin02')`)
	exec(`INSERT INTO ssh_hosts (id, hostname, port, username, via, scope_id, owner_agency, created_at) VALUES ('h-fin02', 'fin02', 22, 'u', 'jump', 'sc:fin', 'ag:FIN', 't')`)
	path := "/api/v1/scopes/sc:fin/ssh-auth"
	rec := gateReq(t, h, http.MethodPut, path, gFinAdmin, `{"sshAuth":"certificate"}`)
	if rec.Code != http.StatusUnprocessableEntity || errCode(rec.Body.Bytes()) != "bastion_host_needs_key" || !strings.Contains(rec.Body.String(), `"hosts":["fin02"]`) {
		t.Fatalf("a host behind a bastion = %d %s", rec.Code, rec.Body)
	}
	exec(`UPDATE ssh_hosts SET via = NULL WHERE id = 'h-fin02'`)
	// SC-19: the hosts not tested yet are named.
	rec = gateReq(t, h, http.MethodPut, path, gFinAdmin, `{"sshAuth":"certificate"}`)
	if rec.Code != http.StatusUnprocessableEntity || errCode(rec.Body.Bytes()) != "hosts_not_ready" || !strings.Contains(rec.Body.String(), `"host":"fin02"`) {
		t.Fatalf("hosts not ready = %d %s", rec.Code, rec.Body)
	}
	exec(`INSERT INTO scope_readiness (scope_id, host, ca_fingerprint, state, at)
	      SELECT 'sc:fin', h.host, c.fingerprint, 'ready', 't' FROM scope_hosts h, agency_ssh_cas c WHERE h.scope_id = 'sc:fin' AND c.agency_id = 'ag:FIN'`)
	exec(`INSERT INTO runners (id, name, status, registered_at, created_at, owner_agency) VALUES ('rn-fin', 'fin-agent', 'online', 't', 't', 'ag:FIN')`)
	exec(`INSERT INTO scope_runners (scope_id, runner_id, runner_name, bound_at) VALUES ('sc:fin', 'rn-fin', 'fin-agent', 't')`)
	rec = gateReq(t, h, http.MethodPut, path, gFinAdmin, `{"sshAuth":"certificate"}`)
	if rec.Code != http.StatusUnprocessableEntity || errCode(rec.Body.Bytes()) != "bound_runner_without_grant" || !strings.Contains(rec.Body.String(), `"runners":["fin-agent"]`) {
		t.Fatalf("an ungranted bound runner = %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/runners/rn-fin/cert-grants", gFinAdmin, `{"grants":[{"scopeId":"sc:fin","principal":"deploy"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("grant = %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodPut, path, gFinAdmin, `{"sshAuth":"certificate"}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"sshAuth":"certificate"`) {
		t.Fatalf("the switch = %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/scopes/sc:fin/agency", gRoot, `{"agencyId":"ag:FIN"}`); rec.Code != http.StatusOK {
		t.Errorf("to its own agency = %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/scopes/sc:fin/agency", gRoot, `{"agencyId":"ag:TAX"}`); rec.Code != http.StatusConflict || errCode(rec.Body.Bytes()) != "certificate_scope_fixed" {
		t.Errorf("a move = %d %s", rec.Code, rec.Body)
	}
}

// The review of SC3g, finding 1: a waiting run of a certificate scope says why
// when it is read, and a stored certificate reason is asked again rather than
// trusted (the installation's switch and a grant move both ways).
func TestSC3_ACertificateRunsWaitIsReadAgain(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`UPDATE scopes SET ssh_auth = 'certificate' WHERE id = 'sc:fin'`)
	exec(`INSERT INTO runners (id, name, status, capabilities, features, registered_at, created_at, last_seen_at, owner_agency)
	      VALUES ('rn-fin', 'fin-agent', 'online', '["bash"]', '["ssh-certificates"]', 't', 't', ?, 'ag:FIN')`,
		time.Now().UTC().Format(time.RFC3339))
	exec(`INSERT INTO runs (id, job_name, job_source, run_type, scope, agencies_json, status, triggered_by, trigger_kind, executor, created_at)
	      VALUES ('run-cert', 'fin-job', 'cronomicon', 'bash', 'fin-hosts', '["FIN"]', 'queued', 'seed', 'manual', 'runner', 't')`)
	exec(`INSERT OR IGNORE INTO run_agencies (run_id, agency) VALUES ('run-cert', 'FIN')`)
	reason := func() string {
		t.Helper()
		rec := gateReq(t, h, http.MethodGet, "/api/v1/runs/run-cert", gRoot, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET run = %d %s", rec.Code, rec.Body)
		}
		var run struct {
			StatusReason string `json:"statusReason"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &run)
		return run.StatusReason
	}
	if got := reason(); !strings.Contains(got, "SSH certificates are off") {
		t.Errorf("certificates off (absent): %q", got)
	}
	exec(`INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES ('sshCertificatesEnabled', 'true', 't', 't')`)
	if got := reason(); !strings.Contains(got, "holds a certificate grant") {
		t.Errorf("on, no grant: %q", got)
	}
	exec(`INSERT INTO runner_cert_grants (runner_id, scope_id, principal, agency_id, granted_by, granted_at) VALUES ('rn-fin', 'sc:fin', 'deploy', 'ag:FIN', 't', 't')`)
	// A reason stamped while it was off is stale now: not shown.
	exec(`UPDATE runs SET queued_reason = ? WHERE id = 'run-cert'`, execspec.ReasonCertificatesOff)
	if got := reason(); strings.Contains(got, "certificates are off") || strings.Contains(got, "certificate grant") {
		t.Errorf("a stale stored reason, now claimable: %q", got)
	}
	// The job row's queuedReason is asked again too (the review of SC3h,
	// finding 8): stale now, then true again once certificates are off.
	exec(`INSERT INTO jobs (name, source, run_type, scope, enabled, created_at) VALUES ('fin-job', 'cronomicon', 'bash', 'fin-hosts', 1, 't')`)
	job := rowID(t, pool, `SELECT rowid FROM jobs WHERE name = 'fin-job'`)
	jobReason := func() string {
		t.Helper()
		rec := gateReq(t, h, http.MethodGet, "/api/v1/jobs/"+job, gRoot, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET job = %d %s", rec.Code, rec.Body)
		}
		var row struct {
			QueuedReason *string `json:"queuedReason"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &row)
		if row.QueuedReason == nil {
			return ""
		}
		return *row.QueuedReason
	}
	if got := jobReason(); got != "" {
		t.Errorf("job row, a stale stored reason: %q", got)
	}
	exec(`DELETE FROM settings WHERE key = 'sshCertificatesEnabled'`)
	if got := jobReason(); got != execspec.ReasonCertificatesOff {
		t.Errorf("job row, certificates off: %q", got)
	}
}

package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// 2.5.9 FOa (SC7f's review, carried): a runner whose stored source addresses
// do not parse is not a 500 on its grants panel. The answer says the list is
// unreadable, with no addresses (never read as "none"), signing stays
// refused, and a PUT replaces the list.
func TestFOa_UnreadableSourceAddressesAreShownAndReplaced(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO runners (id, name, status, registered_at, created_at, owner_agency) VALUES ('rn-fin', 'fin-agent', 'online', 't', 't', 'ag:FIN')`)
	const base = "/api/v1/runners/rn-fin"
	for _, bad := range []string{`'["10.0.0.1/32"'`, `'null'`} {
		exec(`UPDATE runners SET cert_source_addresses = ` + bad + ` WHERE id = 'rn-fin'`)
		rec := gateReq(t, h, http.MethodGet, base+"/cert-grants", gFinAdmin, "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"certSourceAddressesUnreadable":true`) ||
			!strings.Contains(rec.Body.String(), `"certSourceAddresses":[]`) {
			t.Fatalf("%s: GET = %d %s", bad, rec.Code, rec.Body)
		}
	}
	rec := gateReq(t, h, http.MethodPut, base+"/cert-source-addresses", gFinAdmin, `{"addresses":["10.0.0.0/8"]}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"certSourceAddresses":["10.0.0.0/8"]`) ||
		strings.Contains(rec.Body.String(), "Unreadable") {
		t.Fatalf("the repair = %d %s", rec.Code, rec.Body)
	}
}

// The review of 2.5.8, item 16: the scope list says, per row, whether the
// caller may change its operator overlays (its SSH certificates and setup
// runs among them), so the panel is not offered to someone who reads another
// agency's scope and administers only their own. A Git scope's canEdit is
// false for its definition; canConfigure is not.
func TestFOa_ScopeRowsSayWhoMayConfigureThem(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`UPDATE scopes SET source = 'git' WHERE id = 'sc:fin'`)
	rec := gateReq(t, h, http.MethodGet, "/api/v1/scopes", gMixed, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	var rows []struct {
		ID           string `json:"id"`
		CanEdit      bool   `json:"canEdit"`
		CanConfigure *bool  `json:"canConfigure"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, r := range rows {
		if r.CanConfigure == nil {
			t.Errorf("%s: no canConfigure", r.ID)
			continue
		}
		seen[r.ID] = true
		switch r.ID {
		case "sc:fin":
			if !*r.CanConfigure || r.CanEdit {
				t.Errorf("FIN's Git scope: canConfigure %v canEdit %v", *r.CanConfigure, r.CanEdit)
			}
		case "sc:tax":
			if *r.CanConfigure {
				t.Errorf("TAX's scope is configurable by FIN's administrator")
			}
		}
	}
	if !seen["sc:fin"] || !seen["sc:tax"] {
		t.Fatalf("rows %s", rec.Body)
	}
}

// Item 11 through stopRun: a running setup run stopped by revoking the key it
// was handed (RK-14's stopRuns; the one route that stops a running setup run,
// which has no job to Stop) notes the hosts it had not reported for.
func TestFOa_ASetupRunStoppedByARevokeNotesItsHosts(t *testing.T) {
	hp, pool := gateServerSeeded(t, nil, func(exec func(string, ...any)) {
		ts := "2026-12-10T00:00:00Z"
		exec(`INSERT INTO ssh_credentials (id, label, source, created_by, created_at, last_modified_by, last_modified_at, owner_agency)
		      VALUES ('k-run', 'runkey', 'stored', 'seed', ?, 'seed', ?, 'ag:FIN')`, ts, ts)
		exec(`INSERT INTO ssh_credential_agencies (credential_id, agency_id) VALUES ('k-run', 'ag:FIN')`)
		exec(`INSERT INTO runs (id, job_name, job_source, run_type, scope, status, executor, triggered_by, trigger_kind, started_at, created_at,
		                        agencies_json, setup_action, ssh_user, ssh_credential, override_json)
		      VALUES ('setup-live', 'cronomicon:setup:prepare', 'cronomicon', 'ansible', 'fin-hosts', 'running', 'runner', 'ops', 'manual', ?, ?,
		              '["FIN"]', 'prepare', 'deploy', 'runkey', '{"hosts":["fin01"],"setup":{"scopeId":"sc:fin"}}')`, ts, ts)
		exec(`UPDATE runs SET owner_agency = 'ag:FIN' WHERE id = 'setup-live'`)
		exec(`INSERT INTO secret_uses (at, trace_id, kind, row_id, owner_agency, via, ref_name, scope)
		      VALUES (?, 'setup-live', 'key', 'k-run', 'ag:FIN', 'binding', 'runkey', 'fin-hosts')`, ts)
	})
	if rec := gateReq(t, hp, http.MethodPost, "/api/v1/ssh/credentials/k-run/revoke", gFinAdmin, `{"stopRuns":true}`); rec.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s", rec.Code, rec.Body.String())
	}
	var status, note string
	_ = pool.QueryRow(`SELECT status FROM runs WHERE id = 'setup-live'`).Scan(&status)
	_ = pool.QueryRow(`SELECT state FROM scope_host_readings WHERE scope_id = 'sc:fin' AND host = 'fin01' AND kind = 'note' AND subject = 'setup_unreported'`).Scan(&note)
	if status != "killed" || note != "present" {
		t.Errorf("status %q, note %q", status, note)
	}
}

// 2.5.9 FOa: a setup run has no job, so the job's Stop never reached it, and a
// waiting one held its scope's one setup slot with no way to clear it. It is
// stopped from its scope, by whoever may start one there; the readiness
// answer names the run that holds the slot. A run that is not the scope's
// setup run is 404, an ended one 409.
func TestFOa_ASetupRunIsStoppedFromItsScope(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO scope_hosts (scope_id, host) VALUES ('sc:fin', 'fin01')`)
	ins := func(id, status, started, override string) {
		exec(`INSERT INTO runs (id, job_name, job_source, run_type, scope, status, executor, triggered_by, trigger_kind, created_at,
		                        started_at, agencies_json, setup_action, ssh_user, override_json)
		      VALUES (?, 'cronomicon:setup:prepare', 'cronomicon', 'ansible', 'fin-hosts', ?, 'runner', 'ops', 'manual', '2026-12-10T00:00:00Z',
		              NULLIF(?, ''), '["FIN"]', 'prepare', 'deploy', ?)`, id, status, started, override)
		exec(`UPDATE runs SET owner_agency = 'ag:FIN' WHERE id = ?`, id)
	}
	stop := func(g, scope, id string) (int, string) {
		rec := gateReq(t, h, http.MethodPost, "/api/v1/scopes/"+scope+"/setup-runs/"+id+"/stop", g, "")
		return rec.Code, rec.Body.String()
	}
	readiness := func() string {
		return gateReq(t, h, http.MethodGet, "/api/v1/scopes/sc:fin/certificate-readiness", gFinAdmin, "").Body.String()
	}

	ins("setup-q", "queued", "", `{"hosts":["fin01"],"setup":{"scopeId":"sc:fin"}}`)
	if body := readiness(); !strings.Contains(body, `"activeSetupRun":{"traceId":"setup-q"`) || !strings.Contains(body, `"status":"queued"`) {
		t.Errorf("readiness does not name the waiting run: %s", body)
	}
	if code, _ := stop(gTaxAdmin, "sc:fin", "setup-q"); code != http.StatusForbidden && code != http.StatusNotFound {
		t.Errorf("TAX's administrator stopping FIN's setup run = %d", code)
	}
	if code, _ := stop(gFinViewer, "sc:fin", "setup-q"); code != http.StatusForbidden && code != http.StatusNotFound {
		t.Errorf("FIN's viewer = %d", code)
	}
	if code, _ := stop(gFinAdmin, "sc:tax", "setup-q"); code != http.StatusForbidden && code != http.StatusNotFound {
		t.Errorf("through another scope = %d", code)
	}
	if code, body := stop(gFinAdmin, "sc:fin", "setup-q"); code != http.StatusOK || !strings.Contains(body, `"wasRunning":false`) {
		t.Fatalf("stop the waiting run = %d %s", code, body)
	}
	var status, killedBy string
	_ = pool.QueryRow(`SELECT status, COALESCE(killed_by, '') FROM runs WHERE id = 'setup-q'`).Scan(&status, &killedBy)
	if status != "killed" || killedBy == "" {
		t.Errorf("status %s killed_by %q", status, killedBy)
	}
	if body := readiness(); strings.Contains(body, "activeSetupRun") {
		t.Errorf("the slot is still held: %s", body)
	}
	if code, body := stop(gFinAdmin, "sc:fin", "setup-q"); code != http.StatusConflict || !strings.Contains(body, "run_not_active") {
		t.Errorf("stopping it again = %d %s", code, body)
	}
	var notes int
	_ = pool.QueryRow(`SELECT COUNT(*) FROM scope_host_readings WHERE kind = 'note'`).Scan(&notes)
	if notes != 0 {
		t.Errorf("a waiting run left %d notes: it touched no host", notes)
	}

	// A running one, found by name and agency (a run from before 2.5.9): its
	// hosts are noted.
	ins("setup-r", "running", "2026-12-10T00:00:01Z", `{"hosts":["fin01"]}`)
	if code, body := stop(gFinAdmin, "sc:fin", "setup-r"); code != http.StatusOK || !strings.Contains(body, `"wasRunning":true`) {
		t.Fatalf("stop the running run = %d %s", code, body)
	}
	var note string
	_ = pool.QueryRow(`SELECT state FROM scope_host_readings WHERE scope_id = 'sc:fin' AND host = 'fin01' AND kind = 'note' AND subject = 'setup_unreported'`).Scan(&note)
	if note != "present" {
		t.Errorf("the running run's host has no note (%q)", note)
	}

	// Not a setup run of this scope: a job's run.
	exec(`INSERT INTO runs (id, job_name, job_source, run_type, scope, status, executor, triggered_by, trigger_kind, created_at, agencies_json)
	      VALUES ('job-q', 'deploy', 'git', 'bash', 'fin-hosts', 'queued', 'runner', 'ops', 'manual', 't', '["FIN"]')`)
	if code, _ := stop(gFinAdmin, "sc:fin", "job-q"); code != http.StatusNotFound {
		t.Errorf("a job's run through the setup route = %d", code)
	}
}

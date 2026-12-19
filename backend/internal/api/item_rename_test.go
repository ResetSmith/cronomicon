package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// 2.7.1 SR: the scope and key renames through the API, across two agencies.

func TestSR_ScopeRenameRoute(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, content_hash, created_at, owner_agency)
	      VALUES ('j-fin', 'fin-app', 'cronomicon', 'bash', 'true', 'fin-hosts', 'h', 't', 'ag:FIN')`)
	exec(`INSERT INTO runs (id, job_name, run_type, scope, status, triggered_by, trigger_kind, created_at, agencies_json)
	      VALUES ('r-wait', 'fin-app', 'bash', 'fin-hosts', 'queued', 'x', 'manual', 't', '["FIN"]')`)
	scopeName := func() string {
		var n string
		if err := pool.QueryRow(`SELECT name FROM scopes WHERE id = 'sc:fin'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Another agency's administrator: the scope is not theirs (as its edit).
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/scopes/sc:fin/rename", gTaxAdmin, `{"name":"x"}`); rec.Code == http.StatusOK {
		t.Errorf("TAX renames FIN's scope: %d %s", rec.Code, rec.Body)
	}
	// A viewer holds no verb.
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/scopes/sc:fin/rename", gFinViewer, `{"name":"x"}`); rec.Code != http.StatusForbidden {
		t.Errorf("a viewer renames: %d %s", rec.Code, rec.Body)
	}

	// The preview changes nothing and says what moves.
	rec := gateReq(t, h, http.MethodPost, "/api/v1/scopes/sc:fin/rename?dryRun=1", gFinAdmin, `{"name":"fin-prod"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body)
	}
	var out struct {
		DryRun      bool `json:"dryRun"`
		WaitingRuns int  `json:"waitingRuns"`
		Jobs        []struct {
			Name string `json:"name"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%v %s", err, rec.Body)
	}
	if !out.DryRun || out.WaitingRuns != 1 || len(out.Jobs) != 1 || out.Jobs[0].Name != "fin-app" {
		t.Errorf("preview says %s", rec.Body)
	}
	if got := scopeName(); got != "fin-hosts" {
		t.Errorf("the preview renamed the scope: %q", got)
	}

	// A Git job file naming it needs the word (SR-Q5).
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, content_hash, created_at, owner_agency, source_path)
	      VALUES ('j-git', 'fin-git', 'git', 'bash', 'true', 'fin-hosts', 'h', 't', 'ag:FIN', 'jobs/fin-git.yaml')`)
	rec = gateReq(t, h, http.MethodPost, "/api/v1/scopes/sc:fin/rename", gFinAdmin, `{"name":"fin-prod"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "git_files_named") {
		t.Fatalf("without the word: %d %s", rec.Code, rec.Body)
	}
	if got := scopeName(); got != "fin-hosts" {
		t.Errorf("the refused rename renamed the scope: %q", got)
	}
	rec = gateReq(t, h, http.MethodPost, "/api/v1/scopes/sc:fin/rename", gFinAdmin, `{"name":"fin-prod","gitFilesChanged":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("rename: %d %s", rec.Code, rec.Body)
	}
	if got := scopeName(); got != "fin-prod" {
		t.Errorf("the scope is %q", got)
	}
	var runScope, jobScope string
	_ = pool.QueryRow(`SELECT scope FROM runs WHERE id = 'r-wait'`).Scan(&runScope)
	_ = pool.QueryRow(`SELECT scope FROM jobs WHERE uid = 'j-fin'`).Scan(&jobScope)
	if runScope != "fin-prod" || jobScope != "fin-prod" {
		t.Errorf("the waiting run is on %q and the job on %q", runScope, jobScope)
	}
	var logged int
	_ = pool.QueryRow(`SELECT COUNT(*) FROM change_log WHERE category = 'Scopes' AND action = 'renamed' AND target = 'fin-prod' AND agency_id = 'ag:FIN'`).Scan(&logged)
	if logged != 1 {
		t.Errorf("the change log has %d rename rows for FIN", logged)
	}

	// A running run refuses it (SR-Q2).
	exec(`UPDATE runs SET status = 'running', scope = 'fin-prod' WHERE id = 'r-wait'`)
	rec = gateReq(t, h, http.MethodPost, "/api/v1/scopes/sc:fin/rename", gFinAdmin, `{"name":"fin-other","gitFilesChanged":true}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "scope_busy") {
		t.Errorf("with a running run: %d %s", rec.Code, rec.Body)
	}
	// A name the agency holds.
	exec(`INSERT INTO scopes (id, name, source, created_at, owner_agency) VALUES ('sc:fin2', 'fin-two', 'cronomicon', 't', 'ag:FIN')`)
	exec(`DELETE FROM scope_agencies WHERE scope_id = 'sc:fin2'`)
	exec(`INSERT INTO scope_agencies (scope_id, agency_id) VALUES ('sc:fin2', 'ag:FIN')`)
	exec(`UPDATE runs SET status = 'success' WHERE id = 'r-wait'`)
	rec = gateReq(t, h, http.MethodPost, "/api/v1/scopes/sc:fin/rename", gFinAdmin, `{"name":"fin-two","gitFilesChanged":true}`)
	if rec.Code != http.StatusConflict {
		t.Errorf("a name the agency holds: %d %s", rec.Code, rec.Body)
	}
}

func TestSR_KeyRenameRoute(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES ('k-fin', 'deploy', 'stored', 't', 'ag:FIN')`)
	exec(`DELETE FROM ssh_credential_agencies WHERE credential_id = 'k-fin'`)
	exec(`INSERT INTO ssh_credential_agencies (credential_id, agency_id) VALUES ('k-fin', 'ag:FIN')`)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, content_hash, created_at, owner_agency)
	      VALUES ('j-fin', 'fin-app', 'cronomicon', 'bash', 'true', 'fin-hosts', 'h', 't', 'ag:FIN')`)
	exec(`INSERT INTO reference_bindings (owner_kind, owner_source, owner_name, owner_uid, ref_kind, ref_name, alias, created_at)
	      VALUES ('job', 'cronomicon', 'fin-app', 'j-fin', 'key', 'deploy', '', 't')`)
	label := func() string {
		var n string
		if err := pool.QueryRow(`SELECT label FROM ssh_credentials WHERE id = 'k-fin'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	if rec := gateReq(t, h, http.MethodPost, "/api/v1/ssh/credentials/k-fin/rename", gTaxAdmin, `{"name":"x"}`); rec.Code == http.StatusOK {
		t.Errorf("TAX renames FIN's key: %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/ssh/credentials/k-fin/rename", gFinAdmin, `{"name":"has-dash"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a label no binding could name: %d %s", rec.Code, rec.Body)
	}
	rec := gateReq(t, h, http.MethodPost, "/api/v1/ssh/credentials/k-fin/rename?dryRun=1", gFinAdmin, `{"name":"deploy_prod"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"dryRun":true`) || label() != "deploy" {
		t.Fatalf("preview: %d %s (label %q)", rec.Code, rec.Body, label())
	}
	rec = gateReq(t, h, http.MethodPost, "/api/v1/ssh/credentials/k-fin/rename", gFinAdmin, `{"name":"deploy_prod"}`)
	if rec.Code != http.StatusOK || label() != "deploy_prod" {
		t.Fatalf("rename: %d %s (label %q)", rec.Code, rec.Body, label())
	}
	var ref, alias string
	_ = pool.QueryRow(`SELECT ref_name, alias FROM reference_bindings WHERE owner_uid = 'j-fin'`).Scan(&ref, &alias)
	if ref != "deploy_prod" || alias != "deploy" {
		t.Errorf("the binding is %q as %q, want deploy_prod as deploy", ref, alias)
	}

	// The key's edit with a new label goes through the same writer.
	rec = gateReq(t, h, http.MethodPut, "/api/v1/ssh/credentials/k-fin", gFinAdmin, `{"label":"deploy_two","source":"stored"}`)
	if label() != "deploy_two" {
		t.Errorf("the edit's new label: %d %s (label %q)", rec.Code, rec.Body, label())
	}
	_ = pool.QueryRow(`SELECT ref_name, alias FROM reference_bindings WHERE owner_uid = 'j-fin'`).Scan(&ref, &alias)
	if ref != "deploy_two" || alias != "deploy" {
		t.Errorf("after the edit the binding is %q as %q", ref, alias)
	}
}

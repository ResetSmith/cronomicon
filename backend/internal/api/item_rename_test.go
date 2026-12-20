package api_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/api"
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
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/scopes/sc:fin/rename", gTaxAdmin, `{"name":"x"}`); rec.Code != http.StatusForbidden || scopeName() != "fin-hosts" {
		t.Errorf("TAX renames FIN's scope: %d %s (name %q)", rec.Code, rec.Body, scopeName())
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

	exec(`UPDATE jobs SET scope = 'fin-prod' WHERE uid = 'j-git'`) // its file, changed (the word given above)
	// An edit whose other half is refused renames nothing.
	rec = gateReq(t, h, http.MethodPatch, "/api/v1/scopes/sc:fin", gFinAdmin,
		`{"scope":"fin-third","hosts":[],"rawInventory":"[all]\nh1 ansible_password=hunter2\n","gitFilesChanged":true}`)
	if rec.Code != http.StatusUnprocessableEntity || scopeName() != "fin-prod" {
		t.Errorf("a refused edit with a new name: %d %s (name %q)", rec.Code, rec.Body, scopeName())
	}
	// And one whose rename is refused writes nothing either.
	rec = gateReq(t, h, http.MethodPatch, "/api/v1/scopes/sc:fin", gFinAdmin, `{"scope":"fin-third","description":"changed","hosts":[]}`)
	var desc sql.NullString
	_ = pool.QueryRow(`SELECT description FROM scopes WHERE id = 'sc:fin'`).Scan(&desc)
	if rec.Code != http.StatusConflict || scopeName() != "fin-prod" || desc.String == "changed" {
		t.Errorf("an edit whose rename is refused: %d %s (name %q, description %q)", rec.Code, rec.Body, scopeName(), desc.String)
	}
	rec = gateReq(t, h, http.MethodPatch, "/api/v1/scopes/sc:fin", gFinAdmin, `{"scope":"fin-third","description":"changed","hosts":[],"gitFilesChanged":true}`)
	_ = pool.QueryRow(`SELECT description FROM scopes WHERE id = 'sc:fin'`).Scan(&desc)
	if rec.Code != http.StatusOK || scopeName() != "fin-third" || desc.String != "changed" || !strings.Contains(rec.Body.String(), `"scope":"fin-third"`) {
		t.Errorf("an edit that renames: %d %s (name %q, description %q)", rec.Code, rec.Body, scopeName(), desc.String)
	}
	exec(`UPDATE scopes SET name = 'fin-prod' WHERE id = 'sc:fin'`)
	exec(`UPDATE runs SET scope = 'fin-prod' WHERE id = 'r-wait'`)

	// A running run refuses it (SR-Q2).
	exec(`UPDATE runs SET status = 'running', scope = 'fin-prod' WHERE id = 'r-wait'`)
	rec = gateReq(t, h, http.MethodPost, "/api/v1/scopes/sc:fin/rename", gFinAdmin, `{"name":"fin-other","gitFilesChanged":true}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "scope_busy") {
		t.Errorf("with a running run: %d %s", rec.Code, rec.Body)
	}
	// An edit that also renames is one transaction: its rename refused, the
	// rest of it is not kept either.
	rec = gateReq(t, h, http.MethodPatch, "/api/v1/scopes/sc:fin", gFinAdmin, `{"scope":"fin-other","description":"half","hosts":[],"gitFilesChanged":true}`)
	_ = pool.QueryRow(`SELECT description FROM scopes WHERE id = 'sc:fin'`).Scan(&desc)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "scope_busy") || desc.String == "half" || scopeName() != "fin-prod" {
		t.Errorf("an edit whose rename a running run refuses: %d %s (description %q, name %q)", rec.Code, rec.Body, desc.String, scopeName())
	}
	// A form opened before a rename does not rename it back (nameAsRead).
	rec = gateReq(t, h, http.MethodPatch, "/api/v1/scopes/sc:fin", gFinAdmin, `{"scope":"fin-third","nameAsRead":"fin-third","description":"stale","hosts":[]}`)
	_ = pool.QueryRow(`SELECT description FROM scopes WHERE id = 'sc:fin'`).Scan(&desc)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "renamed_since_read") || desc.String == "stale" || scopeName() != "fin-prod" {
		t.Errorf("a stale edit: %d %s (description %q, name %q)", rec.Code, rec.Body, desc.String, scopeName())
	}
	rec = gateReq(t, h, http.MethodPatch, "/api/v1/scopes/sc:fin", gFinAdmin, `{"scope":"fin-prod","nameAsRead":"fin-prod","description":"fresh","hosts":[]}`)
	_ = pool.QueryRow(`SELECT description FROM scopes WHERE id = 'sc:fin'`).Scan(&desc)
	if rec.Code != http.StatusOK || desc.String != "fresh" {
		t.Errorf("an edit from a fresh form: %d %s (description %q)", rec.Code, rec.Body, desc.String)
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
	// A real key (an update reads its material back).
	pem, _ := json.Marshal(credKeyPEM(t))
	rec := gateReq(t, h, http.MethodPost, "/api/v1/ssh/credentials", gFinAdmin,
		`{"label":"deploy","source":"stored","agencyIds":["ag:FIN"],"material":`+string(pem)+`}`)
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("create the key: %d %s", rec.Code, rec.Body)
	}
	var made struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &made)
	kid := made.ID
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, content_hash, created_at, owner_agency)
	      VALUES ('j-fin', 'fin-app', 'cronomicon', 'bash', 'true', 'fin-hosts', 'h', 't', 'ag:FIN')`)
	exec(`INSERT INTO reference_bindings (owner_kind, owner_source, owner_name, owner_uid, ref_kind, ref_name, alias, created_at)
	      VALUES ('job', 'cronomicon', 'fin-app', 'j-fin', 'key', 'deploy', '', 't')`)
	label := func() string {
		var n string
		if err := pool.QueryRow(`SELECT label FROM ssh_credentials WHERE id = ?`, kid).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	if rec := gateReq(t, h, http.MethodPost, "/api/v1/ssh/credentials/"+kid+"/rename", gTaxAdmin, `{"name":"x"}`); rec.Code != http.StatusNotFound || label() != "deploy" {
		t.Errorf("TAX renames FIN's key: %d %s (label %q)", rec.Code, rec.Body, label())
	}
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/ssh/credentials/"+kid+"/rename", gFinAdmin, `{"name":"has-dash"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a label no binding could name: %d %s", rec.Code, rec.Body)
	}
	rec = gateReq(t, h, http.MethodPost, "/api/v1/ssh/credentials/"+kid+"/rename?dryRun=1", gFinAdmin, `{"name":"deploy_prod"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"dryRun":true`) || label() != "deploy" {
		t.Fatalf("preview: %d %s (label %q)", rec.Code, rec.Body, label())
	}
	rec = gateReq(t, h, http.MethodPost, "/api/v1/ssh/credentials/"+kid+"/rename", gFinAdmin, `{"name":"deploy_prod"}`)
	if rec.Code != http.StatusOK || label() != "deploy_prod" {
		t.Fatalf("rename: %d %s (label %q)", rec.Code, rec.Body, label())
	}
	var ref, alias string
	_ = pool.QueryRow(`SELECT ref_name, alias FROM reference_bindings WHERE owner_uid = 'j-fin'`).Scan(&ref, &alias)
	if ref != "deploy_prod" || alias != "deploy" {
		t.Errorf("the binding is %q as %q, want deploy_prod as deploy", ref, alias)
	}

	// An edit whose other half is refused renames nothing (the rename is
	// checked first and made last).
	rec = gateReq(t, h, http.MethodPut, "/api/v1/ssh/credentials/"+kid+"", gFinAdmin, `{"label":"deploy_two","source":"stored","material":"not a key"}`)
	if rec.Code != http.StatusUnprocessableEntity || label() != "deploy_prod" {
		t.Errorf("a refused edit with a new label: %d %s (label %q)", rec.Code, rec.Body, label())
	}
	// The key's edit with a new label goes through the same writer.
	rec = gateReq(t, h, http.MethodPut, "/api/v1/ssh/credentials/"+kid+"", gFinAdmin, `{"label":"deploy_two","source":"stored"}`)
	if rec.Code != http.StatusOK || label() != "deploy_two" || !strings.Contains(rec.Body.String(), `"deploy_two"`) {
		t.Errorf("the edit's new label: %d %s (label %q)", rec.Code, rec.Body, label())
	}
	_ = pool.QueryRow(`SELECT ref_name, alias FROM reference_bindings WHERE owner_uid = 'j-fin'`).Scan(&ref, &alias)
	if ref != "deploy_two" || alias != "deploy" {
		t.Errorf("after the edit the binding is %q as %q", ref, alias)
	}
	desc := func() string {
		var d sql.NullString
		_ = pool.QueryRow(`SELECT description FROM ssh_credentials WHERE id = ?`, kid).Scan(&d)
		return d.String
	}
	// A form opened before a rename does not rename it back (labelAsRead).
	rec = gateReq(t, h, http.MethodPut, "/api/v1/ssh/credentials/"+kid, gFinAdmin, `{"label":"deploy_prod","labelAsRead":"deploy_prod","description":"stale","source":"stored"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "renamed_since_read") || label() != "deploy_two" || desc() == "stale" {
		t.Errorf("a stale edit: %d %s (label %q, description %q)", rec.Code, rec.Body, label(), desc())
	}
	// An empty label is still refused, not read as "keep it".
	rec = gateReq(t, h, http.MethodPut, "/api/v1/ssh/credentials/"+kid, gFinAdmin, `{"label":"  ","source":"stored"}`)
	if rec.Code != http.StatusUnprocessableEntity || label() != "deploy_two" {
		t.Errorf("an empty label: %d %s (label %q)", rec.Code, rec.Body, label())
	}
	// A running run of the job that binds it refuses the rename, and the
	// edit's other half with it (one transaction).
	exec(`INSERT INTO runs (id, job_name, job_uid, run_type, scope, status, triggered_by, trigger_kind, created_at, agencies_json)
	      VALUES ('r-run', 'fin-app', 'j-fin', 'bash', 'fin-hosts', 'running', 'x', 'manual', 't', '["FIN"]')`)
	rec = gateReq(t, h, http.MethodPut, "/api/v1/ssh/credentials/"+kid, gFinAdmin, `{"label":"deploy_three","labelAsRead":"deploy_two","description":"half","source":"stored"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "key_busy") || label() != "deploy_two" || desc() == "half" {
		t.Errorf("an edit whose rename a running run refuses: %d %s (label %q, description %q)", rec.Code, rec.Body, label(), desc())
	}
}

// TestSR_AKeyEditHoldsToTheLabelItRead: another person's rename that lands
// after a key's edit has read the label, and before the edit's transaction, is
// not undone. Both edits are refused (409 renamed_since_read): the plain one,
// which would write the old label back, and the one that changes the label,
// which would write it back and then rename from it, leaving what the other
// rename moved naming a label no key has. The rename in between is a real one,
// made through its route at the seam between the read and the transaction.
func TestSR_AKeyEditHoldsToTheLabelItRead(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	pem, _ := json.Marshal(credKeyPEM(t))
	rec := gateReq(t, h, http.MethodPost, "/api/v1/ssh/credentials", gFinAdmin,
		`{"label":"deploy","source":"stored","agencyIds":["ag:FIN"],"material":`+string(pem)+`}`)
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("create the key: %d %s", rec.Code, rec.Body)
	}
	var made struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &made)
	kid := made.ID
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, content_hash, created_at, owner_agency)
	      VALUES ('j-fin', 'fin-app', 'cronomicon', 'bash', 'true', 'fin-hosts', 'h', 't', 'ag:FIN')`)
	exec(`INSERT INTO reference_bindings (owner_kind, owner_source, owner_name, owner_uid, ref_kind, ref_name, alias, created_at)
	      VALUES ('job', 'cronomicon', 'fin-app', 'j-fin', 'key', 'deploy', '', 't')`)
	state := func() (label, desc, bound string) {
		t.Helper()
		var d sql.NullString
		if err := pool.QueryRow(`SELECT label, description FROM ssh_credentials WHERE id = ?`, kid).Scan(&label, &d); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(`SELECT ref_name FROM reference_bindings WHERE owner_uid = 'j-fin'`).Scan(&bound); err != nil {
			t.Fatal(err)
		}
		return label, d.String, bound
	}
	// renameMeanwhile makes the next key edit's read stale: once it has read
	// the label, someone else renames the key.
	renameMeanwhile := func(to string) {
		t.Cleanup(api.AfterKeyLabelRead(func() {
			if rec := gateReq(t, h, http.MethodPost, "/api/v1/ssh/credentials/"+kid+"/rename", gFinAdmin, `{"name":"`+to+`"}`); rec.Code != http.StatusOK {
				t.Errorf("the rename in between: %d %s", rec.Code, rec.Body)
			}
		}))
	}

	// A plain edit (the label as it read it).
	renameMeanwhile("deploy_b")
	rec = gateReq(t, h, http.MethodPut, "/api/v1/ssh/credentials/"+kid, gFinAdmin, `{"label":"deploy","description":"stale","source":"stored"}`)
	if label, desc, bound := state(); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "renamed_since_read") ||
		label != "deploy_b" || desc == "stale" || bound != "deploy_b" {
		t.Errorf("a plain edit over a rename: %d %s (label %q, description %q, binding %q)", rec.Code, rec.Body, label, desc, bound)
	}

	// An edit that changes the label.
	renameMeanwhile("deploy_c")
	rec = gateReq(t, h, http.MethodPut, "/api/v1/ssh/credentials/"+kid, gFinAdmin, `{"label":"deploy_z","description":"stale","source":"stored"}`)
	if label, desc, bound := state(); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "renamed_since_read") ||
		label != "deploy_c" || desc == "stale" || bound != "deploy_c" {
		t.Errorf("a relabelling edit over a rename: %d %s (label %q, description %q, binding %q)", rec.Code, rec.Body, label, desc, bound)
	}

	// With nothing in between, both edits go through.
	rec = gateReq(t, h, http.MethodPut, "/api/v1/ssh/credentials/"+kid, gFinAdmin, `{"label":"deploy_c","description":"fresh","source":"stored"}`)
	if label, desc, _ := state(); rec.Code != http.StatusOK || label != "deploy_c" || desc != "fresh" {
		t.Errorf("a plain edit: %d %s (label %q, description %q)", rec.Code, rec.Body, label, desc)
	}
	rec = gateReq(t, h, http.MethodPut, "/api/v1/ssh/credentials/"+kid, gFinAdmin, `{"label":"deploy_z","source":"stored"}`)
	if label, _, bound := state(); rec.Code != http.StatusOK || label != "deploy_z" || bound != "deploy_z" {
		t.Errorf("a relabelling edit: %d %s (label %q, binding %q)", rec.Code, rec.Body, label, bound)
	}
}

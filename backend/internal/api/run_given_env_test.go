package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// 2.6.3: a run's detail returns the plain values the run was given
// (runs.env_json, the merge every producer stores), masked at display as its
// outputs are; the list does not carry them, and a setup run shows none.
func TestRunDetailReturnsTheValuesTheRunWasGiven(t *testing.T) {
	ts, pool := newTestServer(t)
	client, csrf := devLoginWithCSRF(t, ts)
	workInAgency(t, pool, client)

	const secret = "typedasafixedvalue987"
	createStoredSecret(t, ts.URL, client, csrf, "TOK", secret)
	seed := func(id, env, setup string) {
		t.Helper()
		if _, err := pool.Exec(
			`INSERT INTO runs (id, job_name, run_type, status, triggered_by, trigger_kind, created_at, env_json, override_json, owner_agency, agencies_json, schedule_name, setup_action)
			 VALUES (?, 'job1', 'bash', 'success', 't@example.com', 'scheduled', '2026-01-01T00:00:00Z', ?, NULL, ?, ?, 'nightly', NULLIF(?, ''))`,
			id, env, workAgency, `["`+workAgencyName+`"]`, setup); err != nil {
			t.Fatalf("seed run %s: %v", id, err)
		}
	}
	// A scheduled run whose schedule replaced the job's MODE, and a fixed
	// value someone typed that is a stored secret's value.
	seed("run-env-00000001", `{"MODE":"fast","REGION":"eu-1","PASS":"`+secret+`"}`, "")
	seed("run-env-00000002", ``, "")
	seed("run-env-00000003", `{"X":"1"}`, "prepare")

	detail := func(id string) (map[string]any, string) {
		t.Helper()
		resp, err := client.Get(ts.URL + "/api/v1/runs/" + id)
		if err != nil {
			t.Fatalf("get run: %v", err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("get run %s = %d: %s", id, resp.StatusCode, body)
		}
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		return m, string(body)
	}

	run, body := detail("run-env-00000001")
	env, _ := run["env"].(map[string]any)
	if env["MODE"] != "fast" || env["REGION"] != "eu-1" {
		t.Errorf("env = %v, want MODE=fast and REGION=eu-1", env)
	}
	if env["PASS"] != "[REDACTED:TOK]" || strings.Contains(body, secret) {
		t.Errorf("a secret's value typed as a plain value = %v, want [REDACTED:TOK] and no value in the body", env["PASS"])
	}

	if run, _ := detail("run-env-00000002"); run["env"] != nil {
		t.Errorf("a run given nothing carries env %v", run["env"])
	}
	if run, _ := detail("run-env-00000003"); run["env"] != nil {
		t.Errorf("a setup run carries env %v", run["env"])
	}

	resp, err := client.Get(ts.URL + "/api/v1/runs?pageSize=50")
	if err != nil {
		t.Fatalf("list runs: %v", err)
	}
	defer resp.Body.Close()
	list, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(list), `"env"`) {
		t.Errorf("the runs list carries env: %s", list)
	}
}

// Another agency's person does not learn a run exists, let alone its values.
func TestRunDetailValuesAreNotAnotherAgencys(t *testing.T) {
	h, pool := gateServer(t)
	seedSwitcher(t, pool)
	if _, err := pool.Exec(`UPDATE runs SET env_json = '{"REGION":"fin-1"}' WHERE id = 'r-fin'`); err != nil {
		t.Fatalf("give the run values: %v", err)
	}
	rec := gateReq(t, h, http.MethodGet, "/api/v1/runs/r-fin", gTaxAdmin, "")
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "fin-1") {
		t.Errorf("as TAX's admin = %d %s, want 404 and no value", rec.Code, rec.Body.String())
	}
	rec = gateReq(t, h, http.MethodGet, "/api/v1/runs/r-fin", gFinViewer, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"REGION":"fin-1"`) {
		t.Errorf("as FIN's viewer = %d, want 200 with the value: %s", rec.Code, rec.Body.String())
	}
}

// When the run's masking cannot be built (a secret it was handed can no
// longer be resolved), every value comes back masked, as outputs do.
func TestRunDetailValuesFailClosed(t *testing.T) {
	ts, pool := injectionServer(t)
	client := devLoginClient(t, ts)
	if _, err := pool.Exec(`INSERT INTO jobs(name, source, run_type, command, concurrency_policy, synced_at)
		VALUES('j1','cronomicon','bash','echo hi','Allow','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("seed job: %v", err)
	}
	if _, err := pool.Exec(`INSERT INTO reference_bindings(owner_kind, owner_source, owner_name, ref_kind, ref_name, created_at)
		VALUES('job','cronomicon','j1','secret','GONE','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("seed binding: %v", err)
	}
	if _, err := pool.Exec(`INSERT INTO runs(id, job_name, job_source, run_type, status, scope, triggered_by, trigger_kind, created_at, env_json)
		VALUES('run-env-closed-01', 'j1', 'cronomicon', 'bash', 'success', 'prod', 't@x', 'manual', '2026-01-01T00:00:00Z', '{"CLEAN":"pg-prod-01"}')`); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	resp, err := client.Get(ts.URL + "/api/v1/runs/run-env-closed-01")
	if err != nil {
		t.Fatalf("get run: %v", err)
	}
	defer resp.Body.Close()
	var run struct {
		Env map[string]string `json:"env"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&run); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if run.Env["CLEAN"] != "[REDACTED]" {
		t.Errorf("CLEAN = %q, want [REDACTED] (masking could not be built)", run.Env["CLEAN"])
	}
}

// 2.6.3: what was typed for a run (a value for this run, an Ansible extra
// var) comes back masked in its override record, on the detail and the list,
// as its outputs do; the names stay, and the rest of the record is as stored.
func TestRunOverridesTypedValuesAreMasked(t *testing.T) {
	ts, pool := newTestServer(t)
	client, csrf := devLoginWithCSRF(t, ts)
	workInAgency(t, pool, client)

	const secret = "typedforthisrun654"
	createStoredSecret(t, ts.URL, client, csrf, "TOK", secret)
	if _, err := pool.Exec(
		`INSERT INTO runs (id, job_name, run_type, status, triggered_by, trigger_kind, created_at, env_json, override_json, owner_agency, agencies_json)
		 VALUES ('run-ovr-00000001', 'job1', 'ansible', 'success', 't@example.com', 'manual', '2026-01-01T00:00:00Z', ?, ?, ?, ?)`,
		`{"PASS":"`+secret+`","PLAIN":"hello"}`,
		`{"env":{"PASS":"`+secret+`","PLAIN":"hello"},"ansibleExtraVars":{"db_pass":"`+secret+`"},"hosts":["h1"]}`,
		workAgency, `["`+workAgencyName+`"]`); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	get := func(path string) string {
		t.Helper()
		resp, err := client.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("get %s: %v", path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("get %s = %d: %s", path, resp.StatusCode, b)
		}
		return string(b)
	}
	for _, path := range []string{"/api/v1/runs/run-ovr-00000001", "/api/v1/runs?pageSize=50"} {
		body := get(path)
		if strings.Contains(body, secret) {
			t.Errorf("%s holds the secret's value: %s", path, body)
		}
		for _, want := range []string{`"PASS":"[REDACTED:TOK]"`, `"PLAIN":"hello"`, `"db_pass":"[REDACTED:TOK]"`, `"hosts":["h1"]`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %s: %s", path, want, body)
			}
		}
	}
}

// When the run's masking cannot be built, every typed value is masked too.
func TestRunOverridesTypedValuesFailClosed(t *testing.T) {
	ts, pool := injectionServer(t)
	client := devLoginClient(t, ts)
	if _, err := pool.Exec(`INSERT INTO jobs(name, source, run_type, command, concurrency_policy, synced_at)
		VALUES('j1','cronomicon','bash','echo hi','Allow','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("seed job: %v", err)
	}
	if _, err := pool.Exec(`INSERT INTO reference_bindings(owner_kind, owner_source, owner_name, ref_kind, ref_name, created_at)
		VALUES('job','cronomicon','j1','secret','GONE','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("seed binding: %v", err)
	}
	if _, err := pool.Exec(`INSERT INTO runs(id, job_name, job_source, run_type, status, scope, triggered_by, trigger_kind, created_at, env_json, override_json)
		VALUES('run-ovr-closed-01', 'j1', 'cronomicon', 'bash', 'success', 'prod', 't@x', 'manual', '2026-01-01T00:00:00Z', '{"CLEAN":"pg-prod-01"}', '{"env":{"CLEAN":"pg-prod-01"}}')`); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	resp, err := client.Get(ts.URL + "/api/v1/runs/run-ovr-closed-01")
	if err != nil {
		t.Fatalf("get run: %v", err)
	}
	defer resp.Body.Close()
	var run struct {
		Overrides struct {
			Env map[string]string `json:"env"`
		} `json:"overrides"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&run); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if run.Overrides.Env["CLEAN"] != "[REDACTED]" {
		t.Errorf("overrides.env.CLEAN = %q, want [REDACTED] (masking could not be built)", run.Overrides.Env["CLEAN"])
	}
}

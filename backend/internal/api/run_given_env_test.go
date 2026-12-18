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

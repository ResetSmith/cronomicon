package api_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
)

// 2.7.0: a job names inventory groups of its scope as its target, in place of
// one host. The composer stores them and refuses what would refuse the job's
// runs; the job's row and detail say them; a run of the job carries them on
// its own column (never under the per-run overrides); and Run refuses, rather
// than widens, when the inventory has lost a group.
func TestAJobTargetsInventoryGroups(t *testing.T) {
	ts, pool := newTestServer(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	scopeID := db.NewID()
	exec(`INSERT INTO scopes(id,name,source,created_at,projection_status) VALUES (?,'Fleet','cronomicon','t','ok')`, scopeID)
	for _, h := range []string{"node1", "node2", "node3"} {
		exec(`INSERT INTO scope_hosts(scope_id,host) VALUES (?,?)`, scopeID, h)
		exec(`INSERT INTO ssh_hosts(id,hostname,port,username,auth_key_env_var,created_at) VALUES (?,?,22,'deploy','','t')`, db.NewID(), h)
	}
	for g, hosts := range map[string][]string{"web": {"node1", "node2"}, "db": {"node3"}} {
		exec(`INSERT INTO scope_groups(scope_id,name) VALUES (?,?)`, scopeID, g)
		for _, h := range hosts {
			exec(`INSERT INTO scope_group_hosts(scope_id,group_name,host) VALUES (?,?,?)`, scopeID, g, h)
		}
	}
	exec(`INSERT INTO scripts(name, run_type, command, executor, content_hash, source_path, synced_at)
	      VALUES('patch','bash','echo hi','ssh','sha256:aaa','scripts/patch.sh','t')`)

	client, csrf := devLoginWithCSRF(t, ts)
	workInAgency(t, pool, client)
	copyGlobalDefsToWorkRepo(t, pool)
	ownScopesByWorkAgency(t, pool, "Fleet")

	call := func(method, path string, body any) (int, string) {
		t.Helper()
		var rdr io.Reader = bytes.NewReader(nil)
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rdr)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", csrf)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	compose := func(name string, extra map[string]any) (int, string) {
		body := map[string]any{"name": name, "scriptRef": "patch", "scope": "Fleet"}
		for k, v := range extra {
			body[k] = v
		}
		return call(http.MethodPost, "/api/v1/jobs", body)
	}
	jobCount := func(name string) int {
		var n int
		_ = pool.QueryRow(`SELECT COUNT(*) FROM jobs WHERE source='cronomicon' AND name=?`, name).Scan(&n)
		return n
	}

	// What the composer refuses, each with nothing written.
	for name, tc := range map[string]struct {
		extra map[string]any
		code  string
	}{
		"both":     {map[string]any{"targetHost": "node1", "targetGroups": []string{"web"}}, "validation_failed"},
		"metachar": {map[string]any{"targetGroups": []string{"web*"}}, "validation_failed"},
		"spaces":   {map[string]any{"targetGroups": []string{"web servers"}}, "validation_failed"},
		"unknown":  {map[string]any{"targetGroups": []string{"web", "retired"}}, "group_membership"},
	} {
		code, body := compose("refused-"+name, tc.extra)
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, tc.code) {
			t.Errorf("%s: %d %s, want 422 %s", name, code, body, tc.code)
		}
		if jobCount("refused-"+name) != 0 {
			t.Errorf("%s: the job was written", name)
		}
	}

	// Stored: trimmed, each once, in the order given.
	code, body := compose("grouped", map[string]any{"targetGroups": []string{" web ", "db", "web", ""}})
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, body)
	}
	var created struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal([]byte(body), &created)
	var stored string
	_ = pool.QueryRow(`SELECT target_groups FROM jobs WHERE source='cronomicon' AND name='grouped'`).Scan(&stored)
	if stored != `["web","db"]` {
		t.Fatalf("jobs.target_groups = %s, want [\"web\",\"db\"]", stored)
	}

	// The detail and the list row say them; a job with none says [].
	type jobView struct {
		Name         string   `json:"name"`
		TargetGroups []string `json:"targetGroups"`
	}
	var detail jobView
	if code, body := call(http.MethodGet, fmt.Sprintf("/api/v1/jobs/%d", created.ID), nil); code != http.StatusOK || json.Unmarshal([]byte(body), &detail) != nil {
		t.Fatalf("detail = %d %s", code, body)
	}
	if strings.Join(detail.TargetGroups, ",") != "web,db" {
		t.Errorf("detail targetGroups = %v", detail.TargetGroups)
	}
	if code, _ := compose("plain", nil); code != http.StatusCreated {
		t.Fatalf("create plain = %d", code)
	}
	var list struct {
		Items []jobView `json:"items"`
	}
	if code, body := call(http.MethodGet, "/api/v1/jobs?pageSize=200", nil); code != http.StatusOK || json.Unmarshal([]byte(body), &list) != nil {
		t.Fatalf("list = %d %s", code, body)
	}
	seen := map[string]string{}
	for _, j := range list.Items {
		if j.TargetGroups == nil {
			t.Errorf("list row %s: targetGroups is null, want an array", j.Name)
		}
		seen[j.Name] = strings.Join(j.TargetGroups, ",")
	}
	if seen["grouped"] != "web,db" || seen["plain"] != "" {
		t.Errorf("list rows = %v", seen)
	}

	// A run of the job carries the groups on its own column, and its
	// overrides do not name them.
	run := func(extra map[string]any) (int, string) {
		return call(http.MethodPost, fmt.Sprintf("/api/v1/jobs/%d/run", created.ID), extra)
	}
	lastRun := func() (id string, groups, override sql.NullString) {
		t.Helper()
		if err := pool.QueryRow(`SELECT id, target_groups, override_json FROM runs WHERE job_name='grouped' ORDER BY rowid DESC LIMIT 1`).
			Scan(&id, &groups, &override); err != nil {
			t.Fatalf("last run: %v", err)
		}
		return
	}
	if code, body := run(map[string]any{}); code != http.StatusAccepted {
		t.Fatalf("run = %d %s", code, body)
	}
	id, groups, override := lastRun()
	if groups.String != `["web","db"]` || strings.Contains(override.String, "groups") {
		t.Errorf("run: target_groups = %q, override_json = %q", groups.String, override.String)
	}
	var runView struct {
		TargetGroups []string `json:"targetGroups"`
	}
	if code, body := call(http.MethodGet, "/api/v1/runs/"+id, nil); code != http.StatusOK || json.Unmarshal([]byte(body), &runView) != nil {
		t.Fatalf("run detail = %d %s", code, body)
	}
	if strings.Join(runView.TargetGroups, ",") != "web,db" {
		t.Errorf("run detail targetGroups = %v", runView.TargetGroups)
	}

	// Hosts picked for one run replace them for that run.
	if code, body := run(map[string]any{"targetHosts": []string{"node3"}}); code != http.StatusAccepted {
		t.Fatalf("run with a host subset = %d %s", code, body)
	}
	if _, groups, override := lastRun(); groups.Valid || !strings.Contains(override.String, "node3") {
		t.Errorf("a host subset: target_groups = %q (want NULL), override_json = %q", groups.String, override.String)
	}

	// The inventory loses a group: Run is refused, and says which.
	before := 0
	_ = pool.QueryRow(`SELECT COUNT(*) FROM runs WHERE job_name='grouped'`).Scan(&before)
	exec(`DELETE FROM scope_group_hosts WHERE scope_id = ? AND group_name = 'db'`, scopeID)
	exec(`DELETE FROM scope_groups WHERE scope_id = ? AND name = 'db'`, scopeID)
	code, body = run(map[string]any{})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "group_membership") || !strings.Contains(body, "db") {
		t.Errorf("run with a group gone = %d %s, want 422 group_membership naming db", code, body)
	}
	after := 0
	_ = pool.QueryRow(`SELECT COUNT(*) FROM runs WHERE job_name='grouped'`).Scan(&after)
	if after != before {
		t.Errorf("a refused run was written")
	}
	// Groups picked for the run are still a way through.
	if code, body := run(map[string]any{"targetGroups": []string{"web"}}); code != http.StatusAccepted {
		t.Errorf("run with groups picked = %d %s", code, body)
	}

	// An edit that sends no groups clears them (a full replace).
	if code, body := call(http.MethodPut, fmt.Sprintf("/api/v1/jobs/%d", created.ID), map[string]any{"name": "grouped", "scriptRef": "patch", "scope": "Fleet", "targetHost": "node1"}); code != http.StatusOK {
		t.Fatalf("edit = %d %s", code, body)
	}
	_ = pool.QueryRow(`SELECT target_groups FROM jobs WHERE source='cronomicon' AND name='grouped'`).Scan(&stored)
	if stored != "[]" {
		t.Errorf("after an edit to one host, target_groups = %s", stored)
	}
}

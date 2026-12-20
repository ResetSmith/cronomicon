package api_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// renameClient is a dev-login session working in the ordinary agency, with a
// script for jobs to bind.
type renameClient struct {
	t      *testing.T
	base   string
	client *http.Client
	csrf   string
	ts     *httptest.Server
	pool   *sql.DB
}

func newRenameClient(t *testing.T) (*renameClient, func(q string, args ...any) string) {
	t.Helper()
	ts, pool := newTestServer(t)
	if _, err := pool.ExecContext(context.Background(),
		`INSERT INTO scripts(name, run_type, command, executor, content_hash, source_path, synced_at)
		 VALUES('backup-db','bash','pg_dump mydb','ssh','sha256:aaa','scripts/backup-db.yaml','t')`); err != nil {
		t.Fatalf("seed script: %v", err)
	}
	client, csrf := devLoginWithCSRF(t, ts)
	workInAgency(t, pool, client)
	copyGlobalDefsToWorkRepo(t, pool)
	one := func(q string, args ...any) string {
		t.Helper()
		var s *string
		if err := pool.QueryRow(q, args...).Scan(&s); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
		if s == nil {
			return ""
		}
		return *s
	}
	return &renameClient{t: t, base: ts.URL, client: client, csrf: csrf, ts: ts, pool: pool}, one
}

func (c *renameClient) do(method, path string, body any) (int, map[string]any) {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, r)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", c.csrf)
	resp, err := c.client.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		out = map[string]any{"_raw": string(raw)}
	}
	return resp.StatusCode, out
}

func (c *renameClient) must(method, path string, body any) map[string]any {
	c.t.Helper()
	code, out := c.do(method, path, body)
	if code >= 300 {
		c.t.Fatalf("%s %s = %d %v", method, path, code, out)
	}
	return out
}

// TestNM_ARenamedJobAndTheWorkflowThatRunsItStillSave renames a job built in
// the app that a workflow built in the app pins, then sends both editors'
// untouched saves, reads the job's revision history (written under the old
// name), and checks the preview changed nothing.
func TestNM_ARenamedJobAndTheWorkflowThatRunsItStillSave(t *testing.T) {
	c, one := newRenameClient(t)
	jobBody := map[string]any{"name": "build", "scriptRef": "backup-db", "scope": "Prod", "description": "first"}
	created := c.must(http.MethodPost, "/api/v1/jobs", jobBody)
	jobID := itoa(int64(created["id"].(float64)))
	jobUID := created["uid"].(string)
	jobBody["description"] = "second"
	c.must(http.MethodPut, "/api/v1/jobs/"+jobID, jobBody)

	wfBody := map[string]any{"name": "flow", "steps": []any{
		map[string]any{"type": "job", "name": "build", "jobUid": jobUID},
	}}
	wf := c.must(http.MethodPost, "/api/v1/workflows", wfBody)
	wfID := itoa(int64(wf["id"].(float64)))

	// The preview changes nothing.
	prev := c.must(http.MethodPost, "/api/v1/jobs/"+jobID+"/rename?dryRun=1", map[string]any{"name": "compile"})
	if prev["dryRun"] != true || prev["oldName"] != "build" {
		t.Fatalf("preview: %v", prev)
	}
	if got := one(`SELECT name FROM jobs WHERE uid = ?`, jobUID); got != "build" {
		t.Fatalf("the preview renamed the job: %s", got)
	}
	if ws, _ := prev["workflows"].([]any); len(ws) != 1 {
		t.Fatalf("the preview lists %v workflows, want flow", prev["workflows"])
	}

	c.must(http.MethodPost, "/api/v1/jobs/"+jobID+"/rename", map[string]any{"name": "compile"})
	if got := one(`SELECT name FROM jobs WHERE uid = ?`, jobUID); got != "compile" {
		t.Fatalf("job name = %s", got)
	}

	// The job's editor sends back what it loaded, under the new name.
	jobBody["name"] = "compile"
	c.must(http.MethodPut, "/api/v1/jobs/"+jobID, jobBody)

	// The workflow's editor sends back the graph it loaded.
	detail := c.must(http.MethodGet, "/api/v1/workflows/"+wfID, nil)
	c.must(http.MethodPut, "/api/v1/workflows/"+wfID, map[string]any{"name": "flow", "steps": detail["steps"]})

	// The job's history keeps what was written under its old name.
	code, revs := c.do(http.MethodGet, "/api/v1/definitions/job/compile/revisions", nil)
	if code != http.StatusOK {
		t.Fatalf("revisions = %d %v", code, revs)
	}
	items, _ := revs["items"].([]any)
	var actions []string
	for _, it := range items {
		actions = append(actions, it.(map[string]any)["action"].(string))
	}
	got := strings.Join(actions, ",")
	for _, want := range []string{"created", "updated", "renamed"} {
		if !strings.Contains(got, want) {
			t.Fatalf("revisions of the renamed job: %s, want %s among them", got, want)
		}
	}

	// The workflow's first revision, saved when its step was called build,
	// restores: the step is brought up to its job's name.
	c.must(http.MethodPost, "/api/v1/definitions/workflow/flow/revisions/1/restore", nil)
	if steps := one(`SELECT steps FROM workflows WHERE name = 'flow'`); !strings.Contains(steps, `"compile"`) || strings.Contains(steps, `"build"`) {
		t.Fatalf("restored graph: %s", steps)
	}

	// A workflow is renamed too, and keeps its runs' identity.
	wfUID := wf["uid"].(string)
	c.must(http.MethodPost, "/api/v1/workflows/"+wfID+"/rename", map[string]any{"name": "pipeline"})
	if got := one(`SELECT name FROM workflows WHERE uid = ?`, wfUID); got != "pipeline" {
		t.Fatalf("workflow name = %s", got)
	}
	if got := one(`SELECT name FROM definition_former_names WHERE uid = ?`, wfUID); got != "flow" {
		t.Fatalf("former name of the workflow = %s", got)
	}

	// A name another of the agency's jobs holds is refused.
	c.must(http.MethodPost, "/api/v1/jobs", map[string]any{"name": "other", "scriptRef": "backup-db", "scope": "Prod"})
	if code, out := c.do(http.MethodPost, "/api/v1/jobs/"+jobID+"/rename", map[string]any{"name": "other"}); code != http.StatusConflict {
		t.Fatalf("rename onto a held name = %d %v", code, out)
	}
}

// TestNM_HistoryFindsARunByEitherName: a run keeps the name its job had, says
// what the job is called now, and a search by either name finds it (NM-Q2).
func TestNM_HistoryFindsARunByEitherName(t *testing.T) {
	c, one := newRenameClient(t)
	created := c.must(http.MethodPost, "/api/v1/jobs", map[string]any{"name": "build", "scriptRef": "backup-db", "scope": "Prod"})
	jobID := itoa(int64(created["id"].(float64)))
	jobUID := created["uid"].(string)
	one(`INSERT INTO runs (id, job_name, job_source, job_uid, run_type, triggered_by, trigger_kind, status, created_at, scope, owner_agency)
		VALUES ('run-before', 'build', 'cronomicon', ?, 'bash', 'x', 'manual', 'success', '2026-12-01T00:00:00Z', 'Prod', ?) RETURNING id`, jobUID, workAgency)
	c.must(http.MethodPost, "/api/v1/jobs/"+jobID+"/rename", map[string]any{"name": "compile"})

	for _, q := range []string{"compile", "build"} {
		out := c.must(http.MethodGet, "/api/v1/runs?job="+q, nil)
		items, _ := out["items"].([]any)
		if len(items) != 1 {
			t.Fatalf("?job=%s found %d runs, want the one made before the rename", q, len(items))
		}
		row := items[0].(map[string]any)
		if row["jobName"] != "build" || row["jobNameNow"] != "compile" {
			t.Fatalf("?job=%s row: jobName %v, jobNameNow %v", q, row["jobName"], row["jobNameNow"])
		}
	}
}

// TestNM_AFormerNameReachesNothingAndIsANotice (2.7.1, the owner's decision
// of 2026-12-20): a trigger by a name the job had before a rename is answered
// 404, as a name nobody holds, and the job's agency gets a notice naming the
// caller. Identity still reaches it, and a job that takes the name later is
// the one the name reaches.
func TestNM_AFormerNameReachesNothingAndIsANotice(t *testing.T) {
	ts, pool := newTestServer(t)
	client, csrf := devLoginWithCSRF(t, ts)
	seedWorkAgency(t, pool)
	seed := func(uid, name string) int64 {
		t.Helper()
		res, err := pool.Exec(`INSERT INTO jobs (uid, name, source, run_type, command, concurrency_policy, enabled, requestable, created_at, owner_agency)
			VALUES (?, ?, 'cronomicon', 'bash', 'true', 'Allow', 1, 1, 't', ?)`, uid, name, workAgency)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	rowid := seed("u-nightly", "nightly")
	_, token := mintAccount(t, ts, client, csrf, map[string]any{"name": "ci", "role": "admin", "allScopes": true})

	rc := &renameClient{t: t, base: ts.URL, client: client, csrf: csrf}
	workInAgency(t, pool, client)
	rc.must(http.MethodPost, "/api/v1/jobs/"+itoa(rowid)+"/rename", map[string]any{"name": "nightly-export"})

	status := func(path string) int {
		t.Helper()
		resp := triggerAs(t, ts, token, path)
		defer resp.Body.Close()
		return resp.StatusCode
	}
	lastRun := func() string {
		t.Helper()
		var uid string
		if err := pool.QueryRow(`SELECT job_uid FROM runs ORDER BY rowid DESC LIMIT 1`).Scan(&uid); err != nil {
			t.Fatal(err)
		}
		return uid
	}
	noticeOf := func() (string, string) {
		var agency, detail string
		_ = pool.QueryRow(`SELECT agency_id, detail FROM notices WHERE kind = 'former_name_called' AND subject = 'job:u-nightly:nightly' AND resolved_at IS NULL`).Scan(&agency, &detail)
		return agency, detail
	}
	if got := status("/api/v1/trigger/jobs/nightly"); got != http.StatusNotFound {
		t.Fatalf("the former name = %d, want 404", got)
	}
	var runs int
	_ = pool.QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&runs)
	if runs != 0 {
		t.Errorf("the former name started %d runs", runs)
	}
	agency, detail := noticeOf()
	if agency != workAgency || !strings.Contains(detail, "nightly-export") || !strings.Contains(detail, "by-uid/u-nightly") {
		t.Errorf("the notice: agency %q, detail %q", agency, detail)
	}
	if got := status("/api/v1/trigger/jobs/by-uid/u-nightly"); got != http.StatusAccepted || lastRun() != "u-nightly" {
		t.Fatalf("by identity = %d", got)
	}
	if got := status("/api/v1/trigger/jobs/nightly-export"); got != http.StatusAccepted || lastRun() != "u-nightly" {
		t.Fatalf("by its name now = %d", got)
	}
	seed("u-new", "nightly")
	if got := status("/api/v1/trigger/jobs/nightly"); got != http.StatusAccepted || lastRun() != "u-new" {
		t.Fatalf("once taken, the name = %d and ran %s, want the job that holds it", got, lastRun())
	}
}

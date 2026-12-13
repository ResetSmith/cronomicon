package api_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/config"
	"github.com/ResetSmith/cronomicon/internal/gitlab"
)

// 2.6.1 HO3, the review of HO3's finding 6: the mark to keep a definition in
// the app is judged by the editor (question 295) on rows a REAL sync stored,
// not on rows a test wrote by hand. Sync stores some values otherwise than the
// editor does (an empty string for NULL, a policy left empty, a value it keeps
// with a warning that the editor refuses), and the judgement must accept what
// the editor accepts and refuse what it refuses, from those rows.
//
// The repository is a real one, served over HTTP by git's own http-backend on
// the test's loopback, and synced by the registry as the server syncs it.
//
// It runs in a process of its own (the test binary run again for this test
// alone): sync installs its guarded HTTP transport for git once per process
// (gitlab.installGuardedGitTransport), with the policy of the first sync to
// run, and another test of this package may have synced first with loopback
// refused.
func TestHO3_AReturnMarkIsJudgedOnWhatARealSyncStored(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed: the repository is served by git http-backend")
	}
	if os.Getenv("CRONOMICON_TEST_HO3_OWN_PROCESS") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHO3_AReturnMarkIsJudgedOnWhatARealSyncStored$", "-test.v")
		cmd.Env = append(os.Environ(), "CRONOMICON_TEST_HO3_OWN_PROCESS=1")
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "--- PASS: TestHO3_AReturnMarkIsJudgedOnWhatARealSyncStored") {
			t.Fatalf("in its own process: %v\n%s", err, out)
		}
		return
	}
	h, pool := gateServer(t)
	agenciesGetTheirOwnRepository(t, pool)
	sql := mustExec(t, pool)

	const scope = "fin-hosts"
	files := map[string]string{
		"scripts/fin-play.yaml":    "apiVersion: cronomicon.io/v1\nkind: Script\nmetadata:\n  name: fin-play\nspec:\n  run_type: ansible\n  command: site.yml\n",
		"scripts/fin-shell.yaml":   "apiVersion: cronomicon.io/v1\nkind: Script\nmetadata:\n  name: fin-shell\nspec:\n  run_type: bash\n  command: echo hi\n",
		"schedules/fin-night.yaml": "apiVersion: cronomicon.io/v1\nkind: Schedule\nmetadata:\n  name: fin-night\nspec:\n  cron: \"0 2 * * *\"\n  description: Every night\n",
		// Written as a person writes a file: most of what a job can say.
		"jobs/fin-rich.yaml": "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: fin-rich\nspec:\n  scope: " + scope +
			"\n  script_ref: fin-play\n  description: Everything\n  env:\n    A: \"1\"\n    B: two\n  timeout_seconds: 300\n  retries: 2\n" +
			"  backoff_seconds: 30\n  continue_on_error: true\n  requestable: true\n  concurrency_policy: Forbid\n  concurrency_key: k1\n" +
			"  prompt_enforcement: block\n  prompts:\n    - name: TARGET\n      label: Target\n      required: true\n      options: [a, b]\n" +
			"  requires: [vault]\n  env_passthrough: [HOME_DIR]\n  ssh_user: deploy\n  warn_after_seconds: 60\n  must_finish_by: \"06:30\"\n" +
			"  scheduleRefs: [fin-night]\n  schedules:\n    - name: morning\n      cron: \"0 6 * * *\"\n      env:\n        C: \"3\"\n",
		// The least a job can say.
		"jobs/fin-bare.yaml": "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: fin-bare\nspec:\n  scope: " + scope + "\n  script_ref: fin-shell\n",
		// Stored by sync with a warning; refused by the editor.
		"jobs/fin-pass.yaml": "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: fin-pass\nspec:\n  scope: " + scope +
			"\n  script_ref: fin-shell\n  env_passthrough: [HOME_DIR]\n",
		// A body of its own, no script: HO0's first case.
		"jobs/fin-body.yaml": "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: fin-body\nspec:\n  scope: " + scope +
			"\n  run_type: bash\n  command: echo inline\n",
		"workflows/fin-flow.yaml": "apiVersion: cronomicon.io/v1\nkind: Workflow\nmetadata:\n  name: fin-flow\nspec:\n  description: Both\n" +
			"  scheduleRefs: [fin-night]\n  steps:\n    - type: job\n      name: fin-rich\n    - type: job\n      name: fin-bare\n      retries: 1\n",
	}

	// The repository, committed with git and served over smart HTTP.
	root := t.TempDir()
	work := filepath.Join(root, "work")
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(gitBin, append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "init.defaultBranch=main"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "HOME="+root)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	git(work, "init", "-q")
	for rel, content := range files {
		p := filepath.Join(work, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(work, "add", ".")
	git(work, "commit", "-q", "-m", "fin")
	git(root, "clone", "-q", "--bare", work, filepath.Join(root, "fin.git"))
	srv := httptest.NewServer(&cgi.Handler{Path: gitBin, Args: []string{"http-backend"},
		Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}})
	defer srv.Close()

	sql(`UPDATE git_repos SET url = ?, branch = 'main' WHERE id = 'repo-ag:FIN'`, srv.URL+"/fin.git")
	sql(`INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES ('gitAllowedHostsEnforced', 'false', 't', 't')`)
	t.Setenv("CRONOMICON_GIT_CACHE_DIR", filepath.Join(t.TempDir(), "job-definitions"))
	reg := gitlab.NewRegistry(pool, slog.New(slog.NewTextHandler(io.Discard, nil)),
		&config.Config{OutboundAllowLoopback: true, OutboundAllowPrivate: true})
	defer reg.Close()
	if err := reg.Restart(context.Background(), "repo-ag:FIN"); err != nil {
		t.Fatal(err)
	}
	res := reg.Service("repo-ag:FIN").SyncBlocking(context.Background(), "manual")
	if res.Status != "success" {
		t.Fatalf("the sync: %s %s", res.Status, res.ErrorMessage)
	}

	uidOf := func(table, name string) string {
		t.Helper()
		var uid string
		if err := pool.QueryRow(`SELECT uid FROM `+table+` WHERE name = ? AND source = 'git'`, name).Scan(&uid); err != nil {
			t.Fatalf("the synced %s %s: %v", table, name, err)
		}
		return uid
	}
	ret := `{"direction":"return"}`

	// What the editor accepts as the files say it is marked.
	for _, c := range []struct{ kind, table, name string }{
		{"job", "jobs", "fin-rich"}, {"job", "jobs", "fin-bare"}, {"workflow", "workflows", "fin-flow"}, {"schedule", "schedules", "fin-night"},
	} {
		path := "/api/v1/moves/" + c.kind + "/" + uidOf(c.table, c.name)
		if rec := gateReq(t, h, http.MethodPut, path, gFinAdmin, ret); rec.Code != http.StatusOK {
			t.Errorf("marking the synced %s %s = %d %s, want 200", c.kind, c.name, rec.Code, rec.Body)
		}
	}
	// What it refuses is refused, in its words.
	for _, c := range []struct{ name, want string }{
		{"fin-pass", "envPassthrough applies only to local-toolchain run types"},
		{"fin-body", "script_ref"},
	} {
		rec := gateReq(t, h, http.MethodPut, "/api/v1/moves/job/"+uidOf("jobs", c.name), gFinAdmin, ret)
		if rec.Code != http.StatusUnprocessableEntity || errCode(rec.Body.Bytes()) != "cannot_keep_in_app" || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("marking the synced job %s = %d %s, want 422 cannot_keep_in_app naming %q", c.name, rec.Code, rec.Body, c.want)
		}
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM definition_moves WHERE direction = 'return'`); n != 4 {
		t.Errorf("return marks = %d, want 4", n)
	}

	// The same files synced again: each mark still holds what it was judged
	// on, so the sync that removes them has nothing to report.
	var before []string
	rows, err := pool.Query(`SELECT judged_digest FROM definition_moves ORDER BY uid`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var d string
		_ = rows.Scan(&d)
		before = append(before, d)
	}
	rows.Close()
	if res := reg.Service("repo-ag:FIN").SyncBlocking(context.Background(), "manual"); res.Status != "success" {
		t.Fatalf("the second sync: %s %s", res.Status, res.ErrorMessage)
	}
	for _, c := range []struct{ kind, table, name string }{
		{"job", "jobs", "fin-rich"}, {"job", "jobs", "fin-bare"}, {"workflow", "workflows", "fin-flow"}, {"schedule", "schedules", "fin-night"},
	} {
		path := "/api/v1/moves/" + c.kind + "/" + uidOf(c.table, c.name)
		if rec := gateReq(t, h, http.MethodPut, path, gFinAdmin, ret); rec.Code != http.StatusOK {
			t.Errorf("marking the synced %s %s again = %d %s", c.kind, c.name, rec.Code, rec.Body)
		}
	}
	var after []string
	rows, err = pool.Query(`SELECT judged_digest FROM definition_moves ORDER BY uid`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var d string
		_ = rows.Scan(&d)
		after = append(after, d)
	}
	rows.Close()
	if strings.Join(before, ",") != strings.Join(after, ",") {
		t.Errorf("an unchanged file judged twice gave other digests:\n  %v\n  %v", before, after)
	}
}

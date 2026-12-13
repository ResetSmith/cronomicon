package api_test

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/gitlab"
	"github.com/ResetSmith/cronomicon/internal/gittest"
)

// Download files (2.6.0, question 278): a zip of a Git-owned job's or
// workflow's files with what it needs. A read, gated as reading the
// definition is; nothing is written, and the route that committed the same
// files into another agency's repository is gone.
func TestDownloadFilesIsARead(t *testing.T) {
	t.Setenv("CRONOMICON_GIT_CACHE_DIR", filepath.Join(t.TempDir(), "global"))
	h, pool := gateServer(t) // fin-hosts is FIN's, tax-hosts is TAX's
	exec := mustExec(t, pool)
	agenciesGetTheirOwnRepository(t, pool)
	const repo = "repo-ag:FIN"
	jobFile := "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: nightly\nspec:\n  scope: fin-hosts\n  script_ref: nightly.sh\n  become_password_secret: DB_PASS\n"
	wfFile := "apiVersion: cronomicon.io/v1\nkind: Workflow\nmetadata:\n  name: chain\nspec:\n  steps:\n    - type: job\n      name: nightly\n"
	gittest.CommitSynced(t, pool, repo, gitlab.CloneDirFor(repo), map[string]string{
		"jobs/nightly.yaml":    jobFile,
		"scripts/nightly.sh":   "#!/bin/sh\necho nightly\n",
		"workflows/chain.yaml": wfFile,
	})
	exec(`INSERT INTO scripts (uid, name, run_type, script_path, source_path, content_hash, synced_at, repo_id)
	      VALUES ('s-nightly', 'nightly.sh', 'bash', 'scripts/nightly.sh', 'scripts/nightly.sh', 'h', 't', ?)`, repo)
	exec(`INSERT INTO jobs (uid, name, source, run_type, scope, enabled, synced_at, repo_id, source_path, script_ref, owner_agency)
	      VALUES ('j-nightly', 'nightly', 'git', 'bash', 'fin-hosts', 1, 't', ?, 'jobs/nightly.yaml', 'nightly.sh', 'ag:FIN')`, repo)
	exec(`INSERT INTO workflows (uid, name, source, steps, enabled, synced_at, repo_id, source_path, owner_agency)
	      VALUES ('w-chain', 'chain', 'git', '[{"type":"job","name":"nightly"}]', 1, 't', ?, 'workflows/chain.yaml', 'ag:FIN')`, repo)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, created_at, owner_agency)
	      VALUES ('j-app', 'built-here', 'cronomicon', 'bash', 'true', 'fin-hosts', 1, 't', 'ag:FIN')`)
	job := "/api/v1/jobs/" + rowID(t, pool, `SELECT rowid FROM jobs WHERE uid = 'j-nightly'`) + "/download"
	wf := "/api/v1/workflows/" + rowID(t, pool, `SELECT rowid FROM workflows WHERE uid = 'w-chain'`) + "/download"
	app := "/api/v1/jobs/" + rowID(t, pool, `SELECT rowid FROM jobs WHERE uid = 'j-app'`) + "/download"
	logs := func() int {
		return count(t, pool, `SELECT (SELECT COUNT(*) FROM change_log) + (SELECT COUNT(*) FROM activity)`)
	}
	before := logs()

	unzip := func(body []byte) map[string]string {
		t.Helper()
		zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
		if err != nil {
			t.Fatalf("the answer is not a zip: %v", err)
		}
		out := map[string]string{}
		for _, f := range zr.File {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(rc)
			rc.Close()
			out[f.Name] = string(b)
		}
		return out
	}
	names := func(files map[string]string) string {
		var n []string
		for k := range files {
			n = append(n, k)
		}
		sort.Strings(n)
		return strings.Join(n, " ")
	}

	// Anyone who reads the job downloads it: a viewer of its agency, and one
	// who reaches every agency. Not a global administrator only.
	for _, who := range []string{gFinViewer, gFinOperator, gFinAdmin, gAllViewer, gRoot} {
		rec := gateReq(t, h, http.MethodGet, job, who, "")
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/zip" ||
			!strings.Contains(rec.Header().Get("Content-Disposition"), `filename="job-nightly.zip"`) {
			t.Fatalf("%s downloading FIN's job = %d %s (%s)", who, rec.Code, rec.Header().Get("Content-Disposition"), rec.Body)
		}
		files := unzip(rec.Body.Bytes())
		if got := names(files); got != "README.txt jobs/nightly.yaml scripts/nightly.sh" {
			t.Errorf("%s: the zip holds %s", who, got)
		}
		if files["jobs/nightly.yaml"] != jobFile || files["scripts/nightly.sh"] != "#!/bin/sh\necho nightly\n" {
			t.Errorf("%s: the files are not as the repository holds them: %q", who, files["jobs/nightly.yaml"])
		}
		if !strings.Contains(files["README.txt"], "DB_PASS") || !strings.Contains(files["README.txt"], "scope: fin-hosts") {
			t.Errorf("%s: the README:\n%s", who, files["README.txt"])
		}
	}
	// A workflow's carries the jobs its steps run, with theirs.
	rec := gateReq(t, h, http.MethodGet, wf, gFinViewer, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("FIN's viewer downloading FIN's workflow = %d (%s)", rec.Code, rec.Body)
	}
	if got := names(unzip(rec.Body.Bytes())); got != "README.txt jobs/nightly.yaml scripts/nightly.sh workflows/chain.yaml" {
		t.Errorf("the workflow's zip holds %s", got)
	}

	// Another agency's people read it as absent, as its detail is: the answer
	// is the one a definition that is not there gets.
	for _, path := range []string{job, wf} {
		gone := gateReq(t, h, http.MethodGet, strings.Replace(path, "/download", "999/download", 1), gTaxAdmin, "")
		for _, who := range []string{gTaxAdmin} {
			rec := gateReq(t, h, http.MethodGet, path, who, "")
			if rec.Code != http.StatusNotFound || rec.Body.String() != gone.Body.String() {
				t.Errorf("%s downloading FIN's %s = %d %s, want 404 as for one that is not there (%s)", who, path, rec.Code, rec.Body, gone.Body)
			}
		}
	}
	// A definition built in the app has files too since 2.6.1 (HO-7; it was
	// 422 not_in_git): its row written as the file a repository would hold.
	// Read by the same people, and absent to another agency's.
	rec = gateReq(t, h, http.MethodGet, app, gFinViewer, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("FIN's viewer downloading a job built in the app = %d (%s)", rec.Code, rec.Body)
	}
	appFiles := unzip(rec.Body.Bytes())
	if got := names(appFiles); got != "README.txt jobs/built-here.yaml" {
		t.Errorf("the app job's zip holds %s", got)
	}
	if got := appFiles["jobs/built-here.yaml"]; !strings.Contains(got, "name: built-here\n") || !strings.Contains(got, "scope: fin-hosts\n") ||
		!strings.Contains(got, `command: "true"`) {
		t.Errorf("the rendered job:\n%s", got)
	}
	if !strings.Contains(appFiles["README.txt"], "written by Cronomicon") {
		t.Errorf("the README does not say the file was written by Cronomicon:\n%s", appFiles["README.txt"])
	}
	gone := gateReq(t, h, http.MethodGet, strings.Replace(app, "/download", "999/download", 1), gTaxAdmin, "")
	if rec := gateReq(t, h, http.MethodGet, app, gTaxAdmin, ""); rec.Code != http.StatusNotFound || rec.Body.String() != gone.Body.String() {
		t.Errorf("TAX downloading FIN's app job = %d %s, want 404 as for one that is not there", rec.Code, rec.Body)
	}
	// Nothing was written or recorded by any of it.
	if after := logs(); after != before {
		t.Errorf("downloads wrote %d log row(s)", after-before)
	}
	// And the route that committed into another agency's repository is gone.
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/agencies/ag:TAX/assign", gRoot, `{"kind":"job","uid":"j-nightly","scope":"tax-hosts"}`); rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /agencies/{id}/assign = %d, want it gone", rec.Code)
	}
	if rec := gateReqWithHeader(t, h, http.MethodPost, "/api/v1/schedules/publish", gRoot, `{}`, "If-Match", "x"); rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /schedules/publish = %d, want it gone", rec.Code)
	}
}

// A job on a scope the caller does not read is left out of a workflow's
// download, by the rule that reads the job itself.
func TestDownloadLeavesOutAJobTheCallerMayNotRead(t *testing.T) {
	t.Setenv("CRONOMICON_GIT_CACHE_DIR", filepath.Join(t.TempDir(), "global"))
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	agenciesGetTheirOwnRepository(t, pool)
	const repo = "repo-ag:FIN"
	// A job of FIN's repository on a scope FIN does not hold (a leftover from
	// before a scope was one agency's): FIN's people do not read it, and
	// those who reach every agency do.
	gittest.CommitSynced(t, pool, repo, gitlab.CloneDirFor(repo), map[string]string{
		"jobs/open.yaml":       "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: open\nspec:\n  scope: fin-hosts\n  run_type: bash\n  command: echo open\n",
		"jobs/closed.yaml":     "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: closed\nspec:\n  scope: tax-hosts\n  run_type: bash\n  command: echo closed\n",
		"workflows/chain.yaml": "apiVersion: cronomicon.io/v1\nkind: Workflow\nmetadata:\n  name: chain\nspec:\n  steps:\n    - type: job\n      name: open\n    - type: job\n      name: closed\n",
	})
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, synced_at, repo_id, source_path, owner_agency) VALUES
	      ('j-open', 'open', 'git', 'bash', 'echo open', 'fin-hosts', 1, 't', ?, 'jobs/open.yaml', 'ag:FIN'),
	      ('j-closed', 'closed', 'git', 'bash', 'echo closed', 'tax-hosts', 1, 't', ?, 'jobs/closed.yaml', 'ag:FIN')`, repo, repo)
	exec(`INSERT INTO workflows (uid, name, source, steps, enabled, synced_at, repo_id, source_path, owner_agency)
	      VALUES ('w-chain', 'chain', 'git', '[{"type":"job","name":"open"},{"type":"job","name":"closed"}]', 1, 't', ?, 'workflows/chain.yaml', 'ag:FIN')`, repo)
	wf := "/api/v1/workflows/" + rowID(t, pool, `SELECT rowid FROM workflows WHERE uid = 'w-chain'`) + "/download"
	closed := "/api/v1/jobs/" + rowID(t, pool, `SELECT rowid FROM jobs WHERE uid = 'j-closed'`)

	contents := func(who string) (string, string) {
		t.Helper()
		rec := gateReq(t, h, http.MethodGet, wf, who, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s downloading the workflow = %d (%s)", who, rec.Code, rec.Body)
		}
		zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		readme := ""
		for _, f := range zr.File {
			names = append(names, f.Name)
			if f.Name == "README.txt" {
				rc, _ := f.Open()
				b, _ := io.ReadAll(rc)
				rc.Close()
				readme = string(b)
			}
		}
		sort.Strings(names)
		return strings.Join(names, " "), readme
	}
	// Whoever reads both jobs gets both.
	if got, _ := contents(gRoot); got != "README.txt jobs/closed.yaml jobs/open.yaml workflows/chain.yaml" {
		t.Errorf("a global administrator's zip holds %s", got)
	}
	if got, readme := contents(gFinAdmin); got != "README.txt jobs/open.yaml workflows/chain.yaml" ||
		!strings.Contains(readme, "the job closed, which a step of the workflow chain runs") {
		t.Errorf("FIN's administrator's zip holds %s\n%s", got, readme)
	}
	// The download and the job's own detail agree, for every member of the
	// cast: a job is in the zip exactly when its detail is read.
	leftOut := 0
	for _, who := range []string{gFinViewer, gFinOperator, gFinAdmin, gAllViewer, gRoot, gFinComposer} {
		detail := gateReq(t, h, http.MethodGet, closed, who, "").Code == http.StatusOK
		if !detail {
			leftOut++
		}
		rec := gateReq(t, h, http.MethodGet, wf, who, "")
		if rec.Code != http.StatusOK {
			continue // may not read the workflow at all
		}
		got, readme := contents(who)
		if in := strings.Contains(got, "jobs/closed.yaml"); in != detail {
			t.Errorf("%s reads the job's detail: %v, and finds it in the workflow's download: %v", who, detail, in)
		}
		if !detail && !strings.Contains(readme, "Left out, because you may not read them") {
			t.Errorf("%s: the README does not say a job was left out:\n%s", who, readme)
		}
	}
	if leftOut == 0 {
		t.Error("nobody in the cast is refused the closed job: the test asks nothing")
	}
}

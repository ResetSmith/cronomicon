package gitlab

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/config"
)

// Download files (2.6.0, question 278): the files of a Git-owned job or
// workflow with what it needs, read from the repository's objects at the
// commit it last synced, and a README naming what they do not carry.

const (
	dlJob = "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: nightly\nspec:\n  # the nightly backup\n  run_type: bash\n" +
		"  script_ref: nightly.sh\n  scheduleRefs:\n    - nightly-cron\n  become_password_secret: DB_PASS\n  ssh_credential: deploy-key\n"
	dlSchedule  = "apiVersion: cronomicon.io/v1\nkind: Schedule\nmetadata:\n  name: nightly-cron\nspec:\n  cron: '0 2 * * *'\n  skipCalendars:\n    - holidays\n"
	dlProject   = "apiVersion: cronomicon.io/v1\nkind: Script\nmetadata:\n  name: proj\nspec:\n  run_type: ansible\n  project_root: scripts/proj\n  entry: scripts/proj/site.yml\n"
	dlPlay      = "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: play\nspec:\n  script_ref: proj\n"
	dlElsewhere = "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: elsewhere\nspec:\n  run_type: bash\n  command: echo elsewhere\n  scope: second\n"
	dlChain     = "apiVersion: cronomicon.io/v1\nkind: Workflow\nmetadata:\n  name: chain\nspec:\n  steps:\n" +
		"    - type: job\n      name: nightly\n" +
		"    - type: parallel\n      name: both\n      jobs:\n        - type: job\n          name: elsewhere\n        - type: job\n          name: app-job\n          jobSource: cronomicon\n" +
		"    - type: workflow\n      name: then\n      workflow: sub\n"
	dlSub = "apiVersion: cronomicon.io/v1\nkind: Workflow\nmetadata:\n  name: sub\nspec:\n  steps:\n    - type: job\n      name: play\n    - type: workflow\n      name: back\n      workflow: chain\n"
)

type dlFixture struct {
	t   *testing.T
	reg *Registry
	svc *Service
}

func newDownloadFixture(t *testing.T) *dlFixture {
	t.Helper()
	a, repo, remote := newSyncFixture(t)
	if _, err := a.db.Exec(`INSERT INTO calendars (source, name, created_by, created_at, owner_agency) VALUES ('cronomicon', 'holidays', 't', 't', ?)`, fixtureAgency); err != nil {
		t.Fatal(err)
	}
	// A link in the project directory to a file of the server, as an agency's
	// checkout could hold one.
	if err := os.MkdirAll(filepath.Join(remote, "scripts", "proj"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hostname", filepath.Join(remote, "scripts", "proj", "leak")); err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("scripts/proj/leak"); err != nil {
		t.Fatal(err)
	}
	grCommitFiles(t, repo, remote, map[string]string{
		"scripts/nightly.sh":            "#!/bin/sh\necho nightly\n",
		"scripts/proj.yaml":             dlProject,
		"scripts/proj/site.yml":         "- hosts: localhost\n  gather_facts: false\n  tasks: []\n",
		"scripts/proj/roles/r/main.yml": "- debug: msg=hi\n",
		"schedules/nightly-cron.yaml":   dlSchedule,
		"inventory/second.ini":          "# cronomicon:v1 owner=t\n[web]\nweb9 ansible_host=10.0.0.9\n",
		"jobs/nightly.yaml":             dlJob,
		"jobs/play.yaml":                dlPlay,
		"jobs/elsewhere.yaml":           dlElsewhere,
		"workflows/chain.yaml":          dlChain,
		"workflows/sub.yaml":            dlSub,
	}, "the definitions")
	if r := grSync(t, a, "the repository"); r.Status != "success" {
		t.Fatalf("the sync: %s %s", r.Status, r.ErrorMessage)
	}
	reg := NewRegistry(a.db, slog.New(slog.NewTextHandler(io.Discard, nil)), &config.Config{})
	reg.services[fixtureRepo] = a
	reg.cloneDir = func(string) string { return a.cloneDir }
	return &dlFixture{t: t, reg: reg, svc: a}
}

func (f *dlFixture) uid(table, name string) string {
	f.t.Helper()
	uid := grString(f.t, f.svc.db, `SELECT uid FROM `+table+` WHERE name = ? AND repo_id = ?`, name, fixtureRepo)
	if uid == "" {
		f.t.Fatalf("%s %s was not synced", table, name)
	}
	return uid
}

func dlPaths(res *DownloadResult) string {
	var out []string
	for _, f := range res.Files {
		out = append(out, f.Role+" "+f.Path)
	}
	return strings.Join(out, "\n")
}

func TestADownloadCarriesAJobWithWhatItNeeds(t *testing.T) {
	f := newDownloadFixture(t)
	before := grString(t, f.svc.db, `SELECT COUNT(*) FROM change_log`) + "/" + grString(t, f.svc.db, `SELECT COUNT(*) FROM activity`)
	res, err := f.reg.Download(context.Background(), DownloadRequest{Kind: "job", UID: f.uid("jobs", "nightly")})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := dlPaths(res), "job jobs/nightly.yaml\nschedule schedules/nightly-cron.yaml\nscript scripts/nightly.sh"; got != want {
		t.Errorf("the files:\n%s\nwant:\n%s", got, want)
	}
	// As the repository holds them, byte for byte: nothing is stamped.
	for _, file := range res.Files {
		if file.Path == "jobs/nightly.yaml" && (!strings.Contains(string(file.Content), "# the nightly backup") || strings.Contains(string(file.Content), "origin")) {
			t.Errorf("the job's file is not as committed:\n%s", file.Content)
		}
	}
	for _, want := range []string{
		"the files of the job nightly", "jobs/nightly.yaml  scope: " + fixtureScope,
		"DB_PASS", "deploy-key", "holidays",
	} {
		if !strings.Contains(res.Readme, want) {
			t.Errorf("the README does not say %q:\n%s", want, res.Readme)
		}
	}
	// Nothing is recorded: a download is a read.
	if after := grString(t, f.svc.db, `SELECT COUNT(*) FROM change_log`) + "/" + grString(t, f.svc.db, `SELECT COUNT(*) FROM activity`); after != before {
		t.Errorf("a download wrote to the logs: %s, then %s", before, after)
	}
}

func TestADownloadOfAWorkflowFollowsItsSteps(t *testing.T) {
	f := newDownloadFixture(t)
	res, err := f.reg.Download(context.Background(), DownloadRequest{Kind: "workflow", UID: f.uid("workflows", "chain")})
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"job jobs/elsewhere.yaml", "job jobs/nightly.yaml", "job jobs/play.yaml",
		"schedule schedules/nightly-cron.yaml",
		"script scripts/nightly.sh", "script scripts/proj.yaml", "script scripts/proj/roles/r/main.yml", "script scripts/proj/site.yml",
		"workflow workflows/chain.yaml", "workflow workflows/sub.yaml",
	}, "\n")
	if got := dlPaths(res); got != want {
		t.Errorf("the files:\n%s\nwant:\n%s", got, want)
	}
	for _, s := range []string{
		// No job of that name is the agency's (2.6.1: one built in the app
		// would come as a rendered file, TestHO7_*).
		"the job app-job, which a step of the workflow chain runs",
		"scripts/proj/leak", // the link: left out, and named
		"jobs/elsewhere.yaml  scope: second",
	} {
		if !strings.Contains(res.Readme, s) {
			t.Errorf("the README does not say %q:\n%s", s, res.Readme)
		}
	}
	for _, file := range res.Files {
		if strings.Contains(file.Path, "leak") {
			t.Errorf("the link was followed or copied: %s", file.Path)
		}
	}

	// A caller who may not read the scope `second`: its job is left out, with
	// its name, and nothing else of it comes.
	res, err = f.reg.Download(context.Background(), DownloadRequest{Kind: "workflow", UID: f.uid("workflows", "chain"),
		MayReadJob: func(agency, scope string) bool { return agency == fixtureAgency && scope != "second" }})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(dlPaths(res), "elsewhere") || !strings.Contains(res.Readme, "Left out, because you may not read them") ||
		!strings.Contains(res.Readme, "the job elsewhere, which a step of the workflow chain runs") {
		t.Errorf("a job the caller may not read:\n%s\n%s", dlPaths(res), res.Readme)
	}
	if !strings.Contains(dlPaths(res), "jobs/nightly.yaml") {
		t.Errorf("the jobs the caller may read are missing:\n%s", dlPaths(res))
	}
}

func TestADownloadIsRefusedWhereThereAreNoFiles(t *testing.T) {
	f := newDownloadFixture(t)
	ctx := context.Background()
	code := func(err error) string {
		var e *DownloadError
		if errors.As(err, &e) {
			return e.Code
		}
		return ""
	}
	// A job built in the app had no files until 2.6.1 (422 not_in_git); it is
	// rendered now (HO-7, TestHO7_*).
	if _, err := f.reg.Download(ctx, DownloadRequest{Kind: "job", UID: "no-such"}); code(err) != "not_found" {
		t.Errorf("no such job: %v, want not_found", err)
	}
	if _, err := f.reg.Download(ctx, DownloadRequest{Kind: "schedule", UID: "no-such"}); code(err) != "not_found" {
		t.Errorf("no such schedule: %v, want not_found", err)
	}
	if _, err := f.reg.Download(ctx, DownloadRequest{Kind: "script", UID: "x"}); code(err) != "validation_failed" {
		t.Errorf("another kind: %v, want validation_failed", err)
	}
	// A Git row that records no file (damage): refused, not rendered.
	if _, err := f.svc.db.Exec(`INSERT INTO jobs (uid, name, source, run_type, command, enabled, scope, synced_at, owner_agency, repo_id)
	                            VALUES ('u-nofile', 'no-file', 'git', 'bash', 'true', 1, ?, 't', ?, ?)`, fixtureScope, fixtureAgency, fixtureRepo); err != nil {
		t.Fatal(err)
	}
	if _, err := f.reg.Download(ctx, DownloadRequest{Kind: "job", UID: "u-nofile"}); code(err) != "unreadable" {
		t.Errorf("a Git job with no file: %v, want unreadable", err)
	}
	// The repository has no synced commit to read.
	uid := f.uid("jobs", "nightly")
	if _, err := f.svc.db.Exec(`UPDATE git_repos SET last_sha = NULL WHERE id = ?`, fixtureRepo); err != nil {
		t.Fatal(err)
	}
	if _, err := f.reg.Download(ctx, DownloadRequest{Kind: "job", UID: uid}); code(err) != "unsynced" {
		t.Errorf("an unsynced repository: %v, want unsynced", err)
	}
}

// A file whose path is not a clean one inside the repository never reaches
// the zip: whoever unpacks it is another agency's.
func TestADownloadLeavesOutAnUnsafePath(t *testing.T) {
	st := &downloadState{files: map[string]DownloadedFile{}}
	for _, p := range []string{"scripts/proj/../../etc/cron.d/x", "../x", "/etc/passwd", "scripts\\..\\x", ".git/config", "a//b", "scripts/./x"} {
		if err := st.add(CommitFile{Path: p, Content: []byte("x")}, "script"); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
	if err := st.add(CommitFile{Path: "scripts/ok.sh", Content: []byte("x")}, "script"); err != nil {
		t.Fatal(err)
	}
	if len(st.files) != 1 || st.files["scripts/ok.sh"].Role != "script" || len(st.unsafe) != 7 {
		t.Errorf("taken %v, left out %v", st.files, st.unsafe)
	}
}

// One file is read where one file is meant (the review of DS4). A job's
// `scriptPath` that names a directory, `jobs` itself for one, brought every
// file under it into the zip as "script", past the question of which jobs the
// caller may read: it is refused. And a project directory over the bound is
// refused on its files' sizes, before any of them is read.
func TestADownloadReadsOneFileWhereOneIsMeant(t *testing.T) {
	a, repo, remote := newSyncFixture(t)
	grCommitFiles(t, repo, remote, map[string]string{
		"jobs/dir.yaml":        "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: dir\nspec:\n  run_type: bash\n  scriptPath: jobs\n",
		"jobs/secret.yaml":     "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: secret\nspec:\n  run_type: bash\n  command: echo other\n",
		"scripts/big.yaml":     "apiVersion: cronomicon.io/v1\nkind: Script\nmetadata:\n  name: big\nspec:\n  run_type: ansible\n  project_root: scripts/big\n  entry: scripts/big/site.yml\n",
		"scripts/big/site.yml": "- hosts: localhost\n  tasks: []\n",
		"jobs/big.yaml":        "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: big\nspec:\n  script_ref: big\n",
	}, "a job whose scriptPath is a directory, and a project")
	grSync(t, a, "the repository")
	reg := NewRegistry(a.db, slog.New(slog.NewTextHandler(io.Discard, nil)), &config.Config{})
	reg.cloneDir = func(string) string { return a.cloneDir }
	uid := grString(t, a.db, `SELECT COALESCE((SELECT uid FROM jobs WHERE name = 'dir' AND repo_id = ?), '')`, fixtureRepo)
	if uid == "" {
		t.Skip("sync refuses a scriptPath that names a directory: nothing to download")
	}
	res, err := reg.Download(context.Background(), DownloadRequest{Kind: "job", UID: uid, MayReadJob: func(string, string) bool { return false }})
	var refused *DownloadError
	if !errors.As(err, &refused) || refused.Code != "unreadable" || !strings.Contains(refused.Message, "is a directory") {
		t.Errorf("a job whose scriptPath is a directory: %v, %v; want it refused as unreadable", res, err)
	}

	// The bound, held before the read: with 10 bytes left, the project
	// directory (more than that) is refused.
	big := grString(t, a.db, `SELECT uid FROM jobs WHERE name = 'big' AND repo_id = ?`, fixtureRepo)
	st := &downloadState{ctx: context.Background(), r: reg, repo: fixtureRepo, cloneDir: a.cloneDir, size: MaxDownloadBytes - 10,
		files: map[string]DownloadedFile{}, scriptsSeen: map[string]bool{}, schedulesSeen: map[string]bool{}, calendars: map[string]bool{}}
	st.sha = grString(t, a.db, `SELECT last_sha FROM git_repos WHERE id = ?`, fixtureRepo)
	if _, err := st.read("scripts/big", true); !errors.As(err, &refused) || refused.Code != "too_large" {
		t.Errorf("a directory over what is left of the bound: %v, want too_large", err)
	}
	if res, err := reg.Download(context.Background(), DownloadRequest{Kind: "job", UID: big}); err != nil || !strings.Contains(dlPaths(res), "scripts/big/site.yml") {
		t.Errorf("the project within the bound: %v, %v", res, err)
	}
}

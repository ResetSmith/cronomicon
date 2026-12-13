package gitlab

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/ResetSmith/cronomicon/internal/config"
)

// 2.6.1 HO-7: Download files for a definition built in the app. The same zip
// as a Git definition's, with the definitions built in the app rendered
// (render.go) and everything else the repository's bytes.

// ho7Fixture is rtFiles' repository, synced, with a registry to download
// from. made makes the named definitions ones built in the app, as a return
// would leave them; "" makes every one of them so.
func ho7Fixture(t *testing.T) (*Registry, *Service) {
	t.Helper()
	svc := rtSync(t, rtFiles())
	reg := NewRegistry(svc.db, slog.New(slog.NewTextHandler(io.Discard, nil)), &config.Config{})
	reg.services[fixtureRepo] = svc
	reg.cloneDir = func(string) string { return svc.cloneDir }
	return reg, svc
}

func ho7MakeApp(t *testing.T, svc *Service, table string, names ...string) {
	t.Helper()
	// Its file leaves the repository, as a definition built in the app has
	// none (one whose file is still there is held by the app, DS-3, and its
	// rendering takes another path: TestHO7_ARenderedFileDoesNotTakeAPathTheRepositoryHolds).
	var paths []string
	for _, name := range names {
		p := grString(t, svc.db, `SELECT COALESCE(source_path, '') FROM `+table+` WHERE name = ? AND source = 'git'`, name)
		if p == "" {
			t.Fatalf("%s %s is not a Git definition of the fixture", table, name)
		}
		paths = append(paths, p)
	}
	repo, err := gogit.PlainOpen(svc.repoURL)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if _, err := wt.Remove(p); err != nil {
			t.Fatalf("remove %s: %v", p, err)
		}
	}
	if _, err := wt.Commit("made in the app", &gogit.CommitOptions{
		Author: &object.Signature{Name: "t", Email: "t@example.com", When: time.Now()},
	}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if r := svc.SyncBlocking(context.Background(), "manual"); r.Status == "failed" {
			t.Fatalf("the sync after the files left: %s", r.ErrorMessage)
		}
	}()
	for _, name := range names {
		res, err := svc.db.Exec(`UPDATE `+table+` SET source = 'cronomicon', repo_id = NULL, source_path = NULL, synced_at = NULL
		                          WHERE name = ? AND source = 'git'`, name)
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			t.Fatalf("%s %s is not a Git definition of the fixture", table, name)
		}
		kind := strings.TrimSuffix(table, "s")
		if table != "schedules" {
			for _, sat := range []string{"definition_schedules", "reactions"} {
				if _, err := svc.db.Exec(`UPDATE `+sat+` SET owner_source = 'cronomicon' WHERE owner_kind = ? AND owner_name = ?`, kind, name); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

func ho7UID(t *testing.T, svc *Service, table, name string) string {
	t.Helper()
	uid := grString(t, svc.db, `SELECT uid FROM `+table+` WHERE name = ?`, name)
	if uid == "" {
		t.Fatalf("no %s %s", table, name)
	}
	return uid
}

func ho7File(res *DownloadResult, path string) string {
	for _, f := range res.Files {
		if f.Path == path {
			return string(f.Content)
		}
	}
	return ""
}

// A job built in the app comes with its script, from its agency's repository,
// and the schedules it names: the repository's file for one managed in Git,
// a rendering for one built in the app.
func TestHO7_AJobBuiltInTheAppDownloadsWithWhatItNeeds(t *testing.T) {
	reg, svc := ho7Fixture(t)
	ho7MakeApp(t, svc, "jobs", "full")
	ho7MakeApp(t, svc, "schedules", "weekly")
	before := grString(t, svc.db, `SELECT COUNT(*) FROM change_log`) + "/" + grString(t, svc.db, `SELECT COUNT(*) FROM activity`)

	res, err := reg.Download(context.Background(), DownloadRequest{Kind: "job", UID: ho7UID(t, svc, "jobs", "full")})
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"job jobs/full.yaml",
		"schedule schedules/cutover.yaml", "schedule schedules/nightly.yaml", "schedule schedules/weekly.yaml",
		"script scripts/play.yaml",
	}, "\n")
	if got := dlPaths(res); got != want {
		t.Errorf("the files:\n%s\nwant:\n%s", got, want)
	}
	if res.Commit == "" {
		t.Errorf("the download read the repository's files and names no commit")
	}
	// The job is rendered: by reference, and stating no source.
	job := ho7File(res, "jobs/full.yaml")
	for _, s := range []string{"script_ref: play\n", "scheduleRefs:\n", "become_password_secret: BECOME\n", "onName: up\n"} {
		if !strings.Contains(job, s) {
			t.Errorf("the rendered job does not say %q:\n%s", s, job)
		}
	}
	for _, s := range []string{"onSource", "site.yml", "uid"} {
		if strings.Contains(job, s) {
			t.Errorf("the rendered job says %q:\n%s", s, job)
		}
	}
	// The Git schedule is the repository's bytes; the app's is rendered.
	if got := ho7File(res, "schedules/nightly.yaml"); got != rtFiles()["schedules/nightly.yaml"] {
		t.Errorf("the Git schedule is not as committed:\n%s", got)
	}
	if got := ho7File(res, "schedules/weekly.yaml"); !strings.Contains(got, "interval: 7d\n") || !strings.Contains(got, "month-end") {
		t.Errorf("the schedule built in the app is not rendered whole:\n%s", got)
	}
	for _, s := range []string{
		"the files of the job full", "Built in the app",
		"jobs/full.yaml   (written by Cronomicon)", "schedules/weekly.yaml   (written by Cronomicon)",
		"It is in no\n  repository", "BECOME", "VP_PROD", "deploy-key", "holidays", "job up", "workflow sub",
	} {
		if !strings.Contains(res.Readme, s) {
			t.Errorf("the README does not say %q:\n%s", s, res.Readme)
		}
	}
	if strings.Contains(res.Readme, "schedules/nightly.yaml   (written") || strings.Contains(res.Readme, "scripts/play.yaml   (written") {
		t.Errorf("the README marks a file of the repository as written by Cronomicon:\n%s", res.Readme)
	}
	if after := grString(t, svc.db, `SELECT COUNT(*) FROM change_log`) + "/" + grString(t, svc.db, `SELECT COUNT(*) FROM activity`); after != before {
		t.Errorf("a download wrote to the logs: %s, then %s", before, after)
	}

	// A schedule alone, either owner.
	for name, rendered := range map[string]bool{"weekly": true, "nightly": false} {
		res, err := reg.Download(context.Background(), DownloadRequest{Kind: "schedule", UID: ho7UID(t, svc, "schedules", name)})
		if err != nil {
			t.Fatalf("the schedule %s: %v", name, err)
		}
		if got := dlPaths(res); got != "schedule schedules/"+name+".yaml" {
			t.Errorf("the schedule %s's files: %s", name, got)
		}
		if got := strings.Contains(res.Readme, "(written by Cronomicon)"); got != rendered {
			t.Errorf("the schedule %s: marked as rendered = %v, want %v", name, got, rendered)
		}
		if (res.Commit == "") != rendered {
			t.Errorf("the schedule %s: commit %q", name, res.Commit)
		}
	}
}

// A workflow brings every definition its steps reach, whoever owns each: a
// Git workflow the rendering of a job built in the app, a workflow built in
// the app its Git jobs' files.
func TestHO7_AWorkflowBringsItsStepsDefinitionsWhoeverOwnsThem(t *testing.T) {
	reg, svc := ho7Fixture(t)
	// chain stays in Git; of what it reaches, `full` and the sub-workflow are
	// built in the app.
	ho7MakeApp(t, svc, "jobs", "full")
	ho7MakeApp(t, svc, "workflows", "sub")
	res, err := reg.Download(context.Background(), DownloadRequest{Kind: "workflow", UID: ho7UID(t, svc, "workflows", "chain")})
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"job jobs/byfile.yaml", "job jobs/full.yaml", "job jobs/inline.yaml", "job jobs/oneline.yaml", "job jobs/up.yaml",
		"schedule schedules/cutover.yaml", "schedule schedules/nightly.yaml", "schedule schedules/weekly.yaml",
		"script scripts/body.sh", "script scripts/play.yaml",
		"workflow workflows/chain.yaml", "workflow workflows/sub.yaml",
	}, "\n")
	if got := dlPaths(res); got != want {
		t.Errorf("the files:\n%s\nwant:\n%s", got, want)
	}
	if got := ho7File(res, "workflows/chain.yaml"); got != rtFiles()["workflows/chain.yaml"] {
		t.Errorf("the Git workflow is not as committed")
	}
	for _, s := range []string{"jobs/full.yaml   (written by Cronomicon)", "workflows/sub.yaml   (written by Cronomicon)", "The repository's files are from"} {
		if !strings.Contains(res.Readme, s) {
			t.Errorf("the README does not say %q:\n%s", s, res.Readme)
		}
	}
	if strings.Contains(res.Readme, "jobs/up.yaml   (written") {
		t.Errorf("a Git job is marked as written by Cronomicon:\n%s", res.Readme)
	}

	// The caller may not read `full`'s scope: left out and named, rendered or not.
	res, err = reg.Download(context.Background(), DownloadRequest{Kind: "workflow", UID: ho7UID(t, svc, "workflows", "chain"),
		MayReadJob: func(_, _ string) bool { return false }})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(dlPaths(res), "job ") || !strings.Contains(res.Readme, "the job full, which a step of the workflow chain runs") {
		t.Errorf("a job the caller may not read was taken, or is not named:\n%s\n%s", dlPaths(res), res.Readme)
	}
}

// A definition built in the app that has no file form: the one asked for is
// refused with the reason; one a workflow reaches is left out and named.
func TestHO7_ADefinitionWithNoFileFormIsRefusedOrLeftOut(t *testing.T) {
	reg, svc := ho7Fixture(t)
	ho7MakeApp(t, svc, "jobs", "up")
	ho7MakeApp(t, svc, "workflows", "sub", "chain")
	pinSteps(t, svc.db)
	// `sub` runs `up`, pinned; `up` becomes another agency's.
	if _, err := svc.db.Exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-other', 'Other', 't')`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.db.Exec(`UPDATE jobs SET owner_agency = 'ag-other' WHERE name = 'up'`); err != nil {
		t.Fatal(err)
	}

	_, err := reg.Download(context.Background(), DownloadRequest{Kind: "workflow", UID: ho7UID(t, svc, "workflows", "sub")})
	var refused *DownloadError
	if !errors.As(err, &refused) || refused.Code != "no_file_form" || refused.Status != 422 || !strings.Contains(refused.Message, "another agency") {
		t.Fatalf("a workflow with a step that has no file form: %v, want 422 no_file_form", err)
	}

	// `chain` reaches `sub`: the rest comes, and `sub` is named with why.
	// (chain's own first step is pinned to `up` too, so it is made a step by
	// name here: what is under test is the dependency.)
	if _, err := svc.db.Exec(`UPDATE workflows SET steps = '[{"type":"workflow","workflow":"sub"},{"type":"job","name":"oneline"}]' WHERE name = 'chain'`); err != nil {
		t.Fatal(err)
	}
	res, err := reg.Download(context.Background(), DownloadRequest{Kind: "workflow", UID: ho7UID(t, svc, "workflows", "chain")})
	if err != nil {
		t.Fatal(err)
	}
	if got := dlPaths(res); strings.Contains(got, "workflows/sub.yaml") || !strings.Contains(got, "job jobs/oneline.yaml") {
		t.Errorf("the files:\n%s", got)
	}
	if !strings.Contains(res.Readme, "Left out: built in the app, and with no file form:") || !strings.Contains(res.Readme, "another agency") {
		t.Errorf("the README does not name the workflow left out:\n%s", res.Readme)
	}
}

// A rendered file never takes the path of a file the repository holds.
func TestHO7_ARenderedFileDoesNotTakeAPathTheRepositoryHolds(t *testing.T) {
	reg, svc := ho7Fixture(t)
	// A job built in the app whose plain path, jobs/up.yaml, is the Git job
	// `up`'s file. (Its name differs: a name is one definition.)
	if _, err := svc.db.Exec(`INSERT INTO jobs (uid, name, source, run_type, command, enabled, scope, created_at, owner_agency)
	                          VALUES ('u-app', 'up?', 'cronomicon', 'bash', 'echo hi', 1, ?, 't', ?)`, fixtureScope, fixtureAgency); err != nil {
		t.Fatal(err)
	}
	res, err := reg.Download(context.Background(), DownloadRequest{Kind: "job", UID: "u-app"})
	if err != nil {
		t.Fatal(err)
	}
	if got := dlPaths(res); got != "job jobs/up-2.yaml" {
		t.Errorf("the files: %s, want job jobs/up-2.yaml (jobs/up.yaml is the repository's)", got)
	}
	if got := ho7File(res, "jobs/up-2.yaml"); !strings.Contains(got, "name: up?\n") {
		t.Errorf("the file's metadata.name is not the job's name:\n%s", got)
	}
	if res.Commit != "" {
		t.Errorf("nothing of the repository was read, and the download names commit %q", res.Commit)
	}
}

// The files of a workflow built in the app, committed to an empty repository
// and synced, are the same definitions: what a person who hands them to
// another agency, or to their own, gets.
func TestHO7_ADownloadOfAWorkflowBuiltInTheAppSyncsInAnEmptyRepository(t *testing.T) {
	reg, svc := ho7Fixture(t)
	ho7MakeApp(t, svc, "jobs", "up", "full", "inline", "byfile", "oneline")
	ho7MakeApp(t, svc, "workflows", "sub", "chain")
	ho7MakeApp(t, svc, "schedules", "nightly", "weekly", "cutover")
	pinSteps(t, svc.db)

	res, err := reg.Download(context.Background(), DownloadRequest{Kind: "workflow", UID: ho7UID(t, svc, "workflows", "chain")})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range res.Files {
		files[f.Path] = string(f.Content)
	}
	second := rtSync(t, files) // fails the test unless the sync is a clean success
	for table, want := range map[string]string{
		"jobs":      "byfile,full,inline,keep,oneline,up",
		"workflows": "chain,sub",
		"schedules": "cutover,nightly,weekly",
	} {
		if got := grString(t, second.db, `SELECT group_concat(name) FROM (SELECT name FROM `+table+` WHERE source = 'git' ORDER BY name)`); got != want {
			t.Errorf("%s synced from the download: %s, want %s", table, got, want)
		}
	}
}

// A repository with no synced commit stops a download only when something of
// the repository's is wanted: a job's script, not a schedule built in the app.
func TestHO7_AnUnsyncedRepositoryStopsOnlyWhatReadsIt(t *testing.T) {
	reg, svc := ho7Fixture(t)
	ho7MakeApp(t, svc, "jobs", "full")
	ho7MakeApp(t, svc, "schedules", "weekly")
	if _, err := svc.db.Exec(`UPDATE git_repos SET last_sha = NULL`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var refused *DownloadError
	if _, err := reg.Download(ctx, DownloadRequest{Kind: "job", UID: ho7UID(t, svc, "jobs", "full")}); !errors.As(err, &refused) ||
		refused.Code != "unsynced" || refused.Status != 409 {
		t.Errorf("a job built in the app whose script cannot be read: %v, want 409 unsynced", err)
	}
	if _, err := reg.Download(ctx, DownloadRequest{Kind: "job", UID: ho7UID(t, svc, "jobs", "up")}); !errors.As(err, &refused) || refused.Code != "unsynced" {
		t.Errorf("a Git job: %v, want 409 unsynced", err)
	}
	res, err := reg.Download(ctx, DownloadRequest{Kind: "schedule", UID: ho7UID(t, svc, "schedules", "weekly")})
	if err != nil {
		t.Fatalf("a schedule built in the app needs nothing of the repository: %v", err)
	}
	if got := dlPaths(res); got != "schedule schedules/weekly.yaml" {
		t.Errorf("the files: %s", got)
	}
}

// The review of HO1, finding 4: a path is the repository's when its tree holds
// it, not only when a synced row names it. A file sync skipped because the app
// holds its name is still there, and unpacking the zip over it would replace it.
func TestHO7_ARenderedFileDoesNotTakeAPathSyncSkipped(t *testing.T) {
	reg, svc := ho7Fixture(t)
	if _, err := svc.db.Exec(`INSERT INTO jobs (uid, name, source, run_type, command, enabled, scope, created_at, owner_agency)
	                          VALUES ('u-held', 'held', 'cronomicon', 'bash', 'echo hi', 1, ?, 't', ?)`, fixtureScope, fixtureAgency); err != nil {
		t.Fatal(err)
	}
	repo, err := gogit.PlainOpen(svc.repoURL)
	if err != nil {
		t.Fatal(err)
	}
	grCommitFiles(t, repo, svc.repoURL, map[string]string{
		"jobs/held.yaml": "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: held\nspec:\n  scope: " + fixtureScope + "\n  script_ref: play\n",
	}, "a file whose name the app holds")
	svc.SyncBlocking(context.Background(), "manual")
	if n := grString(t, svc.db, `SELECT COUNT(*) FROM jobs WHERE name = 'held'`); n != "1" {
		t.Fatalf("the file was not held: %s rows", n)
	}
	res, err := reg.Download(context.Background(), DownloadRequest{Kind: "job", UID: "u-held"})
	if err != nil {
		t.Fatal(err)
	}
	if got := dlPaths(res); got != "job jobs/held-2.yaml" {
		t.Errorf("the files: %s, want job jobs/held-2.yaml (jobs/held.yaml is in the repository, though no row names it)", got)
	}
}

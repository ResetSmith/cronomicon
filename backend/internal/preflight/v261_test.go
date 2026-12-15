package preflight

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
)

// HO-14: the 2.6.1 section, read from a 2.6.0 database (schema 1910), lists
// the files each repository's last sync refused that 2.6.1 accepts, from the
// problems it stored in 2.6.0's words: whether each starts to sync or stays
// refused for something else, and the kinds whose pruning comes back on.
func TestThe261SectionListsTheRefusedFilesItAccepts(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "pf261.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := db.MigrateTo(pool, 1910); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	empty, err := Build261(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	empty.Write(&b)
	if !strings.Contains(b.String(), "nothing starts to sync") {
		t.Errorf("an installation with no stored problem:\n%s", b.String())
	}

	problem := func(path, kind, message string) string {
		return `INSERT INTO git_sync_problems (repo_id, path, kind, severity, message, first_seen, last_seen, pass)
		        VALUES ('repo-fin', '` + path + `', '` + kind + `', 'error', '` + strings.ReplaceAll(message, "'", "''") + `', 't', 't', 'p')`
	}
	for _, q := range []string{
		`INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'FIN', 't')`,
		`INSERT INTO git_repos (id, agency_id, url, branch) VALUES ('repo-fin', 'ag-fin', 'https://git.example/fin.git', 'main')`,
		`INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency, created_at) VALUES ('s-n', 'night', 'cronomicon', '0 2 * * *', 'h', 'ag-fin', 't')`,
		`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, created_at, owner_agency) VALUES ('j-a', 'app-job', 'cronomicon', 'bash', 'true', 'fin-hosts', 1, 't', 'ag-fin')`,
		// 296: a scheduleRef to the agency's schedule built in the app, in
		// both of 2.6.0's words.
		problem("jobs/uses-night.yaml", "job", `spec.scheduleRefs: scheduleRef "night" does not resolve to any schedules/*.yaml`),
		problem("workflows/flow.yaml", "workflow", `spec.scheduleRefs: scheduleRef "night" names a schedule file that was not synced: a schedule built in the app holds the name (2.6.0: a name is one schedule per agency). Rename the schedule file and this reference`),
		// The same, with something else that still refuses the file.
		problem("jobs/two.yaml", "job", `spec.scheduleRefs: scheduleRef "night" does not resolve to any schedules/*.yaml`),
		problem("jobs/two.yaml", "job", `spec.script_ref: script_ref "gone" does not resolve to any script in scripts/`),
		// 297: a schedule with no cron, and a file that names it.
		problem("schedules/weekly.yaml", "schedule", `a Schedule must define spec.cron`),
		problem("jobs/uses-weekly.yaml", "job", `spec.scheduleRefs: scheduleRef "weekly" does not resolve to any schedules/*.yaml`),
		// 287: a reaction to a job only the app holds; and one to nothing.
		problem("jobs/reacts.yaml", "job", `spec.reactions[after].onName: no such job "app-job" (source git)`),
		problem("jobs/nobody.yaml", "job", `spec.reactions[after].onName: no such job "ghost" (source git)`),
		// A name the app holds: never turned pruning off, and still refused.
		problem("workflows/held.yaml", "workflow", `the workflow name "app-flow" is held by a workflow built in the app, so this file was not synced. Change the name`),
		// A reaction to a workflow in the recycle bin, which holds its name:
		// accepted, as sync accepts it (the review of HO4, finding 2).
		`INSERT INTO workflows (uid, name, source, steps, enabled, created_at, owner_agency, deleted_at) VALUES ('w-b', 'binned-flow', 'cronomicon', '[]', 1, 't', 'ag-fin', 't')`,
		problem("workflows/reacts-binned.yaml", "workflow", `spec.reactions[after].onName: no such workflow "binned-flow" (source git)`),
	} {
		if _, err := pool.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	rep, err := Build261(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]FileStart261{}
	for _, f := range rep.Files {
		got[f.Path] = f
	}
	for path, starts := range map[string]bool{
		"jobs/uses-night.yaml": true, "workflows/flow.yaml": true, "jobs/two.yaml": false, "workflows/reacts-binned.yaml": true,
		"schedules/weekly.yaml": true, "jobs/uses-weekly.yaml": true, "jobs/reacts.yaml": true,
	} {
		f, ok := got[path]
		if !ok {
			t.Errorf("%s is not listed", path)
			continue
		}
		if f.Agency != "FIN" || f.Repository != "https://git.example/fin.git" {
			t.Errorf("%s is listed under %s, %s", path, f.Agency, f.Repository)
		}
		if (len(f.Refused) == 0) != starts {
			t.Errorf("%s: starts to sync = %v, want %v (refused for %v)", path, len(f.Refused) == 0, starts, f.Refused)
		}
	}
	for _, path := range []string{"jobs/nobody.yaml", "workflows/held.yaml"} {
		if _, ok := got[path]; ok {
			t.Errorf("%s is listed, and 2.6.1 accepts nothing of it", path)
		}
	}
	// jobs/two.yaml still refuses a job file, so the jobs' pruning stays off;
	// every refused schedule file and workflow file is accepted.
	if strings.Join(rep.PruneBack, ",") != "FIN: https://git.example/fin.git: schedule,FIN: https://git.example/fin.git: workflow" {
		t.Errorf("pruning back on: %v", rep.PruneBack)
	}
	b.Reset()
	rep.Write(&b)
	for _, want := range []string{"jobs/reacts.yaml", "→ starts to sync, unless something its last sync did not reach refuses it",
		"→ still refused, for:", `script_ref "gone"`, "Pruning comes back on"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the section does not say %q:\n%s", want, b.String())
		}
	}
}

// The review of HO4, finding 1: a job confined to another agency's scope is
// refused without turning the jobs' pruning off, so beside it the jobs'
// pruning still comes back on when the other refusals are accepted.
func TestThe261SectionCountsOnlyWhatTurnedPruningOff(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "pf261b.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := db.MigrateTo(pool, 1910); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'FIN', 't')`,
		`INSERT INTO git_repos (id, agency_id, url, branch) VALUES ('repo-fin', 'ag-fin', 'https://git.example/fin.git', 'main')`,
		`INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency, created_at) VALUES ('s-n', 'night', 'cronomicon', '0 2 * * *', 'h', 'ag-fin', 't')`,
		`INSERT INTO git_sync_problems (repo_id, path, kind, severity, message, first_seen, last_seen, pass) VALUES
		 ('repo-fin', 'jobs/uses-night.yaml', 'job', 'error', 'spec.scheduleRefs: scheduleRef "night" does not resolve to any schedules/*.yaml', 't', 't', 'p'),
		 ('repo-fin', 'jobs/confined.yaml', 'job', 'error', 'spec.scope: the scope "tax-hosts" is not one of this repository''s agency''s scopes: a job in an agency''s repository must name a scope its agency owns; this job was not synced', 't', 't', 'p'),
		 ('repo-fin', 'jobs/twice.yaml', 'job', 'error', 'metadata.name: the job "x" is defined in more than one file of this repository (also in jobs/x.yaml): one of them is used and the others are ignored; give each its own name', 't', 't', 'p'),
		 ('global', 'jobs/leftover.yaml', 'job', 'error', 'spec.scheduleRefs: scheduleRef "night" does not resolve to any schedules/*.yaml', 't', 't', 'p')`,
	} {
		if _, err := pool.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	rep, err := Build261(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(rep.PruneBack, ",") != "FIN: https://git.example/fin.git: job" {
		t.Errorf("pruning back on: %v, want the jobs'", rep.PruneBack)
	}
	for _, f := range rep.Files {
		if f.Path == "jobs/leftover.yaml" {
			t.Errorf("the built-in agency's leftover repository, which never syncs, is listed")
		}
	}
}

// The review of HO6, finding 2: migration 1970 records a repository on
// github.com as GitHub's, and its deliveries move to the GitHub route; the
// section names each, so a hook or relay posting X-Gitlab-Token to the GitLab
// route is not refused unannounced after the upgrade.
func TestThe261SectionNamesTheRepositoriesWhoseWebhookMoves(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "pf261gh.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := db.MigrateTo(pool, 1910); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	rep, err := Build261(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	rep.Write(&b)
	if len(rep.GitHub) != 0 || !strings.Contains(b.String(), "No repository's address is on github.com") {
		t.Errorf("an installation with no repository:\n%s", b.String())
	}
	for _, q := range []string{
		`INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'FIN', 't'), ('ag-tax', 'TAX', 't')`,
		`INSERT INTO git_repos (id, agency_id, url, branch) VALUES ('repo-fin', 'ag-fin', 'https://github.com/fin/defs.git', 'main')`,
		`INSERT INTO git_repos (id, agency_id, url, branch) VALUES ('repo-tax', 'ag-tax', 'https://gitlab.example/tax.git', 'main')`,
	} {
		if _, err := pool.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	rep, err = Build261(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.GitHub) != 1 || rep.GitHub[0] != (GitHubRepo261{Agency: "FIN", Address: "https://github.com/fin/defs.git", ID: "repo-fin"}) {
		t.Errorf("the GitHub repositories: %+v", rep.GitHub)
	}
	b.Reset()
	rep.Write(&b)
	for _, want := range []string{"nothing starts to sync", "/api/v1/webhooks/github/<id>", "is refused (401)", "FIN: https://github.com/fin/defs.git (repo-fin)"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the section does not say %q:\n%s", want, b.String())
		}
	}
	if strings.Contains(b.String(), "tax.git") {
		t.Errorf("a GitLab repository is named:\n%s", b.String())
	}
}

package gitlab

import (
	"strings"
	"testing"
)

// 2.6.0 DS-3: a name is one definition per agency and kind. A file whose name
// a definition built in the app holds is not synced: a job, a workflow and a
// schedule of the agency's own (one in the recycle bin too, question 274), and
// a job the built-in agency holds in the app (its pool overlaps every
// agency's). Each is that file's problem in the repository's problems list,
// and no more: the sync is not partial and the other files are synced.
// Another agency's in-app definition of a name is nothing to this repository.
// A job whose scheduleRef names the held schedule is a dangling reference, as
// before (the sync is partial), and says why.
func TestAFileWhoseNameTheAppHoldsIsNotSynced(t *testing.T) {
	svc, repo, remote := newSyncFixture(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := svc.db.Exec(q, args...); err != nil {
			t.Fatalf("exec: %v\n%s", err, q)
		}
	}
	exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-b', 'Beta', 't')`)
	exec(`INSERT INTO jobs(uid, name, source, run_type, command, synced_at, owner_agency, deleted_at) VALUES
	      ('a1', 'held', 'cronomicon', 'bash', 'echo app', 't', ?, '2026-01-01T00:00:00Z'),
	      ('a2', 'central-held', 'cronomicon', 'bash', 'echo app', 't', 'global', NULL),
	      ('a3', 'beta-only', 'cronomicon', 'bash', 'echo app', 't', 'ag-b', NULL)`, fixtureAgency)
	exec(`INSERT INTO workflows(uid, name, source, steps, synced_at, owner_agency) VALUES ('aw', 'flow', 'cronomicon', '[]', 't', ?)`, fixtureAgency)
	exec(`INSERT INTO schedules(uid, name, source, cron, content_hash, owner_agency) VALUES ('as', 'yearly', 'cronomicon', '0 1 1 1 *', 'h', ?)`, fixtureAgency)

	grCommitFiles(t, repo, remote, map[string]string{
		"jobs/held.yaml":         jobYAML("held"),
		"jobs/central-held.yaml": jobYAML("central-held"),
		"jobs/beta-only.yaml":    jobYAML("beta-only"),
		"schedules/yearly.yaml":  grSchedule("0 3 1 1 *"),
		"workflows/flow.yaml": "apiVersion: cronomicon.io/v1\nkind: Workflow\nmetadata:\n  name: flow\nspec:\n  steps:\n" +
			"    - type: job\n      name: keep\n",
	}, "files whose names the app holds")
	res := grSync(t, svc, "sync")
	if res.Status != "success" {
		t.Errorf("sync status = %q (%s), want success: a held name is the file's problem and no more", res.Status, res.ErrorMessage)
	}
	for _, q := range []struct{ what, query string }{
		{"the job held by a binned in-app job", `SELECT COUNT(*) FROM jobs WHERE source='git' AND name='held'`},
		{"the job held by the built-in agency's in-app job", `SELECT COUNT(*) FROM jobs WHERE source='git' AND name='central-held'`},
		{"the workflow", `SELECT COUNT(*) FROM workflows WHERE source='git' AND name='flow'`},
		{"the schedule", `SELECT COUNT(*) FROM schedules WHERE source='git' AND name='yearly'`},
	} {
		if n := grCount(t, svc.db, q.query); n != 0 {
			t.Errorf("%s was synced", q.what)
		}
	}
	for _, name := range []string{"keep", "beta-only"} {
		if n := grCount(t, svc.db, `SELECT COUNT(*) FROM jobs WHERE source='git' AND name=?`, name); n != 1 {
			t.Errorf("the job %s was not synced", name)
		}
	}
	problems := map[string]string{}
	rows, err := svc.db.Query(`SELECT path, message FROM git_sync_problems WHERE repo_id = ? AND severity = 'error'`, fixtureRepo)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var p, m string
		_ = rows.Scan(&p, &m)
		problems[p] = m
	}
	rows.Close()
	for path, want := range map[string]string{
		"jobs/held.yaml":         `the job name "held" is held by a job built in the app`,
		"jobs/central-held.yaml": `the job name "central-held" is held`,
		"workflows/flow.yaml":    `the workflow name "flow" is held`,
		"schedules/yearly.yaml":  `the schedule name "yearly" is held`,
	} {
		if !strings.Contains(problems[path], want) {
			t.Errorf("the problem of %s = %q, want it to say %q", path, problems[path], want)
		}
	}
	if !strings.Contains(problems["jobs/held.yaml"], "recycle bin") {
		t.Errorf("the problem does not say a binned definition holds its name: %q", problems["jobs/held.yaml"])
	}

	// A job naming the held schedule: not synced, and says why.
	grCommitFiles(t, repo, remote, map[string]string{
		"jobs/uses-yearly.yaml": strings.Replace(grYearlyGitJob, "git-job", "uses-yearly", 1),
	}, "a job naming the held schedule")
	res = grSync(t, svc, "sync with the reference")
	if n := grCount(t, svc.db, `SELECT COUNT(*) FROM jobs WHERE source='git' AND name='uses-yearly'`); n != 0 {
		t.Error("the job naming the held schedule was synced")
	}
	if !strings.Contains(res.ErrorMessage, `scheduleRef "yearly" names a schedule file that was not synced`) {
		t.Errorf("the reference's error = %q", res.ErrorMessage)
	}

	// The app's job purged: the file syncs.
	exec(`DELETE FROM jobs WHERE uid = 'a1'`)
	grSync(t, svc, "sync after the purge")
	if n := grCount(t, svc.db, `SELECT COUNT(*) FROM jobs WHERE source='git' AND name='held'`); n != 1 {
		t.Error("the file did not sync once the app's job was purged")
	}
	if n := grCount(t, svc.db, `SELECT COUNT(*) FROM git_sync_problems WHERE repo_id = ? AND path = 'jobs/held.yaml'`, fixtureRepo); n != 0 {
		t.Error("the file's problem was not cleared")
	}
}

// 2.6.0, question 275 (a): a workflow of the repository may go on naming a job
// or sub-workflow the repository does not hold (it runs the agency's one built
// in the app), and sync warns of it, as a warning in the repository's
// problems: the sync is not partial and the workflow is synced. A step whose
// jobSource is git, or cronomicon beside the repository's own job of the
// name, cannot be answered (question 276), and is warned of as failing.
func TestSyncWarnsOfAStepTheRepositoryDoesNotHold(t *testing.T) {
	svc, repo, remote := newSyncFixture(t)
	grCommitFiles(t, repo, remote, map[string]string{
		"jobs/here.yaml": jobYAML("here"),
		"workflows/flow.yaml": "apiVersion: cronomicon.io/v1\nkind: Workflow\nmetadata:\n  name: flow\nspec:\n  steps:\n" +
			"    - {type: job, name: here}\n" +
			"    - {type: job, name: app-made}\n" +
			"    - {type: job, name: gone-git, jobSource: git}\n" +
			"    - {type: job, name: here, jobSource: cronomicon}\n" +
			"    - {type: workflow, workflow: app-flow}\n",
	}, "a workflow naming what the repository does not hold")
	res := grSync(t, svc, "sync")
	if res.Status != "success" {
		t.Fatalf("sync status = %q (%s), want success: these are warnings", res.Status, res.ErrorMessage)
	}
	if n := grCount(t, svc.db, `SELECT COUNT(*) FROM workflows WHERE source='git' AND name='flow'`); n != 1 {
		t.Fatal("the workflow was not synced")
	}
	var all []string
	rows, err := svc.db.Query(`SELECT message FROM git_sync_problems WHERE repo_id = ? AND path = 'workflows/flow.yaml' AND severity = 'warning'`, fixtureRepo)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var m string
		_ = rows.Scan(&m)
		all = append(all, m)
	}
	rows.Close()
	joined := strings.Join(all, "\n")
	for _, want := range []string{
		"names a job this repository does not hold: it runs the agency's job of that name built in the app",
		"job app-made",
		"names a job this repository does not hold, with jobSource git: the step fails",
		"job gone-git",
		"says jobSource: cronomicon, but this repository holds a job of that name",
		"sub-workflow step names a workflow this repository does not hold",
		"step app-flow",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("the warnings do not say %q:\n%s", want, joined)
		}
	}
	if strings.Count(joined, "job here") != 1 {
		t.Errorf("the step on the repository's own job is warned of (or the jobSource: cronomicon one is not):\n%s", joined)
	}
}

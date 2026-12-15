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
	// 2.6.0 DS5: the sentence is read on Settings → Repositories and in the
	// notice, in the app: it says which name to change where, never "here",
	// and never to rename the app's (DS6: a name is fixed once a definition is
	// built in the app, so the remedy there is delete and purge).
	if m := problems["jobs/held.yaml"]; !strings.Contains(m, "Change the name in this file, or delete the app's job and purge it from the recycle bin") ||
		strings.Contains(m, " here") || strings.Contains(m, "or rename") {
		t.Errorf("the held-name problem does not say what to change where: %q", m)
	}
	if !strings.Contains(problems["jobs/held.yaml"], "recycle bin") {
		t.Errorf("the problem does not say a binned definition holds its name: %q", problems["jobs/held.yaml"])
	}

	// A job naming the held schedule. Until 2.6.1 it was not synced; since
	// HO-15 (question 296) a scheduleRef the repository does not hold is the
	// agency's schedule of that name built in the app, which is the one that
	// holds the name: the job syncs, its entry is that schedule's, and the
	// repository's problems say it refers to a schedule it does not hold.
	grCommitFiles(t, repo, remote, map[string]string{
		"jobs/uses-yearly.yaml": strings.Replace(grYearlyGitJob, "git-job", "uses-yearly", 1),
	}, "a job naming the held schedule")
	res = grSync(t, svc, "sync with the reference")
	if n := grCount(t, svc.db, `SELECT COUNT(*) FROM jobs WHERE source='git' AND name='uses-yearly'`); n != 1 {
		t.Errorf("the job naming the schedule built in the app was not synced: %s", res.ErrorMessage)
	}
	if got := grString(t, svc.db, `SELECT COALESCE(ds.schedule_uid, '') = (SELECT uid FROM schedules WHERE source = 'cronomicon' AND name = 'yearly')
	                                  FROM definition_schedules ds JOIN jobs j ON j.uid = ds.owner_uid
	                                 WHERE j.name = 'uses-yearly' AND ds.source_ref = 'yearly'`); got != "1" {
		t.Errorf("the job's entry is not the app's schedule's: %q", got)
	}
	if n := grCount(t, svc.db, `SELECT COUNT(*) FROM git_sync_problems WHERE severity = 'warning' AND path = 'jobs/uses-yearly.yaml'
	                              AND message LIKE '%is the agency''s schedule of that name built in the app%'`); n != 1 {
		t.Error("the repository's problems do not say the file refers to a schedule built in the app")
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

// The review of DS3, finding 1: a job file with no metadata.name is stored
// under its target host's name, and the held-name filter asks THAT name. Until
// then it asked the empty name, and the file landed beside the agency's in-app
// job of the target host's name: one name held in both sources by one agency,
// which the engine then refuses.
func TestANamelessJobFileIsJudgedByTheNameItIsStoredUnder(t *testing.T) {
	svc, repo, remote := newSyncFixture(t)
	if _, err := svc.db.Exec(`INSERT INTO jobs(uid, name, source, run_type, command, synced_at, owner_agency) VALUES
	      ('a-host', 'hosta', 'cronomicon', 'bash', 'echo app', 't', ?)`, fixtureAgency); err != nil {
		t.Fatal(err)
	}
	grCommitFiles(t, repo, remote, map[string]string{
		"jobs/nameless.yaml": "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata: {}\nspec:\n  run_type: bash\n  command: echo hi\n  target_host: hosta\n",
		"jobs/named.yaml":    jobYAML("named"),
	}, "a job file with no name")
	grSync(t, svc, "sync")
	if n := grCount(t, svc.db, `SELECT COUNT(*) FROM jobs WHERE source = 'git' AND name = 'hosta'`); n != 0 {
		t.Fatal("the nameless file was stored beside the agency's in-app job of its target host's name")
	}
	if n := grCount(t, svc.db, `SELECT COUNT(*) FROM git_sync_problems WHERE repo_id = ? AND path = 'jobs/nameless.yaml' AND message LIKE '%"hosta" is held%'`, fixtureRepo); n != 1 {
		t.Error("the nameless file's problem does not name the name it would be stored under")
	}
	if n := grCount(t, svc.db, `SELECT COUNT(*) FROM jobs WHERE source = 'git' AND name = 'named'`); n != 1 {
		t.Error("the other file was not synced")
	}
}

// The review of DS3, finding 2: a job file dropped this sync for another
// problem is still the repository's (pruning is off, its stored row answers
// the step), so a step naming it is not warned of as held by nothing.
func TestAStepOnAJobFileDroppedForAnotherProblemIsNotWarnedOf(t *testing.T) {
	svc, repo, remote := newSyncFixture(t)
	grCommitFiles(t, repo, remote, map[string]string{
		"jobs/broken.yaml": "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: broken\nspec:\n  script_ref: no-such-script\n",
		"workflows/flow.yaml": "apiVersion: cronomicon.io/v1\nkind: Workflow\nmetadata:\n  name: flow\nspec:\n  steps:\n" +
			"    - {type: job, name: broken}\n",
	}, "a workflow naming a job file that does not validate")
	grSync(t, svc, "sync")
	if n := grCount(t, svc.db, `SELECT COUNT(*) FROM git_sync_problems WHERE repo_id = ? AND path = 'workflows/flow.yaml' AND message LIKE '%does not hold%'`, fixtureRepo); n != 0 {
		t.Error("the step on the repository's own (dropped) job file is warned of as held by nothing")
	}
	if n := grCount(t, svc.db, `SELECT COUNT(*) FROM git_sync_problems WHERE repo_id = ? AND path = 'jobs/broken.yaml'`, fixtureRepo); n == 0 {
		t.Error("the job file's own problem is not there: the fixture does not drop it")
	}
}

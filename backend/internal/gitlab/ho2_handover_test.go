package gitlab

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	gogit "github.com/go-git/go-git/v5"
)

// 2.6.1 HO-2 to HO-5: a definition built in the app is handed over to its
// agency's repository, through a real repository and a real sync, and stays
// itself: one row, its uid, and everything that refers to it.

type ho2Fixture struct {
	t      *testing.T
	svc    *Service
	repo   *gogit.Repository
	remote string
}

func newHO2Fixture(t *testing.T) *ho2Fixture {
	t.Helper()
	svc, repo, remote := newSyncFixture(t)
	f := &ho2Fixture{t: t, svc: svc, repo: repo, remote: remote}
	for _, cal := range []string{"holidays", "month-end"} {
		f.exec(`INSERT INTO calendars (source, name, global, record_suppressed, created_at, owner_agency) VALUES ('cronomicon', ?, 0, 0, 't', ?)`,
			cal, fixtureAgency)
	}
	f.commit(map[string]string{rtScripts: rtPlay})
	f.sync()
	return f
}

func (f *ho2Fixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.svc.db.Exec(q, args...); err != nil {
		f.t.Fatalf("%v\n%s", err, q)
	}
}

func (f *ho2Fixture) str(q string, args ...any) string {
	f.t.Helper()
	return grString(f.t, f.svc.db, q, args...)
}

func (f *ho2Fixture) commit(files map[string]string) {
	f.t.Helper()
	grCommitFiles(f.t, f.repo, f.remote, files, "files")
}

func (f *ho2Fixture) sync() SyncResult {
	f.t.Helper()
	return f.svc.SyncBlocking(context.Background(), "manual")
}

// appJob makes a job built in the app on the fixture's script and scope, with
// a revision as a save in the app writes one.
func (f *ho2Fixture) appJob(uid, name string) {
	f.t.Helper()
	f.exec(`INSERT INTO jobs (uid, name, source, run_type, scope, enabled, created_at, created_by, owner_agency,
	                          script_ref, script_uid, command, tags, description)
	        VALUES (?, ?, 'cronomicon', 'ansible', ?, 1, 't', 'maker', ?, 'play',
	                (SELECT uid FROM scripts WHERE name = 'play'), 'site.yml', '["kept-tag"]', 'Built in the app')`,
		uid, name, fixtureScope, fixtureAgency)
	f.exec(`INSERT INTO definition_revisions (id, kind, source, name, revision_no, action, actor, created_at, snapshot_json, snapshot_digest, uid)
	        VALUES (?, 'job', 'cronomicon', ?, 1, 'created', 'maker', 't', '{"name":"`+name+`"}', 'd1', ?)`, uid+"-r1", name, uid)
}

func (f *ho2Fixture) mark(kind, uid string) {
	f.t.Helper()
	f.exec(`INSERT INTO definition_moves (kind, uid, direction, marked_by, marked_at) VALUES (?, ?, 'handover', 'maker', '2026-12-01T00:00:00Z')`, kind, uid)
}

func (f *ho2Fixture) problems(severity string) string {
	f.t.Helper()
	rows, err := f.svc.db.Query(`SELECT path || ': ' || message FROM git_sync_problems WHERE repo_id = ? AND severity = ? ORDER BY path`,
		fixtureRepo, severity)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

// HO-1, HO-4, HO-5: the grid. A job built in the app, with everything that can
// refer to it, is handed over; every reference finds the same definition
// after the move, every live copy of its source is carried, and its history
// stays as it was written.
func TestHO2_AJobHandedOverStaysItself(t *testing.T) {
	f := newHO2Fixture(t)
	f.appJob("u-load", "load")
	f.appJob("u-watcher", "watcher")

	// What refers to it, by identity.
	f.exec(`INSERT INTO annotations (owner_kind, owner_uid, notes) VALUES ('job', 'u-load', 'a note')`)
	f.exec(`INSERT INTO reference_bindings (owner_kind, owner_source, owner_name, ref_kind, ref_name, created_at, owner_uid)
	        VALUES ('job', 'cronomicon', 'load', 'secret', 'DB_PASS', 't', 'u-load')`)
	f.exec(`INSERT INTO paused_jobs (source, owner_kind, name, paused_by, paused_at, owner_uid) VALUES ('cronomicon', 'job', 'load', 'maker', 't', 'u-load')`)
	f.exec(`INSERT INTO pending_runs (id, kind, name, source, run_at, scheduled_by, created_at, params_json, owner_uid)
	        VALUES ('p-1', 'job', 'load', 'cronomicon', '2027-01-01T00:00:00Z', 'maker', 't', '{"JobName":"load","JobSource":"cronomicon","JobUID":"u-load"}', 'u-load')`)
	f.exec(`INSERT INTO entity_codes (kind, source, name, created_at, uid) VALUES ('job', 'cronomicon', 'load', 't', 'u-load')`)
	f.exec(`INSERT INTO reactions (owner_source, owner_kind, owner_name, name, on_source, on_kind, on_name, on_outcome, owner_uid, on_uid)
	        VALUES ('cronomicon', 'job', 'watcher', 'after-load', 'cronomicon', 'job', 'load', 'success', 'u-watcher', 'u-load')`)
	f.exec(`INSERT INTO runs (job_name, job_source, run_type, status, triggered_by, trigger_kind, created_at, job_uid)
	        VALUES ('load', 'cronomicon', 'ansible', 'success', 'maker', 'manual', '2026-11-01T00:00:00Z', 'u-load')`)
	// A workflow built in the app: a step pinned to it, and an unpinned one
	// that names it and says it is built in the app.
	f.exec(`INSERT INTO workflows (uid, name, source, steps, enabled, created_at, owner_agency)
	        VALUES ('w-app', 'chain', 'cronomicon',
	                '[{"type":"job","name":"load","jobUid":"u-load","jobSource":"cronomicon"},{"type":"job","name":"load","jobSource":"cronomicon"},{"type":"job","name":"watcher","jobUid":"u-watcher","jobSource":"cronomicon"}]',
	                1, 't', ?)`, fixtureAgency)

	before := f.str(`SELECT rowid FROM jobs WHERE uid = 'u-load'`)
	f.mark("job", "u-load")
	r, err := RenderJob(context.Background(), f.svc.db, "u-load")
	if err != nil {
		t.Fatal(err)
	}
	// A reaction of the job made in the app AFTER its file was written: the
	// file is the truth from the handover (question 286), and does not say it.
	f.exec(`INSERT INTO reactions (owner_source, owner_kind, owner_name, name, on_source, on_kind, on_name, on_outcome, owner_uid, on_uid)
	        VALUES ('cronomicon', 'job', 'load', 'app-made', 'cronomicon', 'job', 'watcher', 'any', 'u-load', 'u-watcher')`)
	path := "jobs/load.yaml"
	f.commit(map[string]string{path: string(r.Content)})
	res := f.sync()
	if res.Status != "success" {
		t.Fatalf("the sync: %s %s\n%s", res.Status, res.ErrorMessage, f.problems("error"))
	}
	// The reaction made after the download is named as replaced.
	if !strings.Contains(f.problems("warning"), "jobs/load.yaml: handed over from the app: the file differs from what the app held in spec.reactions:") {
		t.Errorf("the handover does not name the reaction the file replaces:\n%s", f.problems("warning"))
	}

	// One row, the same one, managed in Git.
	if got := f.str(`SELECT COUNT(*) FROM jobs WHERE name = 'load'`); got != "1" {
		t.Fatalf("rows named load: %s, want 1", got)
	}
	if got := f.str(`SELECT rowid || '|' || source || '|' || COALESCE(repo_id, '') || '|' || COALESCE(source_path, '') || '|' || tags || '|' || created_by
	                   FROM jobs WHERE uid = 'u-load'`); got != before+"|git|"+fixtureRepo+"|"+path+`|["kept-tag"]|maker` {
		t.Errorf("the job after the handover: %s", got)
	}
	// The file is the truth: its description, not the row's.
	if got := f.str(`SELECT COALESCE(description, '') FROM jobs WHERE uid = 'u-load'`); got != "Built in the app" {
		t.Errorf("the description the file says: %q", got)
	}
	for what, q := range map[string]string{
		"the annotation":                 `SELECT COUNT(*) FROM annotations WHERE owner_kind = 'job' AND owner_uid = 'u-load'`,
		"the binding, carried":           `SELECT COUNT(*) FROM reference_bindings WHERE owner_uid = 'u-load' AND owner_source = 'git'`,
		"the pause, carried":             `SELECT COUNT(*) FROM paused_jobs WHERE owner_uid = 'u-load' AND source = 'git'`,
		"the deferred run, carried":      `SELECT COUNT(*) FROM pending_runs WHERE owner_uid = 'u-load' AND source = 'git' AND json_extract(params_json, '$.JobSource') = 'git'`,
		"the entity code, carried":       `SELECT COUNT(*) FROM entity_codes WHERE uid = 'u-load' AND source = 'git' AND repo_id = '` + fixtureRepo + `'`,
		"the watching reaction, carried": `SELECT COUNT(*) FROM reactions WHERE owner_uid = 'u-watcher' AND on_uid = 'u-load' AND on_source = 'git'`,
		"the run, as it was written":     `SELECT COUNT(*) FROM runs WHERE job_uid = 'u-load' AND job_source = 'cronomicon'`,
		"the app's revision, kept":       `SELECT COUNT(*) FROM definition_revisions WHERE uid = 'u-load' AND revision_no = 1 AND action = 'created'`,
		"the final revision":             `SELECT COUNT(*) FROM definition_revisions WHERE uid = 'u-load' AND revision_no = 2 AND action = 'handed_over'`,
		"the change log's row":           `SELECT COUNT(*) FROM change_log WHERE action = 'Handed over' AND target = 'load' AND agency_id = '` + fixtureAgency + `'`,
		"the activity row":               `SELECT COUNT(*) FROM activity WHERE action = 'handed over' AND job_uid = 'u-load'`,
	} {
		if got := f.str(q); got != "1" {
			t.Errorf("%s: %s rows, want 1", what, got)
		}
	}
	for what, q := range map[string]string{
		"the mark, spent":                  `SELECT COUNT(*) FROM definition_moves WHERE uid = 'u-load'`,
		"the reaction made in the app":     `SELECT COUNT(*) FROM reactions WHERE owner_uid = 'u-load' AND name = 'app-made'`,
		"a 'held by the app' problem":      `SELECT COUNT(*) FROM git_sync_problems WHERE message LIKE '%held by a job built in the app%'`,
		"a 'waiting for its file' warning": `SELECT COUNT(*) FROM git_sync_problems WHERE message LIKE '%waiting for its file%'`,
	} {
		if got := f.str(q); got != "0" {
			t.Errorf("%s: %s rows, want none", what, got)
		}
	}
	// The workflow built in the app: the pinned step is pinned as before, and
	// no step says the job is built in the app any more.
	steps := f.str(`SELECT steps FROM workflows WHERE uid = 'w-app'`)
	var graph []map[string]any
	if err := json.Unmarshal([]byte(steps), &graph); err != nil {
		t.Fatal(err)
	}
	if graph[0]["jobUid"] != "u-load" || graph[0]["jobSource"] != nil || graph[1]["jobSource"] != nil ||
		graph[2]["jobSource"] != "cronomicon" {
		t.Errorf("the workflow's steps after the handover: %s", steps)
	}

	// A second sync changes nothing: the row is the file's.
	f.commit(map[string]string{path: strings.Replace(f.file(path), "Built in the app", "Edited in Git", 1)})
	if r := f.sync(); r.Status != "success" {
		t.Fatalf("the next sync: %s %s", r.Status, r.ErrorMessage)
	}
	if got := f.str(`SELECT description || '|' || rowid FROM jobs WHERE uid = 'u-load'`); got != "Edited in Git|"+before {
		t.Errorf("an edit of the file: %s", got)
	}
}

func (f *ho2Fixture) file(path string) string {
	f.t.Helper()
	wt, err := f.repo.Worktree()
	if err != nil {
		f.t.Fatal(err)
	}
	fh, err := wt.Filesystem.Open(path)
	if err != nil {
		f.t.Fatal(err)
	}
	defer fh.Close()
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := fh.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return b.String()
}

// A workflow and a schedule are handed over the same way, and a schedule
// built in the app that stays in the app goes on being used by a file (HO-15).
func TestHO2_AWorkflowAndAScheduleAreHandedOver(t *testing.T) {
	f := newHO2Fixture(t)
	f.appJob("u-step", "step")
	f.exec(`INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency, created_at, description)
	        VALUES ('s-night', 'night', 'cronomicon', '0 2 * * *', 'h', ?, 't', 'Every night')`, fixtureAgency)
	f.exec(`INSERT INTO schedules (uid, name, source, cron, interval, start_at, content_hash, owner_agency, created_at)
	        VALUES ('s-week', 'week', 'cronomicon', '', '7d', '2027-01-04T02:00:00Z', 'h', ?, 't')`, fixtureAgency)
	f.exec(`INSERT INTO workflows (uid, name, source, steps, enabled, created_at, owner_agency, layout_json)
	        VALUES ('w-flow', 'flow', 'cronomicon', '[{"type":"job","name":"step","jobUid":"u-step","jobSource":"cronomicon"}]', 1, 't', ?, '{"n1":[1,2]}')`,
		fixtureAgency)
	f.exec(`INSERT INTO definition_schedules (owner_source, owner_kind, owner_name, name, cron, position, source_ref, owner_uid, schedule_uid)
	        VALUES ('cronomicon', 'workflow', 'flow', 'night', '0 2 * * *', 0, 'night', 'w-flow', 's-night'),
	               ('cronomicon', 'workflow', 'flow', 'week', '', 1, 'week', 'w-flow', 's-week')`)

	// The workflow and the weekly schedule are marked; the nightly is not.
	f.mark("workflow", "w-flow")
	f.mark("schedule", "s-week")
	wf, err := RenderWorkflow(context.Background(), f.svc.db, "w-flow")
	if err != nil {
		t.Fatal(err)
	}
	week, err := RenderSchedule(context.Background(), f.svc.db, "s-week")
	if err != nil {
		t.Fatal(err)
	}
	f.commit(map[string]string{"workflows/flow.yaml": string(wf.Content), "schedules/week.yaml": string(week.Content)})
	res := f.sync()
	if res.Status != "success" {
		t.Fatalf("the sync: %s %s\n%s", res.Status, res.ErrorMessage, f.problems("error"))
	}
	for what, want := range map[string]string{
		`SELECT source || '|' || COALESCE(source_path, '') || '|' || COALESCE(layout_json, '') FROM workflows WHERE uid = 'w-flow'`: `git|workflows/flow.yaml|{"n1":[1,2]}`,
		`SELECT source || '|' || interval FROM schedules WHERE uid = 's-week'`:                                                      "git|7d",
		`SELECT source FROM schedules WHERE uid = 's-night'`:                                                                        "cronomicon",
		// The workflow's entries are its file's now: the weekly one is the
		// Git schedule's, the nightly one still the app's schedule (HO-15).
		`SELECT group_concat(name || '=' || schedule_uid, ',') FROM (SELECT name, schedule_uid FROM definition_schedules WHERE owner_uid = 'w-flow' ORDER BY name)`: "night=s-night,week=s-week",
		// Its step is by name, as a file's is, and finds the same job.
		`SELECT steps FROM workflows WHERE uid = 'w-flow'`: `[{"name":"step","type":"job"}]`,
		`SELECT COUNT(*) FROM definition_moves`:            "0",
	} {
		if got := f.str(what); got != want {
			t.Errorf("%s\n  = %s, want %s", what, got, want)
		}
	}
	if !strings.Contains(f.problems("warning"), `scheduleRef "night" is the agency's schedule of that name built in the app`) {
		t.Errorf("the repository's problems do not say the file names a schedule built in the app:\n%s", f.problems("warning"))
	}
	// Neither file was changed after it was written: nothing is named as
	// overwritten (the comparison reads both sides through one writer).
	if strings.Contains(f.problems("warning"), "differs from what the app held") ||
		strings.Contains(f.problems("warning"), "could not be compared") {
		t.Errorf("an unchanged file is reported as overwriting the app's state:\n%s", f.problems("warning"))
	}
}

// Question 286 says the file is the truth at a handover; the review of HO2
// found that an edit made in the app after the download was then replaced
// with nothing saying so. The takeover names each field the file changes, in
// the repository's problems and in the change log, and still takes it over.
func TestHO2_AFileThatReplacesAnAppEditSaysSo(t *testing.T) {
	f := newHO2Fixture(t)
	f.appJob("u-edited", "edited")
	f.appJob("u-plain", "plain")
	f.mark("job", "u-edited")
	f.mark("job", "u-plain")
	files := map[string]string{}
	for uid, name := range map[string]string{"u-edited": "edited", "u-plain": "plain"} {
		r, err := RenderJob(context.Background(), f.svc.db, uid)
		if err != nil {
			t.Fatal(err)
		}
		files["jobs/"+name+".yaml"] = string(r.Content)
	}
	// Edited in the app after the download.
	f.exec(`UPDATE jobs SET description = 'Edited after the download', timeout_seconds = 900 WHERE uid = 'u-edited'`)
	f.commit(files)
	res := f.sync()
	if res.Status != "success" {
		t.Fatalf("the sync: %s %s\n%s", res.Status, res.ErrorMessage, f.problems("error"))
	}

	// Taken over, the file in force.
	if got := f.str(`SELECT source || '|' || description || '|' || COALESCE(timeout_seconds, 0) FROM jobs WHERE uid = 'u-edited'`); got != "git|Built in the app|0" {
		t.Errorf("the edited job after the handover = %s, want the file's", got)
	}
	warnings := f.problems("warning")
	var line string
	for _, l := range strings.Split(warnings, "\n") {
		if strings.Contains(l, "differs from what the app held") {
			if line != "" {
				t.Errorf("more than one definition is named as overwritten:\n%s", warnings)
			}
			line = l
		}
	}
	if !strings.HasPrefix(line, "jobs/edited.yaml: ") ||
		!strings.Contains(line, "spec.description, spec.timeout_seconds:") ||
		!strings.Contains(line, "final revision") {
		t.Errorf("the warning for the edited job = %q\nall warnings:\n%s", line, warnings)
	}
	detail := f.str(`SELECT COALESCE(group_concat(details, '\n'), '') FROM change_log WHERE action = 'Handed over' AND target = 'edited'`)
	if !strings.Contains(detail, "differs from what the app held in spec.description, spec.timeout_seconds") {
		t.Errorf("the change log's record of the handover does not name the fields: %q", detail)
	}
	if plain := f.str(`SELECT COALESCE(group_concat(details, '\n'), '') FROM change_log WHERE action = 'Handed over' AND target = 'plain'`); plain == "" ||
		strings.Contains(plain, "differs") {
		t.Errorf("the change log's record of the unchanged job = %q", plain)
	}
	// What the app held is the final revision.
	if got := f.str(`SELECT action FROM definition_revisions WHERE uid = 'u-edited' ORDER BY revision_no DESC LIMIT 1`); got != "handed_over" {
		t.Errorf("the last revision of the edited job = %s, want handed_over", got)
	}
}

// HO-3: a marked definition whose file is refused stays built in the app and
// stays marked, whatever refused it, and the repository's problems say it is
// waiting and why.
func TestHO3_AMarkedDefinitionWhoseFileIsRefusedStaysInTheApp(t *testing.T) {
	jobFile := func(extra string) string {
		return "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: load\nspec:\n  scope: " + fixtureScope + "\n  script_ref: play\n" + extra
	}
	for name, content := range map[string]string{
		"it does not read":            "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: load\nspec:\n  retries: many\n",
		"its script is not there":     strings.Replace(jobFile(""), "script_ref: play", "script_ref: nowhere", 1),
		"its schedule is nobody's":    jobFile("  scheduleRefs:\n    - nobodys\n"),
		"an entry's calendar":         jobFile("  schedules:\n    - name: n\n      cron: \"0 2 * * *\"\n      skipCalendars:\n        - no-such\n"),
		"its own calendar":            jobFile("  forbidCalendars:\n    - no-such\n"),
		"a reaction to nothing":       jobFile("  reactions:\n    - name: r\n      onKind: job\n      onName: nothing\n      onOutcome: any\n"),
		"a reaction to itself":        jobFile("  reactions:\n    - name: r\n      onKind: job\n      onName: load\n      onOutcome: any\n"),
		"a scope not its agency's":    strings.Replace(jobFile(""), fixtureScope, "someone-elses", 1),
		"it states its old source":    jobFile("") + "", // the reaction below, in another file
		"a scope that is not a scope": strings.Replace(jobFile(""), "scope: "+fixtureScope, "scope: \"\"", 1),
	} {
		t.Run(name, func(t *testing.T) {
			f := newHO2Fixture(t)
			f.appJob("u-load", "load")
			f.mark("job", "u-load")
			files := map[string]string{"jobs/load.yaml": content}
			if name == "it states its old source" {
				// The file itself is fine; another file says the job is built
				// in the app, and is refused with the fix (HO-5). The job is
				// taken over: what is refused is the file that states it.
				files["jobs/other.yaml"] = "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: other\nspec:\n  scope: " + fixtureScope +
					"\n  script_ref: play\n  reactions:\n    - name: r\n      onKind: job\n      onName: load\n      onSource: cronomicon\n      onOutcome: any\n"
				f.commit(files)
				f.sync()
				if got := f.str(`SELECT source FROM jobs WHERE uid = 'u-load'`); got != "git" {
					t.Fatalf("the job's file is accepted, and the job was not taken over: %s", got)
				}
				if !strings.Contains(f.problems("error"), `the job "load" is handed over from the app to this repository by this sync`) {
					t.Errorf("the file that says onSource: cronomicon of it is not refused with the fix:\n%s", f.problems("error"))
				}
				return
			}
			f.commit(files)
			f.sync()
			if got := f.str(`SELECT source || '|' || COALESCE(repo_id, '') FROM jobs WHERE uid = 'u-load'`); got != "cronomicon|" {
				t.Errorf("the job whose file was refused: %s, want it built in the app", got)
			}
			if got := f.str(`SELECT COUNT(*) FROM jobs WHERE name = 'load'`); got != "1" {
				t.Errorf("rows named load: %s", got)
			}
			if got := f.str(`SELECT COUNT(*) FROM definition_moves WHERE uid = 'u-load'`); got != "1" {
				t.Errorf("the mark was spent on a refused file")
			}
			if !strings.Contains(f.problems("warning"), "waiting for its file") {
				t.Errorf("the repository's problems do not say the job is waiting:\n%s", f.problems("warning"))
			}
			// And the next sync, with nothing changed, still does not delete it.
			f.sync()
			if got := f.str(`SELECT COUNT(*) FROM jobs WHERE uid = 'u-load' AND source = 'cronomicon'`); got != "1" {
				t.Errorf("a second sync took the job away")
			}
		})
	}
}

// A mark withdrawn, or a marked definition in the recycle bin: the file is
// held by the app, as before 2.6.1.
func TestHO2_NoMarkNoHandover(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(f *ho2Fixture)
	}{
		{"never marked", func(*ho2Fixture) {}},
		{"marked, then withdrawn", func(f *ho2Fixture) {
			f.mark("job", "u-load")
			f.exec(`DELETE FROM definition_moves WHERE uid = 'u-load'`)
		}},
		{"marked, then binned", func(f *ho2Fixture) {
			f.mark("job", "u-load")
			f.exec(`UPDATE jobs SET deleted_at = 't' WHERE uid = 'u-load'`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHO2Fixture(t)
			f.appJob("u-load", "load")
			tc.setup(f)
			r, err := RenderJob(context.Background(), f.svc.db, "u-load")
			if err != nil {
				t.Fatal(err)
			}
			f.commit(map[string]string{"jobs/load.yaml": string(r.Content)})
			f.sync()
			if got := f.str(`SELECT source FROM jobs WHERE uid = 'u-load'`); got != "cronomicon" {
				t.Errorf("the job: %s, want it built in the app", got)
			}
			if !strings.Contains(f.problems("error"), `the job name "load" is held by a job built in the app`) {
				t.Errorf("the file is not held:\n%s", f.problems("error"))
			}
		})
	}
}

// A mark on a definition of another agency is not this repository's to take
// up: a file of the name in this repository is held as before.
func TestHO2_AnotherAgencysMarkIsNotThisRepositorys(t *testing.T) {
	f := newHO2Fixture(t)
	f.exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-b', 'B', 't')`)
	f.appJob("u-theirs", "theirs")
	f.exec(`UPDATE jobs SET owner_agency = 'ag-b' WHERE uid = 'u-theirs'`)
	f.mark("job", "u-theirs")
	f.commit(map[string]string{"jobs/theirs.yaml": "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: theirs\nspec:\n  scope: " +
		fixtureScope + "\n  script_ref: play\n"})
	f.sync()
	if got := f.str(`SELECT source || '|' || owner_agency FROM jobs WHERE uid = 'u-theirs'`); got != "cronomicon|ag-b" {
		t.Errorf("another agency's job: %s", got)
	}
	if got := f.str(`SELECT COUNT(*) FROM definition_moves WHERE uid = 'u-theirs'`); got != "1" {
		t.Errorf("another agency's mark was spent")
	}
	var n int
	if err := f.svc.db.QueryRow(`SELECT COUNT(*) FROM jobs WHERE name = 'theirs' AND source = 'git'`).Scan(&n); err != nil && err != sql.ErrNoRows {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("this repository's own job of the name: %d rows, want its own row (two agencies may each hold a name)", n)
	}
}

// The review of HO2, blocker 1: a name the repository once held as a Git
// definition, pruned, then built in the app and handed over. The pruned
// definition's log-folder code is still live (a prune keeps it, LU-6), and the
// takeover must not let sync give it the handed-over definition's uid too.
func TestHO2_AHandoverOfANameTheRepositoryOnceHeld(t *testing.T) {
	f := newHO2Fixture(t)
	f.exec(`INSERT INTO entity_codes (kind, source, name, created_at, uid, repo_id) VALUES ('job', 'git', 'load', 't', 'u-pruned', ?)`, fixtureRepo)
	f.appJob("u-load", "load")
	f.exec(`INSERT INTO entity_codes (kind, source, name, created_at, uid) VALUES ('job', 'cronomicon', 'load', 't', 'u-load')`)
	mine := f.str(`SELECT code FROM entity_codes WHERE uid = 'u-load'`)
	f.mark("job", "u-load")
	r, err := RenderJob(context.Background(), f.svc.db, "u-load")
	if err != nil {
		t.Fatal(err)
	}
	f.commit(map[string]string{"jobs/load.yaml": string(r.Content)})
	if res := f.sync(); res.Status != "success" {
		t.Fatalf("the sync: %s %s", res.Status, res.ErrorMessage)
	}
	if got := f.str(`SELECT source FROM jobs WHERE uid = 'u-load'`); got != "git" {
		t.Errorf("the job was not taken over: %s", got)
	}
	if got := f.str(`SELECT code FROM entity_codes WHERE kind = 'job' AND uid = 'u-load' AND deleted_at IS NULL`); got != mine {
		t.Errorf("the handed-over job's log folder: %s, want its own %s", got, mine)
	}
	if got := f.str(`SELECT COUNT(*) FROM entity_codes WHERE uid = 'u-pruned' AND deleted_at IS NULL`); got != "0" {
		t.Errorf("the pruned definition's code is still live")
	}
}

// The review of HO2, finding 2: the final revision is the last STATE a save
// wrote, not a recycle-bin restore's or a delete's marker.
func TestHO2_TheFinalRevisionIsAState(t *testing.T) {
	f := newHO2Fixture(t)
	f.appJob("u-load", "load") // revision 1: created
	f.exec(`INSERT INTO definition_revisions (id, kind, source, name, revision_no, action, actor, created_at, snapshot_json, snapshot_digest, uid) VALUES
	        ('r2', 'job', 'cronomicon', 'load', 2, 'updated', 'maker', 't', '{"name":"load","description":"the state"}', 'd2', 'u-load'),
	        ('r3', 'job', 'cronomicon', 'load', 3, 'deleted', 'maker', 't', '{"deletedAt":"t","deletedBy":"maker"}', 'd3', 'u-load'),
	        ('r4', 'job', 'cronomicon', 'load', 4, 'restored', 'maker', 't', '{"restoredFrom":"recycle-bin"}', 'd4', 'u-load')`)
	f.mark("job", "u-load")
	r, err := RenderJob(context.Background(), f.svc.db, "u-load")
	if err != nil {
		t.Fatal(err)
	}
	f.commit(map[string]string{"jobs/load.yaml": string(r.Content)})
	if res := f.sync(); res.Status != "success" {
		t.Fatalf("the sync: %s %s", res.Status, res.ErrorMessage)
	}
	if got := f.str(`SELECT revision_no || '|' || snapshot_json FROM definition_revisions WHERE uid = 'u-load' AND action = 'handed_over'`); got != `5|{"name":"load","description":"the state"}` {
		t.Errorf("the final revision: %s", got)
	}
}

// The review of HO2, finding 3: a file that says, truly, that a definition is
// built in the app is not refused because that definition is marked: only
// when the marked definition's own file is accepted does it stop being true.
func TestHO2_ATrueOnSourceIsNotRefusedWhileTheMarkedFileIsRefused(t *testing.T) {
	f := newHO2Fixture(t)
	f.appJob("u-load", "load")
	f.mark("job", "u-load")
	f.commit(map[string]string{
		"jobs/load.yaml": "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: load\nspec:\n  scope: " + fixtureScope + "\n  script_ref: nowhere\n",
		"jobs/other.yaml": "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: other\nspec:\n  scope: " + fixtureScope +
			"\n  script_ref: play\n  reactions:\n    - name: r\n      onKind: job\n      onName: load\n      onSource: cronomicon\n      onOutcome: any\n",
	})
	f.sync()
	if got := f.str(`SELECT source FROM jobs WHERE uid = 'u-load'`); got != "cronomicon" {
		t.Fatalf("the marked job whose file is refused: %s", got)
	}
	if got := f.str(`SELECT COUNT(*) FROM jobs WHERE name = 'other' AND source = 'git'`); got != "1" {
		t.Errorf("the file that says load is built in the app, which is true, was refused:\n%s", f.problems("error"))
	}
	if got := f.str(`SELECT COUNT(*) FROM reactions WHERE owner_name = 'other' AND on_uid = 'u-load' AND on_source = 'cronomicon'`); got != "1" {
		t.Errorf("its reaction does not watch the job built in the app")
	}
}

// The review of HO2, finding 4: a mark ends when its definition is binned
// (a restore brings it back unmarked) and when it changes agency.
func TestHO2_AMarkEndsWithTheBinOrAMove(t *testing.T) {
	f := newHO2Fixture(t)
	f.exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-b', 'B', 't')`)
	f.appJob("u-load", "load")
	f.exec(`INSERT INTO workflows (uid, name, source, steps, enabled, created_at, owner_agency) VALUES ('w-flow', 'flow', 'cronomicon', '[]', 1, 't', ?)`, fixtureAgency)
	f.exec(`INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency, created_at) VALUES ('s-n', 'n', 'cronomicon', '0 2 * * *', 'h', ?, 't')`, fixtureAgency)
	for _, m := range [][2]string{{"job", "u-load"}, {"workflow", "w-flow"}, {"schedule", "s-n"}} {
		f.mark(m[0], m[1])
	}
	f.exec(`UPDATE jobs SET deleted_at = 't' WHERE uid = 'u-load'`)
	f.exec(`UPDATE workflows SET owner_agency = 'ag-b' WHERE uid = 'w-flow'`)
	f.exec(`UPDATE schedules SET description = 'edited' WHERE uid = 's-n'`) // an edit is not a move
	if got := f.str(`SELECT group_concat(kind) FROM definition_moves`); got != "schedule" {
		t.Errorf("marks left: %s, want the schedule's only", got)
	}
	f.exec(`UPDATE jobs SET deleted_at = NULL WHERE uid = 'u-load'`)
	if got := f.str(`SELECT COUNT(*) FROM definition_moves WHERE uid = 'u-load'`); got != "0" {
		t.Errorf("a restore brought the mark back")
	}
}

// The review of HO2, finding 7: a reaction built in the app that watches the
// job by name, with no identity recorded, is carried too: of the job's agency,
// the name is that job (DS-3).
func TestHO2_AWatcherByNameIsCarried(t *testing.T) {
	f := newHO2Fixture(t)
	f.appJob("u-load", "load")
	f.appJob("u-watcher", "watcher")
	f.exec(`INSERT INTO reactions (owner_source, owner_kind, owner_name, name, on_source, on_kind, on_name, on_outcome, owner_uid, on_uid)
	        VALUES ('cronomicon', 'job', 'watcher', 'by-name', 'cronomicon', 'job', 'load', 'success', 'u-watcher', NULL)`)
	f.exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-b', 'B', 't')`)
	f.appJob("u-elsewhere", "elsewhere")
	f.exec(`UPDATE jobs SET owner_agency = 'ag-b' WHERE uid = 'u-elsewhere'`)
	f.exec(`INSERT INTO reactions (owner_source, owner_kind, owner_name, name, on_source, on_kind, on_name, on_outcome, owner_uid, on_uid)
	        VALUES ('cronomicon', 'job', 'elsewhere', 'their-load', 'cronomicon', 'job', 'load', 'success', 'u-elsewhere', NULL)`)
	f.mark("job", "u-load")
	r, err := RenderJob(context.Background(), f.svc.db, "u-load")
	if err != nil {
		t.Fatal(err)
	}
	f.commit(map[string]string{"jobs/load.yaml": string(r.Content)})
	if res := f.sync(); res.Status != "success" {
		t.Fatalf("the sync: %s %s", res.Status, res.ErrorMessage)
	}
	if got := f.str(`SELECT on_source || '|' || COALESCE(on_uid, '') FROM reactions WHERE name = 'by-name'`); got != "git|u-load" {
		t.Errorf("the watcher by name: %s, want git|u-load", got)
	}
	if got := f.str(`SELECT on_source || '|' || COALESCE(on_uid, '') FROM reactions WHERE name = 'their-load'`); got != "cronomicon|" {
		t.Errorf("another agency's reaction of the name was carried: %s", got)
	}
}

// 2.6.1 HO4 (question 287): a job handed over whose reaction watches a job
// that stays built in the app. Its rendered file states no source, which
// means the agency's definition of the name, whichever owns it: the sync
// takes the job over and its reaction watches the app's job, as before. Until
// HO4 the omitted source meant git and the file was refused.
func TestHO4_AHandedOverJobStillWatchesAJobBuiltInTheApp(t *testing.T) {
	f := newHO2Fixture(t)
	f.appJob("u-load", "load")
	f.appJob("u-watcher", "watcher")
	f.exec(`INSERT INTO reactions (owner_source, owner_kind, owner_name, name, on_source, on_kind, on_name, on_outcome, owner_uid, on_uid)
	        VALUES ('cronomicon', 'job', 'load', 'after-watcher', 'cronomicon', 'job', 'watcher', 'success', 'u-load', 'u-watcher')`)
	f.mark("job", "u-load")
	r, err := RenderJob(context.Background(), f.svc.db, "u-load")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(r.Content), "onSource") {
		t.Fatalf("the rendered file states a source:\n%s", r.Content)
	}
	f.commit(map[string]string{"jobs/load.yaml": string(r.Content)})
	f.syncOK()
	if got := f.str(`SELECT j.source || '|' || r.owner_source || '|' || r.on_source || '|' || r.on_source_stated || '|' || COALESCE(r.on_uid, '-')
	                   FROM jobs j JOIN reactions r ON r.owner_uid = j.uid WHERE j.uid = 'u-load'`); got != "git|git|cronomicon|0|u-watcher" {
		t.Errorf("the handed-over job and its reaction: %s, want the job the repository's, watching the app's job", got)
	}
}

// The review of HO4: a job's reaction that states no source of a workflow
// new in the same sync (written after the jobs) is the repository's, pointed
// at by the upstream pass; and a sync of the same files again leaves every
// reaction row as it was (nothing flips between git and cronomicon).
func TestHO4_AnOmittedSourceOfADefinitionNewInTheSameSyncAndAgain(t *testing.T) {
	f := newHO2Fixture(t)
	f.appJob("u-app", "app-job")
	f.commit(map[string]string{
		"jobs/a.yaml": ho3JobFile("a", "  reactions:\n    - name: after-flow\n      onKind: workflow\n      onName: flow\n      onOutcome: any\n"+
			"    - name: after-app\n      onKind: job\n      onName: app-job\n      onOutcome: any\n"),
		"workflows/flow.yaml": "apiVersion: cronomicon.io/v1\nkind: Workflow\nmetadata:\n  name: flow\nspec:\n  steps:\n    - type: job\n      name: a\n",
	})
	f.syncOK()
	flow := f.str(`SELECT uid FROM workflows WHERE name = 'flow'`)
	rows := func() string {
		return f.str(`SELECT group_concat(name || '=' || on_source || '|' || on_source_stated || '|' || COALESCE(on_uid, '-'), ',')
		                FROM (SELECT * FROM reactions ORDER BY name)`)
	}
	want := "after-app=cronomicon|0|u-app,after-flow=git|0|" + flow
	if got := rows(); got != want {
		t.Errorf("the reactions: %s, want %s", got, want)
	}
	grBackdate(t, f.svc.db)
	f.syncOK()
	if got := rows(); got != want {
		t.Errorf("the reactions after an unchanged sync: %s, want %s", got, want)
	}
}

// HO5: what a definition kept in the app had to check is its file's business
// once it is handed over again.
func TestHO5_AHandoverClearsWhatAReturnLeftToCheck(t *testing.T) {
	f := newHO2Fixture(t)
	f.appJob("u-load", "load")
	f.exec(`INSERT INTO definition_return_checks (kind, uid, notes, returned_at) VALUES ('job', 'u-load', '["x"]', 't')`)
	f.mark("job", "u-load")
	r, err := RenderJob(context.Background(), f.svc.db, "u-load")
	if err != nil {
		t.Fatal(err)
	}
	f.commit(map[string]string{"jobs/load.yaml": string(r.Content)})
	f.syncOK()
	if got := f.str(`SELECT source || '|' || (SELECT COUNT(*) FROM definition_return_checks WHERE uid = 'u-load') FROM jobs WHERE uid = 'u-load'`); got != "git|0" {
		t.Errorf("after the handover: %s, want the repository's and nothing to check", got)
	}
}

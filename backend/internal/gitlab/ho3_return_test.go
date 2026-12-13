package gitlab

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// 2.6.1 HO-9 (HO3): a definition managed in Git is kept in the app when its
// file is removed and it is marked to be, and stays itself, through a real
// repository and a real sync: one row, its uid, and everything that refers
// to it, as the handover's grid holds the other direction.

// markReturn marks a Git definition to be kept in the app, judged on its row
// as it is now, as PUT /moves does once the editor has accepted it.
func (f *ho2Fixture) markReturn(kind, uid string) {
	f.t.Helper()
	in, why, err := ComposeInputOf(context.Background(), f.svc.db, kind, uid)
	if err != nil || why != "" {
		f.t.Fatalf("the compose input of the %s %s: %v %s", kind, uid, err, why)
	}
	digest, err := ComposeInputDigest(in)
	if err != nil {
		f.t.Fatal(err)
	}
	f.exec(`INSERT INTO definition_moves (kind, uid, direction, marked_by, marked_at, judged_digest)
	        VALUES (?, ?, 'return', 'maker', '2026-12-01T00:00:00Z', ?)
	        ON CONFLICT (kind, uid) DO UPDATE SET direction = 'return', judged_digest = excluded.judged_digest`, kind, uid, digest)
}

func (f *ho2Fixture) remove(paths ...string) {
	f.t.Helper()
	for _, p := range paths {
		gitRemoveFile(f.t, f.repo, p, "remove "+p)
	}
}

func (f *ho2Fixture) syncOK() SyncResult {
	f.t.Helper()
	res := f.sync()
	if res.Status != "success" {
		f.t.Fatalf("the sync: %s %s\n%s", res.Status, res.ErrorMessage, f.problems("error"))
	}
	return res
}

func ho3JobFile(name, extra string) string {
	return "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: " + name + "\nspec:\n  scope: " + fixtureScope +
		"\n  script_ref: play\n  description: From its file\n" + extra
}

func TestHO3_AJobKeptInTheAppStaysItself(t *testing.T) {
	f := newHO2Fixture(t)
	f.appJob("u-watcher", "watcher")
	const path = "jobs/load.yaml"
	f.commit(map[string]string{path: ho3JobFile("load",
		"  schedules:\n    - name: morning\n      cron: \"0 6 * * *\"\n"+
			"  reactions:\n    - name: after-watcher\n      onKind: job\n      onName: watcher\n      onSource: cronomicon\n      onOutcome: success\n")})
	f.syncOK()
	uid := f.str(`SELECT uid FROM jobs WHERE name = 'load' AND source = 'git'`)
	rowid := f.str(`SELECT rowid FROM jobs WHERE uid = ?`, uid)

	// What refers to it.
	f.exec(`INSERT INTO annotations (owner_kind, owner_uid, notes) VALUES ('job', ?, 'a note')`, uid)
	f.exec(`INSERT INTO reference_bindings (owner_kind, owner_source, owner_name, ref_kind, ref_name, created_at, owner_uid)
	        VALUES ('job', 'git', 'load', 'secret', 'DB_PASS', 't', ?)`, uid)
	f.exec(`INSERT INTO paused_jobs (source, owner_kind, name, paused_by, paused_at, owner_uid) VALUES ('git', 'job', 'load', 'maker', 't', ?)`, uid)
	f.exec(`INSERT INTO pending_runs (id, kind, name, source, run_at, scheduled_by, created_at, params_json, owner_uid)
	        VALUES ('p-1', 'job', 'load', 'git', '2027-01-01T00:00:00Z', 'maker', 't', ?, ?)`,
		`{"JobName":"load","JobSource":"git","JobUID":"`+uid+`"}`, uid)
	f.exec(`INSERT INTO reactions (owner_source, owner_kind, owner_name, name, on_source, on_kind, on_name, on_outcome, owner_uid, on_uid)
	        VALUES ('cronomicon', 'job', 'watcher', 'after-load', 'git', 'job', 'load', 'success', 'u-watcher', ?)`, uid)
	f.exec(`INSERT INTO runs (job_name, job_source, run_type, status, triggered_by, trigger_kind, created_at, job_uid)
	        VALUES ('load', 'git', 'ansible', 'success', 'maker', 'manual', '2026-11-01T00:00:00Z', ?)`, uid)
	f.exec(`INSERT INTO retired_runner_pins (job_uid, job_name, job_source, scope, runner_tag, reason, recorded_at)
	        VALUES (?, 'load', 'git', '', 'old', 'no_scope', 't')`, uid)
	f.exec(`INSERT INTO workflows (uid, name, source, steps, enabled, created_at, owner_agency)
	        VALUES ('w-app', 'chain', 'cronomicon', ?, 1, 't', ?)`,
		`[{"type":"job","name":"load","jobUid":"`+uid+`","jobSource":"git"},{"type":"job","name":"load","jobSource":"git"},{"type":"job","name":"watcher","jobUid":"u-watcher","jobSource":"cronomicon"}]`,
		fixtureAgency)

	f.markReturn("job", uid)

	// While its file is there, nothing changes.
	f.syncOK()
	if got := f.str(`SELECT source || '|' || (SELECT COUNT(*) FROM definition_moves WHERE uid = jobs.uid) FROM jobs WHERE uid = ?`, uid); got != "git|1" {
		t.Errorf("with its file there: %s, want git and still marked", got)
	}

	// Its file removed: kept in the app.
	f.remove(path)
	grBackdate(t, f.svc.db)
	f.syncOK()
	if got := f.str(`SELECT COUNT(*) FROM jobs WHERE name = 'load'`); got != "1" {
		t.Fatalf("rows named load: %s, want 1", got)
	}
	if got := f.str(`SELECT rowid || '|' || source || '|' || COALESCE(repo_id, '-') || '|' || COALESCE(source_path, '-') || '|' ||
	                        COALESCE(synced_at, '-') || '|' || owner_agency || '|' || COALESCE(description, '')
	                   FROM jobs WHERE uid = ?`, uid); got != rowid+"|cronomicon|-|-|-|"+fixtureAgency+"|From its file" {
		t.Errorf("the job kept in the app: %s", got)
	}
	for what, q := range map[string]string{
		"the annotation":                 `SELECT COUNT(*) FROM annotations WHERE owner_kind = 'job' AND owner_uid = ?1`,
		"the binding, carried":           `SELECT COUNT(*) FROM reference_bindings WHERE owner_uid = ?1 AND owner_source = 'cronomicon'`,
		"the pause, carried":             `SELECT COUNT(*) FROM paused_jobs WHERE owner_uid = ?1 AND source = 'cronomicon'`,
		"the deferred run, carried":      `SELECT COUNT(*) FROM pending_runs WHERE owner_uid = ?1 AND source = 'cronomicon' AND json_extract(params_json, '$.JobSource') = 'cronomicon'`,
		"the entity code, carried":       `SELECT COUNT(*) FROM entity_codes WHERE uid = ?1 AND source = 'cronomicon' AND repo_id IS NULL AND deleted_at IS NULL`,
		"the watching reaction, carried": `SELECT COUNT(*) FROM reactions WHERE owner_uid = 'u-watcher' AND on_uid = ?1 AND on_source = 'cronomicon'`,
		"its own reaction, the app's":    `SELECT COUNT(*) FROM reactions WHERE owner_uid = ?1 AND name = 'after-watcher' AND owner_source = 'cronomicon' AND on_uid = 'u-watcher'`,
		"its own entry, the app's":       `SELECT COUNT(*) FROM definition_schedules WHERE owner_uid = ?1 AND name = 'morning' AND owner_source = 'cronomicon'`,
		"the run, as it was written":     `SELECT COUNT(*) FROM runs WHERE job_uid = ?1 AND job_source = 'git'`,
		"its returned revision":          `SELECT COUNT(*) FROM definition_revisions WHERE uid = ?1 AND action = 'returned' AND source = 'cronomicon' AND revision_no = 1`,
		"the change log's row":           `SELECT COUNT(*) FROM change_log WHERE action = 'Returned to the app' AND target = 'load' AND agency_id = '` + fixtureAgency + `'`,
		"the activity row":               `SELECT COUNT(*) FROM activity WHERE action = 'returned to the app' AND job_uid = ?1`,
	} {
		if got := f.str(q, uid); got != "1" {
			t.Errorf("%s: %s rows, want 1", what, got)
		}
	}
	for what, q := range map[string]string{
		"the mark, spent":             `SELECT COUNT(*) FROM definition_moves WHERE uid = ?1`,
		"the retired runner pins":     `SELECT COUNT(*) FROM retired_runner_pins WHERE job_uid = ?1`,
		"a problem of the repository": `SELECT COUNT(*) FROM git_sync_problems WHERE severity = 'error'`,
		"a 'held as it is' warning":   `SELECT COUNT(*) FROM git_sync_problems WHERE message LIKE '%held as it is%'`,
	} {
		if got := f.str(q, uid); got != "0" {
			t.Errorf("%s: %s rows, want none", what, got)
		}
	}
	// Its revision is its last file as the editor's input, restorable.
	var snap map[string]any
	if err := json.Unmarshal([]byte(f.str(`SELECT snapshot_json FROM definition_revisions WHERE uid = ? AND action = 'returned'`, uid)), &snap); err != nil {
		t.Fatal(err)
	}
	if snap["name"] != "load" || snap["scriptRef"] != "play" || snap["description"] != "From its file" || snap["scope"] != fixtureScope {
		t.Errorf("the returned revision: %v", snap)
	}
	if entries, _ := snap["schedules"].([]any); len(entries) != 1 {
		t.Errorf("the returned revision's entries: %v", snap["schedules"])
	}
	// The workflow built in the app: its pin stays, and no step says the job
	// is a file's any more.
	var graph []map[string]any
	if err := json.Unmarshal([]byte(f.str(`SELECT steps FROM workflows WHERE uid = 'w-app'`)), &graph); err != nil {
		t.Fatal(err)
	}
	if graph[0]["jobUid"] != uid || graph[0]["jobSource"] != nil || graph[1]["jobSource"] != nil || graph[2]["jobSource"] != "cronomicon" {
		t.Errorf("the workflow's steps after the return: %v", graph)
	}

	// The next sync leaves it alone: it is the app's.
	grBackdate(t, f.svc.db)
	f.syncOK()
	if got := f.str(`SELECT source || '|' || rowid FROM jobs WHERE uid = ?`, uid); got != "cronomicon|"+rowid {
		t.Errorf("after the next sync: %s", got)
	}
	if got := f.str(`SELECT COUNT(*) FROM paused_jobs WHERE owner_uid = ?`, uid); got != "1" {
		t.Errorf("the pause after the next sync's sweep: %s rows, want 1", got)
	}
}

// A workflow and a schedule are kept in the app the same way; a file that
// still names the schedule names the one kept in the app (HO-15's first
// case), and the workflow's steps are pinned as a save pins them.
func TestHO3_AWorkflowAndAScheduleAreKeptInTheApp(t *testing.T) {
	f := newHO2Fixture(t)
	f.commit(map[string]string{
		"schedules/night.yaml": "apiVersion: cronomicon.io/v1\nkind: Schedule\nmetadata:\n  name: night\nspec:\n  cron: \"0 2 * * *\"\n",
		"jobs/step.yaml":       ho3JobFile("step", "  scheduleRefs: [night]\n"),
		"workflows/flow.yaml":  "apiVersion: cronomicon.io/v1\nkind: Workflow\nmetadata:\n  name: flow\nspec:\n  steps:\n    - type: job\n      name: step\n",
	})
	f.syncOK()
	sUID := f.str(`SELECT uid FROM schedules WHERE name = 'night'`)
	wUID := f.str(`SELECT uid FROM workflows WHERE name = 'flow'`)
	jUID := f.str(`SELECT uid FROM jobs WHERE name = 'step'`)
	f.markReturn("schedule", sUID)
	f.markReturn("workflow", wUID)
	f.remove("schedules/night.yaml", "workflows/flow.yaml")
	grBackdate(t, f.svc.db)
	f.syncOK()

	for what, want := range map[string]string{
		`SELECT source || '|' || COALESCE(repo_id, '-') FROM schedules WHERE uid = '` + sUID + `'`: "cronomicon|-",
		`SELECT source || '|' || COALESCE(repo_id, '-') FROM workflows WHERE uid = '` + wUID + `'`: "cronomicon|-",
		`SELECT source FROM jobs WHERE uid = '` + jUID + `'`:                                       "git",
		// The job's file names the schedule kept in the app: the same one.
		`SELECT group_concat(schedule_uid) FROM definition_schedules WHERE owner_uid = '` + jUID + `'`: sUID,
		// The workflow's step is pinned to the job, as a save pins it.
		`SELECT json_extract(steps, '$[0].jobUid') FROM workflows WHERE uid = '` + wUID + `'`: jUID,
		`SELECT COUNT(*) FROM definition_revisions WHERE action = 'returned'`:                 "2",
		`SELECT COUNT(*) FROM definition_moves`:                                               "0",
	} {
		if got := f.str(what); got != want {
			t.Errorf("%s\n  = %s, want %s", what, got, want)
		}
	}
	if !strings.Contains(f.problems("warning"), `scheduleRef "night" is the agency's schedule of that name built in the app`) {
		t.Errorf("the job's file names a schedule the repository no longer holds, and no warning says so:\n%s", f.problems("warning"))
	}
	// The next sync: the schedule is the app's, and the file goes on naming it.
	grBackdate(t, f.svc.db)
	f.syncOK()
	if got := f.str(`SELECT source || '|' || (SELECT group_concat(schedule_uid) FROM definition_schedules WHERE owner_uid = ?) FROM schedules WHERE uid = ?`,
		jUID, sUID); got != "cronomicon|"+sUID {
		t.Errorf("after the next sync: %s", got)
	}
}

// The return happens where the prune would delete the row, and nowhere else:
// not while the file is there, not while a file of its kind is refused (a
// refused file is not a file removed), and an unmarked definition whose file
// goes is deleted as before.
func TestHO3_AReturnWaitsForItsKindsPrune(t *testing.T) {
	f := newHO2Fixture(t)
	f.commit(map[string]string{"jobs/kept.yaml": ho3JobFile("kept", ""), "jobs/gone.yaml": ho3JobFile("gone", ""),
		"jobs/other.yaml": ho3JobFile("other", "")})
	f.syncOK()
	uid := f.str(`SELECT uid FROM jobs WHERE name = 'kept'`)
	f.markReturn("job", uid)

	// Another job's file is refused in the same commit: no job is pruned this
	// sync, so none is kept in the app either, and none deleted.
	f.commit(map[string]string{"jobs/other.yaml": strings.Replace(ho3JobFile("other", ""), "script_ref: play", "script_ref: nothing", 1)})
	f.remove("jobs/kept.yaml", "jobs/gone.yaml")
	grBackdate(t, f.svc.db)
	if res := f.sync(); res.Status == "success" {
		t.Fatalf("the sync with a refused file = %s", res.Status)
	}
	if got := f.str(`SELECT group_concat(name || '=' || source, ',') FROM (SELECT name, source FROM jobs WHERE name IN ('kept', 'gone') ORDER BY name)`); got != "gone=git,kept=git" {
		t.Errorf("with a job file refused: %s, want both still the repository's", got)
	}
	// The refused file mended: the marked one is kept in the app, the other
	// deleted.
	f.commit(map[string]string{"jobs/other.yaml": ho3JobFile("other", "")})
	grBackdate(t, f.svc.db)
	f.syncOK()
	if got := f.str(`SELECT group_concat(name || '=' || source, ',') FROM (SELECT name, source FROM jobs WHERE name IN ('kept', 'gone') ORDER BY name)`); got != "kept=cronomicon" {
		t.Errorf("once the file is mended: %s, want kept in the app and gone deleted", got)
	}
}

// A file changed after the mark may say what the editor refuses: the mark was
// judged on another state. Its definition is held as it is, neither kept in
// the app nor deleted, until it is marked again.
func TestHO3_AFileChangedAfterTheMarkIsHeld(t *testing.T) {
	f := newHO2Fixture(t)
	f.commit(map[string]string{"jobs/load.yaml": ho3JobFile("load", "")})
	f.syncOK()
	uid := f.str(`SELECT uid FROM jobs WHERE name = 'load'`)
	f.markReturn("job", uid)
	f.commit(map[string]string{"jobs/load.yaml": ho3JobFile("load", "  timeout_seconds: 600\n")})
	f.syncOK()
	f.remove("jobs/load.yaml")
	grBackdate(t, f.svc.db)
	f.syncOK()
	if got := f.str(`SELECT source || '|' || (SELECT COUNT(*) FROM definition_moves WHERE uid = jobs.uid) FROM jobs WHERE uid = ?`, uid); got != "git|1" {
		t.Errorf("a job whose file changed after its mark: %s, want held (Git, marked)", got)
	}
	if w := f.problems("warning"); !strings.Contains(w, "held as it is, neither kept in the app nor deleted: its file changed after it was marked") {
		t.Errorf("the repository's problems do not say it is held:\n%s", w)
	}
	// Held across syncs, not deleted.
	grBackdate(t, f.svc.db)
	f.syncOK()
	if got := f.str(`SELECT COUNT(*) FROM jobs WHERE uid = ?`, uid); got != "1" {
		t.Fatalf("the held job was deleted")
	}
	// Marked again (judged on what its file said last): kept in the app.
	f.markReturn("job", uid)
	grBackdate(t, f.svc.db)
	f.syncOK()
	if got := f.str(`SELECT source || '|' || COALESCE(timeout_seconds, 0) FROM jobs WHERE uid = ?`, uid); got != "cronomicon|600" {
		t.Errorf("after the mark is set again: %s", got)
	}
}

// What other files say of a definition kept in the app. A reaction that says
// onSource: cronomicon of it, in the commit that removes its file, holds and
// is given its identity. One that states no source still means a file of
// this repository until HO4 (question 287) and is refused, with the fix; the
// refusal turns the jobs' prune off, so the return waits for it.
func TestHO3_ReactionsToADefinitionKeptInTheApp(t *testing.T) {
	f := newHO2Fixture(t)
	reaction := func(source string) string {
		r := "  reactions:\n    - name: after-load\n      onKind: job\n      onName: load\n      onOutcome: success\n"
		if source != "" {
			r += "      onSource: " + source + "\n"
		}
		return r
	}
	f.commit(map[string]string{"jobs/load.yaml": ho3JobFile("load", ""), "jobs/after.yaml": ho3JobFile("after", reaction(""))})
	f.syncOK()
	uid := f.str(`SELECT uid FROM jobs WHERE name = 'load'`)
	f.markReturn("job", uid)
	f.remove("jobs/load.yaml")
	grBackdate(t, f.svc.db)
	res := f.sync()
	// HO4 (question 287) makes an omitted onSource the agency's definition of
	// the name, whichever owns it: then this file is accepted and the job is
	// kept in the app at this sync. Flip these two expectations with it.
	if res.Status == "success" || !strings.Contains(f.problems("error"), "is kept in the app by this sync") ||
		!strings.Contains(f.problems("error"), "say onSource: cronomicon") {
		t.Errorf("a reaction that states no source of a definition kept in the app: %s\n%s", res.Status, f.problems("error"))
	}
	if got := f.str(`SELECT source FROM jobs WHERE uid = ?`, uid); got != "git" {
		t.Errorf("the job while a file that reacts to it is refused: %s, want still Git (the prune is off)", got)
	}
	f.commit(map[string]string{"jobs/after.yaml": ho3JobFile("after", reaction("cronomicon"))})
	grBackdate(t, f.svc.db)
	f.syncOK()
	if got := f.str(`SELECT j.source || '|' || r.on_source || '|' || COALESCE(r.on_uid, '-') FROM jobs j, reactions r
	                  WHERE j.uid = ? AND r.name = 'after-load'`, uid); got != "cronomicon|cronomicon|"+uid {
		t.Errorf("the job and the reaction to it: %s", got)
	}
}

// A definition goes to its repository and comes back, and is one row with one
// identity throughout: a handover, a return, a handover again.
func TestHO3_ThereAndBackAgain(t *testing.T) {
	f := newHO2Fixture(t)
	f.appJob("u-trip", "trip")
	rowid := f.str(`SELECT rowid FROM jobs WHERE uid = 'u-trip'`)
	hand := func() {
		t.Helper()
		f.mark("job", "u-trip")
		r, err := RenderJob(context.Background(), f.svc.db, "u-trip")
		if err != nil {
			t.Fatal(err)
		}
		f.commit(map[string]string{"jobs/trip.yaml": string(r.Content)})
		f.syncOK()
	}
	hand()
	if got := f.str(`SELECT source FROM jobs WHERE uid = 'u-trip'`); got != "git" {
		t.Fatalf("after the handover: %s", got)
	}
	f.markReturn("job", "u-trip")
	f.remove("jobs/trip.yaml")
	grBackdate(t, f.svc.db)
	f.syncOK()
	if got := f.str(`SELECT source FROM jobs WHERE uid = 'u-trip'`); got != "cronomicon" {
		t.Fatalf("after the return: %s", got)
	}
	hand()
	if got := f.str(`SELECT source || '|' || rowid || '|' || (SELECT COUNT(*) FROM jobs WHERE name = 'trip') FROM jobs WHERE uid = 'u-trip'`); got != "git|"+rowid+"|1" {
		t.Errorf("after the second handover: %s", got)
	}
	if got := f.str(`SELECT group_concat(action, ',') FROM (SELECT action FROM definition_revisions WHERE uid = 'u-trip' ORDER BY revision_no)`); got != "created,handed_over,returned,handed_over" {
		t.Errorf("its revisions: %s", got)
	}
}

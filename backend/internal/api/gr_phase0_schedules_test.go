package api_test

// Phase R0 of 2.4.0 read three defects of reusable schedules, and these tests
// reproduced them (as TestGR0_…) before the schedules half of Phase R1 changed
// anything. That half fixed them, and each test now says what is true instead:
// TestGR1_…, with what it used to pin in its comment.
//
// They shared one cause. A definition (a job or a workflow) that takes its
// timing from a reusable schedule holds a COPY of it in definition_schedules,
// with the schedule's NAME in source_ref. A Git schedule and an in-app
// schedule may share a name. Every statement that went from a schedule to the
// definitions bound to it, or from a name to a schedule, went by the bare
// name. Since migration 1300 an entry carries the uid of the schedule it was
// expanded from, and those statements key on it.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

type grSchedAPI struct {
	t      *testing.T
	ts     *httptest.Server
	pool   *sql.DB
	client *http.Client
	csrf   string
}

func newGRSchedAPI(t *testing.T) *grSchedAPI {
	t.Helper()
	ts, pool := newTestServer(t)
	client, csrf := devLoginWithCSRF(t, ts)
	// 2.5.3: the built-in agency composes nothing; the definitions here are an
	// ordinary agency's, and the Git ones are its repository's (workRepo).
	workInAgency(t, pool, client)
	a := &grSchedAPI{t: t, ts: ts, pool: pool, client: client, csrf: csrf}
	a.exec(`INSERT INTO scripts(repo_id, name, run_type, command, content_hash, synced_at) VALUES(?, 'backup-db','bash','pg_dump','sha256:a','t')`, workRepo)
	return a
}

func (a *grSchedAPI) exec(q string, args ...any) {
	a.t.Helper()
	if _, err := a.pool.ExecContext(context.Background(), q, args...); err != nil {
		a.t.Fatalf("seed: %v\n%s", err, q)
	}
}

func (a *grSchedAPI) str(q string, args ...any) string {
	a.t.Helper()
	var s sql.NullString
	if err := a.pool.QueryRowContext(context.Background(), q, args...).Scan(&s); err != nil {
		a.t.Fatalf("query: %v\n%s", err, q)
	}
	return s.String
}

func (a *grSchedAPI) count(q string, args ...any) int {
	a.t.Helper()
	var n int
	if err := a.pool.QueryRowContext(context.Background(), q, args...).Scan(&n); err != nil {
		a.t.Fatalf("query: %v\n%s", err, q)
	}
	return n
}

func (a *grSchedAPI) do(method, path string, body any) (int, []byte) {
	a.t.Helper()
	var rdr io.Reader = bytes.NewReader(nil)
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, a.ts.URL+path, rdr)
	req.Header.Set("Content-Type", "application/json")
	if method != http.MethodGet {
		req.Header.Set("X-CSRF-Token", a.csrf)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		a.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

// must runs a request and fails the test unless it answers one of want.
func (a *grSchedAPI) must(method, path string, body any, want ...int) []byte {
	a.t.Helper()
	code, raw := a.do(method, path, body)
	for _, w := range want {
		if code == w {
			return raw
		}
	}
	a.t.Fatalf("%s %s = %d, want %v: %s", method, path, code, want, raw)
	return nil
}

// gitSchedule writes a Git schedule and a Git job bound to it, as a sync
// leaves them: the job's entry is a copy of the schedule, with its name in
// source_ref and (the name being unique at that moment) its uid.
func (a *grSchedAPI) gitScheduleWithJob(schedule, cron, job string) {
	a.t.Helper()
	a.exec(`INSERT INTO schedules(uid, name, source, cron, content_hash, synced_at, repo_id, owner_agency) VALUES(?, ?, 'git', ?, 'h', 't', ?, ?)`, "s-git-"+schedule, schedule, cron, workRepo, workAgency)
	a.exec(`INSERT INTO jobs(uid, name, source, run_type, command, synced_at, repo_id) VALUES(?, ?, 'git', 'bash', 'echo hi', 't', ?)`, "j-"+job, job, workRepo)
	a.exec(`INSERT INTO definition_schedules(owner_source, owner_kind, owner_name, name, cron, position, source_ref, owner_uid, schedule_uid)
	        VALUES('git', 'job', ?, ?, ?, 0, ?, ?, ?)`, job, schedule, cron, schedule, "j-"+job, "s-git-"+schedule)
}

// An in-app schedule has nothing to do with the definitions bound to a Git
// schedule of the same name.
//
// Until Phase R1 (present defects 12 and 15; H12 of the plan) it did: it
// counted Git's schedule's job as its user, refused to be deleted because of
// it, rewrote that job's timing when it was edited, and removed that job's
// timing when it was force-deleted. From 2.6.0 one agency cannot hold the name
// in both sources (DS-3), so the Git `nightly` here is ANOTHER agency's, where
// a name in both places is still legal (the review of DS2: the test was first
// retired, and its guarantee still matters across agencies).
func TestGR1_AnInAppScheduleLeavesGitsScheduleOfThatNameAlone(t *testing.T) {
	a := newGRSchedAPI(t)
	a.exec(`INSERT OR IGNORE INTO agencies (id, name, created_at) VALUES ('ag-other', 'Other', 't')`)
	a.exec(`INSERT OR IGNORE INTO git_repos (id, agency_id, url, branch) VALUES ('repo-other', 'ag-other', 'https://git.example/other', 'main')`)
	a.exec(`INSERT INTO schedules(uid, name, source, cron, content_hash, synced_at, repo_id, owner_agency) VALUES('s-git-nightly', 'nightly', 'git', '0 0 1 * * *', 'h', 't', 'repo-other', 'ag-other')`)
	a.exec(`INSERT INTO jobs(uid, name, source, run_type, command, synced_at, repo_id) VALUES('j-git-job', 'git-job', 'git', 'bash', 'echo hi', 't', 'repo-other')`)
	a.exec(`INSERT INTO definition_schedules(owner_source, owner_kind, owner_name, name, cron, position, source_ref, owner_uid, schedule_uid)
	        VALUES('git', 'job', 'git-job', 'nightly', '0 0 1 * * *', 0, 'nightly', 'j-git-job', 's-git-nightly')`)
	a.must(http.MethodPost, "/api/v1/schedule-defs", map[string]any{"name": "nightly", "cron": "0 0 3 * * *"}, http.StatusCreated)
	a.must(http.MethodPost, "/api/v1/jobs",
		map[string]any{"name": "app-job", "scriptRef": "backup-db", "scope": workScope, "scheduleRefs": []string{"nightly"}}, http.StatusCreated)
	gitEntry := func() (string, int) {
		n := a.count(`SELECT COUNT(*) FROM definition_schedules WHERE owner_uid='j-git-job'`)
		if n == 0 {
			return "", 0
		}
		return a.str(`SELECT cron FROM definition_schedules WHERE owner_uid='j-git-job'`), n
	}
	appUID := a.str(`SELECT uid FROM schedules WHERE source='cronomicon' AND name='nightly'`)
	if got := a.str(`SELECT schedule_uid FROM definition_schedules WHERE owner_name='app-job' AND name='nightly'`); got != appUID {
		t.Fatalf("the in-app job is bound to %q, want its agency's in-app schedule %q", got, appUID)
	}
	raw := a.must(http.MethodGet, "/api/v1/schedule-defs/nightly?source=cronomicon", nil, http.StatusOK)
	var def struct {
		UsedByCount int `json:"usedByCount"`
	}
	_ = json.Unmarshal(raw, &def)
	if def.UsedByCount != 1 {
		t.Errorf("the in-app schedule is used by %d, want 1 (the other agency's Git job is not its user)", def.UsedByCount)
	}
	// Editing it reaches its own user and leaves the Git one alone.
	a.must(http.MethodPut, "/api/v1/schedule-defs/nightly", map[string]any{"cron": "0 0 5 * * *"}, http.StatusOK)
	if got := a.str(`SELECT cron FROM definition_schedules WHERE owner_name='app-job' AND name='nightly'`); got != "0 0 5 * * *" {
		t.Errorf("the in-app job's entry is %q after its schedule was edited", got)
	}
	if cron, n := gitEntry(); n != 1 || cron != "0 0 1 * * *" {
		t.Errorf("after editing the in-app schedule the Git job has %d entries at %q, want its own untouched", n, cron)
	}
	// The delete is refused on account of the in-app job, and names it alone.
	code, body := a.do(http.MethodDelete, "/api/v1/schedule-defs/nightly", nil)
	if code != http.StatusConflict || !bytes.Contains(body, []byte("app-job")) || bytes.Contains(body, []byte("git-job")) {
		t.Errorf("deleting the in-app schedule while app-job uses it = %d %s, want 409 naming app-job alone", code, body)
	}
	// Forced, then purged: the Git job keeps its timing throughout.
	a.must(http.MethodDelete, "/api/v1/schedule-defs/nightly?force=true", nil, http.StatusNoContent)
	if cron, n := gitEntry(); n != 1 || cron != "0 0 1 * * *" {
		t.Errorf("after force-deleting the in-app schedule the Git job has %d entries at %q", n, cron)
	}
	a.must(http.MethodDelete, "/api/v1/recycle-bin/schedule/nightly", nil, http.StatusOK, http.StatusNoContent)
	if _, n := gitEntry(); n != 1 {
		t.Errorf("purging the in-app schedule removed the Git job's entry (%d left)", n)
	}
}

// A job is never bound to a schedule in the recycle bin. (Until Phase R1,
// present defect 14, a binned in-app schedule was taken over Git's live one of
// the name; from 2.6.0 the two cannot share a name, DS-3.)
func TestGR1_TheComposerNeverBindsABinnedSchedule(t *testing.T) {
	a := newGRSchedAPI(t)

	// With only a binned schedule of the name, there is nothing to bind.
	a.must(http.MethodPost, "/api/v1/schedule-defs", map[string]any{"name": "gone", "cron": "0 0 2 * * 1"}, http.StatusCreated)
	a.must(http.MethodDelete, "/api/v1/schedule-defs/gone", nil, http.StatusNoContent)
	if code, body := a.do(http.MethodPost, "/api/v1/jobs",
		map[string]any{"name": "gone-job", "scriptRef": "backup-db", "scope": workScope, "scheduleRefs": []string{"gone"}}); code != http.StatusUnprocessableEntity {
		t.Errorf("binding a job to a schedule that is only in the recycle bin = %d (%s), want 422", code, body)
	}
}

// A schedule restored from the recycle bin binds its definitions again, and a
// restored binding is a binding like any other: it carries its owner's uid and
// the schedule's, so saving the owning job again replaces it. (Until Phase R1,
// present defect 7, it carried neither, and the save added a second entry of
// the same name.)
func TestGR1_ARestoredSchedulesBindingsAreBindings(t *testing.T) {
	a := newGRSchedAPI(t)
	a.must(http.MethodPost, "/api/v1/schedule-defs", map[string]any{"name": "rs", "cron": "0 0 2 * * *"}, http.StatusCreated)
	job := map[string]any{"name": "rs-job", "scriptRef": "backup-db", "scope": workScope, "scheduleRefs": []string{"rs"}}
	a.must(http.MethodPost, "/api/v1/jobs", job, http.StatusCreated)
	entries := func() int {
		return a.count(`SELECT COUNT(*) FROM definition_schedules WHERE owner_source='cronomicon' AND owner_name='rs-job' AND name='rs'`)
	}
	schedUID := a.str(`SELECT uid FROM schedules WHERE source='cronomicon' AND name='rs'`)
	jobUID := a.str(`SELECT uid FROM jobs WHERE source='cronomicon' AND name='rs-job'`)

	a.must(http.MethodDelete, "/api/v1/schedule-defs/rs?force=true", nil, http.StatusNoContent)
	if n := entries(); n != 0 {
		t.Fatalf("the force-delete left %d entries, want the job detached", n)
	}
	a.must(http.MethodPost, "/api/v1/recycle-bin/schedule/rs/restore", nil, http.StatusOK, http.StatusNoContent)
	if n := entries(); n != 1 {
		t.Fatalf("the restore put back %d entries, want 1", n)
	}
	if got := a.str(`SELECT owner_uid FROM definition_schedules WHERE owner_name='rs-job' AND name='rs'`); got != jobUID {
		t.Errorf("the restored entry's owner_uid = %q, want the job's %q", got, jobUID)
	}
	if got := a.str(`SELECT schedule_uid FROM definition_schedules WHERE owner_name='rs-job' AND name='rs'`); got != schedUID {
		t.Errorf("the restored entry's schedule_uid = %q, want the schedule's %q", got, schedUID)
	}
	// So the restored schedule sees its user again, and an edit reaches it.
	a.must(http.MethodPut, "/api/v1/schedule-defs/rs", map[string]any{"cron": "0 0 9 * * *"}, http.StatusOK)
	if got := a.str(`SELECT cron FROM definition_schedules WHERE owner_name='rs-job' AND name='rs'`); got != "0 0 9 * * *" {
		t.Errorf("an edit of the restored schedule did not reach its restored binding: %q", got)
	}

	// The job is saved again, unchanged: one entry, not two.
	id := a.count(`SELECT rowid FROM jobs WHERE source='cronomicon' AND name='rs-job'`)
	a.must(http.MethodPut, "/api/v1/jobs/"+strconv.Itoa(id), job, http.StatusOK)
	if n := entries(); n != 1 {
		t.Errorf("saving the job after a restore left %d entries of one name, want 1", n)
	}
}

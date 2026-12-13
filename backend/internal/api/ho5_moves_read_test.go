package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// 2.6.1 HO5: what the screens read of a definition's move. Whether the caller
// may mark it (the mark's own gate, asked without writing a denial to the
// audit stream); for a handover, which of what it uses is marked already; for
// a return, what in the repository states its source; and, for a definition a
// sync kept in the app with something to check, what to check, until it is
// saved in its editor (not by a tag edit). The editor's dry run, the return
// mark's judgement, runs only on a definition managed in Git, which has no
// such row.
func TestHO5_TheMoveReadSaysWhatTheScreensNeed(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO scripts(name, run_type, command, executor, content_hash, source_path, synced_at)
	      VALUES('fin-script','bash','echo hi','runner','sha256:aaa','scripts/fin-script.yaml','t')`)
	agenciesGetTheirOwnRepository(t, pool)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, created_at, owner_agency, script_ref)
	      VALUES ('j-fin', 'fin-app', 'cronomicon', 'bash', 'echo hi', 'fin-hosts', 1, 't', 'ag:FIN', 'fin-script')`)
	exec(`INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency, created_at)
	      VALUES ('s-fin', 'fin-night', 'cronomicon', '0 2 * * *', 'h', 'ag:FIN', 't')`)
	exec(`INSERT INTO definition_schedules (owner_source, owner_kind, owner_name, name, cron, position, source_ref, owner_uid, schedule_uid)
	      VALUES ('cronomicon', 'job', 'fin-app', 'fin-night', '0 2 * * *', 0, 'fin-night', 'j-fin', 's-fin')`)
	exec(`INSERT INTO definition_moves (kind, uid, direction, marked_by, marked_at) VALUES ('schedule', 's-fin', 'handover', 'x', 't')`)
	exec(`INSERT INTO definition_return_checks (kind, uid, notes, returned_at) VALUES ('job', 'j-fin', '["its file changed after it was marked"]', 't')`)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, synced_at, owner_agency, repo_id, source_path, script_ref)
	      VALUES ('j-git', 'fin-git', 'git', 'bash', 'echo hi', 'fin-hosts', 1, 't', 'ag:FIN', 'repo-ag:FIN', 'jobs/fin-git.yaml', 'fin-script'),
	             ('j-other', 'fin-other', 'git', 'bash', 'echo hi', 'fin-hosts', 1, 't', 'ag:FIN', 'repo-ag:FIN', 'jobs/fin-other.yaml', 'fin-script')`)
	exec(`INSERT INTO reactions (owner_source, owner_kind, owner_name, name, on_source, on_kind, on_name, on_outcome, owner_uid, on_uid, on_source_stated)
	      VALUES ('git', 'job', 'fin-other', 'says-git', 'git', 'job', 'fin-git', 'any', 'j-other', 'j-git', 1),
	             ('git', 'job', 'fin-other', 'says-nothing', 'git', 'job', 'fin-git', 'any', 'j-other', 'j-git', 0)`)

	type view struct {
		CanMark  bool
		ToCheck  []string
		Handover *struct {
			Uses []struct {
				Name   string
				Marked bool
			}
		}
		Return *struct {
			StatedBy []struct{ Name, What string }
			Callers  string
		}
	}
	read := func(path, who string) view {
		t.Helper()
		rec := gateReq(t, h, http.MethodGet, path, who, "")
		var v view
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &v) != nil {
			t.Fatalf("GET %s as %s = %d %s", path, who, rec.Code, rec.Body)
		}
		return v
	}
	denials := func() int { return count(t, pool, `SELECT COUNT(*) FROM auth_events WHERE kind = 'denied'`) }

	// May mark: FIN's administrator yes; FIN's viewer no, and the read writes
	// no denial of theirs.
	before := denials()
	if v := read("/api/v1/moves/job/j-fin", gFinViewer); v.CanMark {
		t.Errorf("FIN's viewer may mark, says the read")
	}
	if v := read("/api/v1/moves/job/j-git", gFinViewer); v.CanMark || v.Return == nil {
		t.Errorf("FIN's viewer's read of a Git job: canMark %v, return %v", v.CanMark, v.Return)
	}
	if n := denials(); n != before {
		t.Errorf("a read wrote %d denials", n-before)
	}
	v := read("/api/v1/moves/job/j-fin", gFinAdmin)
	if !v.CanMark || len(v.ToCheck) != 1 || v.ToCheck[0] != "its file changed after it was marked" {
		t.Errorf("FIN's administrator's read: canMark %v, toCheck %v", v.CanMark, v.ToCheck)
	}
	if v.Handover == nil || len(v.Handover.Uses) != 1 || v.Handover.Uses[0].Name != "fin-night" || !v.Handover.Uses[0].Marked {
		t.Errorf("what it uses: %+v", v.Handover)
	}
	// The return's read: what states the Git job's source as the repository's.
	g := read("/api/v1/moves/job/j-git", gFinAdmin)
	if g.Return == nil || len(g.Return.StatedBy) != 1 || g.Return.StatedBy[0].Name != "fin-other" ||
		g.Return.StatedBy[0].What != "its reaction says-git says onSource: git" || !strings.Contains(g.Return.Callers, "?source=git") {
		t.Errorf("the return's read: %+v", g.Return)
	}

	// A tag edit (its own route) does not clear what to check; a save in the
	// editor does.
	var id string
	if err := pool.QueryRow(`SELECT CAST(rowid AS TEXT) FROM jobs WHERE uid = 'j-fin'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/job-tags/"+id, gFinAdmin, `{"tags":["t"]}`); rec.Code/100 != 2 {
		t.Fatalf("the tag edit = %d %s", rec.Code, rec.Body)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM definition_return_checks WHERE uid = 'j-fin'`); n != 1 {
		t.Fatalf("what to check went with a tag edit: %d", n)
	}
	save := `{"name":"fin-app","scriptRef":"fin-script","scope":"fin-hosts","scheduleRefs":["fin-night"]}`
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/jobs/"+id, gFinAdmin, save); rec.Code != http.StatusOK {
		t.Fatalf("the save = %d %s", rec.Code, rec.Body)
	}
	if v := read("/api/v1/moves/job/j-fin", gFinAdmin); len(v.ToCheck) != 0 {
		t.Errorf("what to check after a save in the editor: %v", v.ToCheck)
	}
}

// The review of HO5: what a workflow or a schedule kept in the app has to
// check is cleared by a save in its editor and by a revision restored; the
// read's canMark is what the mark's PUT answers the same caller, for a
// workflow and a schedule as for a job, and the read writes no denial; and a
// Git workflow's step that says jobSource: git of a job is what states its
// source for a return.
func TestHO5_WhatIsClearedAndWhoMayMarkEachKind(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO scripts(name, run_type, command, executor, content_hash, source_path, synced_at)
	      VALUES('fin-script','bash','echo hi','runner','sha256:aaa','scripts/fin-script.yaml','t')`)
	agenciesGetTheirOwnRepository(t, pool)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, created_at, owner_agency, script_ref)
	      VALUES ('j-step', 'fin-step', 'cronomicon', 'bash', 'echo hi', 'fin-hosts', 1, 't', 'ag:FIN', 'fin-script')`)
	exec(`INSERT INTO workflows (uid, name, source, steps, enabled, created_at, owner_agency)
	      VALUES ('w-fin', 'fin-flow', 'cronomicon', '[{"type":"job","name":"fin-step","jobUid":"j-step"}]', 1, 't', 'ag:FIN')`)
	exec(`INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency, created_at)
	      VALUES ('s-fin', 'fin-night', 'cronomicon', '0 2 * * *', 'h', 'ag:FIN', 't')`)
	exec(`INSERT INTO definition_return_checks (kind, uid, notes, returned_at) VALUES
	      ('workflow', 'w-fin', '["x"]', 't'), ('schedule', 's-fin', '["y"]', 't')`)
	checks := func(uid string) int {
		return count(t, pool, `SELECT COUNT(*) FROM definition_return_checks WHERE uid = '`+uid+`'`)
	}
	denials := func() int { return count(t, pool, `SELECT COUNT(*) FROM auth_events WHERE kind = 'denied'`) }

	// canMark agrees with the PUT, and the reads write no denial.
	for _, c := range []struct{ path, who string }{
		{"/api/v1/moves/workflow/w-fin", gFinViewer}, {"/api/v1/moves/workflow/w-fin", gFinAdmin},
		{"/api/v1/moves/schedule/s-fin", gFinViewer}, {"/api/v1/moves/schedule/s-fin", gFinAdmin},
	} {
		before := denials()
		rec := gateReq(t, h, http.MethodGet, c.path, c.who, "")
		var v struct{ CanMark bool }
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &v) != nil {
			t.Fatalf("GET %s as %s = %d %s", c.path, c.who, rec.Code, rec.Body)
		}
		if n := denials(); n != before {
			t.Errorf("the read of %s as %s wrote %d denials", c.path, c.who, n-before)
		}
		put := gateReq(t, h, http.MethodPut, c.path, c.who, `{"direction":"handover"}`)
		if v.CanMark != (put.Code == http.StatusOK) {
			t.Errorf("%s as %s: canMark %v, the PUT answered %d %s", c.path, c.who, v.CanMark, put.Code, put.Body)
		}
		_ = gateReq(t, h, http.MethodDelete, c.path, gFinAdmin, "")
	}

	// A save in the workflow editor clears it.
	var wfID string
	if err := pool.QueryRow(`SELECT CAST(rowid AS TEXT) FROM workflows WHERE uid = 'w-fin'`).Scan(&wfID); err != nil {
		t.Fatal(err)
	}
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/workflows/"+wfID, gFinAdmin,
		`{"name":"fin-flow","steps":[{"type":"job","name":"fin-step"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("the workflow's save = %d %s", rec.Code, rec.Body)
	}
	if n := checks("w-fin"); n != 0 {
		t.Errorf("what the workflow has to check after a save: %d rows", n)
	}
	// A save in the schedule editor clears it.
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/schedule-defs/fin-night?agencyId=ag:FIN", gFinAdmin,
		`{"name":"fin-night","cron":"0 3 * * *"}`); rec.Code != http.StatusOK {
		t.Fatalf("the schedule's save = %d %s", rec.Code, rec.Body)
	}
	if n := checks("s-fin"); n != 0 {
		t.Errorf("what the schedule has to check after a save: %d rows", n)
	}
	// A revision restored is a save, and clears it too.
	exec(`INSERT INTO definition_return_checks (kind, uid, notes, returned_at) VALUES ('workflow', 'w-fin', '["z"]', 't')`)
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/definitions/workflow/fin-flow/revisions/1/restore", gFinAdmin, ""); rec.Code != http.StatusOK {
		t.Fatalf("the restore = %d %s", rec.Code, rec.Body)
	}
	if n := checks("w-fin"); n != 0 {
		t.Errorf("what the workflow has to check after a restore: %d rows", n)
	}

	// The step arm of what states a Git job's source.
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, synced_at, owner_agency, repo_id, source_path, script_ref)
	      VALUES ('j-git', 'fin-git', 'git', 'bash', 'echo hi', 'fin-hosts', 1, 't', 'ag:FIN', 'repo-ag:FIN', 'jobs/fin-git.yaml', 'fin-script')`)
	exec(`INSERT INTO workflows (uid, name, source, steps, enabled, synced_at, owner_agency, repo_id, source_path)
	      VALUES ('w-git', 'git-flow', 'git', '[{"type":"job","name":"fin-git","jobSource":"git"}]', 1, 't', 'ag:FIN', 'repo-ag:FIN', 'workflows/git-flow.yaml')`)
	rec := gateReq(t, h, http.MethodGet, "/api/v1/moves/job/j-git", gFinAdmin, "")
	if !strings.Contains(rec.Body.String(), `"name":"git-flow"`) || !strings.Contains(rec.Body.String(), "a step says jobSource: git") {
		t.Errorf("the return's read does not name the step that says jobSource: git: %s", rec.Body)
	}
}

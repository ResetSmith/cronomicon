package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// 2.6.1 HO-9 (HO3), question 295: the mark to keep a definition managed in
// Git in the app when its file is removed. It is the editor's to judge: the
// app's own checks of a save are run on the definition as its file says it
// (gitlab.ComposeInputOf), unchanged, and write nothing; the mark keeps what
// was judged. Gated as a delete, recorded, and read with why not.
func TestHO3_AReturnMarkIsJudgedByTheEditor(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO scripts(name, run_type, command, executor, content_hash, source_path, synced_at)
	      VALUES('fin-script','bash','echo hi','runner','sha256:aaa','scripts/fin-script.yaml','t')`)
	agenciesGetTheirOwnRepository(t, pool)
	gitJob := func(uid, name, extraCols, extraVals string) {
		t.Helper()
		exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, synced_at, owner_agency, repo_id, source_path, script_ref` + extraCols + `)
		      VALUES ('` + uid + `', '` + name + `', 'git', 'bash', 'echo hi', 'fin-hosts', 1, 't', 'ag:FIN', 'repo-ag:FIN', 'jobs/` + name + `.yaml', 'fin-script'` + extraVals + `)`)
	}
	gitJob("j-ok", "fin-ok", "", "")
	gitJob("j-pass", "fin-pass", ", env_passthrough", `, '["HOME_DIR"]'`)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, synced_at, owner_agency, repo_id, source_path)
	      VALUES ('j-body', 'fin-body', 'git', 'bash', 'echo inline', 'fin-hosts', 1, 't', 'ag:FIN', 'repo-ag:FIN', 'jobs/fin-body.yaml')`)
	exec(`INSERT INTO workflows (uid, name, source, steps, enabled, synced_at, owner_agency, repo_id, source_path)
	      VALUES ('w-ok', 'fin-flow', 'git', '[{"type":"job","name":"fin-ok"}]', 1, 't', 'ag:FIN', 'repo-ag:FIN', 'workflows/fin-flow.yaml')`)
	exec(`INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency, repo_id, source_path, synced_at)
	      VALUES ('s-ok', 'fin-night', 'git', '0 2 * * *', 'h', 'ag:FIN', 'repo-ag:FIN', 'schedules/fin-night.yaml', 't')`)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, created_at, owner_agency, script_ref)
	      VALUES ('j-app', 'fin-app', 'cronomicon', 'bash', 'echo hi', 'fin-hosts', 1, 't', 'ag:FIN', 'fin-script')`)
	ret := `{"direction":"return"}`
	revisions := func() int { return count(t, pool, `SELECT COUNT(*) FROM definition_revisions`) }
	revsBefore := revisions()

	type view struct {
		Source   string
		Mark     *struct{ Direction string }
		Handover *struct{ Allowed bool }
		Return   *struct {
			Allowed bool
			Refusal *struct{ Code, Message string }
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

	// The read: a Git definition has a return and no handover; one built in
	// the app the reverse. Its own viewer is told why they may not; its
	// administrator that it may.
	if v := read("/api/v1/moves/job/j-ok", gFinViewer); v.Handover != nil || v.Return == nil || v.Return.Allowed ||
		v.Return.Refusal == nil || v.Return.Refusal.Code != "forbidden" {
		t.Errorf("FIN's viewer's read of a Git job: %+v", v.Return)
	}
	if v := read("/api/v1/moves/job/j-ok", gFinAdmin); v.Return == nil || !v.Return.Allowed {
		t.Errorf("FIN's administrator's read of a Git job: %+v", v.Return)
	}
	if v := read("/api/v1/moves/job/j-app", gFinAdmin); v.Return != nil || v.Handover == nil {
		t.Errorf("the read of a job built in the app has return %+v, handover %+v", v.Return, v.Handover)
	}

	// Who may: as for its delete.
	for _, who := range []string{gFinViewer, gFinOperator} {
		if rec := gateReq(t, h, http.MethodPut, "/api/v1/moves/job/j-ok", who, ret); rec.Code != http.StatusForbidden {
			t.Errorf("%s marking FIN's Git job = %d, want 403", who, rec.Code)
		}
	}
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/moves/job/j-ok", gTaxAdmin, ret); rec.Code != http.StatusNotFound {
		t.Errorf("TAX's administrator marking FIN's Git job = %d, want 404", rec.Code)
	}

	// Marked: stored with what was judged, recorded once.
	logged := func() int {
		return count(t, pool, `SELECT COUNT(*) FROM change_log WHERE action = 'Marked to keep in the app' AND agency_id = 'ag:FIN'`)
	}
	for _, path := range []string{"/api/v1/moves/job/j-ok", "/api/v1/moves/workflow/w-ok", "/api/v1/moves/schedule/s-ok"} {
		rec := gateReq(t, h, http.MethodPut, path, gFinAdmin, ret)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"direction":"return"`) {
			t.Errorf("marking %s = %d %s", path, rec.Code, rec.Body)
		}
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM definition_moves WHERE direction = 'return' AND LENGTH(COALESCE(judged_digest, '')) = 64`); n != 3 {
		t.Errorf("return marks with what they were judged on = %d, want 3", n)
	}
	if n := logged(); n != 3 {
		t.Errorf("change log rows = %d, want 3", n)
	}
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/moves/job/j-ok", gFinAdmin, ret); rec.Code != http.StatusOK || logged() != 3 {
		t.Errorf("marking again = %d, logged %d rows, want the same mark and nothing more", rec.Code, logged())
	}
	// Its file changed (a sync wrote the row): marked again, it is judged anew,
	// and that is recorded.
	before := count(t, pool, `SELECT COUNT(*) FROM definition_moves WHERE uid = 'j-ok' AND judged_digest = (SELECT judged_digest FROM definition_moves WHERE uid = 'j-ok')`)
	var digest string
	_ = pool.QueryRow(`SELECT judged_digest FROM definition_moves WHERE uid = 'j-ok'`).Scan(&digest)
	exec(`UPDATE jobs SET description = 'changed in its file' WHERE uid = 'j-ok'`)
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/moves/job/j-ok", gFinAdmin, ret); rec.Code != http.StatusOK || logged() != 4 {
		t.Errorf("marking again after its file changed = %d, logged %d rows, want a new judgement", rec.Code, logged())
	}
	var after string
	_ = pool.QueryRow(`SELECT judged_digest FROM definition_moves WHERE uid = 'j-ok'`).Scan(&after)
	if before != 1 || after == digest {
		t.Errorf("the judged digest did not move with the file: %s → %s", digest, after)
	}

	// Refused with the editor's words: a body of its own (HO0's list), a
	// value the editor refuses.
	for _, c := range []struct{ uid, want string }{
		{"j-body", "script_ref"},
		{"j-pass", "envPassthrough applies only to local-toolchain run types"},
	} {
		rec := gateReq(t, h, http.MethodPut, "/api/v1/moves/job/"+c.uid, gFinAdmin, ret)
		if rec.Code != http.StatusUnprocessableEntity || errCode(rec.Body.Bytes()) != "cannot_keep_in_app" || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("marking %s = %d %s, want 422 cannot_keep_in_app naming %q", c.uid, rec.Code, rec.Body, c.want)
		}
		if v := read("/api/v1/moves/job/"+c.uid, gFinAdmin); v.Return == nil || v.Return.Allowed || v.Return.Refusal == nil ||
			!strings.Contains(v.Return.Refusal.Message, c.want) {
			t.Errorf("the read of %s: %+v", c.uid, v.Return)
		}
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM definition_moves WHERE uid IN ('j-body', 'j-pass')`); n != 0 {
		t.Errorf("a refused definition was marked: %d", n)
	}
	// A return of a definition built in the app is refused.
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/moves/job/j-app", gFinAdmin, ret); rec.Code != http.StatusConflict || errCode(rec.Body.Bytes()) != "built_in_app" {
		t.Errorf("marking a job built in the app for a return = %d %s", rec.Code, rec.Body)
	}

	// The editor's checks wrote nothing: no row changed source, no revision.
	if n := count(t, pool, `SELECT COUNT(*) FROM jobs WHERE source = 'git'`); n != 3 {
		t.Errorf("Git jobs after the marks = %d, want 3", n)
	}
	if n := revisions(); n != revsBefore {
		t.Errorf("revisions written by the judgement: %d, want %d", n, revsBefore)
	}

	// Withdrawn: recorded as the return's.
	if rec := gateReq(t, h, http.MethodDelete, "/api/v1/moves/job/j-ok", gFinAdmin, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("withdrawing = %d %s", rec.Code, rec.Body)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM change_log WHERE action = 'Keep in the app withdrawn' AND agency_id = 'ag:FIN'`); n != 1 {
		t.Errorf("the withdrawal's change log rows = %d", n)
	}
}

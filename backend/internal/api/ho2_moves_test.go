package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// 2.6.1 HO-2: the mark, the app's half of a handover (moves_mount.go). Set
// and withdrawn by whoever may delete the definition (question 291); refused
// for a definition managed in Git, one in the recycle bin and one of an
// agency with no repository; recorded; and read with what a handover means.
func TestHO2_AMarkIsSetAndWithdrawnAsADeleteIs(t *testing.T) {
	h, pool := gateServer(t) // FIN and TAX, and their people
	exec := mustExec(t, pool)
	agenciesGetTheirOwnRepository(t, pool)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, created_at, owner_agency)
	      VALUES ('j-fin', 'fin-app', 'cronomicon', 'bash', 'true', 'fin-hosts', 1, 't', 'ag:FIN')`)
	exec(`INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency, created_at)
	      VALUES ('s-fin', 'fin-night', 'cronomicon', '0 2 * * *', 'h', 'ag:FIN', 't')`)
	exec(`INSERT INTO definition_schedules (owner_source, owner_kind, owner_name, name, cron, position, source_ref, owner_uid, schedule_uid)
	      VALUES ('cronomicon', 'job', 'fin-app', 'fin-night', '0 2 * * *', 0, 'fin-night', 'j-fin', 's-fin')`)
	const path = "/api/v1/moves/job/j-fin"
	mark := `{"direction":"handover"}`

	// Another agency's people read it as absent; a viewer and an operator of
	// its own agency may not mark it (compose, as for its delete).
	gone := gateReq(t, h, http.MethodGet, "/api/v1/moves/job/no-such", gTaxAdmin, "")
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		if rec := gateReq(t, h, method, path, gTaxAdmin, mark); rec.Code != http.StatusNotFound || rec.Body.String() != gone.Body.String() {
			t.Errorf("TAX %s FIN's job's mark = %d %s, want the answer for one that is not there", method, rec.Code, rec.Body)
		}
	}
	for _, who := range []string{gFinViewer, gFinOperator} {
		if rec := gateReq(t, h, http.MethodPut, path, who, mark); rec.Code != http.StatusForbidden {
			t.Errorf("%s marking FIN's job = %d, want 403", who, rec.Code)
		}
	}

	// The read: not marked, may be, and what it uses.
	rec := gateReq(t, h, http.MethodGet, path, gFinViewer, "")
	var v struct {
		Name     string
		Source   string
		Mark     *struct{ Direction, MarkedBy string }
		Handover *struct {
			Allowed  bool
			Refusal  *struct{ Code string }
			Uses     []struct{ Kind, Name, UID string }
			StatedBy []struct{ Kind, Name, What string }
			Callers  string
		}
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &v) != nil {
		t.Fatalf("FIN's viewer reading the mark = %d %s", rec.Code, rec.Body)
	}
	if v.Mark != nil || v.Handover == nil || !v.Handover.Allowed || len(v.Handover.Uses) != 1 ||
		v.Handover.Uses[0].Name != "fin-night" || v.Handover.Uses[0].Kind != "schedule" || !strings.Contains(v.Handover.Callers, "?source=cronomicon") {
		t.Errorf("the read before a mark: %s", rec.Body)
	}

	// Marked by FIN's administrator: stored, recorded, and read back.
	before := count(t, pool, `SELECT COUNT(*) FROM change_log WHERE action = 'Marked for handover'`)
	if rec := gateReq(t, h, http.MethodPut, path, gFinAdmin, mark); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"direction":"handover"`) {
		t.Fatalf("FIN's administrator marking = %d %s", rec.Code, rec.Body)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM definition_moves WHERE kind = 'job' AND uid = 'j-fin' AND direction = 'handover'`); n != 1 {
		t.Errorf("marks stored = %d", n)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM change_log WHERE action = 'Marked for handover' AND agency_id = 'ag:FIN'`); n != before+1 {
		t.Errorf("change log rows = %d, want %d", n, before+1)
	}
	// Marking it again is the same mark, and logs nothing more.
	if rec := gateReq(t, h, http.MethodPut, path, gFinAdmin, mark); rec.Code != http.StatusOK {
		t.Errorf("marking again = %d", rec.Code)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM change_log WHERE action = 'Marked for handover'`); n != before+1 {
		t.Errorf("marking again logged again: %d rows", n)
	}

	// Withdrawn: gone, recorded; withdrawing again says there is none.
	if rec := gateReq(t, h, http.MethodDelete, path, gFinOperator, ""); rec.Code != http.StatusForbidden {
		t.Errorf("FIN's operator withdrawing = %d, want 403", rec.Code)
	}
	if rec := gateReq(t, h, http.MethodDelete, path, gFinAdmin, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("withdrawing = %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodDelete, path, gFinAdmin, ""); rec.Code != http.StatusNotFound || errCode(rec.Body.Bytes()) != "not_marked" {
		t.Errorf("withdrawing again = %d %s, want 404 not_marked", rec.Code, rec.Body)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM change_log WHERE action = 'Handover withdrawn' AND agency_id = 'ag:FIN'`); n != 1 {
		t.Errorf("the withdrawal's change log rows = %d", n)
	}

	// A schedule is marked the same way, by its uid.
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/moves/schedule/s-fin", gFinAdmin, mark); rec.Code != http.StatusOK {
		t.Errorf("marking a schedule = %d %s", rec.Code, rec.Body)
	}

	// Refusals.
	if rec := gateReq(t, h, http.MethodPut, path, gFinAdmin, `{"direction":"return"}`); rec.Code != http.StatusConflict || errCode(rec.Body.Bytes()) != "built_in_app" {
		t.Errorf("a return mark on a job built in the app = %d %s, want 409 built_in_app", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodPut, path, gFinAdmin, `{"direction":"sideways"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("another direction = %d, want 422", rec.Code)
	}
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, synced_at, owner_agency, repo_id, source_path)
	      VALUES ('j-git', 'fin-git', 'git', 'bash', 'true', 'fin-hosts', 1, 't', 'ag:FIN', 'repo-ag:FIN', 'jobs/fin-git.yaml')`)
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/moves/job/j-git", gFinAdmin, mark); rec.Code != http.StatusConflict || errCode(rec.Body.Bytes()) != "managed_in_git" {
		t.Errorf("marking a Git job = %d %s, want 409 managed_in_git", rec.Code, rec.Body)
	}
	exec(`UPDATE jobs SET deleted_at = 't' WHERE uid = 'j-fin'`)
	if rec := gateReq(t, h, http.MethodPut, path, gFinAdmin, mark); rec.Code != http.StatusConflict || errCode(rec.Body.Bytes()) != "in_recycle_bin" {
		t.Errorf("marking a binned job = %d %s, want 409 in_recycle_bin", rec.Code, rec.Body)
	}
	exec(`UPDATE jobs SET deleted_at = NULL WHERE uid = 'j-fin'`)
	exec(`DELETE FROM git_repos WHERE agency_id = 'ag:FIN'`)
	if rec := gateReq(t, h, http.MethodPut, path, gFinAdmin, mark); rec.Code != http.StatusUnprocessableEntity || errCode(rec.Body.Bytes()) != "no_repository" {
		t.Errorf("marking a job of an agency with no repository = %d %s, want 422 no_repository", rec.Code, rec.Body)
	}
}

// HO-5: the read names what in the agency's repository states the definition's
// source, which a handover makes false.
func TestHO2_TheMarksReadNamesWhatStatesTheSource(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	agenciesGetTheirOwnRepository(t, pool)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, created_at, owner_agency)
	      VALUES ('j-fin', 'fin-app', 'cronomicon', 'bash', 'true', 'fin-hosts', 1, 't', 'ag:FIN')`)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, synced_at, owner_agency, repo_id, source_path)
	      VALUES ('j-git', 'fin-git', 'git', 'bash', 'true', 'fin-hosts', 1, 't', 'ag:FIN', 'repo-ag:FIN', 'jobs/fin-git.yaml')`)
	exec(`INSERT INTO reactions (owner_source, owner_kind, owner_name, name, on_source, on_kind, on_name, on_outcome, owner_uid, on_uid)
	      VALUES ('git', 'job', 'fin-git', 'after-app', 'cronomicon', 'job', 'fin-app', 'any', 'j-git', 'j-fin')`)
	exec(`INSERT INTO workflows (uid, name, source, steps, enabled, synced_at, owner_agency, repo_id, source_path)
	      VALUES ('w-git', 'fin-flow', 'git', '[{"type":"job","name":"fin-app","jobSource":"cronomicon"}]', 1, 't', 'ag:FIN', 'repo-ag:FIN', 'workflows/fin-flow.yaml')`)
	rec := gateReq(t, h, http.MethodGet, "/api/v1/moves/job/j-fin", gFinAdmin, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("the read = %d %s", rec.Code, rec.Body)
	}
	for _, s := range []string{`"name":"fin-git"`, "its reaction after-app says onSource: cronomicon", `"name":"fin-flow"`, "a step says jobSource: cronomicon"} {
		if !strings.Contains(rec.Body.String(), s) {
			t.Errorf("the read does not say %q: %s", s, rec.Body)
		}
	}
}

// HO-11 (question 289): a definition handed over keeps its revisions, read by
// the people who read them before, and a restore of one is refused in words:
// it is its file's now.
func TestHO2_AHandedOverDefinitionsRevisionsAreReadNotRestored(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	agenciesGetTheirOwnRepository(t, pool)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, synced_at, owner_agency, repo_id, source_path)
	      VALUES ('j-moved', 'moved', 'git', 'bash', 'true', 'fin-hosts', 1, 't', 'ag:FIN', 'repo-ag:FIN', 'jobs/moved.yaml')`)
	exec(`INSERT INTO definition_revisions (id, kind, source, name, revision_no, action, actor, created_at, snapshot_json, snapshot_digest, uid)
	      VALUES ('r1', 'job', 'cronomicon', 'moved', 1, 'created', 'a', 't', '{"name":"moved"}', 'd', 'j-moved'),
	             ('r2', 'job', 'cronomicon', 'moved', 2, 'handed_over', 'git-sync', 't', '{"name":"moved"}', 'd', 'j-moved')`)
	rec := gateReq(t, h, http.MethodGet, "/api/v1/definitions/job/moved/revisions", gFinAdmin, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"action":"handed_over"`) || !strings.Contains(rec.Body.String(), `"action":"created"`) {
		t.Errorf("FIN's administrator reading the revisions = %d %s", rec.Code, rec.Body)
	}
	rec = gateReq(t, h, http.MethodPost, "/api/v1/definitions/job/moved/revisions/1/restore", gFinAdmin, "")
	if rec.Code != http.StatusConflict || errCode(rec.Body.Bytes()) != "managed_in_git" {
		t.Errorf("restoring a revision of a job managed in Git = %d %s, want 409 managed_in_git", rec.Code, rec.Body)
	}
	// Another agency's people still read nothing of it.
	if rec := gateReq(t, h, http.MethodGet, "/api/v1/definitions/job/moved/revisions", gTaxAdmin, ""); rec.Code != http.StatusNotFound {
		t.Errorf("TAX reading FIN's revisions = %d, want 404", rec.Code)
	}
}

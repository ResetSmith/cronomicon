package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/notices"
)

// 2.6.0 DS3a (DS-10, question 282): a step of a workflow built in the app
// names its job by identity, and what stays by name is read in the workflow's
// own agency by every reader.
//
// What was wrong. FIN has a workflow whose steps name FIN's jobs by name only
// (saved before the editors wrote the identity, or sent through the API
// without it). The engine has run FIN's own jobs for it since 2.5.0. The check
// behind the notice workflow_spans_agencies and the save refusal
// crosses_agencies read the same names among EVERY agency's jobs, so when
// TAX's administrator made TAX's own job of one of those names, in TAX's own
// scope, the save was refused: 409 "this change is refused: it would take a
// definition across agencies", over a workflow TAX cannot see.

func TestDS3a_AnotherAgencysJobOfANameIsNotRefusedOverAWorkflowItCannotSee(t *testing.T) {
	h, pool := gateServer(t) // fin-hosts is FIN's, tax-hosts is TAX's
	exec := mustExec(t, pool)
	exec(`INSERT INTO scripts(name, run_type, command, executor, content_hash, source_path, synced_at)
	      VALUES('backup-db','bash','pg_dump mydb','ssh','sha256:aaa','scripts/backup-db.yaml','t')`)
	agenciesGetTheirOwnRepository(t, pool)
	job := func(name, scope string) string {
		return `{"name":"` + name + `","scriptRef":"backup-db","scope":"` + scope + `"}`
	}
	post := func(what, who, path, body string, want int) string {
		t.Helper()
		rec := gateReq(t, h, http.MethodPost, path, who, body)
		if rec.Code != want {
			t.Fatalf("%s: POST %s = %d, want %d (%s)", what, path, rec.Code, want, rec.Body)
		}
		return rec.Body.String()
	}
	post("FIN's job backup", gFinAdmin, "/api/v1/jobs", job("backup", "fin-hosts"), http.StatusCreated)
	post("FIN's job fin-own", gFinAdmin, "/api/v1/jobs", job("fin-own", "fin-hosts"), http.StatusCreated)
	// As a release before the pin left it: steps by name. One names a job
	// nothing holds yet, which no pass can pin.
	exec(`INSERT INTO workflows (uid, name, source, steps, enabled, synced_at, owner_agency)
	      VALUES ('w-nightly', 'nightly', 'cronomicon',
	              '[{"type":"job","name":"backup"},{"type":"job","name":"fin-own"},{"type":"job","name":"ghost"}]', 1, 't', 'ag:FIN')`)

	// TAX's own jobs of those names, in TAX's own scope: nothing of FIN's.
	post("TAX's job of a name FIN's step names", gTaxAdmin, "/api/v1/jobs", job("backup", "tax-hosts"), http.StatusCreated)
	post("TAX's job of a name FIN's step names and nothing held", gTaxAdmin, "/api/v1/jobs", job("ghost", "tax-hosts"), http.StatusCreated)
	spanning, err := notices.SpanningWorkflows(context.Background(), pool)
	if err != nil || len(spanning) != 0 {
		t.Fatalf("FIN's workflow runs FIN's jobs only, and is listed as spanning: %+v, %v", spanning, err)
	}

	// And FIN's workflow stays FIN's to change (the review of DS3a): its step
	// that names, by name, the job TAX has now made runs nothing, so nothing of
	// TAX's is asked of FIN's administrator. Read across agencies, the stored
	// graph asked them for compose on TAX's scope: they could neither edit nor
	// delete their own workflow, and the 403 named tax-hosts.
	exec(`INSERT INTO workflows (uid, name, source, steps, enabled, synced_at, owner_agency)
	      VALUES ('w-ghosts', 'ghosts', 'cronomicon', '[{"type":"job","name":"ghost"}]', 1, 't', 'ag:FIN')`)
	wfID := func(uid string) string { return rowID(t, pool, `SELECT rowid FROM workflows WHERE uid = ?`, uid) }
	for _, c := range []struct{ what, method, uid, body string }{
		{"TAX's administrator editing FIN's workflow", http.MethodPut, "w-nightly", `{"name":"nightly","steps":[{"type":"job","name":"ghost"}]}`},
		{"TAX's administrator deleting FIN's workflow whose one step names TAX's job by name", http.MethodDelete, "w-ghosts", ""},
	} {
		if rec := gateReq(t, h, c.method, "/api/v1/workflows/"+wfID(c.uid), gTaxAdmin, c.body); rec.Code/100 == 2 {
			t.Fatalf("%s: %d (%s)", c.what, rec.Code, rec.Body)
		}
	}
	rec := gateReq(t, h, http.MethodPut, "/api/v1/workflows/"+wfID("w-nightly"), gFinAdmin,
		`{"name":"nightly","steps":[{"type":"job","name":"backup"},{"type":"job","name":"fin-own"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("FIN's administrator editing FIN's workflow, dropping the step that runs nothing: %d (%s)", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "tax-hosts") {
		t.Errorf("the answer names TAX's scope: %s", rec.Body)
	}
	if rec := gateReq(t, h, http.MethodDelete, "/api/v1/workflows/"+wfID("w-ghosts"), gFinAdmin, ""); rec.Code/100 != 2 {
		t.Fatalf("FIN's administrator deleting FIN's workflow: %d (%s)", rec.Code, rec.Body)
	}

	// A workflow that does reach another agency's job, by its identity, is
	// still what it was: listed, and a save that makes one is refused.
	var taxBackup string
	if err := pool.QueryRow(`SELECT uid FROM jobs WHERE name = 'backup' AND owner_agency = 'ag:TAX'`).Scan(&taxBackup); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO workflows (uid, name, source, steps, enabled, synced_at, owner_agency)
	      VALUES ('w-reaches', 'reaches', 'cronomicon', ?, 1, 't', 'ag:FIN')`,
		`[{"type":"job","name":"fin-own"},{"type":"job","name":"backup","jobUid":"`+taxBackup+`"}]`)
	spanning, err = notices.SpanningWorkflows(context.Background(), pool)
	if err != nil || len(spanning) != 1 || spanning[0].UID != "w-reaches" || spanning[0].Agencies != "FIN, TAX" {
		t.Fatalf("the workflow pinned to TAX's job: %+v, %v", spanning, err)
	}
	const both = gFinAdmin + "," + gTaxAdmin
	rec = gateReq(t, h, http.MethodPost, "/api/v1/workflows", both,
		`{"name":"both","ownerAgency":"ag:FIN","steps":[{"type":"job","name":"fin-own"},{"type":"job","name":"backup","jobUid":"`+taxBackup+`"}]}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("a workflow of FIN's job and TAX's, by identity: %d, want 409 (%s)", rec.Code, rec.Body)
	}
}

// A save gives a step sent by name the identity of the job the engine runs
// for it: in what it answers, in what it stores, and in the revision it
// keeps; and a revision from before the pin, restored, is pinned again.
func TestDS3a_ASaveGivesAStepByNameItsJobsIdentity(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO scripts(name, run_type, command, executor, content_hash, source_path, synced_at)
	      VALUES('backup-db','bash','pg_dump mydb','ssh','sha256:aaa','scripts/backup-db.yaml','t')`)
	agenciesGetTheirOwnRepository(t, pool)
	for _, name := range []string{"fin-a", "fin-b", "fin-c"} {
		if rec := gateReq(t, h, http.MethodPost, "/api/v1/jobs", gFinAdmin, `{"name":"`+name+`","scriptRef":"backup-db","scope":"fin-hosts"}`); rec.Code != http.StatusCreated {
			t.Fatalf("create %s: %d (%s)", name, rec.Code, rec.Body)
		}
	}
	// TAX's job of one of the names: the pin is FIN's own, never this one.
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/jobs", gTaxAdmin, `{"name":"fin-a","scriptRef":"backup-db","scope":"tax-hosts"}`); rec.Code != http.StatusCreated {
		t.Fatalf("TAX's fin-a: %d (%s)", rec.Code, rec.Body)
	}
	uid := map[string]string{}
	for _, name := range []string{"fin-a", "fin-b", "fin-c"} {
		var u string
		if err := pool.QueryRow(`SELECT uid FROM jobs WHERE name = ? AND owner_agency = 'ag:FIN'`, name).Scan(&u); err != nil {
			t.Fatal(err)
		}
		uid[name] = u
	}
	// A step by name, one in a parallel's arm, one that already says which,
	// and a field of the editor's that the engine does not know.
	const sent = `[{"type":"job","name":"fin-a","editorNote":"kept"},
	               {"type":"parallel","jobs":[{"type":"job","name":"fin-b"}]},
	               {"type":"job","name":"fin-c","jobUid":"%FINC%"}]`
	rec := gateReq(t, h, http.MethodPost, "/api/v1/workflows", gFinAdmin,
		`{"name":"flow","steps":`+strings.ReplaceAll(sent, "%FINC%", uid["fin-c"])+`}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create the workflow: %d (%s)", rec.Code, rec.Body)
	}
	pinnedAs := func(where, steps string) {
		t.Helper()
		for name, u := range uid {
			if !strings.Contains(steps, `"jobUid":"`+u+`"`) {
				t.Errorf("%s: the step %s is not pinned to FIN's job %s:\n%s", where, name, u, steps)
			}
		}
		// The answer is the typed graph, which never carried a field the
		// engine does not know; what is stored keeps it.
		if strings.Count(steps, `"jobUid"`) != 3 || (where != "the answer" && !strings.Contains(steps, `"editorNote":"kept"`)) {
			t.Errorf("%s: want three pins and the editor's field kept:\n%s", where, steps)
		}
	}
	var answered struct {
		Steps json.RawMessage `json:"steps"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answered); err != nil {
		t.Fatal(err)
	}
	pinnedAs("the answer", string(answered.Steps))
	stored := func() string {
		t.Helper()
		var s string
		if err := pool.QueryRow(`SELECT steps FROM workflows WHERE name = 'flow' AND source = 'cronomicon'`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	pinnedAs("the stored workflow", stored())
	var snapshot string
	if err := pool.QueryRow(`SELECT snapshot_json FROM definition_revisions WHERE kind = 'workflow' AND name = 'flow' AND revision_no = 1`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	pinnedAs("the revision", snapshot)

	// An edit sent by name again is pinned again.
	id := rowID(t, pool, `SELECT rowid FROM workflows WHERE name = ? AND source = 'cronomicon'`, "flow")
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/workflows/"+id, gFinAdmin,
		`{"name":"flow","steps":[{"type":"job","name":"fin-b"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("edit the workflow: %d (%s)", rec.Code, rec.Body)
	}
	if s := stored(); !strings.Contains(s, `"jobUid":"`+uid["fin-b"]+`"`) || strings.Count(s, `"jobUid"`) != 1 {
		t.Errorf("the edit sent by name: %s", s)
	}

	// A revision kept by a release before the pin holds its steps by name.
	// Restored, it comes through the save and is pinned.
	exec(`UPDATE definition_revisions SET snapshot_json = ? WHERE kind = 'workflow' AND name = 'flow' AND revision_no = 1`,
		`{"name":"flow","steps":[{"type":"job","name":"fin-a","editorNote":"kept"},{"type":"parallel","jobs":[{"type":"job","name":"fin-b"}]},{"type":"job","name":"fin-c"}]}`)
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/definitions/workflow/flow/revisions/1/restore", gFinAdmin, ""); rec.Code/100 != 2 {
		t.Fatalf("restore revision 1: %d (%s)", rec.Code, rec.Body)
	}
	pinnedAs("the restored revision", stored())
}

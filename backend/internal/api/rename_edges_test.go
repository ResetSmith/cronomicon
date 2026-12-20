package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 2.7.1 NM: the edges of a rename the first tests did not reach — an editor
// left open from before the rename, a restore of a revision from before it,
// the triggers' corners, and another agency's people.

// TestNM_AStaleEditAndARestoreDoNotUndoARename: the editors' saves carry the
// name they loaded. One sent from a tab opened before the rename, and the
// restore of a revision written before it, keep the name the definition has
// now: only the rename route writes a name.
func TestNM_AStaleEditAndARestoreDoNotUndoARename(t *testing.T) {
	c, one := newRenameClient(t)
	jobBody := map[string]any{"name": "build", "scriptRef": "backup-db", "scope": "Prod", "description": "first"}
	created := c.must(http.MethodPost, "/api/v1/jobs", jobBody)
	jobID := itoa(int64(created["id"].(float64)))
	jobUID := created["uid"].(string)
	c.must(http.MethodPost, "/api/v1/jobs/"+jobID+"/rename", map[string]any{"name": "compile"})

	jobBody["description"] = "from a stale tab"
	c.must(http.MethodPut, "/api/v1/jobs/"+jobID, jobBody) // still says "build"
	if got := one(`SELECT name FROM jobs WHERE uid = ?`, jobUID); got != "compile" {
		t.Fatalf("a stale edit renamed the job back: %s", got)
	}
	c.must(http.MethodPost, "/api/v1/definitions/job/compile/revisions/1/restore", nil)
	if got := one(`SELECT name FROM jobs WHERE uid = ?`, jobUID); got != "compile" {
		t.Fatalf("restoring a revision from before the rename renamed the job: %s", got)
	}
	if got := one(`SELECT description FROM jobs WHERE uid = ?`, jobUID); got != "first" {
		t.Fatalf("the restore did not restore: description %q", got)
	}

	wf := c.must(http.MethodPost, "/api/v1/workflows", map[string]any{"name": "flow", "steps": []any{
		map[string]any{"type": "job", "name": "compile", "jobUid": jobUID},
	}})
	wfID := itoa(int64(wf["id"].(float64)))
	wfUID := wf["uid"].(string)
	c.must(http.MethodPost, "/api/v1/workflows/"+wfID+"/rename", map[string]any{"name": "pipeline"})
	detail := c.must(http.MethodGet, "/api/v1/workflows/"+wfID, nil)
	c.must(http.MethodPut, "/api/v1/workflows/"+wfID, map[string]any{"name": "flow", "steps": detail["steps"]})
	if got := one(`SELECT name FROM workflows WHERE uid = ?`, wfUID); got != "pipeline" {
		t.Fatalf("a stale workflow edit renamed it back: %s", got)
	}
	c.must(http.MethodPost, "/api/v1/definitions/workflow/pipeline/revisions/1/restore", nil)
	if got := one(`SELECT name FROM workflows WHERE uid = ?`, wfUID); got != "pipeline" {
		t.Fatalf("restoring the workflow's first revision renamed it: %s", got)
	}
}

// TestNM_TheTriggersCorners: a workflow by its former name (404, as a name
// nobody holds) and by identity; a job that is not requestable stays so by
// identity; a former name held in the recycle bin, and one two definitions
// had, answer as any name nobody live holds (404); a binned definition is not
// triggered by identity.
func TestNM_TheTriggersCorners(t *testing.T) {
	c, _ := newRenameClient(t)
	_, token := mintAccount(t, c.ts, c.client, c.csrf, map[string]any{"name": "ci", "role": "admin", "agencyId": workAgency})
	trigger := func(path string) int {
		t.Helper()
		resp := triggerAs(t, c.ts, token, path)
		defer resp.Body.Close()
		return resp.StatusCode
	}
	newJob := func(name string, requestable bool) (string, string) {
		t.Helper()
		out := c.must(http.MethodPost, "/api/v1/jobs", map[string]any{"name": name, "scriptRef": "backup-db", "scope": "Prod", "requestable": requestable})
		return itoa(int64(out["id"].(float64))), out["uid"].(string)
	}
	rename := func(kind, id, name string) {
		t.Helper()
		c.must(http.MethodPost, "/api/v1/"+kind+"s/"+id+"/rename", map[string]any{"name": name})
	}

	// A workflow.
	_, stepUID := newJob("step", true)
	wf := c.must(http.MethodPost, "/api/v1/workflows", map[string]any{"name": "flow", "steps": []any{
		map[string]any{"type": "job", "name": "step", "jobUid": stepUID},
	}})
	wfID, wfUID := itoa(int64(wf["id"].(float64))), wf["uid"].(string)
	rename("workflow", wfID, "pipeline")
	// The token's grant decides the answer (this one does not reach the
	// step's scope): identity is answered as the current name is; a former
	// name as a name nobody holds (2.7.1: former names reach nothing).
	current := trigger("/api/v1/trigger/workflows/pipeline")
	if current == http.StatusNotFound {
		t.Fatalf("the workflow by its current name = 404")
	}
	if got := trigger("/api/v1/trigger/workflows/flow"); got != http.StatusNotFound {
		t.Errorf("a workflow by its former name = %d, want 404", got)
	}
	if got := trigger("/api/v1/trigger/workflows/by-uid/" + wfUID); got != current {
		t.Errorf("a workflow by identity = %d, by its name %d", got, current)
	}
	if got := trigger("/api/v1/trigger/workflows/never-was"); got != http.StatusNotFound {
		t.Errorf("a workflow name nobody had = %d, want 404", got)
	}

	// Not requestable, by either door.
	closedID, closedUID := newJob("closed", false)
	rename("job", closedID, "closed-two")
	if got := trigger("/api/v1/trigger/jobs/closed"); got != http.StatusNotFound {
		t.Errorf("a job not requestable, by its former name = %d, want 404", got)
	}
	if got := trigger("/api/v1/trigger/jobs/by-uid/" + closedUID); got != http.StatusForbidden {
		t.Errorf("a job not requestable, by identity = %d, want 403", got)
	}

	// A former name whose new holder is in the recycle bin.
	aID, _ := newJob("alpha", true)
	rename("job", aID, "alpha-two")
	holderID, _ := newJob("alpha", true)
	c.must(http.MethodDelete, "/api/v1/jobs/"+holderID, nil)
	if got := trigger("/api/v1/trigger/jobs/alpha"); got != http.StatusNotFound {
		t.Errorf("a former name held in the recycle bin = %d, want 404", got)
	}

	// A name two definitions had before.
	xID, _ := newJob("shared", true)
	rename("job", xID, "shared-one")
	yID, _ := newJob("shared", true)
	rename("job", yID, "shared-two")
	if got := trigger("/api/v1/trigger/jobs/shared"); got != http.StatusNotFound {
		t.Errorf("a former name of two jobs = %d, want 404", got)
	}

	// A binned definition by identity.
	goneID, goneUID := newJob("gone", true)
	c.must(http.MethodDelete, "/api/v1/jobs/"+goneID, nil)
	if got := trigger("/api/v1/trigger/jobs/by-uid/" + goneUID); got != http.StatusNotFound {
		t.Errorf("a binned job by identity = %d, want 404", got)
	}
}

// TestNM_AnotherAgencysPeople: an administrator of FIN neither renames nor
// previews TAX's job, and a TAX rename's report counts a FIN workflow that
// pins the job without naming it. A FIN token calling TAX's job by its former
// name or its identity is answered as a name and an identity nobody holds.
func TestNM_AnotherAgencysPeople(t *testing.T) {
	h, db := gateServer(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, concurrency_policy, enabled, requestable, created_at, owner_agency, scope)
		VALUES ('u-tax', 'taxjob', 'cronomicon', 'bash', 'true', 'Allow', 1, 1, 't', 'ag:TAX', 'tax-hosts')`)
	exec(`INSERT INTO workflows (uid, name, source, steps, created_at, owner_agency)
		VALUES ('u-finwf', 'finflow', 'cronomicon', '[{"type":"job","name":"taxjob","jobUid":"u-tax"}]', 't', 'ag:FIN')`)
	var id string
	if err := db.QueryRow(`SELECT rowid FROM jobs WHERE uid = 'u-tax'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/jobs/" + id + "/rename"
	body := `{"name":"taxjob-two"}`

	for _, p := range []string{path + "?dryRun=1", path} {
		if rec := gateReq(t, h, http.MethodPost, p, gFinAdmin, body); rec.Code < 400 {
			t.Errorf("FIN's administrator: %s = %d %s", p, rec.Code, rec.Body.String())
		}
	}
	var name string
	_ = db.QueryRow(`SELECT name FROM jobs WHERE uid = 'u-tax'`).Scan(&name)
	if name != "taxjob" {
		t.Fatalf("FIN's administrator renamed TAX's job: %s", name)
	}

	rec := gateReq(t, h, http.MethodPost, path+"?dryRun=1", gTaxAdmin, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("TAX's preview = %d %s", rec.Code, rec.Body.String())
	}
	var rep struct {
		Workflows      []map[string]any `json:"workflows"`
		OtherWorkflows int              `json:"otherWorkflows"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &rep)
	if len(rep.Workflows) != 0 || rep.OtherWorkflows != 1 {
		t.Fatalf("TAX's preview names FIN's workflow: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "finflow") {
		t.Fatalf("TAX's preview names FIN's workflow: %s", rec.Body.String())
	}
	if rec := gateReq(t, h, http.MethodPost, path, gTaxAdmin, body); rec.Code != http.StatusOK {
		t.Fatalf("TAX's rename = %d %s", rec.Code, rec.Body.String())
	}

	// A FIN token.
	mint := gateReq(t, h, http.MethodPost, "/api/v1/service-accounts", gRoot, `{"name":"fin-bot","role":"admin","agencyId":"ag:FIN"}`)
	if mint.Code != http.StatusCreated {
		t.Fatalf("mint = %d %s", mint.Code, mint.Body.String())
	}
	var tok struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(mint.Body.Bytes(), &tok)
	call := func(p string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, p, bytes.NewReader(nil))
		req.RemoteAddr = "192.0.2.10:40000"
		req.Header.Set("Authorization", "Bearer "+tok.Token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		b, _ := io.ReadAll(rec.Body)
		return rec.Code, string(b)
	}
	for _, pair := range [][2]string{
		{"/api/v1/trigger/jobs/taxjob", "/api/v1/trigger/jobs/nobody-holds-this"},
		{"/api/v1/trigger/jobs/by-uid/u-tax", "/api/v1/trigger/jobs/by-uid/u-nobody"},
	} {
		code, out := call(pair[0])
		wantCode, wantOut := call(pair[1])
		// The answer repeats what was asked for; nothing else may differ.
		out = strings.ReplaceAll(strings.ReplaceAll(out, "taxjob", "X"), "u-tax", "X")
		wantOut = strings.ReplaceAll(strings.ReplaceAll(wantOut, "nobody-holds-this", "X"), "u-nobody", "X")
		if code != wantCode || out != wantOut {
			t.Errorf("%s = %d %s; a name nobody holds = %d %s", pair[0], code, out, wantCode, wantOut)
		}
	}
}

// TestNM_GitFilesThatNameItNeedTheWord: a file of the agency's repository
// whose workflow step names the job stops finding it; the rename is refused
// until the caller says they will change it (NM-Q4), and a preview is not.
func TestNM_GitFilesThatNameItNeedTheWord(t *testing.T) {
	c, one := newRenameClient(t)
	created := c.must(http.MethodPost, "/api/v1/jobs", map[string]any{"name": "build", "scriptRef": "backup-db", "scope": "Prod"})
	jobID := itoa(int64(created["id"].(float64)))
	jobUID := created["uid"].(string)
	if _, err := c.pool.Exec(`INSERT INTO workflows (uid, name, source, steps, created_at, repo_id, source_path)
		VALUES ('u-gitflow', 'gitflow', 'git', '[{"type":"job","name":"build"}]', 't', 'repo-work', 'workflows/gitflow.yaml')`); err != nil {
		t.Fatal(err)
	}
	prev := c.must(http.MethodPost, "/api/v1/jobs/"+jobID+"/rename?dryRun=1", map[string]any{"name": "compile"})
	if steps, _ := prev["gitSteps"].([]any); len(steps) != 1 {
		t.Fatalf("the preview does not list the file: %v", prev["gitSteps"])
	}
	code, out := c.do(http.MethodPost, "/api/v1/jobs/"+jobID+"/rename", map[string]any{"name": "compile"})
	if code != http.StatusConflict || out["code"] != "git_files_named" {
		t.Fatalf("a rename leaving the file = %d %v, want 409 git_files_named", code, out)
	}
	if got := one(`SELECT name FROM jobs WHERE uid = ?`, jobUID); got != "build" {
		t.Fatalf("the refused rename renamed: %s", got)
	}
	c.must(http.MethodPost, "/api/v1/jobs/"+jobID+"/rename", map[string]any{"name": "compile", "gitFilesChanged": true})
	if got := one(`SELECT name FROM jobs WHERE uid = ?`, jobUID); got != "compile" {
		t.Fatalf("job name = %s", got)
	}
}

// TestNM_ANameTakenAfterARenameHasItsOwnHistory (the review of 2.7.1): a
// global administrator's revision list of a name is the name's definitions'
// by identity; the one renamed away keeps what it saved under the name in its
// own history, not in that of the job that took the name.
func TestNM_ANameTakenAfterARenameHasItsOwnHistory(t *testing.T) {
	c, _ := newRenameClient(t)
	first := c.must(http.MethodPost, "/api/v1/jobs", map[string]any{"name": "build", "scriptRef": "backup-db", "scope": "Prod", "description": "first"})
	c.must(http.MethodPost, "/api/v1/jobs/"+itoa(int64(first["id"].(float64)))+"/rename", map[string]any{"name": "compile"})
	c.must(http.MethodPost, "/api/v1/jobs", map[string]any{"name": "build", "scriptRef": "backup-db", "scope": "Prod", "description": "second"})

	list := func(name string) []map[string]any {
		code, revs := c.do(http.MethodGet, "/api/v1/definitions/job/"+name+"/revisions", nil)
		if code != http.StatusOK {
			t.Fatalf("revisions of %s = %d %v", name, code, revs)
		}
		var out []map[string]any
		for _, it := range revs["items"].([]any) {
			out = append(out, it.(map[string]any))
		}
		return out
	}
	build := list("build")
	seen := map[any]bool{}
	for _, it := range build {
		if seen[it["revisionNo"]] {
			t.Errorf("revision %v listed twice under build: %v", it["revisionNo"], build)
		}
		seen[it["revisionNo"]] = true
		if b, _ := json.Marshal(it); strings.Contains(string(b), "first") {
			t.Errorf("build lists the renamed job's revision: %s", b)
		}
	}
	if len(build) != 1 {
		t.Errorf("build has %d revisions, want the new job's one: %v", len(build), build)
	}
	compile := list("compile")
	var actions []string
	for _, it := range compile {
		actions = append(actions, it["action"].(string))
	}
	if got := strings.Join(actions, ","); !strings.Contains(got, "created") || !strings.Contains(got, "renamed") {
		t.Errorf("compile's history: %s", got)
	}
}

// TestNM_AWorkflowMarkedToMoveHoldsTheRename: a workflow marked to be handed
// over to its repository holds the rename of a job it runs (409
// workflow_moving), in the preview as in the rename, since the file waiting to
// take the workflow over names the job by its current name. The caller is told
// which workflow only where they compose: another agency's is not named.
func TestNM_AWorkflowMarkedToMoveHoldsTheRename(t *testing.T) {
	h, db := gateServer(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, concurrency_policy, enabled, requestable, created_at, owner_agency, scope)
		VALUES ('u-tax', 'taxjob', 'cronomicon', 'bash', 'true', 'Allow', 1, 1, 't', 'ag:TAX', 'tax-hosts')`)
	exec(`INSERT INTO workflows (uid, name, source, steps, created_at, owner_agency)
		VALUES ('u-taxwf', 'taxflow', 'cronomicon', '[{"type":"job","name":"taxjob","jobUid":"u-tax"}]', 't', 'ag:TAX'),
		       ('u-finwf', 'finflow', 'cronomicon', '[{"type":"job","name":"taxjob","jobUid":"u-tax"}]', 't', 'ag:FIN')`)
	var id string
	if err := db.QueryRow(`SELECT rowid FROM jobs WHERE uid = 'u-tax'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/jobs/" + id + "/rename"
	body := `{"name":"taxjob-two"}`
	name := func() string {
		var n string
		_ = db.QueryRow(`SELECT name FROM jobs WHERE uid = 'u-tax'`).Scan(&n)
		return n
	}
	held := func(who, group string, wantNamed, wantUnnamed string) {
		t.Helper()
		for _, p := range []string{path + "?dryRun=1", path} {
			rec := gateReq(t, h, http.MethodPost, p, group, body)
			got := rec.Body.String()
			if rec.Code != http.StatusConflict || !strings.Contains(got, `"workflow_moving"`) {
				t.Errorf("%s, %s = %d %s, want 409 workflow_moving", who, p, rec.Code, got)
				continue
			}
			if wantNamed != "" && !strings.Contains(got, wantNamed) {
				t.Errorf("%s, %s does not name %s: %s", who, p, wantNamed, got)
			}
			if wantUnnamed != "" && strings.Contains(got, wantUnnamed) {
				t.Errorf("%s, %s names %s: %s", who, p, wantUnnamed, got)
			}
		}
		if name() != "taxjob" {
			t.Fatalf("%s: the job was renamed to %s", who, name())
		}
	}

	// Another agency's workflow: TAX's administrator is not told which.
	exec(`INSERT INTO definition_moves (kind, uid, direction, marked_by, marked_at) VALUES ('workflow', 'u-finwf', 'handover', 'x', 't')`)
	held("TAX's administrator, FIN's workflow marked", gTaxAdmin, "", "finflow")
	// A global administrator composes there, and is.
	held("a global administrator, FIN's workflow marked", gRoot, "finflow", "")

	// The agency's own workflow: named.
	exec(`DELETE FROM definition_moves`)
	exec(`INSERT INTO definition_moves (kind, uid, direction, marked_by, marked_at) VALUES ('workflow', 'u-taxwf', 'handover', 'x', 't')`)
	held("TAX's administrator, TAX's workflow marked", gTaxAdmin, "taxflow", "finflow")

	// The mark withdrawn: the rename goes through and both graphs follow.
	exec(`DELETE FROM definition_moves`)
	if rec := gateReq(t, h, http.MethodPost, path, gTaxAdmin, body); rec.Code != http.StatusOK || name() != "taxjob-two" {
		t.Fatalf("the rename with no mark = %d %s (name %s)", rec.Code, rec.Body.String(), name())
	}
	var steps int
	_ = db.QueryRow(`SELECT COUNT(*) FROM workflows WHERE steps LIKE '%taxjob-two%'`).Scan(&steps)
	if steps != 2 {
		t.Errorf("%d of the two workflows' graphs name the new name", steps)
	}
}

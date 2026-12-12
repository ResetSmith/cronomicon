package api_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 2.6.0, question 283 (the owner's answer (a)): a step of a graph being SAVED
// that names its job, or its sub-workflow, by name alone is its workflow's
// own agency's, or it is unknown, in the words a name nobody holds gets.
//
// What was wrong. FIN's composer naming a job only TAX holds was answered 403
// "compose is required on scope tax-hosts": that says another agency holds
// the name, and names its scope. The same for a workflow only TAX holds, with
// the scope of a job INSIDE TAX's workflow. A name nobody holds was 422
// "unknown". The engine runs nothing for either step.

// q283Cast is FIN's and TAX's own jobs and TAX's workflow, made by their own
// administrators.
func q283Cast(t *testing.T) (http.Handler, *sql.DB, func(what, who, method, path, body string, want int) *httptest.ResponseRecorder, func(q string, args ...any) string) {
	t.Helper()
	h, pool := gateServer(t) // fin-hosts is FIN's, tax-hosts is TAX's
	exec := mustExec(t, pool)
	exec(`INSERT INTO scripts(name, run_type, command, executor, content_hash, source_path, synced_at)
	      VALUES('backup-db','bash','pg_dump mydb','ssh','sha256:aaa','scripts/backup-db.yaml','t')`)
	agenciesGetTheirOwnRepository(t, pool)
	do := func(what, who, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		rec := gateReq(t, h, method, path, who, body)
		if rec.Code != want {
			t.Fatalf("%s: %s %s = %d, want %d (%s)", what, method, path, rec.Code, want, rec.Body)
		}
		return rec
	}
	one := func(q string, args ...any) string {
		t.Helper()
		var v string
		if err := pool.QueryRow(q, args...).Scan(&v); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return v
	}
	job := func(name, scope string) string {
		return `{"name":"` + name + `","scriptRef":"backup-db","scope":"` + scope + `"}`
	}
	do("FIN's job", gFinAdmin, http.MethodPost, "/api/v1/jobs", job("fin-own", "fin-hosts"), http.StatusCreated)
	do("TAX's job", gTaxAdmin, http.MethodPost, "/api/v1/jobs", job("tax-only", "tax-hosts"), http.StatusCreated)
	do("TAX's workflow", gTaxAdmin, http.MethodPost, "/api/v1/workflows",
		`{"name":"tax-flow","steps":[{"type":"job","name":"tax-only"}]}`, http.StatusCreated)
	return h, pool, do, one
}

func TestQ283_AnotherAgencysNameIsUnknownNotForbidden(t *testing.T) {
	h, _, do, one := q283Cast(t)
	const nobody = "nobody-holds-this"
	jobStep := func(name string) string { return `{"type":"job","name":"` + name + `"}` }
	wfStep := func(name string) string { return `{"type":"workflow","name":"go","workflow":"` + name + `"}` }
	body := func(wf string, steps ...string) string {
		return `{"name":"` + wf + `","steps":[` + strings.Join(steps, ",") + `]}`
	}

	// The save and the dry run, a job and a workflow: the answer for a name
	// TAX holds is, byte for byte, the answer for a name nobody holds.
	for _, c := range []struct {
		what, path string
		step       func(string) string
		held       string
	}{
		{"a save naming TAX's job", "/api/v1/workflows", jobStep, "tax-only"},
		{"a save naming TAX's workflow", "/api/v1/workflows", wfStep, "tax-flow"},
		{"a dry run naming TAX's job", "/api/v1/workflows/validate", jobStep, "tax-only"},
		{"a dry run naming TAX's workflow", "/api/v1/workflows/validate", wfStep, "tax-flow"},
	} {
		got := gateReq(t, h, http.MethodPost, c.path, gFinAdmin, body("f-leak", jobStep("fin-own"), c.step(c.held)))
		ref := gateReq(t, h, http.MethodPost, c.path, gFinAdmin, body("f-leak", jobStep("fin-own"), c.step(nobody)))
		want := strings.ReplaceAll(ref.Body.String(), nobody, c.held)
		if got.Code != ref.Code || got.Body.String() != want {
			t.Errorf("%s by FIN's composer = %d %s\nwant what a name nobody holds gets: %d %s", c.what, got.Code, got.Body, ref.Code, want)
		}
		if !strings.Contains(ref.Body.String(), "unknown") {
			t.Errorf("%s: a name nobody holds is answered %d %s, want an unknown reference", c.what, ref.Code, ref.Body)
		}
		if strings.Contains(got.Body.String(), "tax-hosts") {
			t.Errorf("%s names TAX's scope: %s", c.what, got.Body)
		}
	}
	if n := one(`SELECT COUNT(*) FROM workflows WHERE name = 'f-leak'`); n != "0" {
		t.Fatalf("a refused workflow was saved (%s)", n)
	}

	// By identity the refusals are the ones there were: an identity is not
	// guessed, and whoever holds one has been shown the definition.
	taxJob := one(`SELECT uid FROM jobs WHERE name = 'tax-only'`)
	taxFlow := one(`SELECT uid FROM workflows WHERE name = 'tax-flow'`)
	do("FIN pinning TAX's job", gFinAdmin, http.MethodPost, "/api/v1/workflows",
		body("f-pin", `{"type":"job","name":"tax-only","jobUid":"`+taxJob+`"}`), http.StatusForbidden)
	do("FIN pinning TAX's workflow", gFinAdmin, http.MethodPost, "/api/v1/workflows",
		body("f-pin", `{"type":"workflow","name":"go","workflow":"tax-flow","workflowUid":"`+taxFlow+`"}`), http.StatusForbidden)

	// A global administrator still names another agency's job by name: that
	// is how a repair is written, and the workflow becomes that agency's.
	do("FIN's workflow", gFinAdmin, http.MethodPost, "/api/v1/workflows", body("f-move", jobStep("fin-own")), http.StatusCreated)
	move := "/api/v1/workflows/" + one(`SELECT rowid FROM workflows WHERE name = 'f-move'`)
	do("a global administrator's repair by name", gRoot, http.MethodPut, move,
		asRepair(body("f-move", jobStep("tax-only"))), http.StatusOK)
	if owner := one(`SELECT owner_agency FROM workflows WHERE name = 'f-move'`); owner != "ag:TAX" {
		t.Errorf("after the repair the workflow is %s's, want TAX's", owner)
	}
	// And FIN's own names are found as they were, and pinned.
	do("FIN's own job by name", gFinAdmin, http.MethodPost, "/api/v1/workflows", body("f-own", jobStep("fin-own")), http.StatusCreated)
}

// A caller with no home: a composer of two agencies who sends no agency and
// names no owner. A name is looked for among the agencies they compose in,
// and in no other.
func TestQ283_AComposerOfTwoAgenciesIsReadAmongTheirOwn(t *testing.T) {
	h, pool, do, one := q283Cast(t)
	both := gFinAdmin + "," + gTaxAdmin
	// A third agency's job and workflow, which neither administers.
	for _, q := range []string{
		`INSERT INTO agencies (id, name, created_at) VALUES ('ag:HR', 'HR', 't')`,
		`INSERT INTO scopes (id, name, source, created_at, owner_agency) VALUES ('sc:hr', 'hr-hosts', 'cronomicon', 't', 'ag:HR')`,
		`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, created_at, owner_agency)
		 VALUES ('u-hr-only', 'hr-only', 'cronomicon', 'bash', 'true', 'hr-hosts', 1, 't', 'ag:HR')`,
		`INSERT INTO workflows (uid, name, source, steps, enabled, created_at, owner_agency)
		 VALUES ('w-hr-flow', 'hr-flow', 'cronomicon', '[{"type":"job","name":"hr-only","jobUid":"u-hr-only"}]', 1, 't', 'ag:HR')`,
	} {
		if _, err := pool.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	do("TAX's job, by name", both, http.MethodPost, "/api/v1/workflows",
		`{"name":"b-tax","steps":[{"type":"job","name":"tax-only"}]}`, http.StatusCreated)
	if owner := one(`SELECT owner_agency FROM workflows WHERE name = 'b-tax'`); owner != "ag:TAX" {
		t.Errorf("a workflow of TAX's job is %s's, want TAX's", owner)
	}
	do("TAX's workflow, by name", both, http.MethodPost, "/api/v1/workflows",
		`{"name":"b-tax-flow","steps":[{"type":"workflow","name":"go","workflow":"tax-flow"}]}`, http.StatusCreated)
	// HR's names, which neither agency holds, are answered as names nobody
	// holds are, byte for byte: with no owner named (the save cannot say whose
	// a workflow with no job is) and with FIN named as the owner (unknown).
	for _, owner := range []string{"", `"ownerAgency":"ag:FIN",`} {
		for _, c := range [][2]string{
			{`[{"type":"job","name":"hr-only"}]`, "hr-only"},
			{`[{"type":"workflow","name":"go","workflow":"hr-flow"}]`, "hr-flow"},
			{`[{"type":"job","name":"tax-only"},{"type":"workflow","name":"go","workflow":"hr-flow"}]`, "hr-flow"},
		} {
			const nobody = "nobody-holds-this"
			got := gateReq(t, h, http.MethodPost, "/api/v1/workflows", both, `{"name":"b-hr",`+owner+`"steps":`+c[0]+`}`)
			ref := gateReq(t, h, http.MethodPost, "/api/v1/workflows", both,
				`{"name":"b-hr",`+owner+`"steps":`+strings.ReplaceAll(c[0], c[1], nobody)+`}`)
			want := strings.ReplaceAll(ref.Body.String(), nobody, c[1])
			if got.Code/100 == 2 || got.Code != ref.Code || got.Body.String() != want {
				t.Errorf("HR's %s to a composer of FIN and TAX (%s) = %d %s\nwant what a name nobody holds gets: %d %s",
					c[1], owner, got.Code, got.Body, ref.Code, want)
			}
			if strings.Contains(got.Body.String(), "hr-hosts") {
				t.Errorf("the answer names HR's scope: %s", got.Body)
			}
		}
	}
}

// Another agency's workflows do not close a cycle. The check joined every
// agency's workflows by NAME: with TAX holding b → a, FIN's own a → b was
// refused "would create a cycle: a → b → a", over edges FIN cannot see.
func TestQ283_AnotherAgencysWorkflowsCloseNoCycle(t *testing.T) {
	_, _, do, one := q283Cast(t)
	wf := func(name, step string) string { return `{"name":"` + name + `","steps":[` + step + `]}` }
	child := func(name string) string { return `{"type":"workflow","name":"go","workflow":"` + name + `"}` }
	do("TAX's a", gTaxAdmin, http.MethodPost, "/api/v1/workflows", wf("a", `{"type":"job","name":"tax-only"}`), http.StatusCreated)
	do("TAX's b runs TAX's a", gTaxAdmin, http.MethodPost, "/api/v1/workflows", wf("b", child("a")), http.StatusCreated)
	do("FIN's b", gFinAdmin, http.MethodPost, "/api/v1/workflows", wf("b", `{"type":"job","name":"fin-own"}`), http.StatusCreated)
	do("FIN's a runs FIN's b, while TAX holds b → a", gFinAdmin, http.MethodPost, "/api/v1/workflows", wf("a", child("b")), http.StatusCreated)

	// A cycle within FIN is still refused, and names its path.
	finB := "/api/v1/workflows/" + one(`SELECT rowid FROM workflows WHERE name = 'b' AND owner_agency = 'ag:FIN'`)
	rec := do("FIN's b made to run FIN's a", gFinAdmin, http.MethodPut, finB, wf("b", child("a")), http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), "would create a cycle: b → a → b") {
		t.Errorf("a real cycle within FIN: %s", rec.Body)
	}
	// A global administrator's edit is judged in the workflow's own agency
	// too: a cycle through TAX's is one.
	taxA := "/api/v1/workflows/" + one(`SELECT rowid FROM workflows WHERE name = 'a' AND owner_agency = 'ag:TAX'`)
	rec = do("TAX's a made to run TAX's b", gRoot, http.MethodPut, taxA, wf("a", child("b")), http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), "would create a cycle") {
		t.Errorf("a real cycle within TAX, saved by a global administrator: %s", rec.Body)
	}
}

// A caller with no home (no agency in use, no ownerAgency): the workflow
// becomes its jobs' agency, and that is where a cycle is judged. Judged in
// every agency it could become, FIN's new c → b was refused over TAX's b → c
// (the review of DS4). And the step is pinned to the workflow's own agency's
// workflow of the name, where both agencies hold one.
func TestQ283_ACallerWithNoHomeIsJudgedInTheWorkflowsOwnAgency(t *testing.T) {
	_, _, do, one := q283Cast(t)
	wf := func(name, steps string) string { return `{"name":"` + name + `","steps":[` + steps + `]}` }
	child := func(name string) string { return `{"type":"workflow","name":"go","workflow":"` + name + `"}` }
	both := gFinAdmin + "," + gTaxAdmin
	do("TAX's c", gTaxAdmin, http.MethodPost, "/api/v1/workflows", wf("c", `{"type":"job","name":"tax-only"}`), http.StatusCreated)
	do("TAX's b runs TAX's c", gTaxAdmin, http.MethodPost, "/api/v1/workflows", wf("b", child("c")), http.StatusCreated)
	do("FIN's b", gFinAdmin, http.MethodPost, "/api/v1/workflows", wf("b", `{"type":"job","name":"fin-own"}`), http.StatusCreated)
	finB := one(`SELECT uid FROM workflows WHERE name = 'b' AND owner_agency = 'ag:FIN'`)
	for i, who := range []string{gRoot, both} {
		name := []string{"c1", "c2"}[i]
		// Named c1/c2, with FIN's job and a step on `b`: FIN's, and no cycle.
		do(who+" creating FIN's workflow with no agency in use", who, http.MethodPost, "/api/v1/workflows",
			wf(name, `{"type":"job","name":"fin-own"},`+child("b")), http.StatusCreated)
		if owner := one(`SELECT owner_agency FROM workflows WHERE name = ?`, name); owner != "ag:FIN" {
			t.Errorf("%s: the workflow is %s's, want FIN's", who, owner)
		}
		if steps := one(`SELECT steps FROM workflows WHERE name = ?`, name); !strings.Contains(steps, finB) {
			t.Errorf("%s: the step on b is not pinned to FIN's b (%s): %s", who, finB, steps)
		}
	}
	// The same with the owner named, and a step on `b` alone: FIN's b.
	for i, who := range []string{gRoot, both} {
		name := []string{"d1", "d2"}[i]
		do(who+" creating a workflow FIN is named the owner of", who, http.MethodPost, "/api/v1/workflows",
			`{"name":"`+name+`","ownerAgency":"ag:FIN","steps":[`+child("b")+`]}`, http.StatusCreated)
		if steps := one(`SELECT steps FROM workflows WHERE name = ?`, name); !strings.Contains(steps, finB) {
			t.Errorf("%s: with FIN named the owner, the step on b is not pinned to FIN's b: %s", who, steps)
		}
	}
	// And a real cycle through the new workflow's own name is still one: TAX's
	// b runs c, so TAX's c made to run b is refused, for a caller with no home.
	rec := do("a real cycle, created with no agency in use", gRoot, http.MethodPost, "/api/v1/workflows",
		wf("e", `{"type":"job","name":"tax-only"},`+child("e")), http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), "cannot run itself") {
		t.Errorf("a workflow that runs itself: %s", rec.Body)
	}
}

// The review of DS4: two requests still told a name another agency holds
// from one nobody holds.
func TestQ283_NoRequestTellsAnotherAgencysNameFromNobodys(t *testing.T) {
	h, _, do, _ := q283Cast(t)
	const nobody = "nobody-holds-this"
	do("TAX's a", gTaxAdmin, http.MethodPost, "/api/v1/workflows", `{"name":"a","steps":[{"type":"job","name":"tax-only"}]}`, http.StatusCreated)
	do("TAX's b runs TAX's a", gTaxAdmin, http.MethodPost, "/api/v1/workflows",
		`{"name":"b","steps":[{"type":"workflow","name":"go","workflow":"a"}]}`, http.StatusCreated)
	same := func(what, who, path, header, held, heldBody, nobodyBody string) {
		t.Helper()
		send := func(body string) (int, string) {
			if header != "" {
				rec := gateReqWithHeader(t, h, http.MethodPost, path, who, body, "X-Cronomicon-Agency", header)
				return rec.Code, rec.Body.String()
			}
			rec := gateReq(t, h, http.MethodPost, path, who, body)
			return rec.Code, rec.Body.String()
		}
		gotCode, got := send(heldBody)
		refCode, ref := send(nobodyBody)
		if want := strings.ReplaceAll(ref, nobody, held); gotCode != refCode || got != want {
			t.Errorf("%s (%s, %s, agency in use %q)\n  a name TAX holds: %d %s\n  a name nobody holds: %d %s", what, who, path, header, gotCode, got, refCode, want)
		}
		if strings.Contains(got, "tax-hosts") || gotCode/100 == 2 && strings.HasSuffix(path, "/workflows") {
			t.Errorf("%s: %d %s", what, gotCode, got)
		}
	}
	for _, who := range []string{gFinAdmin, gFinComposer} {
		for _, path := range []string{"/api/v1/workflows", "/api/v1/workflows/validate"} {
			// H1: the body names TAX the owner, and no agency is in use.
			for _, c := range [][2]string{
				{"tax-only", `{"name":"x","ownerAgency":"ag:TAX","steps":[{"type":"job","name":"%s"}]}`},
				{"tax-flow", `{"name":"x","ownerAgency":"ag:TAX","steps":[{"type":"workflow","name":"go","workflow":"%s"}]}`},
				// A cycle spelled in TAX's workflows' names: `a` with a step on `b`.
				{"b", `{"name":"a","ownerAgency":"ag:TAX","steps":[{"type":"workflow","name":"go","workflow":"%s"}]}`},
				// The workflow's own name is one TAX holds.
				{"tax-flow", `{"name":"%s","ownerAgency":"ag:TAX","steps":[{"type":"job","name":"fin-own"}]}`},
			} {
				same("TAX named the owner by FIN's composer", who, path, "", c[0],
					strings.Replace(c[1], "%s", c[0], 1), strings.Replace(c[1], "%s", nobody, 1))
			}
			// H2: a step that carries an identity, a made-up one included.
			for _, header := range []string{"", "ag:FIN"} {
				const pinned = `{"name":"x","steps":[{"type":"workflow","name":"go","workflow":"%s","workflowUid":"made-up-uid"}]}`
				same("a made-up workflowUid", who, path, header, "tax-flow",
					strings.Replace(pinned, "%s", "tax-flow", 1), strings.Replace(pinned, "%s", nobody, 1))
				const jobPinned = `{"name":"x","steps":[{"type":"job","name":"%s","jobUid":"made-up-uid"}]}`
				same("a made-up jobUid", who, path, header, "tax-only",
					strings.Replace(jobPinned, "%s", "tax-only", 1), strings.Replace(jobPinned, "%s", nobody, 1))
			}
		}
	}
}

// A revision restored is at home in its workflow's agency, as an edit is (the
// review of DS4): its steps by name are its own agency's jobs.
func TestQ283_ARevisionRestoredIsReadInItsWorkflowsAgency(t *testing.T) {
	h, pool, do, one := q283Cast(t)
	job := func(name, scope string) string {
		return `{"name":"` + name + `","scriptRef":"backup-db","scope":"` + scope + `"}`
	}
	// TAX's first: read across agencies, the name finds the older row.
	do("TAX's dup", gTaxAdmin, http.MethodPost, "/api/v1/jobs", job("dup", "tax-hosts"), http.StatusCreated)
	do("FIN's dup", gFinAdmin, http.MethodPost, "/api/v1/jobs", job("dup", "fin-hosts"), http.StatusCreated)
	finDup := one(`SELECT uid FROM jobs WHERE name = 'dup' AND owner_agency = 'ag:FIN'`)
	do("FIN's workflow", gFinAdmin, http.MethodPost, "/api/v1/workflows", `{"name":"fw","steps":[{"type":"job","name":"fin-own"}]}`, http.StatusCreated)
	path := "/api/v1/workflows/" + one(`SELECT rowid FROM workflows WHERE name = 'fw'`)
	do("an edit, which keeps revision 1", gFinAdmin, http.MethodPut, path, `{"name":"fw","steps":[{"type":"job","name":"fin-own"}]}`, http.StatusOK)
	// Revision 1 as a release before the pin kept it: a step by name.
	if _, err := pool.Exec(`UPDATE definition_revisions SET snapshot_json = json_set(snapshot_json, '$.steps', json('[{"type":"job","name":"dup"}]'))
	                         WHERE kind = 'workflow' AND name = 'fw' AND revision_no = 1`); err != nil {
		t.Fatal(err)
	}
	if n := one(`SELECT COUNT(*) FROM definition_revisions WHERE kind = 'workflow' AND name = 'fw' AND revision_no = 1 AND snapshot_json LIKE '%"dup"%'`); n != "1" {
		t.Fatalf("revision 1 was not rewritten (%s)", n)
	}
	const restore = "/api/v1/definitions/workflow/fw/revisions/1/restore"
	for _, who := range []string{gFinAdmin + "," + gTaxAdmin, gRoot} {
		for _, header := range []string{"", "ag:FIN"} {
			var code int
			var body string
			if header != "" {
				rec := gateReqWithHeader(t, h, http.MethodPost, restore, who, `{}`, "X-Cronomicon-Agency", header)
				code, body = rec.Code, rec.Body.String()
			} else {
				rec := gateReq(t, h, http.MethodPost, restore, who, "")
				code, body = rec.Code, rec.Body.String()
			}
			if code/100 != 2 {
				t.Errorf("%s restoring FIN's revision (agency in use %q) = %d %s, want it restored", who, header, code, body)
			}
			if owner, steps := one(`SELECT owner_agency FROM workflows WHERE name = 'fw'`), one(`SELECT steps FROM workflows WHERE name = 'fw'`); owner != "ag:FIN" || !strings.Contains(steps, finDup) {
				t.Errorf("%s: after the restore the workflow is %s's and runs %s; want FIN's, FIN's dup (%s)", who, owner, steps, finDup)
			}
		}
	}
}

// A stored sub-workflow step by name runs its own agency's workflow or
// nothing, and gives nobody else authority. Read across agencies, FIN's
// workflow whose one step names a workflow only TAX holds counted as a
// workflow of TAX's jobs, and was TAX's administrator's to edit and delete.
func TestQ283_AStoredSubWorkflowStepByNameIsItsOwnAgencys(t *testing.T) {
	_, pool, do, one := q283Cast(t)
	if _, err := pool.Exec(`INSERT INTO workflows (uid, name, source, steps, enabled, created_at, owner_agency)
	      VALUES ('w-fin-old', 'fin-old', 'cronomicon', '[{"type":"workflow","name":"go","workflow":"tax-flow"}]', 1, 't', 'ag:FIN')`); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/workflows/" + one(`SELECT rowid FROM workflows WHERE name = 'fin-old'`)
	do("TAX's administrator editing FIN's workflow", gTaxAdmin, http.MethodPut, path,
		`{"name":"fin-old","steps":[{"type":"job","name":"tax-only"}]}`, http.StatusForbidden)
	do("TAX's administrator deleting FIN's workflow", gTaxAdmin, http.MethodDelete, path, "", http.StatusForbidden)
	do("FIN's administrator editing it", gFinAdmin, http.MethodPut, path,
		`{"name":"fin-old","steps":[{"type":"job","name":"fin-own"}]}`, http.StatusOK)
	do("FIN's administrator deleting it", gFinAdmin, http.MethodDelete, path, "", http.StatusNoContent)
}

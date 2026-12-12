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
	// And a global administrator, who has no home on a create, is judged in
	// each agency the workflow could become: a cycle through TAX's is one.
	taxA := "/api/v1/workflows/" + one(`SELECT rowid FROM workflows WHERE name = 'a' AND owner_agency = 'ag:TAX'`)
	rec = do("TAX's a made to run TAX's b", gRoot, http.MethodPut, taxA, wf("a", child("b")), http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), "would create a cycle") {
		t.Errorf("a real cycle within TAX, saved by a global administrator: %s", rec.Body)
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

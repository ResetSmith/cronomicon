package api_test

import (
	"net/http"
	"testing"
)

// Present defect 52 (found by the review of 2.4.x): a save that changes a
// workflow's agency asked for a repair only when the stored graph's jobs still
// resolved. Binning FIN's jobs first (any FIN composer may) made FIN's workflow
// TAX's for an administrator of both, with no repair and no audit row.
func TestRV_BinningAWorkflowsJobsDoesNotMakeItsAgencyFree(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO scripts(name, run_type, command, executor, content_hash, source_path, synced_at)
	      VALUES('backup-db','bash','pg_dump mydb','ssh','sha256:aaa','scripts/backup-db.yaml','t')`)
	agenciesGetTheirOwnRepository(t, pool)
	both := gFinAdmin + "," + gTaxAdmin
	req := func(who, method, path, body string) int {
		t.Helper()
		return gateReq(t, h, method, path, who, body).Code
	}
	for _, j := range []struct{ who, name, scope string }{
		{gFinAdmin, "fin-a", "fin-hosts"}, {gTaxAdmin, "tax-a", "tax-hosts"},
	} {
		if c := req(j.who, http.MethodPost, "/api/v1/jobs", `{"name":"`+j.name+`","scriptRef":"backup-db","scope":"`+j.scope+`"}`); c/100 != 2 {
			t.Fatalf("creating %s = %d", j.name, c)
		}
	}
	if c := req(gFinAdmin, http.MethodPost, "/api/v1/workflows", `{"name":"nightly-flow","steps":[{"type":"job","name":"fin-a"}]}`); c/100 != 2 {
		t.Fatalf("FIN's workflow = %d", c)
	}
	finA := rowID(t, pool, `SELECT rowid FROM jobs WHERE name = 'fin-a'`)
	if c := req(gFinAdmin, http.MethodDelete, "/api/v1/jobs/"+finA, ""); c/100 != 2 {
		t.Fatalf("FIN bins fin-a = %d", c)
	}
	wf := "/api/v1/workflows/" + rowID(t, pool, `SELECT rowid FROM workflows WHERE name = 'nightly-flow'`)
	onTax := `{"name":"nightly-flow","steps":[{"type":"job","name":"tax-a"}]}`
	// By its identity: by its name alone TAX's job is unknown in FIN's
	// workflow to anyone but a global administrator (2.6.0, question 283).
	var taxA string
	if err := pool.QueryRow(`SELECT uid FROM jobs WHERE name = 'tax-a'`).Scan(&taxA); err != nil {
		t.Fatal(err)
	}
	if c := req(both, http.MethodPut, wf, `{"name":"nightly-flow","steps":[{"type":"job","name":"tax-a","jobUid":"`+taxA+`"}]}`); c != http.StatusForbidden {
		t.Errorf("an administrator of both agencies making FIN's workflow TAX's after binning its jobs = %d, want 403", c)
	}
	if c := req(both, http.MethodPut, wf, onTax); c != http.StatusUnprocessableEntity {
		t.Errorf("the same by the job's name alone = %d, want 422 (unknown job)", c)
	}
	if c := req(gRoot, http.MethodPut, wf, onTax); c != http.StatusConflict {
		t.Errorf("a global administrator doing it without a repair = %d, want 409 repair_required", c)
	}
	var owner string
	if err := pool.QueryRow(`SELECT owner_agency FROM workflows WHERE name = 'nightly-flow'`).Scan(&owner); err != nil || owner != "ag:FIN" {
		t.Errorf("the workflow is %q's (%v), want FIN's", owner, err)
	}
}

// Question 52: a workflow with no jobs is its creator's agency's, not
// Global's. FIN may empty its own workflow and keep it; another agency's
// composer may not edit or bin FIN's empty workflow; a global administrator
// names the agency (until 2.5.3, or built Global's: CA-4 refuses that now).
func TestRV_AWorkflowWithNoJobsIsItsCreatorsAgencys(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO scripts(name, run_type, command, executor, content_hash, source_path, synced_at)
	      VALUES('backup-db','bash','pg_dump mydb','ssh','sha256:aaa','scripts/backup-db.yaml','t')`)
	agenciesGetTheirOwnRepository(t, pool)
	req := func(who, method, path, body string) int {
		t.Helper()
		return gateReq(t, h, method, path, who, body).Code
	}
	owner := func(name string) string {
		t.Helper()
		var o string
		if err := pool.QueryRow(`SELECT owner_agency FROM workflows WHERE name = ?`, name).Scan(&o); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return o
	}
	path := func(name string) string {
		return "/api/v1/workflows/" + rowID(t, pool, `SELECT rowid FROM workflows WHERE name = '`+name+`'`)
	}
	if c := req(gFinAdmin, http.MethodPost, "/api/v1/jobs", `{"name":"fin-a","scriptRef":"backup-db","scope":"fin-hosts"}`); c/100 != 2 {
		t.Fatalf("fin-a = %d", c)
	}

	if c := req(gFinAdmin, http.MethodPost, "/api/v1/workflows", `{"name":"flow","steps":[{"type":"job","name":"fin-a"}]}`); c/100 != 2 {
		t.Fatalf("FIN's flow = %d", c)
	}
	if c := req(gFinAdmin, http.MethodPut, path("flow"), `{"name":"flow","steps":[]}`); c != http.StatusOK || owner("flow") != "ag:FIN" {
		t.Errorf("FIN emptying its own workflow = %d, %s's; want 200, FIN's", c, owner("flow"))
	}
	if c := req(gTaxAdmin, http.MethodPut, path("flow"), `{"name":"flow","steps":[],"description":"taken"}`); c != http.StatusForbidden {
		t.Errorf("TAX editing FIN's empty workflow = %d, want 403", c)
	}
	if c := req(gTaxAdmin, http.MethodDelete, path("flow"), ""); c != http.StatusForbidden {
		t.Errorf("TAX binning FIN's empty workflow = %d, want 403", c)
	}

	// Until 2.5.3 a global administrator who named no agency built Global's;
	// since CA-4 Global composes no workflow, so that is refused. Global's
	// draft is then an upgrade's leftover, written here as one.
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/workflows", gRoot, `{"name":"global-draft","steps":[]}`); rec.Code != http.StatusUnprocessableEntity || errCode(rec.Body.Bytes()) != "central_runs_nothing" {
		t.Errorf("a global administrator's empty workflow naming no agency = %d (%s), want 422 central_runs_nothing", rec.Code, rec.Body)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM workflows WHERE name = 'global-draft'`); n != 0 {
		t.Fatalf("the refused draft was saved (%d rows)", n)
	}
	exec(`INSERT INTO workflows (uid, name, source, steps, enabled, created_at, owner_agency)
	      VALUES ('wf-global-draft', 'global-draft', 'cronomicon', '[]', 1, 't', 'global')`)
	if c := req(gRoot, http.MethodPost, "/api/v1/workflows", `{"name":"tax-draft","steps":[],"ownerAgency":"ag:TAX"}`); c/100 != 2 || owner("tax-draft") != "ag:TAX" {
		t.Errorf("a global administrator's empty workflow named for TAX = %d, %s's", c, owner("tax-draft"))
	}
	if c := req(gFinAdmin, http.MethodPost, "/api/v1/workflows", `{"name":"fin-names-tax","steps":[],"ownerAgency":"ag:TAX"}`); c != http.StatusForbidden {
		t.Errorf("FIN naming TAX for its new workflow = %d, want 403", c)
	}
	// A global administrator's draft takes the agency of its first jobs: it
	// held no step, so nothing moves.
	if c := req(gRoot, http.MethodPut, path("global-draft"), `{"name":"global-draft","steps":[{"type":"job","name":"fin-a"}]}`); c != http.StatusOK || owner("global-draft") != "ag:FIN" {
		t.Errorf("filling a global administrator's empty draft with FIN's job = %d, %s's; want 200, FIN's", c, owner("global-draft"))
	}
}

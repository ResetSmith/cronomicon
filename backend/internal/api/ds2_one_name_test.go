package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/agencyctx"
)

// 2.6.0 DS-3: a name is one definition per agency and kind, across both
// sources. Every in-app writer refuses a name the agency's repository holds,
// with the generic wording (the oracle rule): the job, workflow and schedule
// composers' create, and a restore from the recycle bin. (A name is fixed on
// edit; an edit that moves a definition to another agency asks the same
// predicate, execspec.NamePoolConflict.) Another agency's file of the name is nothing to this one.
func TestDS2_TheAppRefusesANameItsAgencysRepositoryHolds(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO scripts(name, run_type, command, executor, content_hash, source_path, synced_at)
	      VALUES ('say-hi','bash','true','ssh','h1','scripts/say-hi.yaml','2026-01-01T00:00:00Z')`)
	agenciesGetTheirOwnRepository(t, pool)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, synced_at, repo_id) VALUES
	        ('gj-fin', 'nightly-report', 'git', 'bash', 'true', 't', 'repo-ag:FIN'),
	        ('gj-tax', 'tax-only', 'git', 'bash', 'true', 't', 'repo-ag:TAX')`)
	exec(`INSERT INTO workflows (uid, name, source, steps, synced_at, repo_id, owner_agency) VALUES
	        ('gw-fin', 'release', 'git', '[]', 't', 'repo-ag:FIN', 'ag:FIN')`)
	exec(`INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency, repo_id) VALUES
	        ('gs-fin', 'yearly', 'git', '0 3 1 1 *', 'h', 'ag:FIN', 'repo-ag:FIN')`)

	refused := func(what string, code int, body string) {
		t.Helper()
		if code != http.StatusConflict || !strings.Contains(body, "name already in use") || strings.Contains(body, "TAX") {
			t.Errorf("%s = %d %s, want 409 with the generic wording", what, code, body)
		}
	}
	job := func(name string) (int, string) {
		r := gateReq(t, h, http.MethodPost, "/api/v1/jobs", gFinAdmin, `{"name":"`+name+`","scriptRef":"say-hi","scope":"fin-hosts"}`)
		return r.Code, r.Body.String()
	}
	code, body := job("nightly-report")
	refused("an in-app job of the name FIN's repository holds", code, body)
	if code, body := job("tax-only"); code/100 != 2 {
		t.Errorf("an in-app job of a name only TAX's repository holds = %d %s, want 2xx", code, body)
	}
	if code, body := job("fin-own"); code/100 != 2 {
		t.Fatalf("a free name = %d %s", code, body)
	}
	var uid string
	if err := pool.QueryRow(`SELECT uid FROM jobs WHERE name = 'fin-own' AND source = 'cronomicon'`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	r := gateReq(t, h, http.MethodPost, "/api/v1/workflows", gFinAdmin, `{"name":"release","steps":[{"type":"job","name":"fin-own"}]}`)
	refused("an in-app workflow of the name FIN's repository holds", r.Code, r.Body.String())

	r = gateReqWithHeader(t, h, http.MethodPost, "/api/v1/schedule-defs", gFinAdmin, `{"name":"yearly","cron":"0 4 1 1 *"}`, agencyctx.Header, "ag:FIN")
	refused("an in-app schedule of the name FIN's repository holds", r.Code, r.Body.String())
	if c := gateReqWithHeader(t, h, http.MethodPost, "/api/v1/schedule-defs", gTaxAdmin, `{"name":"yearly","cron":"0 4 1 1 *"}`, agencyctx.Header, "ag:TAX").Code; c != http.StatusCreated {
		t.Errorf("TAX's in-app schedule of a name only FIN's repository holds = %d, want 201", c)
	}

	// A restore from the recycle bin: an in-app job binned while the name was
	// free, and a file of its name synced since (only a database that was never
	// through 2.6.0's start guard could hold that, but the writer asks).
	exec(`UPDATE jobs SET deleted_at = 't', deleted_by = 'x' WHERE uid = ?`, uid)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, synced_at, repo_id) VALUES ('gj-own', 'fin-own', 'git', 'bash', 'true', 't', 'repo-ag:FIN')`)
	r = gateReq(t, h, http.MethodPost, "/api/v1/recycle-bin/job/fin-own/restore", gFinAdmin, "")
	if r.Code != http.StatusConflict {
		t.Errorf("restoring an in-app job whose name FIN's repository now holds = %d %s, want 409", r.Code, r.Body)
	}
}

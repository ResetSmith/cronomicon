package notices_test

import (
	"context"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/notices"
)

// A workflow built in the app whose jobs are several agencies' is reported to
// Global, naming the agencies, and the notice resolves when its jobs are all
// one agency's. What is not reported: a workflow of one agency's jobs, one
// that runs only Global's, a Git workflow, and one in the recycle bin.
//
// The steps pin their jobs by identity, as the editors and (2.6.0 DS3a) every
// save do: that is the only way a workflow reaches another agency's job. A
// step by name is read in its workflow's own agency, as the engine reads it,
// so a workflow that names another agency's job by name does not span: it
// runs no such job.
func TestWorkflowSpansAgenciesIsAWorkflowOfSeveralAgenciesJobs(t *testing.T) {
	pool := open(t)
	mustExec(t, pool, `INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'Finance', 't'), ('ag-tax', 'Tax', 't')`)
	for _, s := range [][3]string{{"sc-fin", "fin-hosts", "ag-fin"}, {"sc-tax", "tax-hosts", "ag-tax"}} {
		mustExec(t, pool, `INSERT INTO scopes (id, name, source, created_at) VALUES (?, ?, 'cronomicon', 't')`, s[0], s[1])
		mustExec(t, pool, `INSERT INTO scope_agencies (scope_id, agency_id) VALUES (?, ?)`, s[0], s[2])
	}
	job := func(uid, name string, scope any) {
		mustExec(t, pool, `INSERT INTO jobs (uid, name, source, run_type, scope, synced_at) VALUES (?, ?, 'cronomicon', 'bash', ?, 't')`, uid, name, scope)
	}
	job("j-fin", "fin-job", "fin-hosts")
	job("j-tax", "tax-job", "tax-hosts")
	job("j-free", "free-job", nil)
	wf := func(uid, source, steps string, deleted any) {
		mustExec(t, pool, `INSERT INTO workflows (uid, name, source, steps, synced_at, deleted_at) VALUES (?, ?, ?, ?, 't', ?)`,
			uid, "wf-"+uid, source, steps, deleted)
	}
	const fin, tax, free = `{"type":"job","name":"fin-job","jobUid":"j-fin"}`, `{"type":"job","name":"tax-job","jobUid":"j-tax"}`,
		`{"type":"job","name":"free-job","jobUid":"j-free"}`
	// Finance's own workflow, its steps by name: its own job is found, Tax's is
	// not Finance's and is never run, so it is one agency's.
	mustExec(t, pool, `INSERT INTO workflows (uid, name, source, steps, synced_at, owner_agency) VALUES
	    ('by-name', 'wf-by-name', 'cronomicon', '[{"type":"job","name":"fin-job"},{"type":"job","name":"tax-job"}]', 't', 'ag-fin')`)
	wf("spans", "cronomicon", "["+fin+","+tax+"]", nil)                                                   // the condition
	wf("with-global", "cronomicon", "["+fin+","+free+"]", nil)                                            // an agency's and Global's: two
	wf("child", "cronomicon", "["+tax+"]", nil)                                                           // one agency's
	wf("via-child", "cronomicon", `[`+fin+`,{"type":"workflow","name":"go","workflow":"wf-child"}]`, nil) // spans through a sub-workflow
	wf("one", "cronomicon", "["+fin+"]", nil)
	wf("only-global", "cronomicon", "["+free+"]", nil)
	wf("empty", "cronomicon", "[]", nil)
	wf("from-git", "git", "["+fin+","+tax+"]", nil) // a Git workflow is its repository's
	wf("binned", "cronomicon", "["+fin+","+tax+"]", "2026-01-01T00:00:00Z")

	check := func() map[string]notices.Notice {
		t.Helper()
		if err := notices.RunChecks(context.Background(), pool); err != nil {
			t.Fatalf("checks: %v", err)
		}
		return openOf(t, pool, notices.KindWorkflowSpansAgencies)
	}
	got := check()
	if len(got) != 3 {
		t.Fatalf("open notices = %d (%v), want the three workflows that span", len(got), got)
	}
	n, ok := got["spans"]
	if !ok || n.AgencyID != "global" {
		t.Fatalf("the spanning workflow's notice: found %v, agency %q; want it under Global", ok, n.AgencyID)
	}
	// §0a: nobody may save it; until then "a global administrator" might.
	for _, want := range []string{"The workflow wf-spans", "Finance", "Tax", "its own agency's jobs only"} {
		if !strings.Contains(n.Detail, want) {
			t.Errorf("the detail does not say %q: %s", want, n.Detail)
		}
	}
	if d := got["with-global"].Detail; !strings.Contains(d, "Finance") || !strings.Contains(d, "Global") {
		t.Errorf("the workflow of an agency's job and Global's: %q", d)
	}
	if _, ok := got["via-child"]; !ok {
		t.Errorf("no notice for the workflow that spans through a sub-workflow: %v", got)
	}
	if n, ok := got["by-name"]; ok {
		t.Errorf("a workflow that names another agency's job by name is reported (%s); the engine runs no such job", n.Detail)
	}

	// Its jobs become one agency's: the notice clears. A scope given to another
	// agency makes a workflow span that did not.
	mustExec(t, pool, `UPDATE workflows SET steps = ? WHERE uid = 'spans'`, "["+fin+"]")
	mustExec(t, pool, `UPDATE workflows SET steps = ? WHERE uid = 'one'`, "["+fin+","+tax+"]")
	got = check()
	if _, still := got["spans"]; still {
		t.Errorf("the notice did not clear when the workflow's jobs became one agency's")
	}
	if _, now := got["one"]; !now || len(got) != 3 {
		t.Errorf("open notices after the changes = %v, want with-global, via-child and one", got)
	}
}

// 2.6.0 DS3a: a span the old reading missed. Finance's workflow pins one step
// to Tax's job and names another by name; Finance's repository holds a job of
// that name and so does Tax, in the app. The engine runs Finance's own for
// the name, so the workflow runs jobs of both agencies. Read among every
// agency's jobs, the app's first, the name was Tax's too, and the workflow
// counted as one agency's.
func TestAStepByNameIsItsWorkflowsAgencysJob(t *testing.T) {
	pool := open(t)
	mustExec(t, pool, `INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'Finance', 't'), ('ag-tax', 'Tax', 't')`)
	mustExec(t, pool, `INSERT INTO git_repos (id, agency_id, url, branch) VALUES ('repo-fin', 'ag-fin', 'u', 'main')`)
	mustExec(t, pool, `INSERT INTO jobs (uid, name, source, run_type, synced_at, owner_agency, repo_id) VALUES
	    ('j-fin-x', 'x', 'git', 'bash', 't', NULL, 'repo-fin'),
	    ('j-tax-x', 'x', 'cronomicon', 'bash', 't', 'ag-tax', NULL),
	    ('j-tax-y', 'y', 'cronomicon', 'bash', 't', 'ag-tax', NULL)`)
	mustExec(t, pool, `INSERT INTO workflows (uid, name, source, steps, synced_at, owner_agency) VALUES
	    ('both', 'wf-both', 'cronomicon', '[{"type":"job","name":"x"},{"type":"job","name":"y","jobUid":"j-tax-y"}]', 't', 'ag-fin'),
	    ('own', 'wf-own', 'cronomicon', '[{"type":"job","name":"x"}]', 't', 'ag-fin'),
	    ('stated', 'wf-stated', 'cronomicon', '[{"type":"job","name":"x","jobSource":"cronomicon"},{"type":"job","name":"y","jobUid":"j-tax-y"}]', 't', 'ag-fin')`)
	spanning, err := notices.SpanningWorkflows(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	// "stated" says the app's job of the name, and Finance has none there: the
	// step runs nothing, and the workflow reaches Tax's pinned job alone.
	if len(spanning) != 1 || spanning[0].UID != "both" || spanning[0].Agencies != "Finance, Tax" {
		t.Fatalf("spanning = %+v, want the workflow of Finance's x and Tax's y alone", spanning)
	}
}

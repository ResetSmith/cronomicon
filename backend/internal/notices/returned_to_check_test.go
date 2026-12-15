package notices_test

import (
	"context"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/notices"
)

// 2.6.1 HO5: a definition kept in the app with something to check is a notice
// under its agency, naming it and what to check, until it is saved in its
// editor (its row cleared). A binned one, and one handed over again, are not.
func TestADefinitionKeptWithSomethingToCheckIsToldToItsAgency(t *testing.T) {
	pool := open(t)
	ctx := context.Background()
	mustExec(t, pool, `INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'Finance', 't')`)
	mustExec(t, pool, `INSERT INTO jobs (uid, name, source, run_type, scope, created_at, owner_agency, deleted_at) VALUES
	    ('j-load', 'load', 'cronomicon', 'bash', 'fin-hosts', 't', 'ag-fin', NULL),
	    ('j-binned', 'binned-job', 'cronomicon', 'bash', 'fin-hosts', 't', 'ag-fin', 't'),
	    ('j-git', 'git-job', 'git', 'bash', 'fin-hosts', 't', 'ag-fin', NULL)`)
	mustExec(t, pool, `INSERT INTO definition_return_checks (kind, uid, notes, returned_at) VALUES
	    ('job', 'j-load', '["its file changed after it was marked"]', 't'),
	    ('job', 'j-binned', '["x"]', 't'), ('job', 'j-git', '["y"]', 't')`)
	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatal(err)
	}
	got := openOf(t, pool, notices.KindReturnedToCheck)
	n, ok := got["ag-fin"]
	if len(got) != 1 || !ok || n.AgencyID != "ag-fin" {
		t.Fatalf("notices = %+v, want one under ag-fin", got)
	}
	if !strings.Contains(n.Detail, "the job load (its file changed after it was marked)") || !strings.Contains(n.Detail, "Finance's repository") ||
		strings.Contains(n.Detail, "binned-job") || strings.Contains(n.Detail, "git-job") {
		t.Errorf("the notice says: %s", n.Detail)
	}
	mustExec(t, pool, `DELETE FROM definition_return_checks WHERE uid = 'j-load'`)
	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if got := openOf(t, pool, notices.KindReturnedToCheck); len(got) != 0 {
		t.Errorf("still open once saved: %+v", got)
	}
}

package notices_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/notices"
)

// 2.7.1: a trigger by a former name is a notice for the definition's agency.
// It stays while such calls keep coming, and clears a week after the last one,
// or once the definition is gone.
func TestAFormerNameCallIsANoticeUntilTheCallsStop(t *testing.T) {
	pool := open(t)
	ctx := context.Background()
	mustExec(t, pool, `INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'Finance', 't')`)
	mustExec(t, pool, `INSERT INTO jobs (uid, name, source, run_type, scope, created_at, owner_agency) VALUES
	    ('j-1', 'export', 'cronomicon', 'bash', 'fin-hosts', 't', 'ag-fin'),
	    ('j-2', 'import', 'cronomicon', 'bash', 'fin-hosts', 't', 'ag-fin')`)
	for _, c := range []struct{ uid, old, now string }{{"j-1", "nightly", "export"}, {"j-2", "load", "import"}} {
		if err := notices.FormerNameCalled(ctx, pool, "job", c.uid, c.old, c.now, "ag-fin", "svc:ci"); err != nil {
			t.Fatal(err)
		}
	}
	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatal(err)
	}
	got := openOf(t, pool, notices.KindFormerNameCalled)
	n, ok := got["job:j-1:nightly"]
	if len(got) != 2 || !ok || n.AgencyID != "ag-fin" {
		t.Fatalf("notices = %+v", got)
	}
	for _, want := range []string{`"nightly"`, "export", "svc:ci", "/api/v1/trigger/jobs/by-uid/j-1"} {
		if !strings.Contains(n.Detail, want) {
			t.Errorf("the detail lacks %q: %s", want, n.Detail)
		}
	}

	// A week without a call clears one; a deleted definition clears the other.
	stale := time.Now().UTC().Add(-8 * 24 * time.Hour).Format(time.RFC3339)
	mustExec(t, pool, `UPDATE notices SET last_seen_at = ? WHERE subject = 'job:j-1:nightly'`, stale)
	mustExec(t, pool, `UPDATE jobs SET deleted_at = 't' WHERE uid = 'j-2'`)
	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if got := openOf(t, pool, notices.KindFormerNameCalled); len(got) != 0 {
		t.Errorf("still open: %+v", got)
	}

	// A call after it cleared opens it again.
	if err := notices.FormerNameCalled(ctx, pool, "job", "j-1", "nightly", "export", "ag-fin", ""); err != nil {
		t.Fatal(err)
	}
	if got := openOf(t, pool, notices.KindFormerNameCalled); len(got) != 1 || !strings.Contains(got["job:j-1:nightly"].Detail, "a service account") {
		t.Errorf("after a new call: %+v", got)
	}
}

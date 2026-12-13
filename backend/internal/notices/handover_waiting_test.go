package notices_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/notices"
)

// 2.6.1 HO-10 (question 285): a mark to hand a definition over to its
// agency's repository that has waited 14 days is a notice under the agency.
// A newer mark, one on a definition already handed over or binned, and a
// mark of the other direction are not listed.
func TestAMarkThatHasWaitedIsToldToItsAgency(t *testing.T) {
	pool := open(t)
	ctx := context.Background()
	mustExec(t, pool, `INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'Finance', 't')`)
	old := time.Now().UTC().Add(-20 * 24 * time.Hour).Format(time.RFC3339)
	recent := time.Now().UTC().Add(-2 * 24 * time.Hour).Format(time.RFC3339)
	mustExec(t, pool, `INSERT INTO jobs (uid, name, source, run_type, scope, created_at, owner_agency, deleted_at) VALUES
	    ('j-old', 'old-job', 'cronomicon', 'bash', 'fin-hosts', 't', 'ag-fin', NULL),
	    ('j-new', 'new-job', 'cronomicon', 'bash', 'fin-hosts', 't', 'ag-fin', NULL),
	    ('j-binned', 'binned-job', 'cronomicon', 'bash', 'fin-hosts', 't', 'ag-fin', 't'),
	    ('j-git', 'git-job', 'git', 'bash', 'fin-hosts', 't', 'ag-fin', NULL)`)
	mustExec(t, pool, `INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency, created_at) VALUES ('s-old', 'old-sched', 'cronomicon', '0 2 * * *', 'h', 'ag-fin', 't')`)
	mustExec(t, pool, `INSERT INTO definition_moves (kind, uid, direction, marked_by, marked_at) VALUES
	    ('job', 'j-old', 'handover', 'a', ?), ('job', 'j-new', 'handover', 'a', ?),
	    ('job', 'j-binned', 'handover', 'a', ?), ('job', 'j-git', 'handover', 'a', ?),
	    ('schedule', 's-old', 'handover', 'a', ?)`, old, recent, old, old, old)

	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatal(err)
	}
	got := openOf(t, pool, notices.KindHandoverWaiting)
	n, ok := got["ag-fin"]
	if len(got) != 1 || !ok || n.AgencyID != "ag-fin" {
		t.Fatalf("notices = %+v, want one under ag-fin", got)
	}
	for _, s := range []string{"the job old-job", "the schedule old-sched", "Finance's repository", "withdraw the marks"} {
		if !strings.Contains(n.Detail, s) {
			t.Errorf("the notice does not say %q: %s", s, n.Detail)
		}
	}
	for _, s := range []string{"new-job", "binned-job", "git-job"} {
		if strings.Contains(n.Detail, s) {
			t.Errorf("the notice lists %s: %s", s, n.Detail)
		}
	}

	// Taken up or withdrawn: it clears.
	mustExec(t, pool, `DELETE FROM definition_moves WHERE uid IN ('j-old', 's-old')`)
	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if got := openOf(t, pool, notices.KindHandoverWaiting); len(got) != 0 {
		t.Errorf("notices after the marks went = %+v, want none", got)
	}
}

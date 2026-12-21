package notices_test

import (
	"context"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/notices"
)

// 2.7.2 (B1): an agency's reactions whose minimum interval is longer than the
// STORED runs window are listed under the reacting definition's agency, from
// Git and from the app alike. One inside the window, a disabled one and one of
// a binned definition are not; a window of 0 (runs kept forever) lists
// nothing; the notice clears when none is left.
func TestReactionsLongerThanTheRunsWindowAreListed(t *testing.T) {
	pool := open(t)
	ctx := context.Background()
	mustExec(t, pool, `INSERT INTO agencies (id, name, created_at) VALUES ('ag-gto', 'GTO', 't'), ('ag-tax', 'Tax', 't')`)
	mustExec(t, pool, `INSERT INTO jobs (name, uid, source, run_type, scope, synced_at, owner_agency, deleted_at) VALUES
		('load', 'u-load', 'git', 'bash', 'hosts', 't', 'ag-gto', NULL),
		('report', 'u-report', 'cronomicon', 'bash', 'hosts', 't', 'ag-gto', NULL),
		('binned', 'u-binned', 'cronomicon', 'bash', 'hosts', 't', 'ag-gto', 't'),
		('tax-job', 'u-tax', 'cronomicon', 'bash', 'hosts', 't', 'ag-tax', NULL)`)
	mustExec(t, pool, `INSERT INTO workflows (name, uid, source, steps, synced_at, owner_agency) VALUES ('nightly', 'u-nightly', 'cronomicon', '[]', 't', 'ag-tax')`)
	reaction := func(ownerSource, ownerName, ownerUID, name string, intervalDays, enabled int) {
		t.Helper()
		mustExec(t, pool, `INSERT INTO reactions (owner_source, owner_kind, owner_name, owner_uid, name,
		                       on_source, on_kind, on_name, on_outcome, min_interval_seconds, enabled)
		                   VALUES (?, 'job', ?, ?, ?, 'git', 'job', 'extract', 'success', ?, ?)`,
			ownerSource, ownerName, ownerUID, name, intervalDays*86400, enabled)
	}
	reaction("git", "load", "u-load", "after-extract", 60, 1)
	reaction("cronomicon", "report", "u-report", "weekly", 45, 1)
	reaction("cronomicon", "report", "u-report", "inside", 30, 1)
	reaction("cronomicon", "report", "u-report", "off", 60, 0)
	reaction("cronomicon", "binned", "u-binned", "gone", 60, 1)
	reaction("cronomicon", "tax-job", "u-tax", "short", 7, 1)
	// A workflow's reaction, and one from before 1020's backfill that records
	// no owner_uid (found by its one live definition of the name).
	mustExec(t, pool, `INSERT INTO reactions (owner_source, owner_kind, owner_name, owner_uid, name,
	                       on_source, on_kind, on_name, on_outcome, min_interval_seconds, enabled)
	                   VALUES ('cronomicon', 'workflow', 'nightly', 'u-nightly', 'wf-slow', 'git', 'job', 'extract', 'success', ?, 1),
	                          ('cronomicon', 'job', 'tax-job', NULL, 'unattributed', 'git', 'job', 'extract', 'success', ?, 1)`,
		50*86400, 40*86400)
	setRuns := func(days int) {
		t.Helper()
		mustExec(t, pool, `INSERT INTO settings (key, value, last_modified_by, last_modified_at)
			VALUES ('auditCompliance', json_object('retentionDays', json_object('runs', ?)), 't', 't')
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, days)
	}
	setRuns(30)

	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatal(err)
	}
	got := openOf(t, pool, notices.KindReactionIntervalUnanchored)
	n, ok := got["ag-gto"]
	if len(got) != 2 || !ok || n.AgencyID != "ag-gto" {
		t.Fatalf("notices: %+v; want GTO's and Tax's", got)
	}
	tax := got["ag-tax"]
	for _, want := range []string{"2 of Tax's reactions", "wf-slow (workflow nightly, 50 days)", "unattributed (job tax-job, 40 days)"} {
		if !strings.Contains(tax.Detail, want) {
			t.Errorf("Tax's detail does not say %q: %s", want, tax.Detail)
		}
	}
	for _, want := range []string{"2 of GTO's reactions", "after-extract (job load, 60 days)", "weekly (job report, 45 days)", "30 days", "Audit & Compliance"} {
		if !strings.Contains(n.Detail, want) {
			t.Errorf("the detail does not say %q: %s", want, n.Detail)
		}
	}
	for _, not := range []string{"inside", "off", "gone", "short"} {
		if strings.Contains(n.Detail, not+" (") {
			t.Errorf("the detail names %s: %s", not, n.Detail)
		}
	}

	// Runs kept forever: nothing is pruned, nothing is listed.
	setRuns(0)
	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if got := openOf(t, pool, notices.KindReactionIntervalUnanchored); len(got) != 0 {
		t.Errorf("with runs kept forever: %+v, want none", got)
	}

	// A lowered window lists again; shortening the intervals clears it.
	setRuns(30)
	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if got := openOf(t, pool, notices.KindReactionIntervalUnanchored); len(got) != 2 {
		t.Fatalf("after lowering the window again: %+v, want GTO's and Tax's", got)
	}
	mustExec(t, pool, `UPDATE reactions SET min_interval_seconds = 86400`)
	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if got := openOf(t, pool, notices.KindReactionIntervalUnanchored); len(got) != 0 {
		t.Errorf("after shortening every interval: %+v, want none", got)
	}
}

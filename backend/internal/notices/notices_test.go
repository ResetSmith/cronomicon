package notices_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/notices"
)

func open(t *testing.T) *sql.DB {
	t.Helper()
	pool, err := db.Open(filepath.Join(t.TempDir(), "n.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := db.Migrate(pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return pool
}

func mustExec(t *testing.T, pool *sql.DB, q string, a ...any) {
	t.Helper()
	if _, err := pool.Exec(q, a...); err != nil {
		t.Fatalf("exec: %v\n%s", err, q)
	}
}

func openOf(t *testing.T, pool *sql.DB, kind string) map[string]notices.Notice {
	t.Helper()
	all, err := notices.ListOpen(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]notices.Notice{}
	for _, n := range all {
		if n.Kind == kind {
			out[n.Subject] = n
		}
	}
	return out
}

// A notice is a condition keyed by (kind, subject): seeing it again is not a
// second notice, a dismissal sticks while the condition stands, and a condition
// that goes away and comes back is a new occurrence nobody has dismissed.
func TestANoticeIsAConditionNotAnEvent(t *testing.T) {
	pool := open(t)
	ctx := context.Background()
	f := notices.Finding{AgencyID: "global", Subject: "secret:s1", Detail: "first wording"}

	for range 3 {
		if err := notices.Upsert(ctx, pool, "k", f); err != nil {
			t.Fatal(err)
		}
	}
	got := openOf(t, pool, "k")
	if len(got) != 1 {
		t.Fatalf("%d notices after three sightings of one condition, want 1", len(got))
	}
	first := got["secret:s1"]

	// A later sighting refreshes what it says and when it was last seen.
	mustExec(t, pool, `UPDATE notices SET first_seen_at = '2026-01-01T00:00:00Z', last_seen_at = '2026-01-01T00:00:00Z' WHERE id = ?`, first.ID)
	f.Detail, f.AgencyID = "second wording", "ag-fin"
	if err := notices.Upsert(ctx, pool, "k", f); err != nil {
		t.Fatal(err)
	}
	n := openOf(t, pool, "k")["secret:s1"]
	if n.ID != first.ID || n.Detail != "second wording" || n.AgencyID != "ag-fin" {
		t.Errorf("after a later sighting: %+v", n)
	}
	if n.FirstSeenAt != "2026-01-01T00:00:00Z" || n.LastSeenAt == "2026-01-01T00:00:00Z" {
		t.Errorf("first/last seen = %s / %s, want first kept and last moved", n.FirstSeenAt, n.LastSeenAt)
	}

	// Dismissed: hidden, and it stays hidden while the condition stands.
	if ok, err := notices.Dismiss(ctx, pool, n.ID, "alice"); err != nil || !ok {
		t.Fatalf("dismiss = %v, %v", ok, err)
	}
	if ok, _ := notices.Dismiss(ctx, pool, n.ID, "bob"); ok {
		t.Error("a second dismissal reported a change")
	}
	if err := notices.Upsert(ctx, pool, "k", f); err != nil {
		t.Fatal(err)
	}
	if len(openOf(t, pool, "k")) != 0 {
		t.Error("a dismissed notice came back while its condition still stood")
	}
	stored, _ := notices.Get(ctx, pool, n.ID)
	if stored == nil || stored.DismissedBy == nil || *stored.DismissedBy != "alice" {
		t.Errorf("dismissal not recorded against the first person: %+v", stored)
	}

	// Resolved, then seen again: a new occurrence, open, with nobody's dismissal.
	if err := notices.Resolve(ctx, pool, "k", "secret:s1"); err != nil {
		t.Fatal(err)
	}
	if err := notices.Upsert(ctx, pool, "k", f); err != nil {
		t.Fatal(err)
	}
	back := openOf(t, pool, "k")["secret:s1"]
	if back.ID != first.ID {
		t.Fatalf("the returning condition is not open again: %+v", openOf(t, pool, "k"))
	}
	if back.FirstSeenAt == "2026-01-01T00:00:00Z" {
		t.Error("the returning condition kept the first occurrence's first-seen time")
	}

	if err := notices.Upsert(ctx, pool, "k", notices.Finding{Subject: "x", Detail: "no agency"}); err == nil {
		t.Error("a notice with no agency was accepted")
	}
}

// Reconcile makes the open notices of a kind equal to what the check found.
func TestReconcileOpensAndResolves(t *testing.T) {
	pool := open(t)
	ctx := context.Background()
	fs := func(subjects ...string) []notices.Finding {
		var out []notices.Finding
		for _, s := range subjects {
			out = append(out, notices.Finding{AgencyID: "global", Subject: s, Detail: s})
		}
		return out
	}
	if err := notices.Reconcile(ctx, pool, "k", fs("a", "b", "c")); err != nil {
		t.Fatal(err)
	}
	// Another kind is not this check's to resolve.
	if err := notices.Reconcile(ctx, pool, "other", fs("a")); err != nil {
		t.Fatal(err)
	}
	if err := notices.Reconcile(ctx, pool, "k", fs("b", "d")); err != nil {
		t.Fatal(err)
	}
	got := openOf(t, pool, "k")
	if len(got) != 2 || got["b"].Subject != "b" || got["d"].Subject != "d" {
		t.Errorf("open after the second pass = %v, want b and d", got)
	}
	if len(openOf(t, pool, "other")) != 1 {
		t.Error("reconciling one kind resolved another's notice")
	}
	if err := notices.Reconcile(ctx, pool, "k", nil); err != nil {
		t.Fatal(err)
	}
	if len(openOf(t, pool, "k")) != 0 {
		t.Error("a check that found nothing left notices open")
	}
}

// The checks, against the conditions they exist for. Each appears when the
// condition does and resolves itself when the condition is put right.
func TestChecksFindAndResolveTheirConditions(t *testing.T) {
	pool := open(t)
	ctx := context.Background()
	const ts = "2026-01-01T00:00:00Z"
	mustExec(t, pool, `INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'Finance', ?), ('ag-tax', 'Tax', ?)`, ts, ts)
	mustExec(t, pool, `INSERT INTO scopes (id, name, source, created_at) VALUES ('sc1', 'prod', 'cronomicon', ?)`, ts)
	mustExec(t, pool, `INSERT INTO runners (id, name, status, registered_at, created_at) VALUES ('r1', 'runner-one', 'online', ?, ?)`, ts, ts)
	// Global's own, an agency's own, and one Global owns that two agencies use.
	mustExec(t, pool, `INSERT INTO secrets (id, key, scope, source, created_at) VALUES ('s-global', 'SHARED', NULL, 'stored', ?)`, ts)
	mustExec(t, pool, `INSERT INTO secrets (id, key, scope, source, created_at, owner_agency) VALUES ('s-fin', 'FIN_ONLY', 'prod', 'stored', ?, 'ag-fin')`, ts)
	mustExec(t, pool, `INSERT INTO secret_agencies VALUES ('s-fin', 'ag-fin')`)
	mustExec(t, pool, `INSERT INTO secrets (id, key, scope, source, created_at) VALUES ('s-both', 'DB_PASSWORD', 'prod', 'stored', ?)`, ts)
	mustExec(t, pool, `INSERT INTO secret_agencies VALUES ('s-both', 'ag-fin'), ('s-both', 'ag-tax')`)
	mustExec(t, pool, `INSERT INTO ssh_credentials (id, label, source, created_at) VALUES ('k-held', 'deploy', 'stored', ?)`, ts)
	mustExec(t, pool, `INSERT INTO ssh_credential_agencies VALUES ('k-held', 'ag-tax')`)

	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	shared := openOf(t, pool, notices.KindSharedOwnership)
	// Since 2.5.1 (SG-16) one for each member agency of a row Global holds:
	// Finance and Tax for the secret, Tax for the key. The two Global-filed
	// findings of those rows are central_holds_work's since 2.5.3 (CA-18),
	// which lists every row the built-in agency holds.
	if len(shared) != 3 {
		t.Fatalf("shared_ownership = %v, want three, for the member agencies", shared)
	}
	for subject, agency := range map[string]string{"secret:s-both@ag-fin": "ag-fin", "secret:s-both@ag-tax": "ag-tax", "ssh-credential:k-held@ag-tax": "ag-tax"} {
		if got := shared[subject]; got.AgencyID != agency {
			t.Errorf("%s is filed under %q, want %q", subject, got.AgencyID, agency)
		}
	}
	held := openOf(t, pool, notices.KindCentralHoldsWork)
	if n := held["central:secret"]; n.AgencyID != "global" || !strings.Contains(n.Detail, "DB_PASSWORD") {
		t.Errorf("central_holds_work's secrets = %+v, want the global administrators' notice naming DB_PASSWORD", n)
	}
	if n := held["central:ssh-credential"]; !strings.Contains(n.Detail, "deploy") {
		t.Errorf("central_holds_work's SSH keys do not name the key: %s", n.Detail)
	}
	if got := openOf(t, pool, notices.KindOrphaned); len(got) != 0 {
		t.Fatalf("orphaned = %v on a healthy database", got)
	}

	// Settle one (make it Global's), and break two rows around the application.
	mustExec(t, pool, `DELETE FROM secret_agencies WHERE secret_id = 's-both'`)
	mustExec(t, pool, `INSERT INTO secret_agencies VALUES ('s-both', 'global')`)
	mustExec(t, pool, `DELETE FROM runner_agencies WHERE runner_id = 'r1'`)
	mustExec(t, pool, `DELETE FROM scope_agencies WHERE scope_id = 'sc1'`)
	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	// The secret's two findings resolve; the key's (Tax's) stays.
	if shared := openOf(t, pool, notices.KindSharedOwnership); len(shared) != 1 || shared["ssh-credential:k-held@ag-tax"].Subject == "" {
		t.Errorf("shared_ownership after settling the secret = %v, want only the key's", shared)
	}
	orphans := openOf(t, pool, notices.KindOrphaned)
	if len(orphans) != 2 || !strings.Contains(orphans["runner:r1"].Detail, "runner-one") || !strings.Contains(orphans["scope:sc1"].Detail, "prod") {
		t.Fatalf("orphaned = %v, want the runner and the scope by name", orphans)
	}

	// Re-home them; the notices go by themselves.
	mustExec(t, pool, `INSERT INTO runner_agencies VALUES ('r1', 'ag-fin')`)
	mustExec(t, pool, `INSERT INTO scope_agencies VALUES ('sc1', 'global')`)
	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	if got := openOf(t, pool, notices.KindOrphaned); len(got) != 0 {
		t.Errorf("orphaned after re-homing = %v", got)
	}
}

// The rename notice is the migration's. The check only ends it: when the
// agency has a name of its own again, or is gone.
func TestTheRenameNoticeResolvesWhenTheAgencyIsNamed(t *testing.T) {
	pool := open(t)
	ctx := context.Background()
	mustExec(t, pool, `INSERT INTO agencies (id, name, created_at) VALUES ('ag-old', 'GLOBAL (renamed)', 't'), ('ag-gone', 'x', 't')`)
	for _, id := range []string{"ag-old", "ag-gone-already"} {
		if err := notices.Upsert(ctx, pool, notices.KindAgencyRenamed, notices.Finding{AgencyID: "global", Subject: id, Detail: "renamed"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatal(err)
	}
	got := openOf(t, pool, notices.KindAgencyRenamed)
	if len(got) != 1 || got["ag-old"].Subject == "" {
		t.Fatalf("open = %v, want the still-renamed agency and not the one that is gone", got)
	}
	mustExec(t, pool, `UPDATE agencies SET name = 'Shared Services' WHERE id = 'ag-old'`)
	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if got := openOf(t, pool, notices.KindAgencyRenamed); len(got) != 0 {
		t.Errorf("open after the agency was given its own name = %v", got)
	}
}

// Opening the inbox runs the checks, but not once per reader.
func TestRefresherRunsAtMostOncePerInterval(t *testing.T) {
	pool := open(t)
	ctx := context.Background()
	mustExec(t, pool, `INSERT INTO runners (id, name, status, registered_at, created_at) VALUES ('r1', 'one', 'online', 't', 't')`)
	r := &notices.Refresher{Interval: time.Hour}
	if err := r.Refresh(ctx, pool); err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, `DELETE FROM runner_agencies WHERE runner_id = 'r1'`)
	if err := r.Refresh(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if got := openOf(t, pool, notices.KindOrphaned); len(got) != 0 {
		t.Fatalf("a second refresh inside the interval ran the checks again: %v", got)
	}
	r.Interval = 0
	// A cancelled request must not leave the list half-built for the next reader.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := r.Refresh(cancelled, pool); err != nil {
		t.Fatalf("refresh on a cancelled request: %v", err)
	}
	if got := openOf(t, pool, notices.KindOrphaned); len(got) != 1 {
		t.Fatalf("orphaned after a refresh past the interval = %v, want the runner", got)
	}
}

// The checks of other packages (the assignments' update check, 2.5.0 C10.3)
// run with the inbox's own, once per interval, and their failure is reported.
func TestRefresherRunsTheExtraChecks(t *testing.T) {
	pool := open(t)
	ran := 0
	r := &notices.Refresher{Interval: time.Hour, Extra: []func(context.Context) error{
		func(context.Context) error { ran++; return nil },
		func(context.Context) error { return errors.New("the extra check failed") },
	}}
	err := r.Refresh(context.Background(), pool)
	if ran != 1 || err == nil || !strings.Contains(err.Error(), "the extra check failed") {
		t.Fatalf("ran %d, err %v", ran, err)
	}
	_ = r.Refresh(context.Background(), pool)
	if ran != 1 {
		t.Errorf("an extra check ran again inside the interval")
	}
}

// The conditions Phase G2 can find in an installation that predates it: a scope
// in two agencies, a job aimed at a host that is not its scope's, and a record
// that names a key its owner may not use. Each goes to the agency that can
// settle it and resolves itself when that is done.
func TestG2ChecksFindAndResolveTheirConditions(t *testing.T) {
	pool := open(t)
	ctx := context.Background()
	const ts = "2026-01-01T00:00:00Z"
	mustExec(t, pool, `INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'Finance', ?), ('ag-tax', 'Tax', ?)`, ts, ts)
	mustExec(t, pool, `INSERT INTO scopes (id, name, source, created_at) VALUES ('sc-fin', 'fin-prod', 'cronomicon', ?), ('sc-two', 'legacy', 'cronomicon', ?)`, ts, ts)
	mustExec(t, pool, `INSERT INTO scope_agencies VALUES ('sc-fin', 'ag-fin'), ('sc-two', 'ag-fin'), ('sc-two', 'ag-tax')`)
	mustExec(t, pool, `INSERT INTO scope_hosts (scope_id, host) VALUES ('sc-fin', 'web01'), ('sc-two', 'web01')`)
	job := func(uid, name, scope, host string) {
		mustExec(t, pool, `INSERT INTO jobs (uid, name, source, run_type, scope, target_host, concurrency_policy, enabled, synced_at)
		                   VALUES (?, ?, 'git', 'bash', NULLIF(?, ''), NULLIF(?, ''), 'Allow', 1, 't')`, uid, name, scope, host)
	}
	job("u-ok", "inside", "fin-prod", "web01")
	job("u-out", "outside", "fin-prod", "db99")
	job("u-two", "outside-legacy", "legacy", "db99")
	job("u-none", "unscoped", "", "db99")            // no scope: no membership to ask about
	job("u-ghost", "ghost-scope", "no-such", "db99") // a scope the catalog does not hold: the same
	job("u-all", "whole-scope", "fin-prod", "")
	// 2.6.3: target groups. fin-prod's inventory holds the group web and not
	// retired; a scope that lists no groups has no membership to be outside of.
	mustExec(t, pool, `INSERT INTO scope_groups (scope_id, name) VALUES ('sc-fin', 'web')`)
	mustExec(t, pool, `UPDATE jobs SET target_host = NULL, target_groups = '["web"]' WHERE uid = 'u-all'`)
	mustExec(t, pool, `INSERT INTO jobs (uid, name, source, run_type, scope, target_groups, concurrency_policy, enabled, synced_at)
	                   VALUES ('u-grp', 'group-gone', 'cronomicon', 'bash', 'fin-prod', '["web","retired"]', 'Allow', 1, 't'),
	                          ('u-grp-none', 'group-unlisted', 'git', 'bash', 'legacy', '["anything"]', 'Allow', 1, 't')`)
	mustExec(t, pool, `INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES ('k-fin', 'fin_key', 'stored', ?, 'ag-fin'), ('k-glob', 'shared_key', 'stored', ?, 'global')`, ts, ts)
	mustExec(t, pool, `INSERT INTO ssh_credential_agencies VALUES ('k-fin', 'ag-fin')`)
	// Finance's key, shared into Tax by membership: still Finance's (§0a, IN-6;
	// the review of I1 found a Tax record naming it was not listed).
	mustExec(t, pool, `INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES ('k-lent', 'lent_key', 'stored', ?, 'ag-fin')`, ts)
	mustExec(t, pool, `INSERT INTO ssh_credential_agencies VALUES ('k-lent', 'ag-fin'), ('k-lent', 'ag-tax')`)
	mustExec(t, pool, `INSERT INTO ssh_hosts (id, source, hostname, port, created_at, auth_credential_id, owner_agency) VALUES
	                   ('h-bad', 'cronomicon', 'legacy01', 22, ?, 'k-fin', 'global'),
	                   ('h-ok1', 'cronomicon', 'fin01', 22, ?, 'k-fin', 'ag-fin'),
	                   ('h-ok2', 'cronomicon', 'tax01', 22, ?, 'k-glob', 'ag-tax'),
	                   ('h-lent', 'cronomicon', 'tax02', 22, ?, 'k-lent', 'ag-tax')`, ts, ts, ts, ts)
	// An imported record's key is its scope's business (checked at write and at
	// connect against the scope's agencies), not this check's.
	mustExec(t, pool, `INSERT INTO ssh_hosts (id, source, scope_id, hostname, port, created_at, auth_credential_id) VALUES ('h-imp', 'cronomicon', 'sc-fin', 'web01', 22, ?, 'k-fin')`, ts)
	// A bastion's notice from before 2.6.0 removed bastions: nothing finds it
	// now, so the check's next pass resolves it (1880 relies on that).
	mustExec(t, pool, `INSERT INTO notices (id, kind, agency_id, subject, detail, first_seen_at, last_seen_at)
	                   VALUES ('n-old', 'record_key_outside_owner', 'ag-tax', 'bastion:b-old', 'd', 't', 't')`)

	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	several := openOf(t, pool, notices.KindScopeSeveralAgencies)
	if len(several) != 1 || several["sc-two"].AgencyID != "global" || !strings.Contains(several["sc-two"].Detail, "Finance, Tax") {
		t.Errorf("scope_several_agencies = %v, want the legacy scope, under Global, naming both agencies", several)
	}
	groups := openOf(t, pool, notices.KindTargetGroupOutsideScope)
	if len(groups) != 1 {
		t.Fatalf("target_group_outside_scope = %v, want the one job whose group the inventory lacks", groups)
	}
	if n := groups["u-grp"]; n.AgencyID != "ag-fin" || !strings.Contains(n.Detail, "retired") || strings.Contains(n.Detail, "web,") ||
		!strings.Contains(n.Detail, "fin-prod") || !strings.Contains(n.Detail, "edit the job") {
		t.Errorf("the notice for the job with a missing group = %+v, want it under Finance, naming only the missing group and the scope", n)
	}
	targets := openOf(t, pool, notices.KindTargetHostOutsideScope)
	if len(targets) != 2 {
		t.Fatalf("target_host_outside_scope = %v, want the two jobs aimed outside their scope", targets)
	}
	if n := targets["u-out"]; n.AgencyID != "ag-fin" || !strings.Contains(n.Detail, "db99") || !strings.Contains(n.Detail, "fin-prod") || !strings.Contains(n.Detail, "Git") {
		t.Errorf("the notice for Finance's job = %+v, want it filed under Finance, naming the host, the scope and where to fix a Git job", n)
	}
	if n := targets["u-two"]; n.AgencyID != "global" {
		t.Errorf("a job in a scope of several agencies is filed under %q, want global", n.AgencyID)
	}
	keys := openOf(t, pool, notices.KindRecordKeyOutsideOwner)
	// And, since §0a (IN-6), Tax's record that names Global's key: Global's key
	// is not Tax's to use (until then it was).
	if len(keys) != 3 {
		t.Fatalf("record_key_outside_owner = %v, want the Global record that names Finance's key, Tax's record that names Global's, and Tax's that names the key Finance shares with it", keys)
	}
	if n, ok := keys["ssh-host:h-lent"]; !ok || n.AgencyID != "ag-tax" || !strings.Contains(n.Detail, "lent_key") {
		t.Errorf("Tax's record naming Finance's shared key: %+v", n)
	}
	if n, ok := keys["ssh-host:h-ok2"]; !ok || n.AgencyID != "ag-tax" || !strings.Contains(n.Detail, "shared_key") {
		t.Errorf("Tax's record naming Global's key: %+v", n)
	}
	if n := keys["ssh-host:h-bad"]; n.AgencyID != "global" || !strings.Contains(n.Detail, "legacy01") || !strings.Contains(n.Detail, "fin_key") {
		t.Errorf("the host record's notice = %+v", n)
	}
	if _, ok := keys["bastion:b-old"]; ok {
		t.Errorf("a bastion's notice from before 2.6.0 is still open")
	}

	// Settle each: the scope's agency is set, one job's host joins the scope and
	// the other job is re-aimed, the record goes to the agency whose key it
	// names, and Tax's records are given a key of Tax's own (since §0a).
	mustExec(t, pool, `DELETE FROM scope_agencies WHERE scope_id = 'sc-two' AND agency_id = 'ag-tax'`)
	mustExec(t, pool, `INSERT INTO scope_hosts (scope_id, host) VALUES ('sc-fin', 'db99')`)
	mustExec(t, pool, `UPDATE jobs SET target_host = 'web01' WHERE uid = 'u-two'`)
	mustExec(t, pool, `UPDATE ssh_hosts SET owner_agency = 'ag-fin' WHERE id = 'h-bad'`)
	mustExec(t, pool, `INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES ('k-tax', 'tax_key', 'stored', 't', 'ag-tax')`)
	mustExec(t, pool, `INSERT OR IGNORE INTO ssh_credential_agencies (credential_id, agency_id) VALUES ('k-tax', 'ag-tax')`)
	mustExec(t, pool, `UPDATE ssh_hosts SET auth_credential_id = 'k-tax' WHERE id IN ('h-ok2', 'h-lent')`)
	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	for _, kind := range []string{notices.KindScopeSeveralAgencies, notices.KindTargetHostOutsideScope, notices.KindRecordKeyOutsideOwner} {
		if got := openOf(t, pool, kind); len(got) != 0 {
			t.Errorf("%s after everything was settled = %v", kind, got)
		}
	}
}

// TestLeftoverExecutorKeyIsOneNoticePerAgency: `executor` is ignored since
// 2.3.0 (LR-48). A Git job that still stores one is listed in a notice for the
// agency whose scope it runs in — Global for a job with no scope, a scope the
// catalog does not hold, or a scope in several agencies — because nobody reads
// a sync log. Only Git jobs count (a composed job cannot be edited to carry
// one any more, and its stored value is history), a binned job does not, and
// the notice goes when the next sync stores no executor.
func TestLeftoverExecutorKeyIsOneNoticePerAgency(t *testing.T) {
	pool := open(t)
	ctx := context.Background()
	const ts = "2026-01-01T00:00:00Z"
	mustExec(t, pool, `INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'Finance', ?), ('ag-tax', 'Tax', ?)`, ts, ts)
	mustExec(t, pool, `INSERT INTO scopes (id, name, source, created_at) VALUES ('sc-fin', 'fin-prod', 'cronomicon', ?), ('sc-two', 'legacy', 'cronomicon', ?)`, ts, ts)
	mustExec(t, pool, `INSERT INTO scope_agencies VALUES ('sc-fin', 'ag-fin'), ('sc-two', 'ag-fin'), ('sc-two', 'ag-tax')`)
	job := func(uid, name, source, scope, executor string, deleted bool) {
		mustExec(t, pool, `INSERT INTO jobs (uid, name, source, run_type, scope, executor, concurrency_policy, enabled, synced_at, deleted_at)
		                   VALUES (?, ?, ?, 'bash', NULLIF(?, ''), NULLIF(?, ''), 'Allow', 1, 't', ?)`,
			uid, name, source, scope, executor, map[bool]any{true: ts, false: nil}[deleted])
	}
	job("u1", "fin-ssh", "git", "fin-prod", "ssh", false)
	job("u2", "fin-runner", "git", "fin-prod", "runner", false)
	job("u3", "fin-plain", "git", "fin-prod", "", false)
	job("u4", "fin-composed", "cronomicon", "fin-prod", "ssh", false)
	job("u5", "fin-binned", "git", "fin-prod", "ssh", true)
	job("u6", "no-scope", "git", "", "ssh", false)
	job("u7", "shared-scope", "git", "legacy", "ssh", false)
	job("u8", "ghost-scope", "git", "no-such", "runner", false)

	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	got := openOf(t, pool, notices.KindLeftoverExecutorKey)
	if len(got) != 2 {
		t.Fatalf("leftover_executor_key = %v, want one for Finance and one for Global", got)
	}
	fin := got["ag-fin"]
	if fin.AgencyID != "ag-fin" || !strings.Contains(fin.Detail, "2 of Finance's jobs") ||
		!strings.Contains(fin.Detail, "fin-runner (runner), fin-ssh (ssh)") {
		t.Errorf("Finance's notice = %+v, want its two Git jobs, by name and stored value", fin)
	}
	for _, absent := range []string{"fin-plain", "fin-composed", "fin-binned"} {
		if strings.Contains(fin.Detail, absent) {
			t.Errorf("Finance's notice names %s, which declares nothing a sync will store again: %s", absent, fin.Detail)
		}
	}
	glob := got["global"]
	if glob.AgencyID != "global" || !strings.Contains(glob.Detail, "3 jobs in Git that belong to no single agency") {
		t.Errorf("Global's notice = %+v, want the three jobs no single agency answers for, said that way", glob)
	}
	for _, name := range []string{"no-scope", "shared-scope", "ghost-scope"} {
		if !strings.Contains(glob.Detail, name) {
			t.Errorf("Global's notice does not name %s: %s", name, glob.Detail)
		}
	}

	// A long list names five and counts the rest; one job is said in the
	// singular.
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		job("x-"+n, "fin-extra-"+n, "git", "fin-prod", "ssh", false)
	}
	mustExec(t, pool, `UPDATE jobs SET executor = NULL WHERE uid IN ('u6', 'u7')`)
	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	got = openOf(t, pool, notices.KindLeftoverExecutorKey)
	if d := got["ag-fin"].Detail; !strings.Contains(d, "7 of Finance's jobs") || !strings.Contains(d, ", and 2 more") ||
		strings.Count(d, " (ssh)")+strings.Count(d, " (runner)") != 5 {
		t.Errorf("a list of seven = %q, want five named and two counted", d)
	}
	if d := got["global"].Detail; !strings.HasPrefix(d, "One job in Git that belongs to no single agency still declares an executor: ghost-scope (runner).") {
		t.Errorf("a list of one = %q, want the singular", d)
	}

	// The line is removed in Git and the next sync stores no executor.
	mustExec(t, pool, `UPDATE jobs SET executor = NULL WHERE scope = 'fin-prod'`)
	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	got = openOf(t, pool, notices.KindLeftoverExecutorKey)
	if _, still := got["ag-fin"]; still || len(got) != 1 {
		t.Errorf("after Finance's jobs were cleaned up, open notices = %v, want only Global's", got)
	}
}

package settings

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/execspec"
)

// runnerKeysFixture: two agencies, a key of each, two runners of ag-one and
// one of ag-two. Keys inserted raw are unrestricted, as every key from before
// 2.5.7 is (migration 1740's default).
func runnerKeysFixture(t *testing.T) *sql.DB {
	t.Helper()
	database := newTestDB(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := database.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	ts := "2026-11-30T00:00:00Z"
	exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-one', 'One', ?), ('ag-two', 'Two', ?)`, ts, ts)
	exec(`INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES ('k-one', 'deploy', 'stored', ?, 'ag-one')`, ts)
	exec(`INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES ('k-two', 'other', 'stored', ?, 'ag-two')`, ts)
	exec(`INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES ('k-admin', 'shared', 'stored', ?, 'global')`, ts)
	exec(`INSERT INTO runners (id, name, status, registered_at, created_at, owner_agency) VALUES
	        ('rn-a', 'one-a', 'online', ?, ?, 'ag-one'),
	        ('rn-b', 'one-b', 'online', ?, ?, 'ag-one'),
	        ('rn-t', 'two-a', 'online', ?, ?, 'ag-two')`, ts, ts, ts, ts, ts, ts)
	return database
}

func assigned(t *testing.T, database *sql.DB, key string) map[string]string {
	t.Helper()
	rows, err := database.Query(`SELECT runner_id, granted_at FROM runner_keys WHERE credential_id = ?`, key)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, at string
		if err := rows.Scan(&id, &at); err != nil {
			t.Fatal(err)
		}
		out[id] = at
	}
	return out
}

func mayHold(t *testing.T, database *sql.DB, runner, key string) bool {
	t.Helper()
	ok, err := execspec.RunnerMayHoldKey(context.Background(), database, runner, key)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// TestSetKeyRunnersRestrictsAndKeepsWhatStays: RK-1, RK-2. The first runner
// named restricts the key; a second write keeps the row that stays as it was
// granted; an empty list closes a restricted key to everyone and never
// reopens it.
func TestSetKeyRunnersRestrictsAndKeepsWhatStays(t *testing.T) {
	ctx := context.Background()
	database := runnerKeysFixture(t)

	// Before: unrestricted, every runner of its agency may hold it.
	if !mayHold(t, database, "rn-a", "k-one") || !mayHold(t, database, "rn-b", "k-one") {
		t.Fatal("an unrestricted key must reach every runner of its agency")
	}
	// An empty list on an unrestricted key changes nothing (closing it is a revoke, RK-14).
	ch, err := SetKeyRunners(ctx, database, "k-one", []string{}, "alice")
	if err != nil || ch.Restricted {
		t.Fatalf("empty list on an unrestricted key: %+v %v, want unrestricted, no error", ch, err)
	}

	ch, err = SetKeyRunners(ctx, database, "k-one", []string{"rn-a", " rn-a ", ""}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if !ch.Restricted || len(ch.Added) != 1 || ch.Added[0] != "rn-a" {
		t.Fatalf("first assignment: %+v, want restricted, added [rn-a]", ch)
	}
	if !mayHold(t, database, "rn-a", "k-one") || mayHold(t, database, "rn-b", "k-one") {
		t.Fatal("a restricted key must reach its assigned runner only")
	}
	first := assigned(t, database, "k-one")["rn-a"]
	if _, err := database.Exec(`UPDATE runner_keys SET granted_at = 'kept' WHERE runner_id = 'rn-a'`); err != nil {
		t.Fatal(err)
	}
	ch, err = SetKeyRunners(ctx, database, "k-one", []string{"rn-a", "rn-b"}, "bob")
	if err != nil || len(ch.Added) != 1 || ch.Added[0] != "rn-b" || len(ch.Removed) != 0 {
		t.Fatalf("second write: %+v %v, want added [rn-b]", ch, err)
	}
	if got := assigned(t, database, "k-one")["rn-a"]; got != "kept" {
		t.Fatalf("a row that stays was rewritten: granted_at %q (was %q)", got, first)
	}

	// Removing the last assignment closes the key; it does not reopen it.
	ch, err = SetKeyRunners(ctx, database, "k-one", []string{}, "alice")
	if err != nil || !ch.Restricted || len(ch.Removed) != 2 {
		t.Fatalf("empty list on a restricted key: %+v %v", ch, err)
	}
	if mayHold(t, database, "rn-a", "k-one") || mayHold(t, database, "rn-b", "k-one") {
		t.Fatal("a restricted key with no assignment must reach nobody")
	}

	var n int
	if err := database.QueryRow(`SELECT COUNT(*) FROM change_log WHERE category = 'SSH Keys' AND action = 'runners assigned' AND agency_id = 'ag-one'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("change log rows under the key's agency = %d, want 3 (the no-op writes none)", n)
	}
}

// TestSetKeyRunnersRefusesAnotherAgencysRunner: RK-3. Another agency's runner
// and a runner that does not exist get the same refusal, and nothing is
// written; a key the administration holds is assigned by nobody.
func TestSetKeyRunnersRefusesAnotherAgencysRunner(t *testing.T) {
	ctx := context.Background()
	database := runnerKeysFixture(t)
	for _, ids := range [][]string{{"rn-t"}, {"rn-nope"}, {"rn-a", "rn-t"}} {
		if _, err := SetKeyRunners(ctx, database, "k-one", ids, "alice"); !errors.Is(err, ErrRunnerNotAssignable) {
			t.Errorf("%v: err = %v, want ErrRunnerNotAssignable", ids, err)
		}
	}
	if len(assigned(t, database, "k-one")) != 0 || !mayHold(t, database, "rn-b", "k-one") {
		t.Fatal("a refused write must leave the key as it was (unrestricted, no rows)")
	}
	if _, err := SetKeyRunners(ctx, database, "k-admin", []string{}, "alice"); !errors.Is(err, ErrKeyHeldByAdministration) {
		t.Errorf("administration's key: err = %v, want ErrKeyHeldByAdministration", err)
	}
	if _, err := SetKeyRunners(ctx, database, "k-gone", []string{}, "alice"); !errors.Is(err, ErrKeyNotFound) {
		t.Errorf("missing key: err = %v, want ErrKeyNotFound", err)
	}
}

// TestAssignmentsGoWithAMoveOfKeyOrRunner: RK-3. A key moved to another
// agency and a runner whose owner changes lose their assignments; the key
// stays restricted. A runner that is deleted keeps its row (RK-1), shown gone,
// and the key stays closed to everyone else.
func TestAssignmentsGoWithAMoveOfKeyOrRunner(t *testing.T) {
	ctx := context.Background()
	database := runnerKeysFixture(t)
	if _, err := SetKeyRunners(ctx, database, "k-one", []string{"rn-a", "rn-b"}, "alice"); err != nil {
		t.Fatal(err)
	}

	// A runner's owner changes: its rows go.
	if _, err := database.Exec(`UPDATE runners SET owner_agency = 'ag-two' WHERE id = 'rn-b'`); err != nil {
		t.Fatal(err)
	}
	if got := assigned(t, database, "k-one"); len(got) != 1 || got["rn-a"] == "" {
		t.Fatalf("after rn-b changed owner: %v, want rn-a only", got)
	}

	// The runner is deleted: its row stays, gone.
	if _, err := database.Exec(`DELETE FROM runners WHERE id = 'rn-a'`); err != nil {
		t.Fatal(err)
	}
	restricted, list, err := KeyRunners(ctx, database, "k-one")
	if err != nil || !restricted || len(list) != 1 || !list[0].Gone || list[0].RunnerName != "one-a" {
		t.Fatalf("after rn-a was deleted: %v %+v %v, want its row kept, gone, named one-a", restricted, list, err)
	}

	// The key moves to another agency: every row goes, and it stays restricted.
	if err := SetAgencyMembership(ctx, database, MemberSSHCredential,
		[]AgencyMembership{{ID: "k-one", AgencyIDs: []string{"ag-two"}}}, "alice"); err != nil {
		t.Fatal(err)
	}
	restricted, list, err = KeyRunners(ctx, database, "k-one")
	if err != nil || !restricted || len(list) != 0 {
		t.Fatalf("after the key moved: %v %+v %v, want restricted, no rows", restricted, list, err)
	}
	if mayHold(t, database, "rn-t", "k-one") {
		t.Fatal("a moved restricted key must not reopen to its new agency's runners")
	}
}

// TestDeletingAKeyDropsItsAssignments: the one foreign key runner_keys has.
func TestDeletingAKeyDropsItsAssignments(t *testing.T) {
	ctx := context.Background()
	database := runnerKeysFixture(t)
	if _, err := SetKeyRunners(ctx, database, "k-one", []string{"rn-a"}, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`DELETE FROM ssh_credentials WHERE id = 'k-one'`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := database.QueryRow(`SELECT COUNT(*) FROM runner_keys`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("runner_keys after the key's delete: %d (%v), want 0", n, err)
	}
}

// TestTheLocalRunnerIsAssignableWhileItIsTheAgencys: RK-3. The local runner
// (kind 'server') may be assigned a key while it is the key's agency's (2.5.3
// CA3), and not while it is unassigned (the built-in agency's).
func TestTheLocalRunnerIsAssignableWhileItIsTheAgencys(t *testing.T) {
	ctx := context.Background()
	database := runnerKeysFixture(t)
	localID, _, err := EnsureLocalRunner(ctx, database, true, 4)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SetKeyRunners(ctx, database, "k-one", []string{localID}, "alice"); !errors.Is(err, ErrRunnerNotAssignable) {
		t.Fatalf("unassigned local runner: err = %v, want ErrRunnerNotAssignable", err)
	}
	if _, err := database.Exec(`UPDATE runners SET owner_agency = 'ag-one' WHERE id = ?`, localID); err != nil {
		t.Fatal(err)
	}
	if _, err := SetKeyRunners(ctx, database, "k-one", []string{localID}, "alice"); err != nil {
		t.Fatalf("the agency's local runner: %v", err)
	}
	if !mayHold(t, database, localID, "k-one") || mayHold(t, database, "rn-a", "k-one") {
		t.Fatal("the key must reach the local runner and no agent")
	}
}

// TestAKeysRunnersCarryTheirLastUseAndTest: 2.5.7 RK-19, the key's page. Each
// assignment says the last run on that runner that was handed the key and the
// last connection test of it there; a connection test's own use is not a run.
func TestAKeysRunnersCarryTheirLastUseAndTest(t *testing.T) {
	database := runnerKeysFixture(t)
	ctx := context.Background()
	if _, err := SetKeyRunners(ctx, database, "k-one", []string{"rn-a", "rn-b"}, "ops"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO secret_uses (at, trace_id, kind, row_id, owner_agency, via, ref_name, runner_id) VALUES
		   ('2026-12-01T00:00:00Z', 'run-old', 'key', 'k-one', 'ag-one', 'binding', 'deploy', 'rn-a'),
		   ('2026-12-02T00:00:00Z', 'run-new', 'key', 'k-one', 'ag-one', 'binding', 'deploy', 'rn-a'),
		   ('2026-12-03T00:00:00Z', 'test:t1', 'key', 'k-one', 'ag-one', 'test', 'deploy', 'rn-a')`,
		`INSERT INTO runner_tests (id, runner_id, runner_name, owner_agency, credential_id, credential_label, host, status, requested_by, requested_at)
		   VALUES ('t1', 'rn-a', 'one-a', 'ag-one', 'k-one', 'deploy', 'web01', 'auth_refused', 'ops', '2026-12-03T00:00:00Z')`,
	} {
		if _, err := database.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	_, list, err := KeyRunners(ctx, database, "k-one")
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]KeyRunner{}
	for _, k := range list {
		by[k.RunnerID] = k
	}
	if a := by["rn-a"]; a.LastTraceID != "run-new" || a.LastUsedAt != "2026-12-02T00:00:00Z" || a.LastTestStatus != "auth_refused" {
		t.Errorf("rn-a: %+v", a)
	}
	if b := by["rn-b"]; b.LastUsedAt != "" || b.LastTestStatus != "" {
		t.Errorf("rn-b, never used: %+v", b)
	}
}

// TestAGoneRunnersAssignmentIsKeptByAListThatNamesIt: RK-1, RK-15. A runner
// that is deleted leaves its row, which Restore placement hands on. A list that
// keeps it (the screen sends every assignment it shows ticked) is not refused
// for naming a runner that no longer exists; a list that leaves it out removes
// it; and a gone runner is never ADDED, by its id or another's.
func TestAGoneRunnersAssignmentIsKeptByAListThatNamesIt(t *testing.T) {
	ctx := context.Background()
	database := runnerKeysFixture(t)
	if _, err := SetKeyRunners(ctx, database, "k-one", []string{"rn-a", "rn-b"}, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`DELETE FROM runners WHERE id = 'rn-a'`); err != nil {
		t.Fatal(err)
	}
	// Adding a runner while keeping the gone one: accepted, and the row stays.
	if _, err := SetKeyRunners(ctx, database, "k-one", []string{"rn-a", "rn-b", "rn-b"}, "bob"); err != nil {
		t.Fatalf("keeping a gone runner's row: %v", err)
	}
	if got := assigned(t, database, "k-one"); len(got) != 2 || got["rn-a"] == "" {
		t.Fatalf("assignments = %v, want rn-a kept beside rn-b", got)
	}
	// A gone id this key never had is still refused.
	if _, err := SetKeyRunners(ctx, database, "k-one", []string{"rn-a", "rn-b", "rn-nope"}, "bob"); !errors.Is(err, ErrRunnerNotAssignable) {
		t.Errorf("an unknown runner added: err = %v, want ErrRunnerNotAssignable", err)
	}
	// Left out, it goes.
	if _, err := SetKeyRunners(ctx, database, "k-one", []string{"rn-b"}, "bob"); err != nil {
		t.Fatal(err)
	}
	if got := assigned(t, database, "k-one"); len(got) != 1 || got["rn-b"] == "" {
		t.Fatalf("assignments = %v, want rn-b only", got)
	}
}

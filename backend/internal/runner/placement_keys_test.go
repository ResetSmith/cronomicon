package runner

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/settings"
)

// seedKeysOn assigns a key of Carson's and one of Reno's to the runner id.
func seedKeysOn(t *testing.T, svc *Service, runnerID string) {
	t.Helper()
	for _, k := range [][3]string{{"k-carson", "carson_key", "ag-carson"}, {"k-reno", "reno_key", "ag-reno"}} {
		mustExec(t, svc, `INSERT OR IGNORE INTO ssh_credentials (id, label, source, created_at, owner_agency, runner_restricted) VALUES (?, ?, 'stored', 't', ?, 1)`, k[0], k[1], k[2])
		mustExec(t, svc, `INSERT INTO runner_keys (credential_id, runner_id, runner_name, granted_at) VALUES (?, ?, 'x', 't')`, k[0], runnerID)
	}
}

func keysOn(t *testing.T, svc *Service, runnerID string) []string {
	t.Helper()
	rows, err := svc.db.Query(`SELECT credential_id FROM runner_keys WHERE runner_id = ? ORDER BY credential_id`, runnerID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		out = append(out, id)
	}
	return out
}

// TestARestoreCarriesTheAgencysKeyAssignments: 2.5.7 RK-15. A re-enrolled
// agent's offer lists the keys of its own agency still assigned to its
// previous id, and accepting moves those assignments (each with its change-log
// row) and no other agency's.
func TestARestoreCarriesTheAgencysKeyAssignments(t *testing.T) {
	svc := newTestService(t)
	seedPlacedRunner(t, svc, "old", "ansible-rh8")
	seedKeysOn(t, svc, "old")
	svc.deregisterRunner(context.Background(), "old", "ansible-rh8")
	reRegister(t, svc, "new", "ansible-rh8", "10.142.11.7")

	got, err := suggestionsFor(context.Background(), svc.db)
	if err != nil {
		t.Fatal(err)
	}
	if s := got["new"]; s == nil || !slices.Equal(s.Keys, []string{"carson_key"}) {
		t.Fatalf("offer: %+v, want Carson's key only", got["new"])
	}
	if err := svc.ApplyPlacement(context.Background(), "new", historyID(t, svc, "old"), "ops@example"); err != nil {
		t.Fatal(err)
	}
	if got := keysOn(t, svc, "new"); !slices.Equal(got, []string{"k-carson"}) {
		t.Errorf("keys on the new id: %v", got)
	}
	if got := keysOn(t, svc, "old"); !slices.Equal(got, []string{"k-reno"}) {
		t.Errorf("left on the old id: %v, want Reno's", got)
	}
	var n int
	_ = svc.db.QueryRow(`SELECT COUNT(*) FROM change_log WHERE category = 'SSH Keys' AND action = 'runners assigned' AND details LIKE 'id=k-carson %placement restored%'`).Scan(&n)
	if n != 1 {
		t.Errorf("change-log rows for the moved assignment = %d, want 1", n)
	}
}

// TestARunnerThatHeldOnlyKeysIsOfferedAndReplaced: RK-15's keys-only case.
// With no scope binding to restore, the assignments alone make an offer, and
// "Replace this runner" hands them over (it refused a runner with no binding).
func TestARunnerThatHeldOnlyKeysIsOfferedAndReplaced(t *testing.T) {
	svc := newTestService(t)
	seedPlacedRunner(t, svc, "old", "ansible-rh8")
	mustExec(t, svc, `DELETE FROM scope_runners`)
	seedKeysOn(t, svc, "old")
	svc.deregisterRunner(context.Background(), "old", "ansible-rh8")
	reRegister(t, svc, "new", "ansible-rh8", "10.142.11.7")
	got, _ := suggestionsFor(context.Background(), svc.db)
	if s := got["new"]; s == nil || len(s.Scopes) != 0 || !slices.Equal(s.Keys, []string{"carson_key"}) {
		t.Fatalf("offer: %+v", got["new"])
	}
	// Dismissing it is refused: Reno's assignment is on the same snapshot.
	if err := svc.DismissPlacement(context.Background(), "new", historyID(t, svc, "old"), "ops@example"); !errors.Is(err, ErrPlacementShared) {
		t.Errorf("dismiss: %v, want ErrPlacementShared", err)
	}

	// Replace: the same runner replaced by hand instead.
	reRegister(t, svc, "newer", "ansible-rh8-2", "10.142.11.8")
	scopes, err := settings.ReplaceScopeRunner(context.Background(), svc.db, "old", "newer", "ops@example")
	if err != nil {
		t.Fatalf("replace a runner that held only keys: %v", err)
	}
	if len(scopes) != 0 || !slices.Equal(keysOn(t, svc, "newer"), []string{"k-carson"}) || !slices.Equal(keysOn(t, svc, "old"), []string{"k-reno"}) {
		t.Errorf("replace: scopes %v, keys on newer %v, on old %v", scopes, keysOn(t, svc, "newer"), keysOn(t, svc, "old"))
	}
	if _, err := settings.ReplaceScopeRunner(context.Background(), svc.db, "old", "newer", "ops@example"); !errors.Is(err, settings.ErrNoBindings) {
		t.Errorf("nothing of Carson's left: %v, want ErrNoBindings", err)
	}
}

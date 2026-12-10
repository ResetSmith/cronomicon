package runner

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/settings"
)

func grantsOn(t *testing.T, svc *Service, runnerID string) []string {
	t.Helper()
	rows, err := svc.db.Query(`SELECT principal || '@' || agency_id FROM runner_cert_grants WHERE runner_id = ? ORDER BY 1`, runnerID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		out = append(out, s)
	}
	return out
}

// seedGrantsOn gives the runner id a certificate grant of Carson's and one of
// Reno's, every scope of each.
func seedGrantsOn(t *testing.T, svc *Service, runnerID string) {
	t.Helper()
	for _, g := range [][2]string{{"deploy", "ag-carson"}, {"reno-ops", "ag-reno"}} {
		mustExec(t, svc, `INSERT INTO runner_cert_grants (runner_id, scope_id, principal, agency_id, granted_by, granted_at)
			VALUES (?, '', ?, ?, 't', 't')`, runnerID, g[0], g[1])
	}
}

// 2.5.8 SC-9, SC-24, SC-25: a re-enrolled agent's offer lists its agency's
// certificate grants still held by its previous id, with the previous
// runner's "Allow keys kept on this runner" and source addresses; accepting
// moves the grants (not another agency's) and carries both values over the
// defaults a fresh enrolment wrote.
func TestARestoreCarriesGrantsKeptKeysAndSourceAddresses(t *testing.T) {
	svc := newTestService(t)
	seedPlacedRunner(t, svc, "old", "ansible-rh8")
	mustExec(t, svc, `DELETE FROM scope_runners`) // grants alone make the offer
	mustExec(t, svc, `UPDATE runners SET managed_settings = '{"localKeys":true}', cert_source_addresses = '["10.142.0.0/16"]' WHERE id = 'old'`)
	seedGrantsOn(t, svc, "old")
	svc.deregisterRunner(context.Background(), "old", "ansible-rh8")
	reRegister(t, svc, "new", "ansible-rh8", "10.142.11.7")
	mustExec(t, svc, `UPDATE runners SET managed_settings = '{"localKeys":false}', settings_version = 1 WHERE id = 'new'`)

	got, err := suggestionsFor(context.Background(), svc.db)
	if err != nil {
		t.Fatal(err)
	}
	s := got["new"]
	if s == nil || !slices.Equal(s.Grants, []string{"deploy on every scope"}) || s.LocalKeys == nil || !*s.LocalKeys ||
		!slices.Equal(s.CertSourceAddresses, []string{"10.142.0.0/16"}) {
		t.Fatalf("offer: %+v", s)
	}
	if err := svc.ApplyPlacement(context.Background(), "new", historyID(t, svc, "old"), "ops@example"); err != nil {
		t.Fatal(err)
	}
	if got := grantsOn(t, svc, "new"); !slices.Equal(got, []string{"deploy@ag-carson"}) {
		t.Errorf("grants on the new id: %v", got)
	}
	if got := grantsOn(t, svc, "old"); !slices.Equal(got, []string{"reno-ops@ag-reno"}) {
		t.Errorf("left on the old id: %v, want Reno's", got)
	}
	var managed, sources string
	var version int
	if err := svc.db.QueryRow(`SELECT COALESCE(managed_settings, ''), settings_version, cert_source_addresses FROM runners WHERE id = 'new'`).
		Scan(&managed, &version, &sources); err != nil {
		t.Fatal(err)
	}
	if managed != `{"localKeys":true}` || version != 2 || sources != `["10.142.0.0/16"]` {
		t.Errorf("carried: managed %s version %d sources %s", managed, version, sources)
	}
	if got, err := settings.ListRunnerCertGrants(context.Background(), svc.db, "new"); err != nil || len(got) != 1 || got[0].RunnerName != "ansible-rh8" {
		t.Errorf("the moved grant's runner name: %+v %v", got, err)
	}
}

// A previous runner with no setting of its own carries "no setting": the
// fresh enrolment's refusal is cleared, as the old runner had none.
func TestARestoreCarriesNoSetting(t *testing.T) {
	svc := newTestService(t)
	seedPlacedRunner(t, svc, "old", "ansible-rh8")
	seedGrantsOn(t, svc, "old")
	svc.deregisterRunner(context.Background(), "old", "ansible-rh8")
	reRegister(t, svc, "new", "ansible-rh8", "10.142.11.7")
	mustExec(t, svc, `UPDATE runners SET managed_settings = '{"localKeys":false}', settings_version = 1 WHERE id = 'new'`)
	got, _ := suggestionsFor(context.Background(), svc.db)
	if s := got["new"]; s == nil || s.LocalKeys != nil {
		t.Fatalf("offer: %+v", s)
	}
	if err := svc.ApplyPlacement(context.Background(), "new", historyID(t, svc, "old"), "ops@example"); err != nil {
		t.Fatal(err)
	}
	var managed string
	_ = svc.db.QueryRow(`SELECT COALESCE(managed_settings, '') FROM runners WHERE id = 'new'`).Scan(&managed)
	if managed != "" {
		t.Errorf("managed settings %q, want none", managed)
	}
}

// "Replace this runner" hands the replacement's agency's grants over, and the
// replaced runner's source addresses when the replacement has none.
func TestReplaceHandsGrantsAndAddressesOver(t *testing.T) {
	svc := newTestService(t)
	seedPlacedRunner(t, svc, "old", "ansible-rh8")
	mustExec(t, svc, `DELETE FROM scope_runners`)
	mustExec(t, svc, `UPDATE runners SET cert_source_addresses = '["192.0.2.0/24"]' WHERE id = 'old'`)
	seedGrantsOn(t, svc, "old")
	svc.deregisterRunner(context.Background(), "old", "ansible-rh8")
	reRegister(t, svc, "newer", "ansible-rh8-2", "10.142.11.8")
	if _, err := settings.ReplaceScopeRunner(context.Background(), svc.db, "old", "newer", "ops@example"); err != nil {
		t.Fatalf("replace a runner that held only grants: %v", err)
	}
	if got := grantsOn(t, svc, "newer"); !slices.Equal(got, []string{"deploy@ag-carson"}) {
		t.Errorf("grants on newer: %v", got)
	}
	var sources string
	_ = svc.db.QueryRow(`SELECT cert_source_addresses FROM runners WHERE id = 'newer'`).Scan(&sources)
	if sources != `["192.0.2.0/24"]` {
		t.Errorf("addresses %s", sources)
	}
}

// SC-24 (question 230): a runner row a registration creates refuses keys
// kept on the runner, delivered at its first poll.
func TestARegistrationRefusesKeptKeys(t *testing.T) {
	svc := newTestService(t)
	tok := opsToken(t, svc)
	runnerID, _ := registeredID(t, registerWith(t, svc, tok, "fresh-agent"))
	var managed string
	var version int
	if err := svc.db.QueryRow(`SELECT COALESCE(managed_settings, ''), settings_version FROM runners WHERE id = ?`, runnerID).Scan(&managed, &version); err != nil {
		t.Fatal(err)
	}
	if managed != `{"localKeys":false}` || version != 1 {
		t.Errorf("a new runner: managed %q version %d, want localKeys false at version 1", managed, version)
	}
	// Its first poll delivers it (the review of SC3b, finding 9).
	bindRunnerToken(t, svc, "crn_run_fresh", runnerID)
	pr, code := pollDecode(t, svc, authSvc(t, svc), runnerID, "crn_run_fresh", "settingsVersion=0")
	if code != http.StatusOK || pr == nil {
		t.Fatalf("first poll: %d", code)
	}
	if pr.Settings == nil || pr.Settings.Values.LocalKeys == nil || *pr.Settings.Values.LocalKeys {
		t.Errorf("first poll's settings: %+v", pr.Settings)
	}
}

// The review of SC3b, finding 3: a snapshot from before 2.5.8 recorded
// neither value, so accepting it leaves the runner's own (the enrolment's
// refusal of kept keys stands); an empty address list never replaces one the
// runner has.
func TestARestoreOfAnOldSnapshotKeepsTheRunnersValues(t *testing.T) {
	svc := newTestService(t)
	seedPlacedRunner(t, svc, "old", "ansible-rh8")
	seedGrantsOn(t, svc, "old")
	svc.deregisterRunner(context.Background(), "old", "ansible-rh8")
	mustExec(t, svc, `UPDATE runner_placement_history SET local_keys = NULL, cert_source_addresses = NULL`)
	reRegister(t, svc, "new", "ansible-rh8", "10.142.11.7")
	mustExec(t, svc, `UPDATE runners SET managed_settings = '{"localKeys":false}', settings_version = 1, cert_source_addresses = '["10.9.0.0/16"]' WHERE id = 'new'`)
	got, _ := suggestionsFor(context.Background(), svc.db)
	if s := got["new"]; s == nil || s.CarriesLocalKeys {
		t.Fatalf("offer: %+v", s)
	}
	if err := svc.ApplyPlacement(context.Background(), "new", historyID(t, svc, "old"), "ops@example"); err != nil {
		t.Fatal(err)
	}
	var managed, sources string
	_ = svc.db.QueryRow(`SELECT COALESCE(managed_settings, ''), cert_source_addresses FROM runners WHERE id = 'new'`).Scan(&managed, &sources)
	if managed != `{"localKeys":false}` || sources != `["10.9.0.0/16"]` {
		t.Errorf("after accepting an old snapshot: managed %q sources %s", managed, sources)
	}
}

// The review of SC3c, finding 8: a runner whose managed settings cannot be
// read leaves its snapshot's setting unrecorded (NULL), not "no setting".
func TestAnUnreadableSettingIsNotRecorded(t *testing.T) {
	svc := newTestService(t)
	seedPlacedRunner(t, svc, "old", "ansible-rh8")
	mustExec(t, svc, `UPDATE runners SET managed_settings = 'not json' WHERE id = 'old'`)
	svc.deregisterRunner(context.Background(), "old", "ansible-rh8")
	var lk sql.NullString
	if err := svc.db.QueryRow(`SELECT local_keys FROM runner_placement_history WHERE runner_id = 'old'`).Scan(&lk); err != nil {
		t.Fatal(err)
	}
	if lk.Valid {
		t.Errorf("local_keys %q, want NULL", lk.String)
	}
}

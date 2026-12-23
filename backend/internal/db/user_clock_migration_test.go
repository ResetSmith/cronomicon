package db

import (
	"path/filepath"
	"testing"
)

// 2.7.2 (UN-3): user_preferences.clock is NULL (the default, 24-hour), '24h'
// or '12h', and nothing else; a person's row keeps their default agency
// whatever their clock.
func TestUserClockTakesTwoValuesOrNone(t *testing.T) {
	pool, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := Migrate(pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := pool.Exec(`INSERT INTO user_preferences (email, default_agency, updated_at) VALUES ('a@x', 'overview', 't')`); err != nil {
		t.Fatalf("a row with no clock: %v", err)
	}
	for _, v := range []string{"24h", "12h"} {
		if _, err := pool.Exec(`UPDATE user_preferences SET clock = ? WHERE email = 'a@x'`, v); err != nil {
			t.Errorf("clock %q refused: %v", v, err)
		}
	}
	for _, v := range []string{"", "24", "12H", "auto"} {
		if _, err := pool.Exec(`UPDATE user_preferences SET clock = ? WHERE email = 'a@x'`, v); err == nil {
			t.Errorf("clock %q taken, want refused", v)
		}
	}
	var def string
	if err := pool.QueryRow(`SELECT default_agency FROM user_preferences WHERE email = 'a@x'`).Scan(&def); err != nil || def != "overview" {
		t.Errorf("default agency %q (%v), want overview kept", def, err)
	}
}

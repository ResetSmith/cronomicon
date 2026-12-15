package db

import (
	"slices"
	"testing"
)

// TestRunnerKeysSurviveAnSSHCredentialsRebuild holds what migration 1740 asks
// of the schema and of any later migration that rebuilds ssh_credentials (the
// 170/490 12-step pattern).
//
//   - runner_keys has NO foreign key to runners (RK-1): the reaper's delete of a
//     runner must not cascade, or a restricted key would lose the record of who
//     held it, as scope_runners would reopen a confined scope.
//   - runner_keys references ssh_credentials ON DELETE CASCADE. So a rebuild's
//     DROP of the old ssh_credentials deletes every assignment, and the table's
//     trigger ssh_credentials_moved_drops_runner_keys goes with it: the rebuild
//     must stash and restore runner_keys, as 890 does run_agencies, and
//     re-create the trigger.
//
// The list of tables that hang off ssh_credentials is pinned, so a new one is
// a deliberate change to it (and to the next rebuild's stash list).
func TestRunnerKeysSurviveAnSSHCredentialsRebuild(t *testing.T) {
	pool := migratedPool(t)
	rows, err := pool.Query(`
		SELECT m.name, f."table", f.on_delete FROM sqlite_master m, pragma_foreign_key_list(m.name) f
		 WHERE m.type = 'table' AND (f."table" = 'ssh_credentials' OR m.name = 'runner_keys')
		 ORDER BY m.name, f."table"`)
	if err != nil {
		t.Fatal(err)
	}
	var deps []string
	runnerKeysFKs := map[string]string{}
	for rows.Next() {
		var name, target, onDelete string
		if err := rows.Scan(&name, &target, &onDelete); err != nil {
			t.Fatal(err)
		}
		if name == "runner_keys" {
			runnerKeysFKs[target] = onDelete
		}
		if target == "ssh_credentials" {
			deps = append(deps, name)
		}
	}
	rows.Close()
	deps = slices.Compact(deps)
	want := []string{"runner_keys", "ssh_credential_agencies", "ssh_hosts"} // bastions until 2.6.0 (1880)
	if !slices.Equal(deps, want) {
		t.Errorf("tables referencing ssh_credentials = %v, want %v: a rebuild of ssh_credentials must stash and restore each one", deps, want)
	}
	if len(runnerKeysFKs) != 1 || runnerKeysFKs["ssh_credentials"] != "CASCADE" {
		t.Errorf("runner_keys' foreign keys = %v, want exactly ssh_credentials ON DELETE CASCADE (and none to runners, RK-1)", runnerKeysFKs)
	}

	var triggers int
	if err := pool.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'trigger' AND name IN
		('ssh_credentials_moved_drops_runner_keys', 'runners_owner_changed_drops_runner_keys')`).Scan(&triggers); err != nil {
		t.Fatal(err)
	}
	if triggers != 2 {
		t.Errorf("RK-3's triggers present = %d, want 2: a rebuild of ssh_credentials or runners drops its table's one", triggers)
	}
}

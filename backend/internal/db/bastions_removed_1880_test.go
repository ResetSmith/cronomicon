package db

import (
	"path/filepath"
	"strings"
	"testing"
)

// Migration 1880 (2.6.0 DS1, question 280) removes bastions and refuses
// nothing: the bastion records and each host record's `via` go, the host
// records themselves stay (dialled directly), a behind-a-bastion readiness row
// goes, the open bastion_in_use notices are resolved, and the agency delete
// guard still works with the table gone. The down puts the table and columns
// back empty.
func TestMigrate1880RemovesBastions(t *testing.T) {
	pool, err := Open(filepath.Join(t.TempDir(), "b.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := MigrateTo(pool, 1870); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'Finance', 't'), ('ag-tax', 'Tax', 't')`)
	exec(`INSERT INTO bastions (id, hostname, name, address, port, created_at, owner_agency) VALUES ('b1', 'jump', 'jump', '10.9.0.1', 22, 't', 'ag-tax')`)
	exec(`INSERT INTO ssh_hosts (id, hostname, address, port, via, bastion_id, status, last_checked_at, created_at, owner_agency)
	      VALUES ('h1', 'db1', '10.0.0.1', 22, 'jump', 'b1', 'verified', 't', 't', 'ag-fin'),
	             ('h2', 'db2', '10.0.0.2', 22, NULL, NULL, 'verified', 't', 't', 'ag-fin')`)
	exec(`INSERT INTO scopes (id, name, source, created_at, owner_agency) VALUES ('sc1', 'web', 'cronomicon', 't', 'ag-fin')`)
	exec(`INSERT INTO scope_readiness (scope_id, host, ca_fingerprint, state, at) VALUES
	      ('sc1', 'db1', 'fp', 'behind_bastion', 't'), ('sc1', 'db2', 'fp', 'ready', 't')`)
	exec(`INSERT INTO notices (id, kind, agency_id, subject, detail, first_seen_at, last_seen_at) VALUES
	      ('n1', 'bastion_in_use', 'ag-tax', 'ag-tax', 'd', 't', 't'),
	      ('n2', 'key_binding_unused', 'ag-fin', 'ag-fin', 'd', 't', 't')`)

	if err := MigrateTo(pool, 1880); err != nil {
		t.Fatalf("up: %v", err)
	}
	var n int
	if err := pool.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'bastions' OR sql LIKE '%bastions%'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d schema objects still name bastions (%v)", n, err)
	}
	for _, col := range []string{"via", "bastion_id"} {
		if err := pool.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('ssh_hosts') WHERE name = ?`, col).Scan(&n); err != nil || n != 0 {
			t.Errorf("ssh_hosts.%s still there (%v)", col, err)
		}
	}
	if err := pool.QueryRow(`SELECT COUNT(*) FROM ssh_hosts`).Scan(&n); err != nil || n != 2 {
		t.Errorf("%d host records kept, want both (%v)", n, err)
	}
	// A record tested through its bastion is not verified any more; the other is.
	var st1, st2 string
	var checked1 *string
	_ = pool.QueryRow(`SELECT status, last_checked_at FROM ssh_hosts WHERE id = 'h1'`).Scan(&st1, &checked1)
	_ = pool.QueryRow(`SELECT status FROM ssh_hosts WHERE id = 'h2'`).Scan(&st2)
	if st1 != "unverified" || checked1 != nil || st2 != "verified" {
		t.Errorf("statuses after the up: db1 %q (checked %v), db2 %q; want unverified with no check, and verified", st1, checked1, st2)
	}
	var states string
	_ = pool.QueryRow(`SELECT group_concat(host || ':' || state) FROM scope_readiness`).Scan(&states)
	if states != "db2:ready" {
		t.Errorf("readiness after the up = %q, want the behind-a-bastion row gone and the other kept", states)
	}
	var resolved1, resolved2 *string
	_ = pool.QueryRow(`SELECT resolved_at FROM notices WHERE id = 'n1'`).Scan(&resolved1)
	_ = pool.QueryRow(`SELECT resolved_at FROM notices WHERE id = 'n2'`).Scan(&resolved2)
	if resolved1 == nil || resolved2 != nil {
		t.Errorf("bastion_in_use resolved %v, another kind resolved %v: want only the first", resolved1, resolved2)
	}
	// The delete guard still guards, and an empty agency still goes.
	if _, err := pool.Exec(`DELETE FROM agencies WHERE id = 'ag-fin'`); err == nil || !strings.Contains(err.Error(), "agency_in_use") {
		t.Errorf("deleting an agency with host records: %v, want agency_in_use", err)
	}
	if _, err := pool.Exec(`DELETE FROM agencies WHERE id = 'ag-tax'`); err != nil {
		t.Errorf("deleting an empty agency once its bastion is gone: %v", err)
	}

	if err := MigrateTo(pool, 1870); err != nil {
		t.Fatalf("down: %v", err)
	}
	if err := pool.QueryRow(`SELECT COUNT(*) FROM bastions`).Scan(&n); err != nil || n != 0 {
		t.Errorf("after the down: bastions %d (%v), want an empty table", n, err)
	}
	exec(`INSERT INTO bastions (id, hostname, name, address, port, created_at, owner_agency) VALUES ('b2', 'j', 'j', 'a', 22, 't', 'ag-fin')`)
	exec(`UPDATE ssh_hosts SET via = 'j' WHERE id = 'h1'`)
	if _, err := pool.Exec(`DELETE FROM agencies WHERE id = 'ag-fin'`); err == nil {
		t.Error("after the down, the guard did not count a bastion")
	}
	if _, err := pool.Exec(`UPDATE bastions SET owner_agency = '' WHERE id = 'b2'`); err == nil {
		t.Error("after the down, bastions_owner_required is missing")
	}
}

package main

import (
	"path/filepath"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
)

// 2.5.8 SC2 (the review of 2026-12-07, finding 5): a database 2.5.8 will
// refuse to start on makes preflight exit 4, so an upgrade script that gates
// on the status stops.
func TestPreflightExitsFourWhen258WillRefuse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	pool, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.MigrateTo(pool, 1710); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'Finance', 't');
		INSERT INTO agency_vaults (agency_id, addr, namespace, role_id_enc, secret_id_enc, ca_pem, created_by, created_at, last_modified_by, last_modified_at)
		VALUES ('ag-fin', 'https://v', '', 'tok', 'tok', '', 't', 't', 't', 't')`); err != nil {
		t.Fatal(err)
	}
	pool.Close()
	if got := runPreflight([]string{"-db", path}); got != 4 {
		t.Errorf("preflight exited %d, want 4", got)
	}
}

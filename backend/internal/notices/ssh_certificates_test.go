package notices_test

import (
	"context"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/notices"
)

// 2.5.8 SC-22: bastion_in_use, one per owning agency, naming its bastion
// records and the host records behind one (an imported record is its scope's
// agency's); cleared when none is left.
func TestBastionInUse(t *testing.T) {
	pool := open(t)
	mustExec(t, pool, `INSERT INTO agencies (id, name, created_at) VALUES ('ag-tax', 'Tax', 't'), ('ag-fin', 'Fin', 't')`)
	mustExec(t, pool, `INSERT INTO scopes (id, name, source, created_at, owner_agency) VALUES ('sc-fin', 'fin-web', 'cronomicon', 't', 'ag-fin')`)
	mustExec(t, pool, `INSERT INTO bastions (id, hostname, port, username, created_at, name, owner_agency) VALUES ('b1', 'jump.tax', 22, 'u', 't', 'tax-jump', 'ag-tax')`)
	mustExec(t, pool, `INSERT INTO ssh_hosts (id, hostname, port, username, via, scope_id, owner_agency, created_at)
		VALUES ('h1', 'db1', 22, 'u', 'fin-jump', 'sc-fin', 'global', 't'), ('h2', 'db2', 22, 'u', NULL, 'sc-fin', 'global', 't')`)
	if err := notices.RunChecks(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	got := openOf(t, pool, notices.KindBastionInUse)
	if len(got) != 2 || !strings.Contains(got["ag-tax"].Detail, "bastion tax-jump") ||
		!strings.Contains(got["ag-fin"].Detail, "host db1 (through fin-jump)") || strings.Contains(got["ag-fin"].Detail, "db2") ||
		!strings.Contains(got["ag-fin"].Detail, "2.6.0") {
		t.Fatalf("notices %+v", got)
	}
	mustExec(t, pool, `DELETE FROM bastions`)
	mustExec(t, pool, `UPDATE ssh_hosts SET via = NULL`)
	if err := notices.RunChecks(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	if got := openOf(t, pool, notices.KindBastionInUse); len(got) != 0 {
		t.Errorf("still open: %+v", got)
	}
}

// 2.5.8 SC-23: key_binding_unused names the jobs on a certificate scope that
// bind a key, by themselves or through their script; a job on a key scope,
// or one binding only a secret, is not named.
func TestKeyBindingUnused(t *testing.T) {
	pool := open(t)
	mustExec(t, pool, `INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'Fin', 't')`)
	mustExec(t, pool, `INSERT INTO scopes (id, name, source, created_at, owner_agency, ssh_auth) VALUES
		('sc-cert', 'web', 'cronomicon', 't', 'ag-fin', 'certificate'), ('sc-key', 'old', 'cronomicon', 't', 'ag-fin', 'key')`)
	for _, j := range [][4]string{
		{"j1", "direct", "web", ""}, {"j2", "via-script", "web", "s1"}, {"j3", "secret-only", "web", ""}, {"j4", "key-scope", "old", ""},
	} {
		mustExec(t, pool, `INSERT INTO jobs (uid, name, source, run_type, scope, script_uid, owner_agency, created_at)
			VALUES (?, ?, 'cronomicon', 'bash', ?, NULLIF(?, ''), 'ag-fin', 't')`, j[0], j[1], j[2], j[3])
	}
	for _, b := range [][3]string{{"job", "j1", "key"}, {"script", "s1", "key"}, {"job", "j3", "secret"}, {"job", "j4", "key"}} {
		mustExec(t, pool, `INSERT INTO reference_bindings (owner_kind, owner_name, ref_kind, ref_name, created_at, owner_uid)
			VALUES (?, 'x', ?, 'k', 't', ?)`, b[0], b[2], b[1])
	}
	if err := notices.RunChecks(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	n := openOf(t, pool, notices.KindKeyBindingUnused)["ag-fin"]
	if !strings.Contains(n.Detail, "direct (scope web), via-script (scope web)") || strings.Contains(n.Detail, "secret-only") ||
		strings.Contains(n.Detail, "key-scope") {
		t.Errorf("detail %q", n.Detail)
	}
}

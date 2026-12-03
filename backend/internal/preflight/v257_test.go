package preflight

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
)

// TestThe257SectionListsTheJobsThatWillFail: RK-21's preflight, read from a
// 2.5.6 database. The Ansible jobs that require vault and name no password are
// listed (named ones, binned ones and other run types are not), and so are the
// agents still advertising `vault`.
func TestThe257SectionListsTheJobsThatWillFail(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "pf257.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := db.MigrateTo(pool, 1730); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO agencies (id, name, created_at) VALUES ('ag-gto', 'GTO', 't')`,
		`INSERT INTO jobs (name, source, run_type, scope, synced_at, owner_agency, requires_json, vault_passwords_json) VALUES
		   ('unnamed', 'git', 'ansible', 's', 't', 'ag-gto', '["vault"]', '[]'),
		   ('named', 'git', 'ansible', 's', 't', 'ag-gto', '["vault"]', '[{"id":"","secret":"VP"}]'),
		   ('plain', 'git', 'ansible', 's', 't', 'ag-gto', '[]', '[]'),
		   ('shell', 'git', 'bash', 's', 't', 'ag-gto', '["vault"]', '[]')`,
		`INSERT INTO jobs (name, source, run_type, scope, synced_at, owner_agency, requires_json, deleted_at) VALUES
		   ('binned', 'cronomicon', 'ansible', 's', 't', 'ag-gto', '["vault"]', 't')`,
		`INSERT INTO runners (id, name, status, registered_at, created_at, owner_agency, capabilities) VALUES
		   ('r1', 'gto-vault', 'online', 't', 't', 'ag-gto', '["ansible","vault"]'),
		   ('r2', 'gto-plain', 'online', 't', 't', 'ag-gto', '["ansible"]')`,
		// TAX: a job that names its password, whose secret TAX does not have,
		// and an agent allowed to receive secrets; GTO has none so allowed.
		`INSERT INTO agencies (id, name, created_at) VALUES ('ag-tax', 'TAX', 't')`,
		`INSERT INTO jobs (name, source, run_type, scope, synced_at, owner_agency, requires_json, vault_passwords_json) VALUES
		   ('tax-named', 'git', 'ansible', 's', 't', 'ag-tax', '[]', '[{"id":"","secret":"TAX_VP"},{"id":"prod","secret":"GTO_ONLY"}]')`,
		`INSERT INTO secrets (id, key, source, created_at, owner_agency) VALUES ('s1', 'TAX_VP', 'stored', 't', 'ag-tax'), ('s2', 'GTO_ONLY', 'stored', 't', 'ag-gto'), ('s3', 'VP', 'stored', 't', 'ag-gto')`,
		`INSERT INTO runners (id, name, status, registered_at, created_at, owner_agency, capabilities, allow_secret_injection) VALUES
		   ('r3', 'tax-1', 'online', 't', 't', 'ag-tax', '["ansible"]', 1)`,
		`INSERT INTO jobs (name, source, run_type, scope, synced_at, owner_agency, become_password_secret) VALUES
		   ('tax-become', 'git', 'ansible', 's', 't', 'ag-tax', 'SUDO_PW')`,
	} {
		if _, err := pool.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	rep, err := Build257(context.Background(), pool, 1730)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.JobsWithoutPassword) != 1 || rep.JobsWithoutPassword[0] != (AgencyJob{"GTO", "unnamed"}) {
		t.Errorf("jobs: %+v", rep.JobsWithoutPassword)
	}
	if len(rep.RunnersWithVaultFile) != 1 || rep.RunnersWithVaultFile[0].Runner != "gto-vault" {
		t.Errorf("runners: %+v", rep.RunnersWithVaultFile)
	}
	if len(rep.AgenciesWithNoFlaggedAgent) != 1 || rep.AgenciesWithNoFlaggedAgent[0] != "GTO" {
		t.Errorf("agencies with no flagged agent: %v, want GTO", rep.AgenciesWithNoFlaggedAgent)
	}
	if len(rep.MissingSecrets) != 1 || rep.MissingSecrets[0] != (AgencyJob{"TAX", "tax-named: GTO_ONLY"}) {
		t.Errorf("missing secrets: %+v", rep.MissingSecrets)
	}
	var out bytes.Buffer
	off := false
	rep.Write(&out, &off)
	for _, want := range []string{"GTO — unnamed", "FAILS from its first run", "GTO — gto-vault", "protocol 15",
		"CRONOMICON_SECRETS_INJECTION is off", "no agent allowed to receive secrets", "TAX — tax-named: GTO_ONLY",
		"name a become password (1)", "TAX — tax-become"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the report does not say %q:\n%s", want, out.String())
		}
	}
	// RK-22: with the switch on, the become-password jobs change nothing and are not listed.
	out.Reset()
	on := true
	rep.Write(&out, &on)
	if strings.Contains(out.String(), "tax-become") {
		t.Errorf("listed with the switch on:\n%s", out.String())
	}
}

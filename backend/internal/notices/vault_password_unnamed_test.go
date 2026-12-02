package notices_test

import (
	"context"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/notices"
)

// 2.5.6 VP-4: an agency's Ansible jobs that use Ansible Vault (require
// `vault`) and name no password are listed under that agency, from Git and
// from the app alike, before 2.5.7 needs a name. A job that names one, one
// that does not use Vault, a bash job, a binned job and the administration's
// are not listed; the notice clears when the agency has none left.
func TestAnAgencysVaultJobsWithNoPasswordAreListed(t *testing.T) {
	pool := open(t)
	ctx := context.Background()
	mustExec(t, pool, `INSERT INTO agencies (id, name, created_at) VALUES ('ag-gto', 'GTO', 't'), ('ag-tax', 'Tax', 't')`)
	job := func(name, source, runType, requires, passwords, owner string, deleted bool) {
		t.Helper()
		var del any
		if deleted {
			del = "t"
		}
		mustExec(t, pool, `INSERT INTO jobs (name, source, run_type, scope, synced_at, owner_agency, deleted_at, requires_json, vault_passwords_json)
		                   VALUES (?, ?, ?, 'hosts', 't', ?, ?, ?, ?)`, name, source, runType, owner, del, requires, passwords)
	}
	job("gto-git", "git", "ansible", `["vault"]`, `[]`, "ag-gto", false)
	job("gto-app", "cronomicon", "ansible", `["collection:a.b","vault"]`, `[]`, "ag-gto", false)
	job("gto-named", "git", "ansible", `["vault"]`, `[{"id":"","secret":"vault-pass"}]`, "ag-gto", false)
	job("gto-no-vault", "git", "ansible", `[]`, `[]`, "ag-gto", false)
	job("gto-bash", "git", "bash", `["vault"]`, `[]`, "ag-gto", false)
	job("gto-binned", "cronomicon", "ansible", `["vault"]`, `[]`, "ag-gto", true)
	job("tax-named", "git", "ansible", `["vault"]`, `[{"id":"","secret":"v"}]`, "ag-tax", false)
	job("central", "cronomicon", "ansible", `["vault"]`, `[]`, "global", false)

	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatal(err)
	}
	got := openOf(t, pool, notices.KindVaultPasswordUnnamed)
	n, ok := got["ag-gto"]
	if len(got) != 1 || !ok || n.AgencyID != "ag-gto" {
		t.Fatalf("notices: %+v; want one, GTO's", got)
	}
	for _, want := range []string{"2 of GTO's Ansible jobs", "gto-app, gto-git", "vault_password_required", "spec.vault_password_secret"} {
		if !strings.Contains(n.Detail, want) {
			t.Errorf("the detail does not say %q: %s", want, n.Detail)
		}
	}
	for _, not := range []string{"gto-named", "gto-no-vault", "gto-bash", "gto-binned", "central"} {
		if strings.Contains(n.Detail, not) {
			t.Errorf("the detail names %s: %s", not, n.Detail)
		}
	}

	mustExec(t, pool, `UPDATE jobs SET vault_passwords_json = '[{"id":"","secret":"vault-pass"}]' WHERE name IN ('gto-git', 'gto-app')`)
	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if got := openOf(t, pool, notices.KindVaultPasswordUnnamed); len(got) != 0 {
		t.Errorf("after each named its password: %v; want none", got)
	}
}

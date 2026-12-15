package preflight

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
)

// FO-12: the 2.5.9 section, read from a 2.5.8 database (schema 1860, before
// Manage freezes exists): a grant of a role other than admin that holds
// compose loses its agency's freeze calendars (and, on every agency, the
// catalogue's), one that holds configureApp on every agency the installation
// freeze; admin loses nothing; the agencies with freeze calendars are listed.
func TestThe259SectionListsTheGrantsThatLoseFreezes(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "pf259.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := db.MigrateTo(pool, 1860); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'FIN', 't'), ('ag-tax', 'TAX', 't')`,
		`INSERT INTO roles (name, description, builtin, rank, trigger_jobs, kill_jobs, manage_env_vars, publish_schedule, configure_app, manage_roles, compose)
		 VALUES ('composer', '', 0, 2, 0,0,0, 0,0,0, 1), ('confapp', '', 0, 2, 0,0,0, 0,1,0, 0)`,
		`INSERT INTO access_grants (id, ad_group, role, agency_id, all_scopes, created_at) VALUES
		   ('g1', 'fin-composers', 'composer', 'ag-fin', 0, 't'),
		   ('g2', 'all-composers', 'composer', NULL, 1, 't'),
		   ('g3', 'all-confapp', 'confapp', NULL, 1, 't'),
		   ('g4', 'fin-confapp', 'confapp', 'ag-fin', 0, 't'),
		   ('g5', 'root-admins', 'admin', NULL, 1, 't')`,
		`INSERT INTO calendars (source, name, global, record_suppressed, created_at, owner_agency) VALUES
		   ('cronomicon', 'fin-freeze', 1, 0, 't', 'ag-fin'), ('cronomicon', 'tax-holidays', 0, 0, 't', 'ag-tax'),
		   ('cronomicon', 'central-freeze', 1, 0, 't', 'global')`,
	} {
		if _, err := pool.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	rep, err := Build259(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, l := range rep.Losses {
		got[l.ADGroup] = strings.Join(l.Loses, "; ")
	}
	if !strings.Contains(got["fin-composers"], "freeze calendars of FIN") || strings.Contains(got["fin-composers"], "catalogue") {
		t.Errorf("FIN's composers lose %q", got["fin-composers"])
	}
	if !strings.Contains(got["all-composers"], "every agency") || !strings.Contains(got["all-composers"], "catalogue") {
		t.Errorf("every agency's composers lose %q", got["all-composers"])
	}
	if !strings.Contains(got["all-confapp"], "installation freeze") {
		t.Errorf("configureApp on every agency loses %q", got["all-confapp"])
	}
	if _, ok := got["fin-confapp"]; ok {
		t.Errorf("configureApp on one agency lost %q (it never set a freeze)", got["fin-confapp"])
	}
	if _, ok := got["root-admins"]; ok {
		t.Error("admin is listed: the upgrade gives it Manage freezes")
	}
	if len(rep.FreezeAgencies) != 1 || rep.FreezeAgencies[0] != "FIN" || rep.CatalogueFreezes != 1 {
		t.Errorf("freeze agencies %v, catalogue freezes %d", rep.FreezeAgencies, rep.CatalogueFreezes)
	}
	var out bytes.Buffer
	rep.Write(&out)
	if !strings.Contains(out.String(), "Manage freezes") || !strings.Contains(out.String(), "all-confapp") {
		t.Errorf("the section:\n%s", out.String())
	}
	// After the migration it reads the same (the boot log's case).
	if err := db.Migrate(pool); err != nil {
		t.Fatal(err)
	}
	after, err := Build259(context.Background(), pool)
	if err != nil || len(after.Losses) != len(rep.Losses) {
		t.Errorf("after the migration: %d losses (%v), before %d", len(after.Losses), err, len(rep.Losses))
	}
	var admin int
	_ = pool.QueryRow(`SELECT manage_freezes FROM roles WHERE name = 'admin'`).Scan(&admin)
	var others int
	_ = pool.QueryRow(`SELECT COUNT(*) FROM roles WHERE name <> 'admin' AND manage_freezes = 1`).Scan(&others)
	if admin != 1 || others != 0 {
		t.Errorf("after 1870: admin %d, other roles holding it %d", admin, others)
	}
}

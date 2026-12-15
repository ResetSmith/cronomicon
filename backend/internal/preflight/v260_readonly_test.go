package preflight

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
)

// 2.6.0 DS4 (question 281): the section says, before the upgrade, what
// migration 1900 does with the built-in role approver, and nobody's access
// changes. The rule is written twice (here in Go, there in SQL): this holds
// the two to one outcome for every case, on 2.5.9's schema and on the oldest
// the section reads.

// access260 is what every grant and service account may do, over the
// permissions that stay: "<who>|<where>" → the permissions its role gives.
//
// perms are the permission columns asked: those the database had BEFORE the
// upgrade, since a migration on the way gives a new permission to `admin`
// (1870's Manage freezes), which is that release's change and not this one's.
func access260(t *testing.T, pool *sql.DB, perms []string) map[string]string {
	t.Helper()
	bits := "COALESCE((SELECT " + strings.Join(perms, " || ") + " FROM roles r WHERE r.name = lower(trim(x.role, " + roleSpace + "))), 'no role')"
	out := map[string]string{}
	for _, q := range []string{
		`SELECT 'group ' || x.ad_group || '|' || COALESCE(x.agency_id, '*'), ` + bits + ` FROM access_grants x`,
		`SELECT 'account ' || x.name || '|' || COALESCE(x.agency_id, '*'), ` + bits + ` FROM service_accounts x`,
	} {
		rows, err := pool.Query(q)
		if err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
		for rows.Next() {
			var who, what string
			if err := rows.Scan(&who, &what); err != nil {
				t.Fatal(err)
			}
			// Two grants of one group in one place add up.
			if have, ok := out[who]; ok && have != "no role" && what != "no role" {
				merged := []byte(have)
				for i := range merged {
					if what[i] == '1' {
						merged[i] = '1'
					}
				}
				what = string(merged)
			}
			out[who] = what
		}
		rows.Close()
	}
	return out
}

func TestThe260SectionSaysWhatTheMigrationDoesWithApprover(t *testing.T) {
	const named = `
		INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'FIN', 't'), ('ag-tax', 'TAX', 't');
		INSERT INTO access_grants (id, ad_group, role, agency_id, all_scopes, created_at) VALUES
		  ('g1', 'fin-approvers', 'approver', 'ag-fin', 0, 't'),
		  ('g2', 'all-approvers', 'approver', NULL, 1, 't'),
		  ('g3', 'both', 'approver', 'ag-tax', 0, 't'),
		  ('g4', 'both', 'operator', 'ag-tax', 0, 't'),
		  ('g5', 'both', 'operator', 'ag-fin', 0, 't'),
		  ('g6', 'odd-case', ' Approver', 'ag-fin', 0, 't'),
		  ('g8', 'odd-tab', 'approver' || char(9), 'ag-tax', 0, 't'),
		  ('g9', 'odd-newline', char(10) || 'APPROVER' || char(13), 'ag-tax', 0, 't'),
		  ('g7', 'fin-admins', 'admin', 'ag-fin', 0, 't');
		INSERT INTO service_accounts (id, name, token_hash, role, agency_id, all_scopes, created_by, created_at) VALUES
		  ('s1', 'ci-approver', 'h1', 'approver', 'ag-fin', 0, 't', 't'),
		  ('s3', 'ci-odd', 'h3', char(9) || 'Approver', 'ag-fin', 0, 't', 't'),
		  ('s2', 'ci-operator', 'h2', 'operator', NULL, 1, 't', 't');`
	cases := []struct {
		name, seed, want string
		// approverAfter: the role is there after the upgrade, as an ordinary one.
		approverAfter bool
		says          []string
	}{
		{"as shipped, nothing names it", ``, ApproverRemoved, false, []string{"nothing names it: the upgrade removes it"}},
		{"as shipped, named", named, ApproverMoved, false,
			[]string{"the group fin-approvers, on FIN", "the group all-approvers, on every agency",
				"the group both, on TAX (the group holds operator there already", "the group odd-case, on FIN", "the service account ci-approver",
				"the group odd-tab, on TAX", "the group odd-newline, on TAX", "the service account ci-odd"}},
		{"publish taken off approver, named", named + `UPDATE roles SET publish_schedule = 0 WHERE name = 'approver';`, ApproverMoved, false, nil},
		{"approver given more", named + `UPDATE roles SET manage_env_vars = 1 WHERE name = 'approver';`, ApproverKept, true,
			[]string{"differ in more (Manage variables and secrets)", "the group fin-approvers, on FIN"}},
		{"operator given less", named + `UPDATE roles SET kill_jobs = 0 WHERE name = 'operator';`, ApproverKept, true, []string{"differ in more (Stop jobs)"}},
		{"both edited alike", named + `UPDATE roles SET compose = 1 WHERE name IN ('approver', 'operator');`, ApproverMoved, false, nil},
		{"no operator", `DELETE FROM roles WHERE name = 'operator';`, ApproverKept, true, []string{"there is no role operator"}},
		{"no approver", `DELETE FROM roles WHERE name = 'approver';`, ApproverAbsent, false, []string{"There is no role named approver"}},
		{"its description rewritten, as shipped otherwise", `UPDATE roles SET description = 'Ours.' WHERE name = 'approver';`, ApproverRemoved, false, nil},
	}
	for _, schema := range []uint{1870, MinSchema260} {
		for _, c := range cases {
			t.Run(fmt.Sprintf("%d %s", schema, c.name), func(t *testing.T) {
				pool, err := db.Open(filepath.Join(t.TempDir(), "approver.db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { pool.Close() })
				if err := db.MigrateTo(pool, schema); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(c.seed); err != nil {
					t.Fatalf("seed: %v", err)
				}
				rep, err := Build260(context.Background(), pool)
				if err != nil {
					t.Fatal(err)
				}
				var b bytes.Buffer
				rep.Write(&b)
				if rep.Approver.State != c.want {
					t.Errorf("the section says %q, want %q\n%s", rep.Approver.State, c.want, b.String())
				}
				for _, s := range c.says {
					if !strings.Contains(b.String(), s) {
						t.Errorf("the section does not say %q:\n%s", s, b.String())
					}
				}
				var perms []string
				for _, p := range approverPermissions {
					var has int
					if err := pool.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('roles') WHERE name = ?`, p[0]).Scan(&has); err != nil {
						t.Fatal(err)
					}
					if has > 0 {
						perms = append(perms, p[0])
					}
				}
				before := access260(t, pool, perms)

				if err := db.Migrate(pool); err != nil {
					t.Fatalf("the upgrade: %v", err)
				}
				// Nobody's access changes, whatever the case.
				after := access260(t, pool, perms)
				var whos []string
				for who := range before {
					whos = append(whos, who)
				}
				sort.Strings(whos)
				for _, who := range whos {
					if after[who] != before[who] {
						t.Errorf("%s could do %s (over %v) and can do %q after the upgrade", who, before[who], perms, after[who])
					}
				}
				if len(after) != len(before) {
					t.Errorf("who holds a grant changed: %v before, %v after", before, after)
				}
				// And the role is what the section said it would be.
				var have, builtin int
				var description string
				_ = pool.QueryRow(`SELECT COUNT(*), COALESCE(MAX(builtin), 0), COALESCE(MAX(description), '') FROM roles WHERE name = 'approver'`).
					Scan(&have, &builtin, &description)
				if (have == 1) != c.approverAfter || builtin != 0 {
					t.Errorf("after the upgrade approver: %d row(s), builtin %d; want there %v, never built-in", have, builtin, c.approverAfter)
				}
				if strings.Contains(description, "publishes") {
					t.Errorf("the kept role still says it publishes: %q", description)
				}
				var naming int
				_ = pool.QueryRow(`SELECT (SELECT COUNT(*) FROM access_grants WHERE lower(trim(role, ` + roleSpace + `)) = 'approver') +
				                          (SELECT COUNT(*) FROM service_accounts WHERE lower(trim(role, ` + roleSpace + `)) = 'approver')`).Scan(&naming)
				if !c.approverAfter && naming != 0 {
					t.Errorf("%d grant(s) or service account(s) name a role that is gone", naming)
				}
				var col int
				_ = pool.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('roles') WHERE name = 'publish_schedule'`).Scan(&col)
				if col != 0 {
					t.Error("roles.publish_schedule is still there")
				}
				// On the upgraded database the section has nothing of this
				// left to read, and the 2.2.2 section still builds.
				past, err := Build260(context.Background(), pool)
				if err != nil || past.ReadOnly {
					t.Errorf("the section on the upgraded database: read-only part %v, %v", past.ReadOnly, err)
				}
				if _, err := Build(context.Background(), pool); err != nil {
					t.Errorf("the 2.2.2 section on the upgraded database: %v", err)
				}
			})
		}
	}
}

// The record of past assignments goes, and the section counts it.
func TestThe260SectionCountsThePastAssignments(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "assign.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := db.MigrateTo(pool, 1870); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'FIN', 't'), ('ag-tax', 'TAX', 't')`,
		`INSERT INTO assignments (id, kind, origin_agency, origin_repo, origin_uid, origin_name, origin_path, origin_commit,
		                          target_agency, target_repo, target_path, commit_sha, created_by, created_at)
		 VALUES ('a1', 'job', 'ag-fin', 'repo-fin', 'u1', 'nightly', 'jobs/nightly.yaml', 'c0', 'ag-tax', 'repo-tax', 'jobs/nightly.yaml', 'c1', 't', 't')`,
		`INSERT INTO assignment_files (assignment_id, target_path, origin_path, role, origin_hash, committed_hash)
		 VALUES ('a1', 'jobs/nightly.yaml', 'jobs/nightly.yaml', 'definition', 'h', 'h')`,
		`INSERT INTO notices (id, kind, subject, agency_id, detail, first_seen_at, last_seen_at)
		 VALUES ('n1', 'assignment_update_available', 'assignment:a1', 'ag-tax', 'd', 't', 't')`,
	} {
		if _, err := pool.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	rep, err := Build260(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	rep.Write(&b)
	if rep.Assignments != 1 || !strings.Contains(b.String(), "1 assignment(s) were made") || !strings.Contains(b.String(), "read access only") {
		t.Errorf("the section on past assignments (%d):\n%s", rep.Assignments, b.String())
	}
	if err := db.Migrate(pool); err != nil {
		t.Fatalf("the upgrade: %v", err)
	}
	var tables, open int
	_ = pool.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name IN ('assignments', 'assignment_files')`).Scan(&tables)
	_ = pool.QueryRow(`SELECT COUNT(*) FROM notices WHERE kind = 'assignment_update_available' AND resolved_at IS NULL`).Scan(&open)
	if tables != 0 || open != 0 {
		t.Errorf("after the upgrade: %d assignment table(s), %d open notice(s) nothing will resolve", tables, open)
	}
	// The agency an assignment named is deleted as any other.
	if _, err := pool.Exec(`DELETE FROM agencies WHERE id = 'ag-tax'`); err != nil {
		t.Errorf("deleting an agency that had received an assignment: %v", err)
	}
}

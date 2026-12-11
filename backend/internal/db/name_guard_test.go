package db

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// 2.6.0 DS-6 (question 273): a database that holds a name both in the app and
// in a repository is not upgraded, and is left as it was. The guard's test is
// DS-3's rule, binned rows included (question 274): an agency's own two, the
// built-in agency's in-app one against any agency's file; never two Git
// definitions, never another agency's. Once resolved, the upgrade goes on and
// the schedules' index holds the rule.
func TestTheNameGuard(t *testing.T) {
	pool, err := Open(filepath.Join(t.TempDir(), "names.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := MigrateTo(pool, lastSchema259); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-a', 'Alpha', 't'), ('ag-b', 'Beta', 't')`)
	exec(`INSERT INTO git_repos (id, agency_id, url, branch) VALUES ('r-a', 'ag-a', 'https://git/a', 'main'), ('r-b', 'ag-b', 'https://git/b', 'main')`)
	job := func(uid, name, source, owner, repo, deleted string) {
		exec(`INSERT INTO jobs (uid, name, source, run_type, command, synced_at, owner_agency, repo_id, deleted_at)
		      VALUES (?, ?, ?, 'bash', 'true', 't', ?, NULLIF(?, ''), NULLIF(?, ''))`, uid, name, source, owner, repo, deleted)
	}
	job("ja1", "both", "cronomicon", "ag-a", "", "")      // Alpha holds "both" in the app
	job("jg1", "both", "git", "global", "r-a", "")        // and in its repository: a collision
	job("ja2", "central", "cronomicon", "global", "", "") // the built-in agency's in-app job
	job("jg2", "central", "git", "global", "r-b", "")     // against Beta's file: a collision
	job("ja3", "other", "cronomicon", "ag-b", "", "")     // Beta's in-app job
	job("jg3", "other", "git", "global", "r-a", "")       // against Alpha's file: nothing
	job("jg4", "twogit", "git", "global", "r-a", "")      // two repositories' files: nothing
	job("jg5", "twogit", "git", "global", "r-b", "")
	exec(`INSERT INTO workflows (uid, name, source, steps, synced_at, owner_agency, repo_id, deleted_at) VALUES
	      ('wa1', 'flow', 'cronomicon', '[]', 't', 'ag-a', NULL, 't'),
	      ('wg1', 'flow', 'git', '[]', 't', 'ag-a', 'r-a', NULL)`) // binned in the app, still a collision
	exec(`INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency, repo_id) VALUES
	      ('sa1', 'nightly', 'cronomicon', '0 2 * * *', 'h', 'ag-a', NULL),
	      ('sg1', 'nightly', 'git', '0 3 * * *', 'h', 'ag-a', 'r-a'),
	      ('sa2', 'weekly', 'cronomicon', '0 2 * * 0', 'h', 'ag-b', NULL),
	      ('sg2', 'weekly', 'git', '0 3 * * 0', 'h', 'ag-a', 'r-a')`)

	found, err := NameCollisions(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range found {
		got = append(got, c.Kind+":"+c.Name+":"+c.AppAgencyID+"/"+c.GitAgencyID)
		if c.Kind == "workflow" && !c.AppBinned {
			t.Errorf("the binned in-app workflow is not said to be in the bin: %+v", c)
		}
	}
	want := "job:both:ag-a/ag-a job:central:global/ag-b schedule:nightly:ag-a/ag-a workflow:flow:ag-a/ag-a"
	if strings.Join(got, " ") != want {
		t.Fatalf("collisions = %v, want %s", got, want)
	}

	err = Migrate(pool)
	if !errors.Is(err, ErrNameCollisions) || !strings.Contains(err.Error(), `the job "both" (in the app: Alpha; in Git: Alpha)`) ||
		!strings.Contains(err.Error(), "in the recycle bin") || !strings.Contains(err.Error(), "Nothing was changed") {
		t.Fatalf("Migrate = %v", err)
	}
	if v, dirty, err := Status(pool); err != nil || dirty || v != lastSchema259 {
		t.Fatalf("after the refusal the schema is %d (dirty %v, %v), want %d untouched", v, dirty, err, lastSchema259)
	}

	// Resolved as the person would on 2.5.9: renamed, deleted, purged.
	exec(`UPDATE jobs SET name = 'both-app' WHERE uid = 'ja1'`)
	exec(`DELETE FROM jobs WHERE uid = 'ja2'`)
	exec(`DELETE FROM workflows WHERE uid = 'wa1'`)
	exec(`UPDATE schedules SET name = 'nightly-app' WHERE uid = 'sa1'`)
	if err := Migrate(pool); err != nil {
		t.Fatalf("Migrate once resolved: %v", err)
	}
	if v, _, _ := Status(pool); v < SchemaNameIndex {
		t.Fatalf("schema %d, want at least %d", v, SchemaNameIndex)
	}
	// The index: a Git schedule cannot take an in-app one's name in its agency,
	// a binned one included; another agency's is nothing to it.
	exec(`UPDATE schedules SET deleted_at = 't' WHERE uid = 'sa1'`)
	if _, err := pool.Exec(`INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency, repo_id) VALUES ('sg3', 'nightly-app', 'git', '0 4 * * *', 'h', 'ag-a', 'r-a')`); err == nil {
		t.Error("a Git schedule took the name of the agency's binned in-app one")
	}
	exec(`INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency, repo_id) VALUES ('sg4', 'nightly-app', 'git', '0 4 * * *', 'h', 'ag-b', 'r-b')`)
}

// A database older than the guard can read is brought to 2.5.9's schema
// first, asked there, and left there when it is refused.
func TestTheNameGuardOnAnOlderDatabase(t *testing.T) {
	pool, err := Open(filepath.Join(t.TempDir(), "old.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := MigrateTo(pool, nameGuardFloor-10); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency) VALUES
	      ('sa', 'nightly', 'cronomicon', '0 2 * * *', 'h', 'global'), ('sg', 'nightly', 'git', '0 3 * * *', 'h', 'global')`); err != nil {
		t.Fatal(err)
	}
	err = Migrate(pool)
	if !errors.Is(err, ErrNameCollisions) || !strings.Contains(err.Error(), "brought to 2.5.9's schema (1870)") {
		t.Fatalf("Migrate = %v", err)
	}
	if v, _, _ := Status(pool); v != lastSchema259 {
		t.Fatalf("schema %d, want %d", v, lastSchema259)
	}
}

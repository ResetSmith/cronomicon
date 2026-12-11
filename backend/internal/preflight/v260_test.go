package preflight

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
)

// DS1 (question 280): the 2.6.0 section, read from a 2.5.9 database, lists the
// bastion records the upgrade deletes and the host records it will dial
// directly, each under its agency (an imported record under its scope's); with
// none, it says there is nothing to do.
func TestThe260SectionListsWhatUsesABastion(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "pf260.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := db.MigrateTo(pool, 1870); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	empty, err := Build260(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	empty.Write(&b)
	if !strings.Contains(b.String(), "nothing to do") {
		t.Errorf("an installation with no bastion:\n%s", b.String())
	}

	for _, q := range []string{
		`INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'FIN', 't'), ('ag-tax', 'TAX', 't')`,
		`INSERT INTO bastions (id, hostname, name, address, port, created_at, owner_agency) VALUES ('b1', 'jump.tax', 'tax-jump', '10.9.0.1', 22, 't', 'ag-tax')`,
		`INSERT INTO scopes (id, name, source, created_at, owner_agency) VALUES ('sc-fin', 'fin-web', 'cronomicon', 't', 'ag-fin')`,
		`INSERT INTO ssh_hosts (id, hostname, port, via, scope_id, owner_agency, created_at) VALUES
		   ('h1', 'db1', 22, 'fin-jump', 'sc-fin', 'global', 't'),
		   ('h2', 'db2', 22, NULL, 'sc-fin', 'global', 't'),
		   ('h3', 'db3', 22, 'tax-jump', NULL, 'ag-tax', 't')`,
	} {
		if _, err := pool.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	rep, err := Build260(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	b.Reset()
	rep.Write(&b)
	out := b.String()
	for _, want := range []string{"Bastion records deleted (1)", "TAX: tax-jump", "Host records dialled directly from now on (2)",
		"FIN: db1 (through fin-jump)", "TAX: db3 (through tax-jump)"} {
		if !strings.Contains(out, want) {
			t.Errorf("the section does not say %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "db2") {
		t.Errorf("a host with no bastion is listed:\n%s", out)
	}
	if strings.Contains(out, "!!") || strings.Contains(out, "trusts a key for these bastions") {
		t.Errorf("a warning with no shared address and no trusted bastion:\n%s", out)
	}

	// The review of DS1, finding 1: a host behind a bastion whose own address a
	// bastion or a direct record also has reaches THAT machine once dialled
	// directly; and a key the local runner trusts for a bastion's address
	// vouches for whatever is dialled there next.
	for _, q := range []string{
		`UPDATE ssh_hosts SET address = '10.9.0.1' WHERE id = 'h3'`,          // the address of the bastion tax-jump
		`UPDATE ssh_hosts SET address = '10.0.0.2' WHERE id IN ('h1', 'h2')`, // db1 (via) and db2 (direct) share one
		// db1 imported for a scope at its own address, twice (an inventory cannot
		// name a bastion): the same host, not another machine, and said once.
		`INSERT INTO scopes (id, name, source, created_at, owner_agency) VALUES ('sc-fin2', 'fin-web2', 'cronomicon', 't', 'ag-fin'), ('sc-fin3', 'fin-web3', 'cronomicon', 't', 'ag-fin')`,
		`INSERT INTO ssh_hosts (id, hostname, address, port, scope_id, owner_agency, created_at) VALUES
		   ('h4', 'db1', '10.0.0.2', 22, 'sc-fin2', 'global', 't'), ('h5', 'db1', '10.0.0.2', 22, 'sc-fin3', 'global', 't')`,
		`INSERT INTO runners (id, name, kind, status, registered_at, created_at, owner_agency) VALUES ('rn-local', 'Local runner', 'server', 'online', 't', 't', 'global')`,
		`INSERT INTO host_key_ledger (batch_id, runner_id, runner_name, host, key_type, fingerprint, known_hosts_line, decision, source, actor, decided_at)
		   VALUES ('b', 'rn-local', 'Local runner', '10.9.0.1', 'ssh-ed25519', 'SHA256:x', '10.9.0.1 ssh-ed25519 AAAA', 'approved', 'pasted', 't', 't')`,
	} {
		if _, err := pool.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	if rep, err = Build260(ctx, pool); err != nil {
		t.Fatal(err)
	}
	b.Reset()
	rep.Write(&b)
	out = b.String()
	for _, want := range []string{"Host records whose own address another record also uses (2)",
		"FIN: db1 (10.0.0.2, also the host record db2)\n", "TAX: db3 (10.9.0.1, also the bastion tax-jump)",
		"trusts a key for these bastions' addresses (1)", "TAX: tax-jump (10.9.0.1)"} {
		if !strings.Contains(out, want) {
			t.Errorf("the section does not say %q:\n%s", want, out)
		}
	}
}

// The review of DS1, finding 2: the section reads the oldest schema it says
// it reads.
func TestThe260SectionReadsItsOldestSchema(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "pf260old.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := db.MigrateTo(pool, MinSchema260); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`INSERT INTO ssh_hosts (id, hostname, port, via, created_at) VALUES ('h1', 'db1', 22, 'jump', 't')`); err != nil {
		t.Fatal(err)
	}
	rep, err := Build260(context.Background(), pool)
	if err != nil || len(rep.Hosts) != 1 {
		t.Fatalf("at schema %d: %+v, %v", MinSchema260, rep, err)
	}
}

// DS-6 (question 273): the section lists each name an agency holds both in
// the app and in its repository, and what refers to it with which of the two
// it takes today: a Git workflow's step its own source, an in-app one's its
// pin, a reaction the uid it holds, a schedule binding its schedule's uid,
// and the trigger route refuses.
func TestThe260SectionListsTheNamesHeldTwice(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "pf260names.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := db.MigrateTo(pool, 1870); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'FIN', 't')`,
		`INSERT INTO git_repos (id, agency_id, url, branch) VALUES ('r-fin', 'ag-fin', 'https://git/fin', 'main')`,
		`INSERT INTO jobs (uid, name, source, run_type, command, synced_at, owner_agency, repo_id, deleted_at) VALUES
		   ('ja', 'backup', 'cronomicon', 'bash', 'true', 't', 'ag-fin', NULL, 't'),
		   ('jg', 'backup', 'git', 'bash', 'true', 't', 'global', 'r-fin', NULL)`,
		`INSERT INTO workflows (uid, name, source, steps, synced_at, owner_agency, repo_id) VALUES
		   ('wg', 'nightly-git', 'git', '[{"type":"job","name":"backup"}]', 't', 'ag-fin', 'r-fin'),
		   ('wa', 'nightly-app', 'cronomicon', '[{"type":"parallel","jobs":[{"type":"job","name":"backup","jobUid":"ja"}]}]', 't', 'ag-fin', NULL)`,
		`INSERT INTO reactions (owner_source, owner_kind, owner_name, name, on_source, on_kind, on_name, on_outcome, position, on_uid)
		   VALUES ('cronomicon', 'job', 'other', 'after-backup', 'git', 'job', 'backup', 'success', 0, 'jg')`,
		`INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency, repo_id) VALUES
		   ('sa', 'yearly', 'cronomicon', '0 2 1 1 *', 'h', 'ag-fin', NULL), ('sg', 'yearly', 'git', '0 3 1 1 *', 'h', 'ag-fin', 'r-fin')`,
		`INSERT INTO definition_schedules (owner_source, owner_kind, owner_name, name, cron, position, source_ref, owner_uid, schedule_uid)
		   VALUES ('git', 'job', 'backup', 'yearly', '0 3 1 1 *', 0, 'yearly', 'jg', 'sg')`,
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
	out := b.String()
	for _, want := range []string{
		"2.6.0 will REFUSE TO START", "file of a repository (2)",
		"the job backup: in the app FIN, in the recycle bin; in Git FIN",
		"a step of the Git workflow nightly-git takes the Git one",
		"a step of the in-app workflow nightly-app takes the one built in the app",
		"the reaction after-backup of the job other listens to the Git one",
		"the trigger route (POST /trigger/jobs/backup) refuses the name",
		"the schedule yearly: in the app FIN; in Git FIN",
		"the job backup follows the Git one",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the section does not say %q:\n%s", want, out)
		}
	}
}

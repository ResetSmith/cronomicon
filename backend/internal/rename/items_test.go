package rename_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/rename"
	"github.com/ResetSmith/cronomicon/internal/runref"
)

// 2.7.1 SR: renaming a scope and an SSH key.

func scope(t *testing.T, p *sql.DB, id, name, source, owner string) {
	t.Helper()
	exec(t, p, `INSERT INTO scopes (id, name, source, created_at, owner_agency, source_path) VALUES (?, ?, ?, 't', ?, ?)`,
		id, name, source, owner, map[bool]any{true: "scopes/" + name + ".ini", false: nil}[source == "git"])
	exec(t, p, `DELETE FROM scope_agencies WHERE scope_id = ?`, id)
	exec(t, p, `INSERT INTO scope_agencies (scope_id, agency_id) VALUES (?, ?)`, id, owner)
}

func scopedJob(t *testing.T, p *sql.DB, uid, name, source, owner, scopeName string) {
	t.Helper()
	repo, path := any(nil), any(nil)
	if source == "git" {
		repo, path = "repo-work", "jobs/"+name+".yaml"
	}
	exec(t, p, `INSERT INTO jobs (uid, name, source, run_type, command, scope, content_hash, created_at, owner_agency, repo_id, source_path)
		VALUES (?, ?, ?, 'bash', 'true', ?, 'h', 't', ?, ?, ?)`, uid, name, source, scopeName, owner, repo, path)
}

func secret(t *testing.T, p *sql.DB, id, key, scopeName, owner string, members ...string) {
	t.Helper()
	exec(t, p, `INSERT INTO secrets (id, key, scope, source, vault_ref, created_at, owner_agency) VALUES (?, ?, ?, 'vault', 'kv/x', 't', ?)`, id, key, scopeName, owner)
	if len(members) == 0 {
		members = []string{owner}
	}
	exec(t, p, `DELETE FROM secret_agencies WHERE secret_id = ?`, id)
	for _, m := range members {
		exec(t, p, `INSERT INTO secret_agencies (secret_id, agency_id) VALUES (?, ?)`, id, m)
	}
}

func key(t *testing.T, p *sql.DB, id, label, owner string, members ...string) {
	t.Helper()
	exec(t, p, `INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES (?, ?, 'stored', 't', ?)`, id, label, owner)
	if len(members) == 0 {
		members = []string{owner}
	}
	exec(t, p, `DELETE FROM ssh_credential_agencies WHERE credential_id = ?`, id)
	for _, m := range members {
		exec(t, p, `INSERT INTO ssh_credential_agencies (credential_id, agency_id) VALUES (?, ?)`, id, m)
	}
}

func bindKey(t *testing.T, p *sql.DB, ownerKind, ownerSource, ownerName, ownerUID, label, alias string) {
	t.Helper()
	exec(t, p, `INSERT INTO reference_bindings (owner_kind, owner_source, owner_name, owner_uid, ref_kind, ref_name, alias, created_at)
		VALUES (?, ?, ?, ?, 'key', ?, ?, 't')`, ownerKind, ownerSource, ownerName, ownerUID, label, alias)
}

func run(t *testing.T, p *sql.DB, id, status, scopeName, agencyName, cred, override string) {
	t.Helper()
	exec(t, p, `INSERT INTO runs (id, job_name, run_type, status, triggered_by, trigger_kind, created_at, scope, agencies_json, ssh_credential, override_json)
		VALUES (?, 'j', 'bash', ?, 'x', 'manual', 't', ?, ?, NULLIF(?, ''), NULLIF(?, ''))`, id, status, scopeName, `["`+agencyName+`"]`, cred, override)
}

func str(t *testing.T, p *sql.DB, q string, args ...any) string {
	t.Helper()
	var s sql.NullString
	if err := p.QueryRow(q, args...).Scan(&s); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
	return s.String
}

func inTx[R any](t *testing.T, p *sql.DB, f func(*sql.Tx) (R, error)) (R, error) {
	t.Helper()
	tx, err := p.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := f(tx)
	if err != nil {
		_ = tx.Rollback()
		return r, err
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return r, nil
}

func renameScope(t *testing.T, p *sql.DB, id, to string) (*rename.ScopeReport, error) {
	t.Helper()
	return inTx(t, p, func(tx *sql.Tx) (*rename.ScopeReport, error) {
		return rename.ApplyScope(context.Background(), tx, rename.ScopeRequest{ScopeID: id, NewName: to, Actor: "tester", At: at})
	})
}

func renameKey(t *testing.T, p *sql.DB, id, to string) (*rename.KeyReport, error) {
	t.Helper()
	return inTx(t, p, func(tx *sql.Tx) (*rename.KeyReport, error) {
		return rename.ApplyKey(context.Background(), tx, rename.KeyRequest{KeyID: id, NewName: to, Actor: "tester", At: at})
	})
}

func TestScopeRenameMovesWhatTheAppHolds(t *testing.T) {
	p := pool(t)
	scope(t, p, "s-work", "work-hosts", "cronomicon", agency)
	scope(t, p, "s-other", "work-hosts", "cronomicon", other) // another agency's scope of the name
	scopedJob(t, p, "u-app", "app", "cronomicon", agency, "work-hosts")
	scopedJob(t, p, "u-git", "gitjob", "git", agency, "work-hosts")
	scopedJob(t, p, "u-oth", "oth", "cronomicon", other, "work-hosts")
	scopedJob(t, p, "u-new", "waits", "cronomicon", agency, "prod-hosts") // names the new name already
	secret(t, p, "sec-own", "DB_PASS", "work-hosts", agency)
	secret(t, p, "sec-oth", "DB_PASS", "work-hosts", other)
	secret(t, p, "sec-shared", "SHARED", "work-hosts", other, other, agency) // a legacy row shared into the agency
	exec(t, p, `INSERT INTO env_vars (id, key, scope, value, created_at, owner_agency) VALUES ('v-own', 'REGION', 'work-hosts', 'eu', 't', ?)`, agency)
	exec(t, p, `DELETE FROM env_var_agencies WHERE env_var_id = 'v-own'`)
	exec(t, p, `INSERT INTO env_var_agencies (env_var_id, agency_id) VALUES ('v-own', ?)`, agency)
	run(t, p, "r-q", "queued", "work-hosts", "Work", "", `{"scope":"work-hosts","hosts":["h1"]}`)
	run(t, p, "r-q-oth", "queued", "work-hosts", "Other", "", "")
	run(t, p, "r-done", "success", "work-hosts", "Work", "", "")
	exec(t, p, `INSERT INTO pending_runs (id, kind, name, source, scope, run_at, scheduled_by, created_at, status, params_json, owner_uid)
		VALUES ('pr1', 'job', 'app', 'cronomicon', 'work-hosts', 't', 'x', 't', 'pending', ?, 'u-app')`,
		`{"JobName":"app","Scope":"work-hosts","ReactionDepth":2,"OverrideJSON":"{\"scope\":\"work-hosts\"}"}`)
	exec(t, p, `INSERT INTO definition_revisions (id, kind, source, name, revision_no, action, actor, created_at, snapshot_json, snapshot_digest, uid)
		VALUES ('rev1', 'job', 'cronomicon', 'app', 1, 'created', 'x', 't', '{"name":"app","scope":"work-hosts"}', 'd', 'u-app')`)
	exec(t, p, `INSERT INTO runners (id, name, kind, status, registered_at, created_at, owner_agency, inventory) VALUES ('rn-local', 'segment', 'agent', 'online', 't', 't', ?, 'local')`, agency)

	exec(t, p, `INSERT INTO pending_host_keys (id, runner_id, host, key_type, fingerprint, known_hosts_line, scanned_at, scope_id, scope_name)
		VALUES ('pk1', 'rn-local', 'h1', 'ssh-ed25519', 'f', 'l', 't', 's-work', 'work-hosts'),
		       ('pk2', 'rn-local', 'h2', 'ssh-ed25519', 'f', 'l', 't', 's-other', 'work-hosts')`)
	rep, err := renameScope(t, p, "s-work", "prod-hosts")
	if err != nil {
		t.Fatal(err)
	}
	if got := str(t, p, `SELECT scope_name FROM pending_host_keys WHERE id = 'pk1'`) + "/" + str(t, p, `SELECT scope_name FROM pending_host_keys WHERE id = 'pk2'`); got != "prod-hosts/work-hosts" {
		t.Errorf("pending host keys' labels: %q", got)
	}
	if got := str(t, p, `SELECT name FROM scopes WHERE id = 's-work'`); got != "prod-hosts" {
		t.Errorf("scope name %q", got)
	}
	for q, want := range map[string]string{
		`SELECT scope FROM jobs WHERE uid = 'u-app'`:                                                                     "prod-hosts",
		`SELECT scope FROM jobs WHERE uid = 'u-git'`:                                                                     "work-hosts", // the file's
		`SELECT scope FROM jobs WHERE uid = 'u-oth'`:                                                                     "work-hosts",
		`SELECT scope FROM secrets WHERE id = 'sec-own'`:                                                                 "prod-hosts",
		`SELECT scope FROM secrets WHERE id = 'sec-oth'`:                                                                 "work-hosts",
		`SELECT scope FROM secrets WHERE id = 'sec-shared'`:                                                              "work-hosts",
		`SELECT scope FROM env_vars WHERE id = 'v-own'`:                                                                  "prod-hosts",
		`SELECT scope FROM runs WHERE id = 'r-q'`:                                                                        "prod-hosts",
		`SELECT json_extract(override_json, '$.scope') FROM runs WHERE id = 'r-q'`:                                       "prod-hosts",
		`SELECT scope FROM runs WHERE id = 'r-q-oth'`:                                                                    "work-hosts",
		`SELECT scope FROM runs WHERE id = 'r-done'`:                                                                     "work-hosts", // history
		`SELECT scope FROM pending_runs WHERE id = 'pr1'`:                                                                "prod-hosts",
		`SELECT json_extract(params_json, '$.Scope') FROM pending_runs WHERE id = 'pr1'`:                                 "prod-hosts",
		`SELECT json_extract(json_extract(params_json, '$.OverrideJSON'), '$.scope') FROM pending_runs WHERE id = 'pr1'`: "prod-hosts",
		`SELECT json_type(params_json, '$.OverrideJSON') FROM pending_runs WHERE id = 'pr1'`:                             "text",
		`SELECT json_extract(params_json, '$.ReactionDepth') FROM pending_runs WHERE id = 'pr1'`:                         "2",
		`SELECT json_extract(snapshot_json, '$.scope') FROM definition_revisions WHERE id = 'rev1'`:                      "prod-hosts",
	} {
		if got := str(t, p, q); got != want {
			t.Errorf("%s = %q, want %q", q, got, want)
		}
	}
	blob := str(t, p, `SELECT snapshot_json FROM definition_revisions WHERE id = 'rev1'`)
	if got := str(t, p, `SELECT snapshot_digest FROM definition_revisions WHERE id = 'rev1'`); got != rename.Digest(blob) {
		t.Errorf("a rewritten version's digest is its own: %q", got)
	}
	if len(rep.Jobs) != 1 || rep.Jobs[0].UID != "u-app" || len(rep.Rows) != 2 || rep.WaitingRuns != 1 || rep.DeferredRuns != 1 || rep.Revisions != 1 {
		t.Errorf("moved: %+v", rep)
	}
	if len(rep.GitJobs) != 1 || rep.GitJobs[0].Path != "jobs/gitjob.yaml" || !rep.NeedsAck() {
		t.Errorf("a Git job file is listed and needs the word: %+v", rep.GitJobs)
	}
	if len(rep.StopReaching) != 1 || rep.StopReaching[0].Key != "SHARED" {
		t.Errorf("a shared row stays and is listed: %+v", rep.StopReaching)
	}
	if len(rep.LocalInventory) != 1 || rep.LocalInventory[0].Name != "segment" {
		t.Errorf("a runner on its own inventory is listed: %+v", rep.LocalInventory)
	}
	if len(rep.AlreadyJobs) != 1 || rep.AlreadyJobs[0].UID != "u-new" {
		t.Errorf("a job already naming the new name is listed: %+v", rep.AlreadyJobs)
	}
}

func TestScopeRenameRefusals(t *testing.T) {
	p := pool(t)
	scope(t, p, "s-work", "work-hosts", "cronomicon", agency)
	scope(t, p, "s-taken", "prod-hosts", "cronomicon", agency)
	scope(t, p, "s-git", "git-hosts", "git", agency)
	if _, err := renameScope(t, p, "s-work", "prod-hosts"); !errors.Is(err, rename.ErrScopeNameInUse) {
		t.Errorf("a name the agency holds: %v", err)
	}
	if _, err := renameScope(t, p, "s-git", "x"); !errors.Is(err, rename.ErrScopeInGit) {
		t.Errorf("a Git scope: %v", err)
	}
	if _, err := renameScope(t, p, "s-work", " lead"); !errors.Is(err, rename.ErrScopeBadName) {
		t.Errorf("a padded name: %v", err)
	}
	if _, err := renameScope(t, p, "nope", "x"); !errors.Is(err, rename.ErrNotFound) {
		t.Errorf("no scope: %v", err)
	}

	secret(t, p, "a", "TOKEN", "work-hosts", agency)
	secret(t, p, "b", "TOKEN", "new-hosts", agency)
	var clash *rename.RowClash
	if _, err := renameScope(t, p, "s-work", "new-hosts"); !errors.As(err, &clash) || clash.Rows[0].Key != "TOKEN" {
		t.Errorf("a key on both names: %v", err)
	}
	exec(t, p, `DELETE FROM secrets WHERE id = 'b'`)

	run(t, p, "r-run", "running", "work-hosts", "Work", "", "")
	run(t, p, "r-q", "queued", "work-hosts", "Work", "", "")
	var busy *rename.ScopeBusy
	if _, err := renameScope(t, p, "s-work", "new-hosts"); !errors.As(err, &busy) || busy.Running != 1 {
		t.Errorf("a running run: %v", err)
	}
	if got := str(t, p, `SELECT scope FROM runs WHERE id = 'r-q'`); got != "work-hosts" {
		t.Errorf("a refused rename moves nothing: %q", got)
	}
}

func TestKeyRenameMovesWhatResolvesToIt(t *testing.T) {
	p := pool(t)
	key(t, p, "k-work", "deploy", agency)
	key(t, p, "k-oth", "deploy", other) // another agency's key of the label
	scopedJob(t, p, "u-app", "app", "cronomicon", agency, "work-hosts")
	scopedJob(t, p, "u-git", "gitjob", "git", agency, "work-hosts")
	scopedJob(t, p, "u-oth", "oth", "cronomicon", other, "work-hosts")
	exec(t, p, `UPDATE jobs SET ssh_credential = 'deploy'`)
	bindKey(t, p, "job", "cronomicon", "app", "u-app", "deploy", "")
	bindKey(t, p, "job", "git", "gitjob", "u-git", "deploy", "SSH")
	bindKey(t, p, "job", "cronomicon", "oth", "u-oth", "deploy", "")
	run(t, p, "r-q", "queued", "work-hosts", "Work", "deploy",
		`{"sshCredential":"deploy","references":[{"kind":"key","name":"deploy"},{"kind":"secret","name":"deploy"}]}`)
	run(t, p, "r-q-oth", "queued", "work-hosts", "Other", "deploy", "")
	exec(t, p, `INSERT INTO pending_runs (id, kind, name, source, scope, run_at, scheduled_by, created_at, status, params_json, owner_uid)
		VALUES ('pr1', 'job', 'app', 'cronomicon', 'work-hosts', 't', 'x', 't', 'pending', ?, 'u-app')`,
		`{"JobName":"app","SSHCredential":"deploy","OverrideJSON":"{\"references\":[{\"kind\":\"key\",\"name\":\"deploy\",\"as\":\"MINE\"}]}"}`)
	exec(t, p, `INSERT INTO ssh_hosts (id, hostname, port, created_at, auth_key_env_var, owner_agency) VALUES ('h-hand', 'bastion1', 22, 't', 'CRONOMICON_KEY_deploy', ?)`, agency)
	exec(t, p, `INSERT INTO definition_revisions (id, kind, source, name, revision_no, action, actor, created_at, snapshot_json, snapshot_digest, uid)
		VALUES ('rev1', 'job', 'cronomicon', 'app', 1, 'created', 'x', 't', '{"name":"app","sshCredential":"deploy"}', 'd', 'u-app')`)
	// A job that logs in with another key now, saved when it used this one.
	scopedJob(t, p, "u-then", "then", "cronomicon", agency, "work-hosts")
	exec(t, p, `UPDATE jobs SET ssh_credential = 'other' WHERE uid = 'u-then'`)
	exec(t, p, `INSERT INTO definition_revisions (id, kind, source, name, revision_no, action, actor, created_at, snapshot_json, snapshot_digest, uid)
		VALUES ('rev2', 'job', 'cronomicon', 'then', 1, 'created', 'x', 't', '{"name":"then","sshCredential":"deploy"}', 'd', 'u-then'),
		       ('rev3', 'job', 'cronomicon', 'oth', 1, 'created', 'x', 't', '{"name":"oth","sshCredential":"deploy"}', 'd', 'u-oth')`)

	rep, err := renameKey(t, p, "k-work", "deploy_prod")
	if err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]string{
		`SELECT label FROM ssh_credentials WHERE id = 'k-work'`:                                                                       "deploy_prod",
		`SELECT label FROM ssh_credentials WHERE id = 'k-oth'`:                                                                        "deploy",
		`SELECT ref_name || '/' || alias FROM reference_bindings WHERE owner_uid = 'u-app'`:                                           "deploy_prod/deploy", // the script still reads CRONOMICON_KEY_deploy
		`SELECT ref_name || '/' || alias FROM reference_bindings WHERE owner_uid = 'u-git'`:                                           "deploy_prod/SSH",    // a Git job's binding is the app's
		`SELECT ref_name || '/' || alias FROM reference_bindings WHERE owner_uid = 'u-oth'`:                                           "deploy/",
		`SELECT ssh_credential FROM jobs WHERE uid = 'u-app'`:                                                                         "deploy_prod",
		`SELECT ssh_credential FROM jobs WHERE uid = 'u-git'`:                                                                         "deploy", // the file's
		`SELECT ssh_credential FROM jobs WHERE uid = 'u-oth'`:                                                                         "deploy",
		`SELECT ssh_credential FROM runs WHERE id = 'r-q'`:                                                                            "deploy_prod",
		`SELECT json_extract(override_json, '$.sshCredential') FROM runs WHERE id = 'r-q'`:                                            "deploy_prod",
		`SELECT json_extract(override_json, '$.references[0].name') FROM runs WHERE id = 'r-q'`:                                       "deploy_prod",
		`SELECT json_extract(override_json, '$.references[0].as') FROM runs WHERE id = 'r-q'`:                                         "deploy",
		`SELECT json_extract(override_json, '$.references[1].name') FROM runs WHERE id = 'r-q'`:                                       "deploy", // a secret of the name
		`SELECT ssh_credential FROM runs WHERE id = 'r-q-oth'`:                                                                        "deploy",
		`SELECT json_extract(params_json, '$.SSHCredential') FROM pending_runs WHERE id = 'pr1'`:                                      "deploy_prod",
		`SELECT json_extract(json_extract(params_json, '$.OverrideJSON'), '$.references[0].name') FROM pending_runs WHERE id = 'pr1'`: "deploy_prod",
		`SELECT json_extract(json_extract(params_json, '$.OverrideJSON'), '$.references[0].as') FROM pending_runs WHERE id = 'pr1'`:   "MINE",
		`SELECT auth_key_env_var FROM ssh_hosts WHERE id = 'h-hand'`:                                                                  "CRONOMICON_KEY_deploy_prod",
		`SELECT json_extract(snapshot_json, '$.sshCredential') FROM definition_revisions WHERE id = 'rev1'`:                           "deploy_prod",
		`SELECT json_extract(snapshot_json, '$.sshCredential') FROM definition_revisions WHERE id = 'rev2'`:                           "deploy_prod",
		`SELECT json_extract(snapshot_json, '$.sshCredential') FROM definition_revisions WHERE id = 'rev3'`:                           "deploy", // another agency's key
	} {
		if got := str(t, p, q); got != want {
			t.Errorf("%s = %q, want %q", q, got, want)
		}
	}
	if len(rep.Bindings) != 2 || len(rep.LoginJobs) != 1 || rep.WaitingRuns != 1 || rep.DeferredRuns != 1 || len(rep.HostRecords) != 1 || rep.Revisions != 2 {
		t.Errorf("moved: %+v", rep)
	}
	if len(rep.GitJobs) != 1 || rep.GitJobs[0].UID != "u-git" || !rep.NeedsAck() {
		t.Errorf("a Git job file logging in with it is listed: %+v", rep.GitJobs)
	}
}

func TestKeyRenameRefusals(t *testing.T) {
	p := pool(t)
	key(t, p, "k-work", "deploy", agency)
	key(t, p, "k-taken", "taken", agency)
	if _, err := renameKey(t, p, "k-work", "taken"); !errors.Is(err, rename.ErrKeyNameInUse) {
		t.Errorf("a label the agency holds: %v", err)
	}
	var bad *rename.KeyBadName
	if _, err := renameKey(t, p, "k-work", "has-dash"); !errors.As(err, &bad) {
		t.Errorf("a label no binding could name: %v", err)
	}
	scopedJob(t, p, "u-app", "app", "cronomicon", agency, "work-hosts")
	bindKey(t, p, "job", "cronomicon", "app", "u-app", "deploy", "")
	bindKey(t, p, "job", "cronomicon", "app", "u-app", "deploy_prod", "deploy")
	var clash *rename.BindingClash
	if _, err := renameKey(t, p, "k-work", "deploy_prod"); !errors.As(err, &clash) {
		t.Errorf("a binding the rename would write already exists: %v", err)
	}
	exec(t, p, `DELETE FROM reference_bindings WHERE ref_name = 'deploy_prod'`)
	exec(t, p, `INSERT INTO runs (id, job_name, job_uid, run_type, status, triggered_by, trigger_kind, created_at, agencies_json)
		VALUES ('r-run', 'app', 'u-app', 'bash', 'running', 'x', 'manual', 't', '["Work"]')`)
	var busy *rename.KeyBusy
	if _, err := renameKey(t, p, "k-work", "deploy_prod"); !errors.As(err, &busy) || busy.Running != 1 {
		t.Errorf("a running run of a job binding it: %v", err)
	}
	if got := str(t, p, `SELECT label FROM ssh_credentials WHERE id = 'k-work'`); got != "deploy" {
		t.Errorf("a refused rename changes nothing: %q", got)
	}
}

// TestKeyRenameResolvesAsBefore walks every arrangement of a label held by
// the agency, by another agency, and by a legacy key shared into both, and
// every choice of the one renamed: a binding that found the renamed key finds
// it after, and every other binding finds what it found before (plan 2.3a).
func TestKeyRenameResolvesAsBefore(t *testing.T) {
	type cand struct {
		id, owner string
		members   []string
	}
	cands := []cand{
		{"k-work", agency, []string{agency}},
		{"k-oth", other, []string{other}},
		{"k-shared", "ag-third", []string{agency, other}}, // a legacy key of a third agency shared into both: no run of theirs finds it (pickOwned)
	}
	jobs := []struct{ uid, owner string }{{"u-w", agency}, {"u-o", other}}
	agencyName := map[string]string{agency: "Work", other: "Other"}
	for mask := 1; mask < 1<<len(cands); mask++ {
		for pick := range cands {
			if mask&(1<<pick) == 0 {
				continue
			}
			t.Run(fmt.Sprintf("set%d/rename-%s", mask, cands[pick].id), func(t *testing.T) {
				p := pool(t)
				exec(t, p, `INSERT INTO agencies (id, name, created_at) VALUES ('ag-third', 'Third', 't')`)
				for i, c := range cands {
					if mask&(1<<i) != 0 {
						key(t, p, c.id, "deploy", c.owner, c.members...)
					}
				}
				for _, j := range jobs {
					scopedJob(t, p, j.uid, j.uid, "cronomicon", j.owner, "work-hosts")
					bindKey(t, p, "job", "cronomicon", j.uid, j.uid, "deploy", "")
				}
				resolve := func(label, owner string) string {
					id, found, err := runref.LookupEntityID(context.Background(), p, runref.KindKey, label, "", []string{agencyName[owner]})
					if errors.Is(err, runref.ErrAmbiguousReference) {
						return "ambiguous"
					}
					if err != nil {
						t.Fatal(err)
					}
					if !found {
						return ""
					}
					return id
				}
				before := map[string]string{}
				for _, j := range jobs {
					before[j.uid] = resolve("deploy", j.owner)
				}
				if _, err := renameKey(t, p, cands[pick].id, "deploy_new"); err != nil {
					t.Fatal(err)
				}
				for _, j := range jobs {
					label := str(t, p, `SELECT ref_name FROM reference_bindings WHERE owner_uid = ?`, j.uid)
					after := resolve(label, j.owner)
					if before[j.uid] == cands[pick].id && after != cands[pick].id {
						t.Errorf("%s found the renamed key and now finds %q (label %q)", j.uid, after, label)
					}
					if before[j.uid] != cands[pick].id && after != before[j.uid] {
						t.Errorf("%s found %q and now finds %q (label %q)", j.uid, before[j.uid], after, label)
					}
				}
			})
		}
	}
}

// TestScopeRenameResolvesAsBefore is the same walk for a scope's secrets: a
// run of the agency's job on the renamed scope finds what it found before,
// except a shared row on the old name, which stays (other agencies' scopes of
// the name use it) and is listed as no longer reaching it.
func TestScopeRenameResolvesAsBefore(t *testing.T) {
	type cand struct {
		id, scope, owner string
		members          []string
	}
	cands := []cand{
		{"s-own", "work-hosts", agency, []string{agency}},
		{"s-wide", "", agency, []string{agency}},
		{"s-oth", "work-hosts", other, []string{other}},
		{"s-shared", "work-hosts", "global", []string{other, agency}}, // a legacy row shared into both
	}
	for mask := 1; mask < 1<<len(cands); mask++ {
		t.Run(fmt.Sprintf("set%d", mask), func(t *testing.T) {
			p := pool(t)
			scope(t, p, "sc", "work-hosts", "cronomicon", agency)
			for i, c := range cands {
				if mask&(1<<i) != 0 {
					secret(t, p, c.id, "TOKEN", c.scope, c.owner, c.members...)
				}
			}
			resolve := func(scopeName string) string {
				id, found, err := runref.LookupEntityID(context.Background(), p, runref.KindSecret, "TOKEN", scopeName, []string{"Work"})
				if errors.Is(err, runref.ErrAmbiguousReference) {
					return "ambiguous"
				}
				if err != nil {
					t.Fatal(err)
				}
				if !found {
					return ""
				}
				return id
			}
			before := resolve("work-hosts")
			rep, err := renameScope(t, p, "sc", "prod-hosts")
			if err != nil {
				t.Fatal(err)
			}
			after := resolve("prod-hosts")
			listed := map[string]bool{}
			for _, r := range rep.StopReaching {
				listed[r.Key] = true
			}
			var beforeOwner string
			if before != "" && before != "ambiguous" {
				beforeOwner = str(t, p, `SELECT owner_agency FROM secrets WHERE id = ?`, before)
			}
			switch {
			case before == "" || before == "ambiguous" || beforeOwner == agency:
				if after != before {
					t.Errorf("found %q, now %q", before, after)
				}
			default:
				if !listed["TOKEN"] {
					t.Errorf("found the shared %q, now %q, and the rename did not say so", before, after)
				}
			}
		})
	}
}

var _ = json.Marshal

// The review of 2.7.1 (2026-12-19): a binding clash is judged on the job's
// own bindings (by uid), never on another agency's job of the same name; and
// a running run that reaches a host record naming the key holds the rename.
func TestKeyRenameReviewCases(t *testing.T) {
	t.Run("another agency's job of the name is not a clash", func(t *testing.T) {
		p := pool(t)
		key(t, p, "k-work", "deploy", agency)
		key(t, p, "k-ops", "ops", other)
		scopedJob(t, p, "u-work", "backup", "cronomicon", agency, "work-hosts")
		scopedJob(t, p, "u-oth", "backup", "cronomicon", other, "other-hosts")
		bindKey(t, p, "job", "cronomicon", "backup", "u-work", "deploy", "")
		bindKey(t, p, "job", "cronomicon", "backup", "u-oth", "ops", "deploy")
		if _, err := renameKey(t, p, "k-work", "ops"); err != nil {
			t.Fatalf("refused on the other agency's binding: %v", err)
		}
		if got := str(t, p, `SELECT ref_name || ' as ' || alias FROM reference_bindings WHERE owner_uid = 'u-work'`); got != "ops as deploy" {
			t.Errorf("the agency's binding is %q", got)
		}
		if got := str(t, p, `SELECT ref_name || ' as ' || alias FROM reference_bindings WHERE owner_uid = 'u-oth'`); got != "ops as deploy" {
			t.Errorf("the other agency's binding is %q", got)
		}
	})
	t.Run("a running run reaching a host record that names it", func(t *testing.T) {
		p := pool(t)
		key(t, p, "k-work", "deploy", agency)
		scope(t, p, "sc-work", "work-hosts", "cronomicon", agency)
		exec(t, p, `INSERT INTO scope_hosts (scope_id, host) VALUES ('sc-work', 'h1')`)
		exec(t, p, `INSERT INTO ssh_hosts (id, hostname, port, created_at, auth_key_env_var, owner_agency) VALUES ('host-1', 'h1', 22, 't', 'CRONOMICON_KEY_deploy', ?)`, agency)
		run(t, p, "r-run", "running", "work-hosts", "Work", "", "")
		var busy *rename.KeyBusy
		if _, err := renameKey(t, p, "k-work", "deploy_prod"); !errors.As(err, &busy) {
			t.Fatalf("a running run on a scope whose host record names the key: %v", err)
		}
		if got := str(t, p, `SELECT auth_key_env_var FROM ssh_hosts WHERE id = 'host-1'`); got != "CRONOMICON_KEY_deploy" {
			t.Errorf("a refused rename changed the record: %q", got)
		}
		exec(t, p, `UPDATE runs SET status = 'success' WHERE id = 'r-run'`)
		if _, err := renameKey(t, p, "k-work", "deploy_prod"); err != nil {
			t.Fatalf("once the run ended: %v", err)
		}
		if got := str(t, p, `SELECT auth_key_env_var FROM ssh_hosts WHERE id = 'host-1'`); got != "CRONOMICON_KEY_deploy_prod" {
			t.Errorf("the record names %q", got)
		}
	})
}

// The review of 2.7.1: the built-in agency's variables and secrets on a
// scope's name are read by every agency's scope of that name. Renaming the
// built-in agency's scope of it is refused while another scope has the name,
// and allowed once none does.
func TestScopeRenameKeepsTheBuiltInAgencysSharedRows(t *testing.T) {
	p := pool(t)
	scope(t, p, "sc-g", "shared-hosts", "cronomicon", "global")
	scope(t, p, "sc-w", "shared-hosts", "cronomicon", agency)
	secret(t, p, "s-g", "DB_PASS", "shared-hosts", "global")
	var shared *rename.ScopeRowsShared
	if _, err := renameScope(t, p, "sc-g", "core-hosts"); !errors.As(err, &shared) || shared.Scopes != 1 || shared.Rows != 1 {
		t.Fatalf("another agency's scope reads its rows: %v", err)
	}
	if got := str(t, p, `SELECT scope FROM secrets WHERE id = 's-g'`); got != "shared-hosts" {
		t.Errorf("a refused rename moved the secret: %q", got)
	}
	// The agency's own scope of the name renames as before: the built-in
	// agency's row stays where it is.
	if _, err := renameScope(t, p, "sc-w", "work-hosts"); err != nil {
		t.Fatalf("the agency's scope: %v", err)
	}
	if got := str(t, p, `SELECT scope FROM secrets WHERE id = 's-g'`); got != "shared-hosts" {
		t.Errorf("the agency's rename moved the built-in agency's secret: %q", got)
	}
	if _, err := renameScope(t, p, "sc-g", "core-hosts"); err != nil {
		t.Fatalf("no other scope of the name: %v", err)
	}
	if got := str(t, p, `SELECT scope FROM secrets WHERE id = 's-g'`); got != "core-hosts" {
		t.Errorf("the secret is on %q", got)
	}
}

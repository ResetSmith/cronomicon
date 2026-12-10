package notices_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/notices"
	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// keysFixture: two agencies, FIN and TAX, with their keys and runners.
func keysFixture(t *testing.T) func(...string) map[string]notices.Notice {
	t.Helper()
	pool := open(t)
	mustExec(t, pool, `INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'FIN', 't'), ('ag-tax', 'TAX', 't')`)
	key := func(id, label, owner string, restricted int, fp string, members ...string) {
		mustExec(t, pool, `INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency, runner_restricted, fingerprint)
		                   VALUES (?, ?, 'stored', 't', ?, ?, ?)`, id, label, owner, restricted, fp)
		for _, m := range members {
			mustExec(t, pool, `INSERT INTO ssh_credential_agencies (credential_id, agency_id) VALUES (?, ?)`, id, m)
		}
	}
	// FIN: two unrestricted keys, one restricted and assigned, one restricted
	// and assigned to nobody (bound by a job and named by a queued run), one
	// restricted, assigned to nobody and unused, one assigned to a runner that
	// is gone; a key still shared with TAX since before 2.3.0. The
	// administration's key is never counted.
	key("k-open1", "open1", "ag-fin", 0, "", "ag-fin")
	key("k-open2", "open2", "ag-fin", 0, "SHA256:match", "ag-fin")
	key("k-held", "held", "ag-fin", 1, "", "ag-fin")
	key("k-orphan", "orphan", "ag-fin", 1, "", "ag-fin")
	key("k-idle", "idle", "ag-fin", 1, "", "ag-fin")
	key("k-ghost", "ghost", "ag-fin", 1, "", "ag-fin")
	key("k-legacy", "legacy", "ag-fin", 0, "", "ag-fin", "ag-tax")
	key("k-admin", "admin", "global", 0, "")

	runner := func(id, name, owner string, storage any, toolchains, managed any) {
		mustExec(t, pool, `INSERT INTO runners (id, name, status, registered_at, created_at, owner_agency, secret_storage, toolchains, managed_settings, protocol_version)
		                   VALUES (?, ?, 'online', 't', 't', ?, ?, ?, ?, ?)`, id, name, owner, storage, toolchains, managed, runnerproto.ProtocolVersion)
	}
	runner("rn-mem", "fin-mem", "ag-fin", "memory", `{"localKeys":[]}`, nil)
	runner("rn-disk", "fin-disk", "ag-fin", "disk", `{"localKeys":[{"name":"deploy","source":"key-dir","fingerprint":"SHA256:match"},{"name":"other","source":"env","fingerprint":"unreadable"}]}`, nil)
	runner("rn-quiet", "tax-quiet", "ag-tax", nil, nil, `{"localKeys":false}`)
	mustExec(t, pool, `INSERT INTO runner_keys (credential_id, runner_id, runner_name, granted_at) VALUES
	                   ('k-held', 'rn-mem', 'fin-mem', 't'), ('k-ghost', 'rn-old', 'fin-old', 't')`)
	mustExec(t, pool, `INSERT INTO jobs (name, source, run_type, scope, synced_at, owner_agency, uid) VALUES ('deploy', 'git', 'ansible', 'hosts', 't', 'ag-fin', 'uid-deploy')`)
	mustExec(t, pool, `INSERT INTO reference_bindings (owner_kind, owner_source, owner_name, owner_uid, ref_kind, ref_name, created_at)
	                   VALUES ('job', 'git', 'deploy', 'uid-deploy', 'key', 'orphan', 't')`)
	// A binding from before the uid, found by source and name.
	mustExec(t, pool, `INSERT INTO jobs (name, source, run_type, scope, synced_at, owner_agency, uid) VALUES ('old', 'cronomicon', 'bash', 'hosts', 't', 'ag-fin', 'uid-old')`)
	mustExec(t, pool, `INSERT INTO reference_bindings (owner_kind, owner_source, owner_name, ref_kind, ref_name, created_at)
	                   VALUES ('job', 'cronomicon', 'old', 'key', 'idle2', 't')`)
	key("k-idle2", "idle2", "ag-fin", 1, "", "ag-fin")
	mustExec(t, pool, `INSERT INTO runs (id, job_name, job_source, run_type, agencies_json, status, triggered_by, trigger_kind, executor, created_at, ssh_credential, owner_agency)
	                   VALUES ('run1', 'other', 'git', 'bash', '["FIN"]', 'queued', 't', 'manual', 'runner', 't', 'orphan', 'ag-fin'),
	                          ('run2', 'other', 'git', 'bash', '["FIN"]', 'queued', 't', 'manual', 'runner', 't', 'held', 'ag-fin')`)

	return func(stmts ...string) map[string]notices.Notice {
		t.Helper()
		for _, s := range stmts {
			mustExec(t, pool, s)
		}
		if err := notices.RunChecks(context.Background(), pool); err != nil {
			t.Fatal(err)
		}
		all := map[string]notices.Notice{}
		for _, kind := range []string{notices.KindKeyUnrestricted, notices.KindKeyUnassignedInUse, notices.KindKeyRunnerGone,
			notices.KindRunnerStorageOnDisk, notices.KindRunnerLocalKeys} {
			for subject, n := range openOf(t, pool, kind) {
				all[kind+"|"+subject] = n
			}
		}
		return all
	}
}

func wantDetail(t *testing.T, got map[string]notices.Notice, key, agency string, says, not []string) {
	t.Helper()
	n, ok := got[key]
	if !ok {
		t.Errorf("no %s notice; open: %v", key, keysOf(got))
		return
	}
	if n.AgencyID != agency {
		t.Errorf("%s is filed under %s, want %s", key, n.AgencyID, agency)
	}
	for _, s := range says {
		if !strings.Contains(n.Detail, s) {
			t.Errorf("%s does not say %q: %s", key, s, n.Detail)
		}
	}
	for _, s := range not {
		if strings.Contains(n.Detail, s) {
			t.Errorf("%s says %q: %s", key, s, n.Detail)
		}
	}
}

func keysOf(m map[string]notices.Notice) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestKeysByRunnerNoticesFindAndResolveTheirConditions: RK3's five notices.
func TestKeysByRunnerNoticesFindAndResolveTheirConditions(t *testing.T) {
	check := keysFixture(t)
	got := check()

	// key_unrestricted: FIN's two, counted; the shared one under the built-in
	// agency (a global administrator's to restrict); the administration's none.
	wantDetail(t, got, "key_unrestricted|ag-fin", "ag-fin", []string{"2 SSH keys in FIN", "open1, open2"}, []string{"legacy", "admin"})
	wantDetail(t, got, "key_unrestricted|shared", "global", []string{"FIN: legacy", "global administrator"}, nil)

	// key_unassigned_in_use: orphan (a run waits, a job binds it); not held
	// (assigned), not idle (in no use), not the run waiting on held.
	wantDetail(t, got, "key_unassigned_in_use|ag-fin", "ag-fin",
		[]string{"orphan (a run waits for it; jobs bind it)", "idle2 (jobs bind it)", "moves to another agency"}, []string{"idle,", "idle (", "held"})

	// key_runner_gone: ghost → fin-old.
	wantDetail(t, got, "key_runner_gone|ag-fin", "ag-fin", []string{"ghost → fin-old"}, nil)

	// runner_storage_on_disk: the disk runner and the one that never said;
	// not the memory one.
	wantDetail(t, got, "runner_storage_on_disk|rn-disk", "ag-fin", []string{"fin-disk writes", "to disk"}, []string{"refuses"})
	wantDetail(t, got, "runner_storage_on_disk|rn-quiet", "ag-tax", []string{"has not said"}, nil)
	if _, ok := got["runner_storage_on_disk|rn-mem"]; ok {
		t.Error("a runner that reports memory is noticed")
	}
	// A row still at an older protocol is refused on every poll: its notice
	// would send its owner to the wrong fix. Checked at the end (below).

	// runner_local_keys: the runner with keys, with the stored key it matches.
	wantDetail(t, got, "runner_local_keys|rn-disk", "ag-fin",
		[]string{"keeps 2 SSH keys", "deploy (key-dir, the stored key open2)", "other (env)", "Allow keys kept on this runner"}, nil)
	if len(got) != 7 {
		t.Errorf("open notices: %v, want 7", keysOf(got))
	}

	// The refusal, when FIN turns it on, is said on the disk runner's notice.
	got = check(`UPDATE agencies SET refuse_disk_storage = 1 WHERE id = 'ag-fin'`)
	wantDetail(t, got, "runner_storage_on_disk|rn-disk", "ag-fin", []string{"Its agency refuses such runners"}, nil)

	// Each condition put right resolves its notice.
	got = check(
		`UPDATE ssh_credentials SET runner_restricted = 1 WHERE id IN ('k-open1', 'k-open2', 'k-legacy')`,
		`INSERT INTO runner_keys (credential_id, runner_id, granted_at) VALUES ('k-orphan', 'rn-mem', 't'), ('k-idle2', 'rn-mem', 't')`,
		`DELETE FROM runner_keys WHERE runner_id = 'rn-old'`,
		`UPDATE runners SET secret_storage = 'memory'`,
		`UPDATE runners SET toolchains = '{"localKeys":[]}' WHERE id = 'rn-disk'`,
	)
	if len(got) != 0 {
		t.Errorf("open after each was put right: %v", keysOf(got))
	}
	got = check(`UPDATE runners SET secret_storage = NULL, protocol_version = ` + strconv.Itoa(runnerproto.MinProtocolVersion-1) + ` WHERE id = 'rn-quiet'`)
	if len(got) != 0 {
		t.Errorf("a row at an older protocol is noticed: %v", keysOf(got))
	}
}

// TestALocalKeysNoticeSaysWhenTheSwitchIsOff: the keys are still on the host,
// and no run uses them.
func TestALocalKeysNoticeSaysWhenTheSwitchIsOff(t *testing.T) {
	check := keysFixture(t)
	got := check(`UPDATE runners SET managed_settings = '{"localKeys":false}' WHERE id = 'rn-disk'`)
	wantDetail(t, got, "runner_local_keys|rn-disk", "ag-fin", []string{"still has 2 SSH keys", "is off, so no run uses them"}, nil)
}

// TestAnIgnoredVaultPasswordFileIsNoticed: 2.5.7 RK-21. An agent still
// configured with its own Vault password file reports it, and is noticed under
// its owner until the report says otherwise.
func TestAnIgnoredVaultPasswordFileIsNoticed(t *testing.T) {
	pool := open(t)
	mustExec(t, pool, `INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'FIN', 't')`)
	mustExec(t, pool, `INSERT INTO runners (id, name, status, registered_at, created_at, owner_agency, toolchains)
	                   VALUES ('rn-v', 'fin-vault', 'online', 't', 't', 'ag-fin', '{"legacyVaultFile":true}'),
	                          ('rn-n', 'fin-none', 'online', 't', 't', 'ag-fin', '{}')`)
	if err := notices.RunChecks(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	got := openOf(t, pool, notices.KindRunnerVaultFileIgnored)
	if n, ok := got["rn-v"]; len(got) != 1 || !ok || n.AgencyID != "ag-fin" || !strings.Contains(n.Detail, "delete the file") {
		t.Fatalf("notices: %+v", got)
	}
	mustExec(t, pool, `UPDATE runners SET toolchains = '{}' WHERE id = 'rn-v'`)
	if err := notices.RunChecks(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	if got := openOf(t, pool, notices.KindRunnerVaultFileIgnored); len(got) != 0 {
		t.Errorf("after the file went: %v", got)
	}
}

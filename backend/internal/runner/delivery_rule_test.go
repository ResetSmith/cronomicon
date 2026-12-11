package runner

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/runref"
)

// deliveryCase is one thing a run can carry that the delivery rule (2.5.7 RK2)
// asks about, seeded on top of a plain run of job `twin` (uid-j) of alpha.
type deliveryCase struct {
	name string
	seed func(exec func(string, ...any))
	// agencies is the run's agency snapshot; ["alpha"] when empty.
	agencies string
}

func deliveryCases() []deliveryCase {
	key := func(exec func(string, ...any), id, label, owner string, restricted int) {
		exec(`INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency, runner_restricted) VALUES (?, ?, 'stored', 't', ?, ?)`,
			id, label, owner, restricted)
		exec(`INSERT INTO ssh_credential_agencies (credential_id, agency_id) VALUES (?, ?)`, id, owner)
	}
	jobBinding := func(exec func(string, ...any), kind, name, delivery string) {
		exec(`INSERT INTO reference_bindings (owner_kind, owner_source, owner_name, owner_uid, ref_kind, ref_name, delivery, created_at)
		      VALUES ('job', 'cronomicon', 'twin', 'uid-j', ?, ?, ?, 't')`, kind, name, delivery)
	}
	perRun := func(exec func(string, ...any), refs string) {
		exec(`UPDATE runs SET override_json = ? WHERE id = 'run'`, `{"references":`+refs+`}`)
	}
	return []deliveryCase{
		{name: "nothing delivered", seed: func(func(string, ...any)) {}},
		{name: "a declared secret", seed: func(e func(string, ...any)) { jobBinding(e, "secret", "TOKEN", "env") }},
		{name: "a per-run secret", seed: func(e func(string, ...any)) { perRun(e, `[{"kind":"secret","name":"TOKEN"}]`) }},
		{name: "a become password", seed: func(e func(string, ...any)) {
			e(`UPDATE jobs SET become_password_secret = 'BECOME_PW' WHERE uid = 'uid-j'`)
		}},
		// 2.5.7 RK-20: an Ansible job's named Vault password, a secret file.
		{name: "an Ansible Vault password", seed: func(e func(string, ...any)) {
			e(`UPDATE jobs SET run_type = 'ansible', vault_passwords_json = '[{"id":"","secret":"VAULT_PW"}]' WHERE uid = 'uid-j'`)
		}},
		{name: "connect-as, an unrestricted key", seed: func(e func(string, ...any)) {
			key(e, "k1", "deploy", "a1", 0)
			e(`UPDATE runs SET ssh_credential = 'deploy' WHERE id = 'run'`)
		}},
		{name: "connect-as, restricted, unassigned", seed: func(e func(string, ...any)) {
			key(e, "k1", "deploy", "a1", 1)
			e(`UPDATE runs SET ssh_credential = 'deploy' WHERE id = 'run'`)
		}},
		{name: "connect-as, restricted, assigned to this runner", seed: func(e func(string, ...any)) {
			key(e, "k1", "deploy", "a1", 1)
			e(`INSERT INTO runner_keys (credential_id, runner_id, granted_at) VALUES ('k1', 'r1', 't')`)
			e(`UPDATE runs SET ssh_credential = 'deploy' WHERE id = 'run'`)
		}},
		{name: "a declared key, restricted, assigned elsewhere", seed: func(e func(string, ...any)) {
			key(e, "k1", "deploy", "a1", 1)
			e(`INSERT INTO runner_keys (credential_id, runner_id, granted_at) VALUES ('k1', 'r-else', 't')`)
			jobBinding(e, "key", "deploy", "env")
		}},
		{name: "a declared key, unrestricted", seed: func(e func(string, ...any)) {
			key(e, "k1", "deploy", "a1", 0)
			jobBinding(e, "key", "deploy", "env")
		}},
		{name: "a per-run key, restricted, unassigned", seed: func(e func(string, ...any)) {
			key(e, "k1", "deploy", "a1", 1)
			perRun(e, `[{"kind":"key","name":"deploy"}]`)
		}},
		{name: "a per-run key, restricted, assigned", seed: func(e func(string, ...any)) {
			key(e, "k1", "deploy", "a1", 1)
			e(`INSERT INTO runner_keys (credential_id, runner_id, granted_at) VALUES ('k1', 'r1', 't')`)
			perRun(e, `[{"kind":"key","name":"deploy"}]`)
		}},
		{name: "a secret bound for file delivery", seed: func(e func(string, ...any)) { jobBinding(e, "secret", "TOKEN", "file") }},
		{name: "a per-run secret for file delivery", seed: func(e func(string, ...any)) {
			perRun(e, `[{"kind":"secret","name":"TOKEN","delivery":"file"}]`)
		}},
		// Two of the run's agencies hold the label: the resolver refuses it as
		// ambiguous at the manifest, so the claim must not decide it.
		{name: "an ambiguous restricted label", agencies: `["alpha","beta"]`, seed: func(e func(string, ...any)) {
			key(e, "k1", "deploy", "a1", 1)
			key(e, "k2", "deploy", "a2", 1)
			e(`UPDATE runs SET ssh_credential = 'deploy' WHERE id = 'run'`)
		}},
		// A key of another agency's is no candidate: the label resolves to none.
		{name: "a restricted label only another agency holds", seed: func(e func(string, ...any)) {
			key(e, "k2", "deploy", "a2", 1)
			e(`UPDATE runs SET ssh_credential = 'deploy' WHERE id = 'run'`)
		}},
	}
}

// TestDeliveryRuleMirrorsAgreeWithTheClaim is TestClaimRuleMirrorsAgreeWithTheClaim
// for 2.5.7 RK2's dimensions: what a run delivers (the injection flag, now
// counting per-run references and a become password), the keys it names
// (assignments, RK-6), the files it writes (storage, RK-10) and the retired
// `vault` token (RK-21). For every combination the claim, EligibleOnlineRunnerForRun
// and UnclaimableReason give one answer; spot checks below say what it is.
func TestDeliveryRuleMirrorsAgreeWithTheClaim(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	t.Cleanup(func() { execspec.SetInjectionGateArmed(true) })
	insertAgencyRow(t, svc, "a1", "alpha")
	insertAgencyRow(t, svc, "a2", "beta")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := svc.db.Exec(q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}

	results := map[string]bool{}
	checked, claimedN := 0, 0
	for _, armed := range []bool{true, false} {
		svc.cfg.SecretsInjectionEnabled = armed
		execspec.SetInjectionGateArmed(armed)
		for _, kind := range []string{"agent", "server"} {
			for _, allowInjection := range []bool{false, true} {
				if kind == "server" && !allowInjection {
					continue // LR-46: fixed on for the local runner
				}
				for _, storage := range []string{"", "memory"} {
					if kind == "server" && storage != "" {
						continue // the local runner reports nothing; it writes no files
					}
					for _, refuse := range []string{"off", "agency", "installation"} {
						for _, requires := range []string{`[]`, `["vault"]`} {
							for _, dc := range deliveryCases() {
								for _, q := range []string{`DELETE FROM runs`, `DELETE FROM runner_keys`, `DELETE FROM reference_bindings`,
									`DELETE FROM ssh_credential_agencies`, `DELETE FROM ssh_credentials`, `DELETE FROM jobs`, `DELETE FROM runners`,
									`DELETE FROM settings WHERE key = '` + execspec.RefuseDiskStorageKey + `'`, `UPDATE agencies SET refuse_disk_storage = 0`} {
									exec(q)
								}
								insertRunner(t, svc, "r1", "r1", "online", []string{"bash"})
								exec(`UPDATE runners SET kind = ? WHERE id = 'r1'`, kind)
								addRunnerAgency(t, svc, "r1", "a1")
								if allowInjection {
									exec(`UPDATE runners SET allow_secret_injection = 1 WHERE id = 'r1'`)
								}
								if storage != "" {
									exec(`UPDATE runners SET secret_storage = ? WHERE id = 'r1'`, storage)
								}
								switch refuse {
								case "agency":
									exec(`UPDATE agencies SET refuse_disk_storage = 1 WHERE id = 'a1'`)
								case "installation":
									exec(`INSERT INTO settings (key, value) VALUES (?, 'true')`, execspec.RefuseDiskStorageKey)
								}
								exec(`INSERT INTO jobs (uid, name, source, run_type, command, concurrency_policy, synced_at, owner_agency)
								      VALUES ('uid-j', 'twin', 'cronomicon', 'bash', 'echo', 'Allow', 't', 'a1')`)
								agencies := dc.agencies
								if agencies == "" {
									agencies = `["alpha"]`
								}
								exec(`INSERT INTO runs (id, job_name, job_source, job_uid, run_type, requires_json, agencies_json, status,
								                        triggered_by, trigger_kind, executor, created_at)
								      VALUES ('run', 'twin', 'cronomicon', 'uid-j', 'bash', ?, ?, 'queued', 'test', 'manual', 'runner', 't')`, requires, agencies)
								exec(`INSERT OR IGNORE INTO run_agencies (run_id, agency) SELECT 'run', value FROM json_each(?)`, agencies)
								dc.seed(exec)

								eligible, _, err := execspec.EligibleOnlineRunnerForRun(ctx, svc.db, "run")
								if err != nil {
									t.Fatalf("EligibleOnlineRunnerForRun: %v", err)
								}
								reason, err := execspec.UnclaimableReason(ctx, svc.db, "run")
								if err != nil {
									t.Fatalf("UnclaimableReason: %v", err)
								}
								got, err := Claim(ctx, svc.db, svc.log, ClaimRequest{
									RunnerID: "r1", Caps: []string{"bash"},
									InjectionOK: !armed || allowInjection, Disarmed: !armed,
									Local: kind == "server", Actor: "test",
								})
								if err != nil {
									t.Fatalf("Claim: %v", err)
								}
								claimed := got != nil
								checked++
								if claimed {
									claimedN++
								}
								label := fmt.Sprintf("armed=%v %s injection=%v storage=%q refuse=%s requires=%s | %s",
									armed, kind, allowInjection, storage, refuse, requires, dc.name)
								results[label] = claimed
								if eligible != claimed || (reason == "") != claimed {
									t.Errorf("%s\n  claimed=%v  EligibleOnlineRunnerForRun=%v  UnclaimableReason=%q", label, claimed, eligible, reason)
								}
							}
						}
					}
				}
			}
		}
	}
	t.Logf("%d combinations, %d claimed, three copies agree", checked, claimedN)

	// What the one answer is, for the cases RK2 exists for.
	for label, want := range map[string]bool{
		// RK0 item 3: an unflagged agent no longer takes a run whose only
		// material is a per-run reference or a become password.
		`armed=true agent injection=false storage="" refuse=off requires=[] | a per-run secret`:  false,
		`armed=true agent injection=false storage="" refuse=off requires=[] | a become password`: false,
		`armed=true agent injection=true storage="" refuse=off requires=[] | a become password`:  true,
		// RK-20: a Vault password is material, and a file.
		`armed=true agent injection=false storage="" refuse=off requires=[] | an Ansible Vault password`:         false,
		`armed=true agent injection=true storage="" refuse=off requires=[] | an Ansible Vault password`:          true,
		`armed=true agent injection=true storage="" refuse=agency requires=[] | an Ansible Vault password`:       false,
		`armed=true agent injection=true storage="memory" refuse=agency requires=[] | an Ansible Vault password`: true,
		// RK-6: a restricted key goes to its assigned runner only, by every source.
		`armed=true agent injection=true storage="" refuse=off requires=[] | connect-as, restricted, unassigned`:              false,
		`armed=true agent injection=true storage="" refuse=off requires=[] | connect-as, restricted, assigned to this runner`: true,
		`armed=true agent injection=true storage="" refuse=off requires=[] | a declared key, restricted, assigned elsewhere`:  false,
		`armed=true agent injection=true storage="" refuse=off requires=[] | a per-run key, restricted, unassigned`:           false,
		`armed=true agent injection=true storage="" refuse=off requires=[] | a per-run key, restricted, assigned`:             true,
		`armed=true agent injection=true storage="" refuse=off requires=[] | a declared key, unrestricted`:                    true,
		`armed=true agent injection=true storage="" refuse=off requires=[] | an ambiguous restricted label`:                   true,
		`armed=true agent injection=true storage="" refuse=off requires=[] | a restricted label only another agency holds`:    true,
		`armed=true server injection=true storage="" refuse=off requires=[] | connect-as, restricted, unassigned`:             false,
		`armed=false server injection=true storage="" refuse=off requires=[] | connect-as, restricted, unassigned`:            false,
		`armed=false agent injection=false storage="" refuse=off requires=[] | connect-as, restricted, unassigned`:            true,
		// RK-10: files go to memory when the agency or the installation refuses disk.
		`armed=true agent injection=true storage="" refuse=agency requires=[] | connect-as, an unrestricted key`:        false,
		`armed=true agent injection=true storage="" refuse=installation requires=[] | a secret bound for file delivery`: false,
		`armed=true agent injection=true storage="" refuse=agency requires=[] | a per-run secret for file delivery`:     false,
		`armed=true agent injection=true storage="memory" refuse=agency requires=[] | connect-as, an unrestricted key`:  true,
		`armed=true agent injection=true storage="" refuse=agency requires=[] | a declared secret`:                      true,
		`armed=true server injection=true storage="" refuse=installation requires=[] | connect-as, an unrestricted key`: true,
		// RK-21: the vault token is asked of nobody.
		`armed=true agent injection=false storage="" refuse=off requires=["vault"] | nothing delivered`: true,
	} {
		got, ok := results[label]
		if !ok {
			t.Errorf("no such combination: %s", label)
			continue
		}
		if got != want {
			t.Errorf("%s: claimed=%v, want %v", label, got, want)
		}
	}
}

// TestUnclaimableReasonNamesTheKeyAndTheStorage: RK-17's sentences.
func TestUnclaimableReasonNamesTheKeyAndTheStorage(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	execspec.SetInjectionGateArmed(true)
	insertAgencyRow(t, svc, "a1", "alpha")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := svc.db.Exec(q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	insertRunner(t, svc, "r1", "r1", "online", []string{"bash"})
	addRunnerAgency(t, svc, "r1", "a1")
	exec(`UPDATE runners SET allow_secret_injection = 1 WHERE id = 'r1'`)
	insertRunner(t, svc, "r2", "edge-2", "offline", []string{"bash"})
	addRunnerAgency(t, svc, "r2", "a1")
	exec(`INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency, runner_restricted) VALUES ('k1', 'deploy', 'stored', 't', 'a1', 1)`)
	exec(`INSERT INTO ssh_credential_agencies (credential_id, agency_id) VALUES ('k1', 'a1')`)
	exec(`INSERT INTO runner_keys (credential_id, runner_id, granted_at) VALUES ('k1', 'r2', 't')`)
	exec(`INSERT INTO runs (id, job_name, job_source, run_type, requires_json, agencies_json, ssh_credential, status, triggered_by, trigger_kind, executor, created_at)
	      VALUES ('run', 'j', 'cronomicon', 'bash', '[]', '["alpha"]', 'deploy', 'queued', 'test', 'manual', 'runner', 't')`)
	exec(`INSERT INTO run_agencies (run_id, agency) VALUES ('run', 'alpha')`)

	reason, err := execspec.UnclaimableReason(ctx, svc.db, "run")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reason, "deploy (assigned to edge-2)") || !strings.Contains(reason, "restricted") {
		t.Errorf("assignment reason = %q, want it to name the key and the runner it is assigned to", reason)
	}

	exec(`INSERT INTO runner_keys (credential_id, runner_id, granted_at) VALUES ('k1', 'r1', 't')`)
	exec(`UPDATE agencies SET refuse_disk_storage = 1 WHERE id = 'a1'`)
	reason, err = execspec.UnclaimableReason(ctx, svc.db, "run")
	if err != nil {
		t.Fatal(err)
	}
	if reason != execspec.ReasonStorageRefused {
		t.Errorf("storage reason = %q, want ReasonStorageRefused", reason)
	}
}

// TestTheClaimStatementSeeksEveryTable reads the REAL claim's query plan
// (claimSQLText; TestClaimQueryPlan explains the benchmark's hand-held copy)
// and fails on a SCAN of any table: a scan here is per candidate run, per
// claim, per poll. RK2 found two the empty benchmark fixture hid — the job arm
// of a binding match written as a CASE (it sought reference_bindings by
// owner_kind alone) and the become-password lookup (it scanned jobs) — and
// split each into indexable arms. Scans of json_each (a run's own JSON) and the
// one-row constant are not table scans.
func TestTheClaimStatementSeeksEveryTable(t *testing.T) {
	svc := newTestService(t)
	for _, disarmed := range []bool{false, true} {
		text := claimSQLText(disarmed)
		// The freezes bound as a freeze in force would bind them (2.5.9 FO-13):
		// a json_each list reads as a virtual table, never a scan.
		args := claimStatementArgs("rn", "t", `["bash"]`, 1, 0, execspec.RunnerIDPlaceholders(execspec.DeliveryRuleSQL("runs", "?", !disarmed)), 5,
			[]any{1, `[{"a":"ag","u":"uid","d":"2026-12-10"}]`})
		rows, err := svc.db.Query("EXPLAIN QUERY PLAN "+text, args...)
		if err != nil {
			t.Fatalf("explain: %v", err)
		}
		var scans []string
		for rows.Next() {
			var a, b, c int
			var detail string
			if err := rows.Scan(&a, &b, &c, &detail); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(detail, "SCAN ") && !strings.Contains(detail, "VIRTUAL TABLE") && !strings.Contains(detail, "CONSTANT ROW") {
				scans = append(scans, detail)
			}
		}
		rows.Close()
		if len(scans) > 0 {
			t.Errorf("disarmed=%v: the claim scans %v", disarmed, scans)
		}
	}
}

// TestTheEnqueueRefusalAgreesWithTheClaim holds RK-7's question asked before a
// run exists (runref.KeyBindingsNeedAgent, its own SQL) to the claim's: a shell
// run that binds a key is refused at enqueue exactly when no registered agent
// of its scope could claim it, for each state of the key and both states of the
// kill switch. Two agents of the agency, one of which may be offline: an
// offline agent assigned the key is someone to wait for.
func TestTheEnqueueRefusalAgreesWithTheClaim(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	t.Cleanup(func() { execspec.SetInjectionGateArmed(true) })
	insertAgencyRow(t, svc, "a1", "alpha")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := svc.db.Exec(q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	exec(`INSERT INTO scopes (id, name, source, created_at) VALUES ('sc1', 's1', 'cronomicon', 't')`)
	exec(`INSERT INTO scope_agencies (scope_id, agency_id) VALUES ('sc1', 'a1')`)
	job := runref.Owner{Kind: "job", Source: "cronomicon", Name: "twin", UID: "uid-j"}

	for _, armed := range []bool{true, false} {
		execspec.SetInjectionGateArmed(armed)
		for _, keyState := range []string{"unrestricted", "restricted, unassigned", "restricted, assigned to r1", "restricted, assigned to r2"} {
			for _, q := range []string{`DELETE FROM runs`, `DELETE FROM runner_keys`, `DELETE FROM reference_bindings`,
				`DELETE FROM ssh_credential_agencies`, `DELETE FROM ssh_credentials`, `DELETE FROM runners`} {
				exec(q)
			}
			for _, r := range []string{"r1", "r2"} {
				insertRunner(t, svc, r, r, "online", []string{"bash"})
				addRunnerAgency(t, svc, r, "a1")
				exec(`UPDATE runners SET allow_secret_injection = 1 WHERE id = ?`, r)
			}
			exec(`UPDATE runners SET status = 'offline' WHERE id = 'r2'`)
			restricted := 0
			if keyState != "unrestricted" {
				restricted = 1
			}
			exec(`INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency, runner_restricted) VALUES ('k1', 'deploy', 'stored', 't', 'a1', ?)`, restricted)
			exec(`INSERT INTO ssh_credential_agencies (credential_id, agency_id) VALUES ('k1', 'a1')`)
			switch keyState {
			case "restricted, assigned to r1":
				exec(`INSERT INTO runner_keys (credential_id, runner_id, granted_at) VALUES ('k1', 'r1', 't')`)
			case "restricted, assigned to r2":
				exec(`INSERT INTO runner_keys (credential_id, runner_id, granted_at) VALUES ('k1', 'r2', 't')`)
			}
			exec(`INSERT INTO reference_bindings (owner_kind, owner_source, owner_name, owner_uid, ref_kind, ref_name, created_at)
			      VALUES ('job', 'cronomicon', 'twin', 'uid-j', 'key', 'deploy', 't')`)

			refused, err := runref.KeyBindingsNeedAgent(ctx, svc.db, []runref.Owner{job}, nil, "bash", "a1", "s1")
			if err != nil {
				t.Fatal(err)
			}
			exec(`INSERT INTO runs (id, job_name, job_source, job_uid, run_type, scope, agencies_json, status, triggered_by, trigger_kind, executor, created_at)
			      VALUES ('run', 'twin', 'cronomicon', 'uid-j', 'bash', 's1', '["alpha"]', 'queued', 'test', 'manual', 'runner', 't')`)
			exec(`INSERT INTO run_agencies (run_id, agency) VALUES ('run', 'alpha')`)
			claimable := false
			for _, r := range []string{"r1", "r2"} {
				got, err := Claim(ctx, svc.db, svc.log, ClaimRequest{RunnerID: r, Caps: []string{"bash"}, InjectionOK: true, Disarmed: !armed, Actor: "test"})
				if err != nil {
					t.Fatal(err)
				}
				if got != nil {
					claimable = true
					exec(`UPDATE runs SET status = 'queued', runner_id = NULL, started_at = NULL WHERE id = 'run'`)
				}
			}
			if (len(refused) == 0) != claimable {
				t.Errorf("armed=%v %s: enqueue refused=%v (%v), some agent could claim=%v", armed, keyState, len(refused) > 0, refused, claimable)
			}
		}
	}
}

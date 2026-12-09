package runner

import (
	"context"
	"fmt"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/execspec"
)

// 2.5.8 SC5g (the review of SC5e, finding 12, the claim half): a setup run is
// handed Cronomicon's inventory and a login, which the manifest refuses an
// agent on its own inventory, so the claim never hands it one; any other run
// is as before. The claim and its two mirrors give one answer for every
// combination, and a setup run that waits says why.
func TestASetupRunIsNotTakenByAnAgentOnItsOwnInventory(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	insertAgencyRow(t, svc, "a1", "alpha")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := svc.db.Exec(q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	exec(`INSERT INTO scopes (id, name, source, created_at, owner_agency) VALUES ('sc-web', 'web', 'cronomicon', 't', 'a1')`)
	exec(`INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES (?, 'true', 't', 't')`, execspec.SSHCertificatesEnabledKey)

	checked := 0
	for _, auth := range []string{"key", "certificate"} {
		for _, action := range []string{"", "prepare", "prepare_new", "retire", "break_glass", "publish_next"} {
			for _, inv := range []string{"cronomicon", "local"} {
				for _, q := range []string{`DELETE FROM runs`, `DELETE FROM runner_cert_grants`, `DELETE FROM jobs`, `DELETE FROM runners`} {
					exec(q)
				}
				exec(`UPDATE scopes SET ssh_auth = ? WHERE id = 'sc-web'`, auth)
				insertRunner(t, svc, "r1", "r1", "online", []string{"ansible"})
				exec(`UPDATE runners SET inventory = ?, features = '["ssh-certificates"]' WHERE id = 'r1'`, inv)
				addRunnerAgency(t, svc, "r1", "a1")
				exec(`INSERT INTO runner_cert_grants (runner_id, scope_id, principal, agency_id, granted_by, granted_at) VALUES ('r1', '', 'deploy', 'a1', 't', 't')`)
				if action == "" {
					exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, concurrency_policy, synced_at, owner_agency)
					      VALUES ('uid-j', 'deploy', 'cronomicon', 'ansible', '- hosts: all', 'web', 'Allow', 't', 'a1')`)
					exec(`INSERT INTO runs (id, job_name, job_source, job_uid, run_type, scope, agencies_json, status, triggered_by, trigger_kind, executor, created_at)
					      VALUES ('run', 'deploy', 'cronomicon', 'uid-j', 'ansible', 'web', '["alpha"]', 'queued', 'test', 'manual', 'runner', 't')`)
				} else {
					exec(`INSERT INTO runs (id, job_name, job_source, run_type, scope, agencies_json, status, triggered_by, trigger_kind, executor, created_at,
					                        setup_action, ssh_user, override_json)
					      VALUES ('run', ?, 'cronomicon', 'ansible', 'web', '["alpha"]', 'queued', 'test', 'manual', 'runner', 't', ?, 'deploy', '{"hosts":["web01"]}')`,
						"cronomicon:setup:"+action, action)
				}
				exec(`INSERT OR IGNORE INTO run_agencies (run_id, agency) VALUES ('run', 'alpha')`)

				eligible, _, err := execspec.EligibleOnlineRunnerForRun(ctx, svc.db, "run")
				if err != nil {
					t.Fatalf("EligibleOnlineRunnerForRun: %v", err)
				}
				reason, err := execspec.UnclaimableReason(ctx, svc.db, "run")
				if err != nil {
					t.Fatalf("UnclaimableReason: %v", err)
				}
				got, err := Claim(ctx, svc.db, svc.log, ClaimRequest{RunnerID: "r1", Caps: []string{"ansible"}, Actor: "test"})
				if err != nil {
					t.Fatalf("Claim: %v", err)
				}
				claimed := got != nil
				checked++
				label := fmt.Sprintf("%s scope, setup=%q, inventory=%s", auth, action, inv)
				if eligible != claimed || (reason == "") != claimed {
					t.Errorf("%s\n  claimed=%v  EligibleOnlineRunnerForRun=%v  UnclaimableReason=%q", label, claimed, eligible, reason)
				}
				want := action == "" || inv == "cronomicon"
				if claimed != want {
					t.Errorf("%s: claimed=%v, want %v (reason %q)", label, claimed, want, reason)
				}
				if !claimed && reason != execspec.ReasonSetupRunNeedsCronomiconInventory {
					t.Errorf("%s: reason %q, want the setup run's", label, reason)
				}
			}
		}
	}
	t.Logf("%d combinations, three copies agree", checked)
}

// The review of 2.5.8, item 15: Prepare new hosts is the one run of a
// certificate scope that logs in with a key, so an agent without the
// ssh-certificates feature, or with no grant for the scope, or certificates
// turned off, takes it; a setup run that logs in with a certificate waits for
// all three. The claim and its two mirrors agree on every combination.
func TestPrepareNewHostsIsAKeyRunWhateverTheRunnersCertificates(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	insertAgencyRow(t, svc, "a1", "alpha")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := svc.db.Exec(q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	exec(`INSERT INTO scopes (id, name, source, created_at, owner_agency, ssh_auth) VALUES ('sc-web', 'web', 'cronomicon', 't', 'a1', 'certificate')`)
	exec(`INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES ('k1', 'deploy_key', 'stored', 't', 'a1')`)

	checked := 0
	for _, certsOn := range []bool{true, false} {
		for _, action := range []string{"prepare_new", "prepare"} {
			for _, feature := range []bool{true, false} {
				for _, grant := range []bool{true, false} {
					for _, q := range []string{`DELETE FROM runs`, `DELETE FROM runner_cert_grants`, `DELETE FROM runners`, `DELETE FROM settings WHERE key = '` + execspec.SSHCertificatesEnabledKey + `'`} {
						exec(q)
					}
					if certsOn {
						exec(`INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES (?, 'true', 't', 't')`, execspec.SSHCertificatesEnabledKey)
					}
					insertRunner(t, svc, "r1", "r1", "online", []string{"ansible"})
					// Flagged for injection: Prepare new hosts carries a key.
					exec(`UPDATE runners SET allow_secret_injection = 1 WHERE id = 'r1'`)
					if feature {
						exec(`UPDATE runners SET features = '["ssh-certificates"]' WHERE id = 'r1'`)
					}
					addRunnerAgency(t, svc, "r1", "a1")
					if grant {
						exec(`INSERT INTO runner_cert_grants (runner_id, scope_id, principal, agency_id, granted_by, granted_at) VALUES ('r1', '', 'deploy', 'a1', 't', 't')`)
					}
					cred := ""
					if action == "prepare_new" {
						cred = "deploy_key" // the route requires a key for it
					}
					exec(`INSERT INTO runs (id, job_name, job_source, run_type, scope, agencies_json, status, triggered_by, trigger_kind, executor, created_at,
					                        setup_action, ssh_user, ssh_credential, override_json)
					      VALUES ('run', ?, 'cronomicon', 'ansible', 'web', '["alpha"]', 'queued', 'test', 'manual', 'runner', 't', ?, 'deploy', NULLIF(?, ''), '{"hosts":["web01"]}')`,
						"cronomicon:setup:"+action, action, cred)
					exec(`INSERT OR IGNORE INTO run_agencies (run_id, agency) VALUES ('run', 'alpha')`)

					eligible, _, err := execspec.EligibleOnlineRunnerForRun(ctx, svc.db, "run")
					if err != nil {
						t.Fatalf("EligibleOnlineRunnerForRun: %v", err)
					}
					reason, err := execspec.UnclaimableReason(ctx, svc.db, "run")
					if err != nil {
						t.Fatalf("UnclaimableReason: %v", err)
					}
					got, err := Claim(ctx, svc.db, svc.log, ClaimRequest{RunnerID: "r1", Caps: []string{"ansible"}, InjectionOK: true, Actor: "test"})
					if err != nil {
						t.Fatalf("Claim: %v", err)
					}
					claimed := got != nil
					checked++
					label := fmt.Sprintf("certs=%v %s feature=%v grant=%v", certsOn, action, feature, grant)
					if eligible != claimed || (reason == "") != claimed {
						t.Errorf("%s\n  claimed=%v  EligibleOnlineRunnerForRun=%v  UnclaimableReason=%q", label, claimed, eligible, reason)
					}
					want := action == "prepare_new" || (certsOn && feature && grant)
					if claimed != want {
						t.Errorf("%s: claimed=%v, want %v (reason %q)", label, claimed, want, reason)
					}
				}
			}
		}
	}
	t.Logf("%d combinations, three copies agree", checked)
}

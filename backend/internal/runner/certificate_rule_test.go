package runner

import (
	"context"
	"fmt"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// 2.5.8 SC-12, SC-23: a run of a certificate scope goes to an agent that
// declares ssh-certificates and holds a grant for the scope (for the run's
// login where it is known), never to the local runner; a key binding on such
// a scope is not delivered, so it asks nothing of the runner. The claim and
// its two mirrors give one answer for every combination.
func TestCertificateRuleMirrorsAgreeWithTheClaim(t *testing.T) {
	if execspec.FeatureSSHCertificatesName != runnerproto.FeatureSSHCertificates {
		t.Fatalf("execspec's feature name %q is not runnerproto's %q", execspec.FeatureSSHCertificatesName, runnerproto.FeatureSSHCertificates)
	}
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
	exec(`INSERT INTO scopes (id, name, source, created_at, owner_agency) VALUES ('sc-web', 'web', 'cronomicon', 't', 'a1'),
	                                                                        ('sc-other', 'other', 'cronomicon', 't', 'a1')`)
	exec(`INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES ('k1', 'deploy_key', 'stored', 't', 'a1')`)

	grants := map[string]string{
		"no grant":            ``,
		"every scope, deploy": `('r1', '', 'deploy', 'a1', 't', 't')`,
		"this scope, deploy":  `('r1', 'sc-web', 'deploy', 'a1', 't', 't')`,
		"this scope, ops":     `('r1', 'sc-web', 'ops', 'a1', 't', 't')`,
		"another scope":       `('r1', 'sc-other', 'deploy', 'a1', 't', 't')`,
	}
	results := map[string]bool{}
	checked := 0
	// "Answers" row 28: with SSH certificates off for the installation, a
	// certificate run waits, and says why; a key scope is untouched.
	// Off is the row absent (an upgraded installation) and the row 'false'
	// (what turning it off stores): the review of SC3h, finding 1.
	for _, certs := range []string{"true", "absent", "false"} {
		certsOn := certs == "true"
		exec(`DELETE FROM settings WHERE key = ?`, execspec.SSHCertificatesEnabledKey)
		if certs != "absent" {
			exec(`INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES (?, ?, 't', 't')`, execspec.SSHCertificatesEnabledKey, certs)
		}
		for _, armed := range []bool{true, false} {
			svc.cfg.SecretsInjectionEnabled = armed
			execspec.SetInjectionGateArmed(armed)
			for _, kind := range []string{"agent", "server"} {
				for _, feature := range []bool{false, true} {
					for _, auth := range []string{"key", "certificate"} {
						for gname, grant := range grants {
							for _, user := range []string{"", "deploy"} {
								for _, binds := range []string{"none", "binding", "connect-as", "per-run key", "restricted binding"} {
									for _, q := range []string{`DELETE FROM runs`, `DELETE FROM runner_cert_grants`, `DELETE FROM reference_bindings`,
										`DELETE FROM jobs`, `DELETE FROM runners`} {
										exec(q)
									}
									exec(`UPDATE scopes SET ssh_auth = ? WHERE id = 'sc-web'`, auth)
									insertRunner(t, svc, "r1", "r1", "online", []string{"bash"})
									exec(`UPDATE runners SET kind = ?, allow_secret_injection = ? WHERE id = 'r1'`, kind, kind == "server")
									if feature {
										exec(`UPDATE runners SET features = '["ssh-certificates"]' WHERE id = 'r1'`)
									}
									addRunnerAgency(t, svc, "r1", "a1")
									if grant != "" {
										exec(`INSERT INTO runner_cert_grants (runner_id, scope_id, principal, agency_id, granted_by, granted_at) VALUES ` + grant)
									}
									exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, concurrency_policy, synced_at, owner_agency)
								      VALUES ('uid-j', 'deploy', 'cronomicon', 'bash', 'echo', 'web', 'Allow', 't', 'a1')`)
									exec(`UPDATE ssh_credentials SET runner_restricted = ? WHERE id = 'k1'`, binds == "restricted binding")
									if binds == "binding" || binds == "restricted binding" {
										exec(`INSERT INTO reference_bindings (owner_kind, owner_source, owner_name, ref_kind, ref_name, created_at, owner_uid)
									      VALUES ('job', 'cronomicon', 'deploy', 'key', 'deploy_key', 't', 'uid-j')`)
									}
									cred, override := "", ""
									if binds == "connect-as" {
										cred = "deploy_key"
									}
									if binds == "per-run key" {
										override = `{"references":[{"kind":"key","name":"deploy_key"}]}`
									}
									exec(`INSERT INTO runs (id, job_name, job_source, job_uid, run_type, scope, ssh_user, ssh_credential, override_json, agencies_json, status,
								                        triggered_by, trigger_kind, executor, created_at)
								      VALUES ('run', 'deploy', 'cronomicon', 'uid-j', 'bash', 'web', NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), '["alpha"]', 'queued', 'test', 'manual', 'runner', 't')`, user, cred, override)
									exec(`INSERT OR IGNORE INTO run_agencies (run_id, agency) VALUES ('run', 'alpha')`)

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
										InjectionOK: !armed || kind == "server", Disarmed: !armed,
										Local: kind == "server", Actor: "test",
									})
									if err != nil {
										t.Fatalf("Claim: %v", err)
									}
									claimed := got != nil
									checked++
									label := fmt.Sprintf("armed=%v %s feature=%v %s | %s | user=%q binds=%s", armed, kind, feature, auth, gname, user, binds)
									if !certsOn {
										label = "certs=" + certs + " " + label
									}
									results[label] = claimed
									if eligible != claimed || (reason == "") != claimed {
										t.Errorf("%s\n  claimed=%v  EligibleOnlineRunnerForRun=%v  UnclaimableReason=%q", label, claimed, eligible, reason)
									}
									// On a certificate scope no key is asked, so a run that
									// waits waits for the certificate rule, and says so
									// (the review of SC3d, finding 1: disarmed, it named a key).
									wantReason := execspec.ReasonNoCertificateRunner
									if !certsOn {
										wantReason = execspec.ReasonCertificatesOff
									}
									if auth == "certificate" && !claimed && reason != wantReason {
										t.Errorf("%s\n  reason %q, want %q", label, reason, wantReason)
									}
									// SC-10: a certificate run the claim hands out always has
									// a principal to sign (one arm, runCertGrantsSQL).
									if auth == "certificate" && claimed {
										if gs, err := execspec.RunCertGrants(ctx, svc.db, "run", "r1"); err != nil || len(gs) == 0 {
											t.Errorf("%s\n  claimed, and no principal to sign (%v)", label, err)
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}
	t.Logf("%d combinations, three copies agree", checked)

	for label, want := range map[string]bool{
		// A key scope is as before: an agent with no grant takes it.
		`armed=true agent feature=false key | no grant | user="" binds=none`: true,
		// A certificate scope needs the feature and a grant.
		`armed=true agent feature=false certificate | every scope, deploy | user="" binds=none`: false,
		`armed=true agent feature=true certificate | no grant | user="" binds=none`:             false,
		`armed=true agent feature=true certificate | every scope, deploy | user="" binds=none`:  true,
		`armed=true agent feature=true certificate | this scope, deploy | user="" binds=none`:   true,
		`armed=true agent feature=true certificate | another scope | user="" binds=none`:        false,
		// Where the run's login is known, the grant must be for it.
		`armed=true agent feature=true certificate | this scope, ops | user="deploy" binds=none`:    false,
		`armed=true agent feature=true certificate | this scope, deploy | user="deploy" binds=none`: true,
		`armed=true agent feature=true certificate | this scope, ops | user="" binds=none`:          true,
		// Never the local runner.
		`armed=true server feature=true certificate | every scope, deploy | user="" binds=none`: false,
		`armed=true server feature=false key | no grant | user="" binds=none`:                   true,
		// SC-23: a key binding on a certificate scope is not delivered, so an
		// agent not flagged for secret injection takes the run; on a key
		// scope it is material, and the agent is not flagged.
		`armed=true agent feature=true certificate | every scope, deploy | user="" binds=binding`: true,
		`armed=true agent feature=true key | every scope, deploy | user="" binds=binding`:         false,
		// The review of SC3d: a per-run key, and a restricted key assigned
		// to nobody, ask nothing on a certificate scope.
		`armed=true agent feature=true certificate | every scope, deploy | user="" binds=per-run key`:        true,
		`armed=true agent feature=true certificate | every scope, deploy | user="" binds=restricted binding`: true,
		`armed=true agent feature=true key | every scope, deploy | user="" binds=restricted binding`:         false,
		// SC-23: so is a connect-as key frozen from the job.
		`armed=true agent feature=true certificate | every scope, deploy | user="" binds=connect-as`: true,
		`armed=true agent feature=true key | every scope, deploy | user="" binds=connect-as`:         false,
		// "Answers" row 28: off for the installation, nothing on a certificate
		// scope is taken; a key scope is as before.
		`certs=absent armed=true agent feature=true certificate | every scope, deploy | user="" binds=none`: false,
		`certs=absent armed=true agent feature=false key | no grant | user="" binds=none`:                   true,
		`certs=false armed=true agent feature=true certificate | every scope, deploy | user="" binds=none`:  false,
		`certs=false armed=true agent feature=false key | no grant | user="" binds=none`:                    true,
		// The injection kill switch does not lift the certificate rule.
		`armed=false agent feature=false certificate | every scope, deploy | user="" binds=none`: false,
		`armed=false agent feature=true certificate | every scope, deploy | user="" binds=none`:  true,
	} {
		got, ok := results[label]
		if !ok {
			t.Errorf("no such case: %s", label)
			continue
		}
		if got != want {
			t.Errorf("%s: claimed=%v, want %v", label, got, want)
		}
	}
}

// The review of SC3d, finding 6: a Terraform run never logs in over SSH, so
// a certificate scope asks no certificate agent of it.
func TestTerraformOnACertificateScopeNeedsNoCertificate(t *testing.T) {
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
	insertRunner(t, svc, "r1", "r1", "online", []string{"terraform"})
	addRunnerAgency(t, svc, "r1", "a1")
	exec(`INSERT INTO runs (id, job_name, run_type, scope, agencies_json, status, triggered_by, trigger_kind, executor, created_at)
	      VALUES ('run', 'infra', 'terraform', 'web', '["alpha"]', 'queued', 'test', 'manual', 'runner', 't')`)
	exec(`INSERT OR IGNORE INTO run_agencies (run_id, agency) VALUES ('run', 'alpha')`)
	got, err := Claim(ctx, svc.db, svc.log, ClaimRequest{RunnerID: "r1", Caps: []string{"terraform"}, InjectionOK: true, Actor: "test"})
	if err != nil || got == nil {
		t.Errorf("a terraform run on a certificate scope: claimed=%v err=%v", got != nil, err)
	}
}

package runner

import (
	"context"
	"fmt"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/scheduler"
)

// The review of 2.5.8, item 6: the setup route asks, before it writes a
// setup run, whether a registered runner could take it
// (execspec.RegisteredRunnerCouldClaim, over the run about to be written).
// Its answer must be the claim's: for every arrangement below, the run is
// written as the route writes it, both runners are brought online, and "some
// runner claims it" must equal the route's answer. r2 is the decoy of item 6:
// it may hold the grant or the key's assignment, but runs no setup run (no
// feature, no secrets), so a check that asks each condition of ANY runner
// would accept a run only r2's half-answers cover.
func TestTheSetupRouteAsksTheClaimItsQuestion(t *testing.T) {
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
	exec(`INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES ('k1', 'deploy_key', 'stored', 't', 'a1')`)

	type cell struct {
		auth, action      string
		feature, inject   bool
		grant             string // "", "r1", "r2"
		keyOn             string // "", "r1", "r2": the key restricted and assigned to that runner
		become, becomeCap bool
	}
	var cells []cell
	for _, auth := range []string{"key", "certificate"} {
		actions := []string{"prepare", "break_glass"}
		if auth == "certificate" {
			actions = []string{"prepare", "prepare_new", "retire", "break_glass"}
		}
		for _, action := range actions {
			keyed := auth == "key" || action == "prepare_new"
			for _, inject := range []bool{true, false} {
				for _, become := range []bool{false, true} {
					for _, becomeCap := range []bool{true, false} {
						if keyed {
							for _, keyOn := range []string{"", "r1", "r2"} {
								cells = append(cells, cell{auth: auth, action: action, inject: inject, keyOn: keyOn, become: become, becomeCap: becomeCap, feature: true})
							}
							continue
						}
						for _, feature := range []bool{true, false} {
							for _, grant := range []string{"", "r1", "r2"} {
								cells = append(cells, cell{auth: auth, action: action, feature: feature, inject: inject, grant: grant, become: become, becomeCap: becomeCap})
							}
						}
					}
				}
			}
		}
	}

	agree, accepted := 0, 0
	for _, c := range cells {
		for _, q := range []string{`DELETE FROM runs`, `DELETE FROM runner_cert_grants`, `DELETE FROM runner_keys`, `DELETE FROM runners`} {
			exec(q)
		}
		exec(`UPDATE scopes SET ssh_auth = ? WHERE id = 'sc-web'`, c.auth)
		r1caps := []string{"ansible"}
		if c.becomeCap {
			r1caps = append(r1caps, "become-file")
		}
		insertRunner(t, svc, "r1", "r1", "online", r1caps)
		insertRunner(t, svc, "r2", "r2", "online", []string{"ansible", "become-file"})
		addRunnerAgency(t, svc, "r1", "a1")
		addRunnerAgency(t, svc, "r2", "a1")
		if c.feature {
			exec(`UPDATE runners SET features = '["ssh-certificates"]' WHERE id = 'r1'`)
		}
		if c.inject {
			exec(`UPDATE runners SET allow_secret_injection = 1 WHERE id = 'r1'`)
		}
		if c.grant != "" {
			exec(`INSERT INTO runner_cert_grants (runner_id, scope_id, principal, agency_id, granted_by, granted_at) VALUES (?, '', 'deploy', 'a1', 't', 't')`, c.grant)
		}
		exec(`UPDATE ssh_credentials SET runner_restricted = ? WHERE id = 'k1'`, c.keyOn != "")
		if c.keyOn != "" {
			exec(`INSERT INTO runner_keys (credential_id, runner_id, granted_by, granted_at) VALUES ('k1', ?, 't', 't')`, c.keyOn)
		}

		keyed := c.auth == "key" || c.action == "prepare_new"
		cred, become := "", ""
		if keyed {
			cred = "deploy_key"
		}
		if c.become {
			become = "become_pw"
		}
		override := `{"hosts":["web01"],"setup":{"scopeId":"sc-web"}}`
		// What the route asks, and then what it writes.
		could, err := execspec.RegisteredRunnerCouldClaim(ctx, svc.db, execspec.ProspectiveRun{
			Scope: "web", AgenciesJSON: `["alpha"]`, OwnerAgency: "a1", RunType: "ansible",
			RequiresJSON: scheduler.SetupRequires(become), SetupAction: c.action,
			SSHCredential: cred, SSHUser: "deploy", BecomeSecret: become, OverrideJSON: override,
			JobName: scheduler.SetupJobName(c.action), JobSource: "cronomicon",
		})
		if err != nil {
			t.Fatalf("RegisteredRunnerCouldClaim: %v", err)
		}
		// Asked with both runners OFFLINE: offline is an ordinary wait.
		exec(`UPDATE runners SET status = 'offline'`)
		couldOffline, err := execspec.RegisteredRunnerCouldClaim(ctx, svc.db, execspec.ProspectiveRun{
			Scope: "web", AgenciesJSON: `["alpha"]`, OwnerAgency: "a1", RunType: "ansible",
			RequiresJSON: scheduler.SetupRequires(become), SetupAction: c.action,
			SSHCredential: cred, SSHUser: "deploy", BecomeSecret: become, OverrideJSON: override,
			JobName: scheduler.SetupJobName(c.action), JobSource: "cronomicon",
		})
		if err != nil {
			t.Fatalf("RegisteredRunnerCouldClaim offline: %v", err)
		}
		exec(`UPDATE runners SET status = 'online'`)
		if _, err := scheduler.EnqueueRowWithID(ctx, svc.db, scheduler.RunRow{
			EnqueueParams: scheduler.EnqueueParams{
				JobName: scheduler.SetupJobName(c.action), JobSource: "cronomicon", RunType: "ansible", Scope: "web",
				TriggeredBy: "test", TriggerKind: "manual", OverrideJSON: override,
				SSHUser: "deploy", SSHCredential: cred, AgenciesJSON: `["alpha"]`,
			},
			NoDefinition: true, SetupAction: c.action, BecomeSecret: become,
		}); err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		claimed := false
		for _, rn := range []struct {
			id     string
			caps   []string
			inject bool
		}{{"r1", r1caps, c.inject}, {"r2", []string{"ansible", "become-file"}, false}} {
			got, err := Claim(ctx, svc.db, svc.log, ClaimRequest{RunnerID: rn.id, Caps: rn.caps, InjectionOK: rn.inject, Actor: "test"})
			if err != nil {
				t.Fatalf("Claim: %v", err)
			}
			if got != nil {
				claimed = true
				break
			}
		}
		label := fmt.Sprintf("%+v", c)
		if could != claimed {
			t.Errorf("%s: the route's answer %v, the claim %v", label, could, claimed)
		}
		if couldOffline != could {
			t.Errorf("%s: offline %v, online %v: offline is a wait", label, couldOffline, could)
		}
		if could == claimed {
			agree++
		}
		if could {
			accepted++
		}
	}
	if accepted == 0 || accepted == len(cells) {
		t.Fatalf("%d of %d cells accepted: the grid does not tell the two answers apart", accepted, len(cells))
	}
	t.Logf("%d arrangements (%d accepted), the route's answer is the claim's in %d", len(cells), accepted, agree)
}

// The advisor's review of FOa: the grid above holds the binding and storage
// rules still. The storage rule is the one the stand-in row's owner_agency
// feeds (the real row gets it from runs_owner_stamped), and a bound scope is
// a narrowing the route's own "capable" count asks too. Here: the scope bound
// to no runner, r1 or r2; the agency refusing disk storage or not; r1 keeping
// secrets in memory or on disk (unknown is disk). r1 is otherwise able.
func TestTheSetupRouteAsksTheClaimAboutBindingAndStorage(t *testing.T) {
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
	exec(`INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES ('k1', 'deploy_key', 'stored', 't', 'a1')`)
	n, accepted := 0, 0
	for _, auth := range []string{"key", "certificate"} {
		for _, bound := range []string{"", "r1", "r2"} {
			for _, refuseDisk := range []bool{false, true} {
				for _, storage := range []string{"", "memory", "disk"} {
					for _, q := range []string{`DELETE FROM runs`, `DELETE FROM runner_cert_grants`, `DELETE FROM scope_runners`, `DELETE FROM runners`} {
						exec(q)
					}
					exec(`UPDATE scopes SET ssh_auth = ? WHERE id = 'sc-web'`, auth)
					exec(`UPDATE agencies SET refuse_disk_storage = ? WHERE id = 'a1'`, refuseDisk)
					insertRunner(t, svc, "r1", "r1", "online", []string{"ansible"})
					insertRunner(t, svc, "r2", "r2", "online", []string{"ansible"})
					addRunnerAgency(t, svc, "r1", "a1")
					addRunnerAgency(t, svc, "r2", "a1")
					exec(`UPDATE runners SET features = '["ssh-certificates"]', allow_secret_injection = 1 WHERE id = 'r1'`)
					if storage != "" {
						exec(`UPDATE runners SET secret_storage = ? WHERE id = 'r1'`, storage)
					}
					exec(`INSERT INTO runner_cert_grants (runner_id, scope_id, principal, agency_id, granted_by, granted_at) VALUES ('r1', '', 'deploy', 'a1', 't', 't')`)
					if bound != "" {
						exec(`INSERT INTO scope_runners (scope_id, runner_id, runner_name, bound_at) VALUES ('sc-web', ?, ?, 't')`, bound, bound)
					}
					cred := ""
					if auth == "key" {
						cred = "deploy_key"
					}
					override := `{"hosts":["web01"],"setup":{"scopeId":"sc-web"}}`
					could, err := execspec.RegisteredRunnerCouldClaim(ctx, svc.db, execspec.ProspectiveRun{
						Scope: "web", AgenciesJSON: `["alpha"]`, OwnerAgency: "a1", RunType: "ansible",
						SetupAction: "prepare", SSHCredential: cred, SSHUser: "deploy", OverrideJSON: override,
						JobName: scheduler.SetupJobName("prepare"), JobSource: "cronomicon",
					})
					if err != nil {
						t.Fatalf("RegisteredRunnerCouldClaim: %v", err)
					}
					if _, err := scheduler.EnqueueRowWithID(ctx, svc.db, scheduler.RunRow{
						EnqueueParams: scheduler.EnqueueParams{
							JobName: scheduler.SetupJobName("prepare"), JobSource: "cronomicon", RunType: "ansible", Scope: "web",
							TriggeredBy: "test", TriggerKind: "manual", OverrideJSON: override,
							SSHUser: "deploy", SSHCredential: cred, AgenciesJSON: `["alpha"]`,
						},
						NoDefinition: true, SetupAction: "prepare",
					}); err != nil {
						t.Fatalf("enqueue: %v", err)
					}
					claimed := false
					for _, rn := range []struct {
						id     string
						inject bool
					}{{"r1", true}, {"r2", false}} {
						got, err := Claim(ctx, svc.db, svc.log, ClaimRequest{RunnerID: rn.id, Caps: []string{"ansible"}, InjectionOK: rn.inject, Actor: "test"})
						if err != nil {
							t.Fatalf("Claim: %v", err)
						}
						if got != nil {
							claimed = true
							break
						}
					}
					n++
					if could {
						accepted++
					}
					if could != claimed {
						t.Errorf("%s bound=%q refuseDisk=%v storage=%q: the route's answer %v, the claim %v", auth, bound, refuseDisk, storage, could, claimed)
					}
				}
			}
		}
	}
	if accepted == 0 || accepted == n {
		t.Fatalf("%d of %d accepted: the grid does not tell the answers apart", accepted, n)
	}
	t.Logf("%d arrangements (%d accepted), the route's answer is the claim's in each", n, accepted)
}

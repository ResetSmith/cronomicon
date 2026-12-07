package runner

import (
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
)

// 2.5.8 SC-22 (b), SC-23: the manifest of a run on a certificate scope marks
// every target `certificate` with no key name, fails a target reached through
// a bastion (with the reason and the fix) while the others run, and delivers
// no key for the job's binding or its connect-as key.
func TestManifestOnACertificateScope(t *testing.T) {
	svc := newTestService(t)
	as := authSvc(t, svc)
	runnerID, tok := "runner-cert", "crn_run_cert"
	insertRunner(t, svc, runnerID, "cert", "online", []string{"bash"})
	bindRunnerToken(t, svc, tok, runnerID)

	seedScopeHost(t, svc, "prod", "web01", "PROD_DEPLOY_KEY")
	mustExec(t, svc, `INSERT INTO scope_hosts (scope_id, host) SELECT id, 'web02' FROM scopes WHERE name = 'prod'`)
	mustExec(t, svc, `INSERT INTO ssh_hosts (id, hostname, port, username, via, auth_key_env_var, created_at)
		VALUES ('h-web02', 'web02', 22, 'deploy', 'jump-1', 'PROD_DEPLOY_KEY', 't')`)
	mustExec(t, svc, `UPDATE scopes SET ssh_auth = 'certificate' WHERE name = 'prod'`)
	insertJobDef(t, svc, "deploy", "bash", "echo deploy", 120)
	mustExec(t, svc, `INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES ('k1', 'deploy_key', 'stored', 't', 'global')`)
	mustExec(t, svc, `INSERT INTO reference_bindings (owner_kind, owner_source, owner_name, ref_kind, ref_name, created_at)
		VALUES ('job', 'git', 'deploy', 'key', 'deploy_key', 't')`)

	traceID := db.NewTraceID()
	insertClaimedRun(t, svc, traceID, "deploy", "bash", "prod", runnerID, "")
	mustExec(t, svc, `UPDATE runs SET ssh_credential = 'deploy_key' WHERE id = ?`, traceID)

	m := getManifest(t, svc, as, traceID, tok)
	if len(m.Targets) != 2 {
		t.Fatalf("targets %+v", m.Targets)
	}
	for _, tg := range m.Targets {
		if tg.Auth != "certificate" || tg.AuthKeyEnvVar != "" {
			t.Errorf("target %s: auth %q key %q, want certificate and no key", tg.Name, tg.Auth, tg.AuthKeyEnvVar)
		}
		switch tg.Name {
		case "web01":
			if tg.ResolveErr != "" {
				t.Errorf("web01 refused: %s", tg.ResolveErr)
			}
		case "web02":
			if !strings.Contains(tg.ResolveErr, "bastion jump-1") || !strings.Contains(tg.ResolveErr, "place an agent inside its network") {
				t.Errorf("web02: %q, want the bastion's refusal", tg.ResolveErr)
			}
		}
	}
	if len(m.Keys) != 0 {
		t.Errorf("keys delivered on a certificate scope: %+v", m.Keys)
	}
	if m.SSHKeyRef != "" {
		t.Errorf("connect-as key %q on a certificate scope", m.SSHKeyRef)
	}

	// The same run on the scope set to keys delivers the binding, as before.
	mustExec(t, svc, `UPDATE scopes SET ssh_auth = 'key' WHERE name = 'prod'`)
	m = getManifest(t, svc, as, traceID, tok)
	if m.Targets[0].Auth != "" || m.Targets[0].AuthKeyEnvVar == "" {
		t.Errorf("a key scope's target: %+v", m.Targets[0])
	}
}

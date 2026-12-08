package runner

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/sshkeys"
)

// sealTestKey stores a real, sealed ed25519 key under label, the built-in
// agency's (the fixtures' runs are).
func sealTestKey(t *testing.T, svc *Service, label string) {
	t.Helper()
	_, k, _ := ed25519.GenerateKey(rand.Reader)
	block, err := ssh.MarshalPrivateKey(k, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sshkeys.New(svc.db, svc.cfg, svc.log).Create(context.Background(), sshkeys.CreateInput{
		Label: label, Source: "stored", Material: string(pem.EncodeToMemory(block)), OwnerAgency: "global"}, "tester"); err != nil {
		t.Fatalf("seal a key: %v", err)
	}
}

// 2.5.8 SC-22 (b), SC-23 (the review of SC3d, finding 3: the first version ran
// with injection off, so it proved nothing about keys). With injection on, a
// flagged runner and a real sealed key: on a key scope the job's bound key is
// delivered; on a certificate scope no key is (bound, per-run or connect-as),
// every target is `certificate` with no key name, a host behind a bastion is
// refused, and the manifest says sshAuth certificate.
func TestManifestOnACertificateScope(t *testing.T) {
	svc := newTestService(t)
	enableInjection(svc)
	as := authSvc(t, svc)
	runnerID, tok := "runner-cert", "crn_run_cert"
	insertRunner(t, svc, runnerID, "cert", "online", []string{"bash", "ansible"})
	bindRunnerToken(t, svc, tok, runnerID)
	mustExec(t, svc, `UPDATE runners SET allow_secret_injection = 1 WHERE id = ?`, runnerID)

	seedScopeHost(t, svc, "prod", "web01", "PROD_DEPLOY_KEY")
	mustExec(t, svc, `INSERT INTO scope_hosts (scope_id, host) SELECT id, 'web02' FROM scopes WHERE name = 'prod'`)
	mustExec(t, svc, `INSERT INTO ssh_hosts (id, hostname, port, username, via, auth_key_env_var, created_at)
		VALUES ('h-web02', 'web02', 22, 'deploy', 'jump-1', 'PROD_DEPLOY_KEY', 't')`)
	insertJobDef(t, svc, "deploy", "bash", "echo deploy", 120)
	sealTestKey(t, svc, "deploy_key")
	mustExec(t, svc, `INSERT INTO runner_keys (credential_id, runner_id, runner_name, granted_at)
		SELECT id, ?, 'cert', 't' FROM ssh_credentials WHERE label = 'deploy_key'`, runnerID)
	mustExec(t, svc, `INSERT INTO reference_bindings (owner_kind, owner_source, owner_name, ref_kind, ref_name, created_at)
		VALUES ('job', 'git', 'deploy', 'key', 'deploy_key', 't')`)

	traceID := db.NewTraceID()
	insertClaimedRun(t, svc, traceID, "deploy", "bash", "prod", runnerID, "")

	// A key scope: the bound key is delivered, as before.
	m := getManifest(t, svc, as, traceID, tok)
	if len(m.Keys) != 1 || m.SSHAuth != "" || m.Targets[0].Auth != "" || m.Targets[0].AuthKeyEnvVar == "" {
		t.Fatalf("a key scope: keys %d sshAuth %q target %+v", len(m.Keys), m.SSHAuth, m.Targets[0])
	}

	// The certificate scope: nothing delivered, by any way the run names it.
	mustExec(t, svc, `UPDATE scopes SET ssh_auth = 'certificate' WHERE name = 'prod'`)
	mustExec(t, svc, `UPDATE runs SET ssh_credential = 'deploy_key',
		override_json = '{"references":[{"kind":"key","name":"deploy_key","as":"OTHER"}]}' WHERE id = ?`, traceID)
	m = getManifest(t, svc, as, traceID, tok)
	if len(m.Keys) != 0 {
		t.Errorf("keys delivered on a certificate scope: %d", len(m.Keys))
	}
	if m.SSHAuth != "certificate" {
		t.Errorf("sshAuth %q", m.SSHAuth)
	}
	for _, tg := range m.Targets {
		if tg.Auth != "certificate" || tg.AuthKeyEnvVar != "" {
			t.Errorf("target %s: auth %q key %q", tg.Name, tg.Auth, tg.AuthKeyEnvVar)
		}
		if tg.Name == "web02" && !strings.Contains(tg.ResolveErr, "bastion jump-1") {
			t.Errorf("web02: %q", tg.ResolveErr)
		}
		if tg.Name == "web01" && tg.ResolveErr != "" {
			t.Errorf("web01 refused: %s", tg.ResolveErr)
		}
	}

	// An Ansible run: no connect-as key reference either.
	insertJobDef(t, svc, "play", "ansible", "- hosts: all", 120)
	mustExec(t, svc, `UPDATE scopes SET raw_inventory = '[web]
web01 ansible_ssh_private_key_file="{{ lookup(''env'',''DEPLOY_KEY'') }}" region="{{ lookup(''env'',''REGION'') }}"', inventory_format = 'ini' WHERE name = 'prod'`)
	ansibleID := db.NewTraceID()
	insertClaimedRun(t, svc, ansibleID, "play", "ansible", "prod", runnerID, "")
	mustExec(t, svc, `UPDATE runs SET ssh_user = 'deploy', ssh_credential = 'deploy_key' WHERE id = ?`, ansibleID)
	m = getManifest(t, svc, as, ansibleID, tok)
	if m.SSHKeyRef != "" || m.SSHUser != "deploy" || len(m.Keys) != 0 || m.SSHAuth != "certificate" {
		t.Errorf("Ansible on a certificate scope: keyRef %q user %q keys %d sshAuth %q", m.SSHKeyRef, m.SSHUser, len(m.Keys), m.SSHAuth)
	}
	// The inventory's key file name is not passed to the play; its other
	// lookups are (the review of SC4, finding 1).
	if strings.Join(m.EnvPassthrough, ",") != "REGION" {
		t.Errorf("passthrough on a certificate scope: %v", m.EnvPassthrough)
	}
	mustExec(t, svc, `UPDATE scopes SET ssh_auth = 'key' WHERE name = 'prod'`)
	if m := getManifest(t, svc, as, ansibleID, tok); !strings.Contains(strings.Join(m.EnvPassthrough, ","), "DEPLOY_KEY,") {
		t.Errorf("passthrough on a key scope: %v", m.EnvPassthrough)
	}
}

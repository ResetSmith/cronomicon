package runner

import (
	"context"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/runref"
)

// 2.5.8 SC-19: the manifest's three readers of a job's become password, Vault
// passwords and bindings read a setup run's own, never a same-named job's.
func TestTheManifestReadsASetupRunsOwn(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	const name = "cronomicon:setup:prepare"
	mustExec(t, svc, `INSERT INTO jobs (name, source, run_type, command, synced_at, become_password_secret, vault_passwords_json)
	                  VALUES (?, 'cronomicon', 'ansible', 'x', 't', 'job_pw', '[{"id":"","secret":"vault_pw"}]')`, name)
	mustExec(t, svc, `INSERT INTO reference_bindings (owner_kind, owner_source, owner_name, ref_kind, ref_name, created_at)
	                  VALUES ('job', 'cronomicon', ?, 'secret', 'API', 't')`, name)
	mustExec(t, svc, `INSERT INTO runs (id, job_name, job_source, run_type, status, triggered_by, trigger_kind, executor, created_at, setup_action, become_secret)
	                  VALUES ('setup-1', ?, 'cronomicon', 'ansible', 'queued', 't', 'manual', 'runner', 't', 'prepare', 'setup_pw')`, name)
	if got := becomeSecretFor(ctx, svc.db, "setup-1", name, "cronomicon", ""); got != "setup_pw" {
		t.Errorf("become %q", got)
	}
	if got := vaultPasswordsFor(ctx, svc.db, "setup-1", name, "cronomicon", ""); len(got) != 0 {
		t.Errorf("vault %v", got)
	}
	bs, err := svc.collectReferenceBindings(ctx, "setup-1", name, "cronomicon", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(bs) != 1 || bs[0].Name != "setup_pw" || bs[0].Origin != runref.OriginBecome {
		t.Errorf("bindings %+v", bs)
	}
}

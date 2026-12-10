package runner

import (
	"testing"

	"github.com/ResetSmith/cronomicon/internal/settings"
)

// Retire revokes a retired key only when nothing else uses it: a job of
// another scope by any of its bindings (by uid, by source and name, through
// its script) or its connect-as key, a host record of another scope or
// written by hand, or a bastion (the reviews of SC5 and SC5e, finding 5).
func TestARetiredKeyInUseAnywhereIsKept(t *testing.T) {
	f := certTestFixture(t)
	for _, k := range []string{"k1", "k2", "k3", "k4", "k5", "k6", "k7", "k8", "k9"} {
		f.exec(t, `INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency) VALUES (?, ?, 'stored', 't', 'a1')`, k, "l"+k[1:])
	}
	f.exec(t, `INSERT INTO jobs (uid, name, source, run_type, command, scope, synced_at, owner_agency) VALUES
		('u1', 'j1', 'cronomicon', 'bash', 'echo', 'other', 't', 'a1'),
		('u2', 'j2', 'cronomicon', 'bash', 'echo', 'other', 't', 'a1'),
		('u8', 'j8', 'cronomicon', 'bash', 'echo', 'web', 't', 'a1')`)
	f.exec(t, `INSERT INTO jobs (uid, name, source, run_type, command, scope, synced_at, owner_agency, script_uid)
		VALUES ('u3', 'j3', 'cronomicon', 'bash', 'echo', 'other', 't', 'a1', 'su3')`)
	f.exec(t, `INSERT INTO reference_bindings (owner_kind, owner_source, owner_name, owner_uid, ref_kind, ref_name, created_at) VALUES
		('job', 'cronomicon', 'j1', 'u1', 'key', 'l1', 't'),
		('job', 'cronomicon', 'j2', NULL, 'key', 'l2', 't'),
		('script', 'cronomicon', 's3', 'su3', 'key', 'l3', 't'),
		('job', 'cronomicon', 'j8', 'u8', 'key', 'l8', 't')`)
	f.exec(t, `INSERT INTO ssh_hosts (id, hostname, created_at, scope_id, auth_credential_id, owner_agency) VALUES
		('h4', 'db1', 't', 'sc-other', 'k4', 'a1'),
		('h5', 'db2', 't', NULL, 'k5', 'a1'),
		('h7', 'web01', 't', 'sc-web', 'k7', 'a1')`)
	f.exec(t, `INSERT INTO bastions (id, hostname, created_at, name, auth_credential_id) VALUES ('b6', 'jump', 't', 'jump', 'k6')`)
	want := map[string]bool{"k1": true, "k2": true, "k3": true, "k4": true, "k5": true, "k6": true, "k7": false, "k8": false, "k9": false}
	for k, w := range want {
		got, err := settings.KeyUsedByAnotherScope(f.ctx, f.svc.db, "a1", "web", "sc-web", k, "l"+k[1:])
		if err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		if got != w {
			t.Errorf("%s: used = %v, want %v", k, got, w)
		}
	}
}

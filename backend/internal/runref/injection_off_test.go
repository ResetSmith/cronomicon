package runref

import (
	"context"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/execspec"
)

// TestANamedPasswordIsRefusedWhileSecretsAreNotDelivered: 2.5.7 RK-22 at the
// seam every producer calls. With the injection switch off, a job that names a
// become password or an Ansible Vault password is refused, with its own reason
// and code, whatever its run type; with the switch on, it is not (and the
// file and key rules go on as before).
func TestANamedPasswordIsRefusedWhileSecretsAreNotDelivered(t *testing.T) {
	f := newOwnerFixture(t)
	ctx := context.Background()
	f.exec(`INSERT INTO jobs (name, source, run_type, scope, synced_at, uid, become_password_secret) VALUES ('esc', 'git', 'ansible', 's', 't', 'uid-esc', 'SUDO_PW')`)
	f.exec(`INSERT INTO jobs (name, source, run_type, scope, synced_at, uid, vault_passwords_json) VALUES ('vlt', 'git', 'ansible', 's', 't', 'uid-vlt', '[{"id":"prod","secret":"VAULT_PW"}]')`)
	f.exec(`INSERT INTO jobs (name, source, run_type, scope, synced_at, uid) VALUES ('plain', 'git', 'ansible', 's', 't', 'uid-plain')`)
	job := func(name string) []Owner { return []Owner{{Kind: "job", Source: "git", Name: name, UID: "uid-" + name}} }

	execspec.SetInjectionGateArmed(false)
	t.Cleanup(func() { execspec.SetInjectionGateArmed(true) })
	for name, want := range map[string]string{"esc": "SUDO_PW", "vlt": "VAULT_PW"} {
		got, err := KeyBindingsNeedAgent(ctx, f.pool, job(name), nil, "ansible", "ag-a", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].Name != want || !got[0].InjectionOff || KeyBindingCode(got) != CodeSecretsInjectionOff ||
			KeyBindingReason(got) != ReasonSecretsInjectionOff || !strings.Contains(KeyBindingRefusal(got), "CRONOMICON_SECRETS_INJECTION") {
			t.Errorf("%s, the switch off: %+v %q", name, got, KeyBindingRefusal(got))
		}
	}
	if got, _ := KeyBindingsNeedAgent(ctx, f.pool, job("plain"), nil, "ansible", "ag-a", ""); len(got) != 0 {
		t.Errorf("a job that names no password was refused: %+v", got)
	}
	execspec.SetInjectionGateArmed(true)
	for _, name := range []string{"esc", "vlt"} {
		if got, _ := KeyBindingsNeedAgent(ctx, f.pool, job(name), nil, "ansible", "ag-a", ""); len(got) != 0 {
			t.Errorf("%s, the switch on: refused %+v", name, got)
		}
	}
}

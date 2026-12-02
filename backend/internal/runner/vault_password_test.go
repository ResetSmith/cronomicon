package runner

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// vaultRun turns seedInjectionRun's bash job and run into an Ansible job that
// names its Ansible Vault password (DB_PASS, the fixture's secret), with no
// other binding, and a scope with an inventory.
func vaultRun(t *testing.T) (svc *Service, runnerID, tok, traceID, secretVal string) {
	t.Helper()
	svc = newTestService(t)
	enableInjection(svc)
	runnerID, tok = "runner-vp", "crn_run_vp"
	insertRunner(t, svc, runnerID, "vp", "online", []string{"ansible"})
	bindRunnerToken(t, svc, tok, runnerID)
	traceID, secretVal, _ = seedInjectionRun(t, svc, runnerID, runnerproto.ProtocolVersion, true)
	mustExec(t, svc, `DELETE FROM reference_bindings`)
	mustExec(t, svc, `UPDATE jobs SET run_type = 'ansible', vault_passwords_json = '[{"id":"","secret":"DB_PASS"},{"id":"prod","secret":"DB_PASS"}]' WHERE name = 'j1'`)
	mustExec(t, svc, `UPDATE runs SET run_type = 'ansible' WHERE id = ?`, traceID)
	mustExec(t, svc, `INSERT INTO scopes (id, name, source, created_at, raw_inventory, inventory_format) VALUES ('sc-prod', 'prod', 'cronomicon', 't', '[web]\nweb01', 'ini')`)
	return svc, runnerID, tok, traceID, secretVal
}

// TestTheVaultPasswordIsDeliveredAsASecretFile: 2.5.7 RK-20. A job's named
// Ansible Vault password reaches its run as a secret file, by reference for
// each vault id, and its use is recorded (via vault_password: a value the
// table's CHECK refused before 1770 would have been dropped without a word by
// RecordUses' INSERT OR IGNORE).
func TestTheVaultPasswordIsDeliveredAsASecretFile(t *testing.T) {
	svc, _, tok, traceID, secretVal := vaultRun(t)
	code, body := manifestRaw(t, svc, authSvc(t, svc), traceID, tok)
	if code != http.StatusOK {
		t.Fatalf("manifest: %d %s", code, body)
	}
	var m runnerproto.ManifestResponse
	_ = json.Unmarshal([]byte(body), &m)
	if len(m.VaultPasswords) != 2 || m.VaultPasswords[0].Reference != "CRONOMICON_SECRET_DB_PASS" || m.VaultPasswords[1].ID != "prod" {
		t.Errorf("vault passwords: %+v", m.VaultPasswords)
	}
	if len(m.SecretFiles) != 1 || m.SecretFiles[0].Value != secretVal {
		t.Errorf("secret files: %+v", m.SecretFiles)
	}
	if _, inEnv := m.Secrets["CRONOMICON_SECRET_DB_PASS"]; inEnv {
		t.Error("the Vault password is also an environment value")
	}
	var uses int
	_ = svc.db.QueryRow(`SELECT COUNT(*) FROM secret_uses WHERE trace_id = ? AND via = 'vault_password'`, traceID).Scan(&uses)
	if uses != 1 {
		t.Errorf("%d vault_password uses recorded, want 1", uses)
	}
}

// TestAVaultRunThatNamesNoPasswordIsRefused: RK-21. A run that requires the
// retired `vault` token and names no password cannot decrypt (no runner keeps a
// password any more): its manifest is refused with the reason, which also ends
// a run queued across the upgrade. With the injection switch off, a run that
// names one is refused too.
func TestAVaultRunThatNamesNoPasswordIsRefused(t *testing.T) {
	svc, _, tok, traceID, _ := vaultRun(t)
	mustExec(t, svc, `UPDATE jobs SET vault_passwords_json = '[]' WHERE name = 'j1'`)
	mustExec(t, svc, `UPDATE runs SET requires_json = '["vault"]' WHERE id = ?`, traceID)
	code, body := manifestRaw(t, svc, authSvc(t, svc), traceID, tok)
	if code != http.StatusConflict || !strings.Contains(body, "vault_password_required") {
		t.Errorf("requires vault, names none: %d %s", code, body)
	}

	mustExec(t, svc, `UPDATE jobs SET vault_passwords_json = '[{"id":"","secret":"DB_PASS"}]' WHERE name = 'j1'`)
	svc.cfg.SecretsInjectionEnabled = false
	code, body = manifestRaw(t, svc, authSvc(t, svc), traceID, tok)
	if code != http.StatusConflict || !strings.Contains(body, "secrets_injection_disabled") {
		t.Errorf("names one, the switch off: %d %s", code, body)
	}
}

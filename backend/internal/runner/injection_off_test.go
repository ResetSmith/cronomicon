package runner

import (
	"net/http"
	"strings"
	"testing"
)

// TestABecomeRunIsRefusedWhileSecretsAreNotDelivered: 2.5.7 RK-22's backstop.
// A run of a job that names a become password, reaching its manifest with the
// injection switch off (queued before it was turned off), is refused with the
// reason instead of starting without the password; with the switch on it is
// delivered as before.
func TestABecomeRunIsRefusedWhileSecretsAreNotDelivered(t *testing.T) {
	svc, _, tok, traceID, _ := vaultRun(t)
	mustExec(t, svc, `UPDATE jobs SET vault_passwords_json = '[]', become_password_secret = 'DB_PASS' WHERE name = 'j1'`)
	svc.cfg.SecretsInjectionEnabled = false
	code, body := manifestRaw(t, svc, authSvc(t, svc), traceID, tok)
	if code != http.StatusConflict || !strings.Contains(body, "secrets_injection_disabled") || !strings.Contains(body, "become password") {
		t.Errorf("the switch off: %d %s", code, body)
	}
	svc.cfg.SecretsInjectionEnabled = true
	code, body = manifestRaw(t, svc, authSvc(t, svc), traceID, tok)
	if code != http.StatusOK || !strings.Contains(body, `"becomePasswordRef":"CRONOMICON_SECRET_DB_PASS"`) {
		t.Errorf("the switch on: %d %s", code, body)
	}
}

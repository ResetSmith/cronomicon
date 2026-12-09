package runner

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// TestTheManifestDeliversASecretFileToAnAnsibleRunOnly: 2.5.7 RK-12. A secret
// bound for file delivery reaches an Ansible run as a file, and is not also an
// environment value; a shell run that reaches its manifest with one (queued
// before the refusals could see it) is refused with the reason, nothing sent.
func TestTheManifestDeliversASecretFileToAnAnsibleRunOnly(t *testing.T) {
	svc := newTestService(t)
	enableInjection(svc)
	as := authSvc(t, svc)
	runnerID, tok := "runner-file", "crn_run_file"
	insertRunner(t, svc, runnerID, "file", "online", []string{"bash", "ansible"})
	bindRunnerToken(t, svc, tok, runnerID)
	traceID, secretVal, _ := seedInjectionRun(t, svc, runnerID, runnerproto.ProtocolVersion, true)
	mustExec(t, svc, `UPDATE reference_bindings SET delivery = 'file' WHERE ref_name = 'DB_PASS'`)

	code, body := manifestRaw(t, svc, as, traceID, tok)
	if code != http.StatusConflict || !strings.Contains(body, "file_delivery_local_only") || strings.Contains(body, secretVal) {
		t.Fatalf("a shell run with a secret file: %d %s", code, body)
	}

	mustExec(t, svc, `UPDATE jobs SET run_type = 'ansible' WHERE name = 'j1'`)
	mustExec(t, svc, `UPDATE runs SET run_type = 'ansible' WHERE id = ?`, traceID)
	mustExec(t, svc, `INSERT INTO scopes (id, name, source, created_at, raw_inventory, inventory_format) VALUES ('sc-prod', 'prod', 'cronomicon', 't', '[web]
web01', 'ini')`)
	code, body = manifestRaw(t, svc, as, traceID, tok)
	if code != http.StatusOK {
		t.Fatalf("an Ansible run with a secret file: %d %s", code, body)
	}
	var m runnerproto.ManifestResponse
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	if len(m.SecretFiles) != 1 || m.SecretFiles[0].Value != secretVal || m.SecretFiles[0].Reference != "CRONOMICON_SECRET_DB_PASS" {
		t.Errorf("secret files: %+v", m.SecretFiles)
	}
	if _, inEnv := m.Secrets["CRONOMICON_SECRET_DB_PASS"]; inEnv {
		t.Error("the file-bound secret is also an environment value")
	}
}

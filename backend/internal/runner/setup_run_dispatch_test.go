package runner

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// 2.5.8 SC-19: a setup run's manifest is the setup playbook with its input
// (the agency's CA lines as they are at the handover, its logins), its own
// timeout; after the switch it logs in with a certificate whose key id names
// the action. A Prepare new hosts run is a key run of a certificate scope:
// no certificate, and no certificate signal on its manifest.
func TestASetupRunsManifestAndCertificate(t *testing.T) {
	f := newCertFixture(t)
	started := time.Now().UTC().Format(time.RFC3339)
	for _, r := range []struct{ id, action, cred string }{{"setup-p", "prepare", ""}, {"setup-n", "prepare_new", "deploy_key"}} {
		f.exec(t, `INSERT INTO runs (id, job_name, job_source, run_type, scope, agencies_json, status, runner_id, triggered_by, trigger_kind,
		                             executor, started_at, created_at, setup_action, ssh_user, ssh_credential, override_json)
		           VALUES (?, ?, 'cronomicon', 'ansible', 'web', '["alpha"]', 'running', 'r1', 'alice', 'manual', 'runner', ?, ?, ?, 'deploy', NULLIF(?, ''),
		                   '{"setup":{"principalsFiles":true}}')`,
			r.id, "cronomicon:setup:"+r.action, started, started, r.action, r.cred)
		f.exec(t, `INSERT OR IGNORE INTO run_agencies (run_id, agency) VALUES (?, 'alpha')`, r.id)
	}
	// web02 has no host record: it does not resolve, and is left out (a host
	// behind a bastion was, until 2.6.0 removed them).
	f.exec(t, `INSERT INTO scope_hosts (scope_id, host) VALUES ('sc-web', 'web01'), ('sc-web', 'web02')`)
	f.exec(t, `INSERT INTO ssh_hosts (id, hostname, address, port, username, owner_agency, created_at)
	           VALUES ('h1', 'web01', '192.0.2.1', 2222, 'deploy', 'a1', 't')`)
	m := getManifest(t, f.svc, f.as, "setup-p", "crn_run_r1")
	if m.Inventory == nil || !strings.Contains(m.Inventory.Raw, "web01 ansible_host=192.0.2.1 ansible_port=2222") || strings.Contains(m.Inventory.Raw, "web02") {
		t.Errorf("inventory %+v", m.Inventory)
	}
	var fp string
	_ = f.svc.db.QueryRow(`SELECT fingerprint FROM agency_ssh_cas WHERE agency_id = 'a1' AND state = 'active'`).Scan(&fp)
	input := ""
	if i := strings.Index(m.Body, `cronomicon_input: "`); i >= 0 {
		rest := m.Body[i+len(`cronomicon_input: "`):]
		raw, _ := base64.StdEncoding.DecodeString(rest[:strings.Index(rest, `"`)])
		input = string(raw)
	}
	if m.RunType != "ansible" || m.SSHAuth != "certificate" || m.TimeoutSeconds != 3600 ||
		!strings.Contains(input, `{"action":"prepare","agency":"a1"`) || !strings.Contains(input, fp) ||
		!strings.Contains(input, `"logins":["deploy"]`) || !strings.Contains(input, `"principals_files":true`) {
		t.Errorf("prepare's manifest: %s %q %d\n%s", m.RunType, m.SSHAuth, m.TimeoutSeconds, input)
	}
	rec := f.ask(t, "setup-p", "r1", edKey(t))
	if rec.Code != http.StatusOK {
		t.Fatalf("prepare's certificate: %d %s", rec.Code, rec.Body)
	}
	var out runnerproto.RunCertificateResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.KeyID != "crn:setup-p:r1:setup:prepare" {
		t.Errorf("key id %q", out.KeyID)
	}
	if rec := f.ask(t, "setup-n", "r1", edKey(t)); rec.Code != http.StatusConflict || code(rec) != "scope_not_certificate" {
		t.Errorf("prepare_new's certificate: %d %s", rec.Code, rec.Body)
	}
	// The one predicate behind the claim, both mirrors, the manifest and the
	// certificate route: a Prepare new hosts run is not a certificate run.
	for id, want := range map[string]bool{"setup-p": true, "setup-n": false} {
		var cert bool
		if err := f.svc.db.QueryRow(`SELECT `+execspec.RunScopeIsCertificateSQL("r")+` FROM runs r WHERE r.id = ?`, id).Scan(&cert); err != nil || cert != want {
			t.Errorf("%s certificate=%v (%v), want %v", id, cert, err, want)
		}
	}
}

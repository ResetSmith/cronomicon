package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/execspec"
)

// TestASecretFileAtTheRoutes: 2.5.7 RK-12 (question 232). A secret may be
// bound for file delivery on an Ansible or Terraform job and is read back so;
// on a shell job or script it is refused when saved (422
// file_delivery_local_only); a variable is never a file; and a shell run's own
// reference asking for a file is refused at the trigger.
func TestASecretFileAtTheRoutes(t *testing.T) {
	ts, pool := newTestServer(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339)
	for _, q := range []string{
		`INSERT INTO jobs(name, source, run_type, command, content_hash, synced_at) VALUES('play','cronomicon','ansible','- hosts: all','sha256:p',?)`,
		`INSERT INTO jobs(name, source, run_type, command, content_hash, synced_at) VALUES('shell','cronomicon','bash','echo hi','sha256:s',?)`,
		`INSERT INTO scripts(name, run_type, script, content_hash, synced_at) VALUES('sh-script','bash','echo','sha256:x',?)`,
	} {
		if _, err := pool.ExecContext(ctx, q, now); err != nil {
			t.Fatal(err)
		}
	}
	rowid := func(name string) string {
		var id int64
		if err := pool.QueryRow(`SELECT rowid FROM jobs WHERE name = ?`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return strconv.FormatInt(id, 10)
	}
	client, csrf := devLoginWithCSRF(t, ts)
	put := func(path, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPut, ts.URL+path, bytes.NewReader([]byte(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", csrf)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var b bytes.Buffer
		_, _ = b.ReadFrom(resp.Body)
		return resp.StatusCode, b.String()
	}
	file := `{"bindings":[{"kind":"secret","name":"DB_PASS","delivery":"file"}]}`

	code, body := put("/api/v1/job-reference-bindings/"+rowid("play"), file)
	if code != http.StatusOK || !strings.Contains(body, `"delivery":"file"`) {
		t.Fatalf("an Ansible job's file binding: %d %s", code, body)
	}
	var d string
	_ = pool.QueryRow(`SELECT delivery FROM reference_bindings WHERE ref_name = 'DB_PASS'`).Scan(&d)
	if d != "file" {
		t.Errorf("stored delivery %q", d)
	}
	for what, c := range map[string]struct{ path, body, code string }{
		"a shell job":    {"/api/v1/job-reference-bindings/" + rowid("shell"), file, "file_delivery_local_only"},
		"a shell script": {"/api/v1/script-reference-bindings/sh-script", file, "file_delivery_local_only"},
		"a variable":     {"/api/v1/job-reference-bindings/" + rowid("play"), `{"bindings":[{"kind":"var","name":"V","delivery":"file"}]}`, "invalid_binding"},
		"not a delivery": {"/api/v1/job-reference-bindings/" + rowid("play"), `{"bindings":[{"kind":"secret","name":"P","delivery":"disk"}]}`, "invalid_binding"},
	} {
		code, body := put(c.path, c.body)
		var e struct{ Code string }
		_ = json.Unmarshal([]byte(body), &e)
		if code != http.StatusUnprocessableEntity || e.Code != c.code {
			t.Errorf("%s: %d %s, want 422 %s", what, code, body, c.code)
		}
	}
}

// TestAShellRunsOwnSecretFileIsRefusedAtTheTrigger: the manual trigger's
// per-run reference, through the seam every producer shares.
func TestAShellRunsOwnSecretFileIsRefusedAtTheTrigger(t *testing.T) {
	h, pool := secretRBACServer(t, map[string]string{"admin": "tax"}) // per-run references need manageEnvVars
	if _, err := pool.Exec(`INSERT INTO jobs (name, source, run_type, scope, executor, enabled) VALUES ('deploy','git','bash','tax','ssh',1)`); err != nil {
		t.Fatal(err)
	}
	rec := reqAs(t, h, http.MethodPost, runPath(t, pool, "deploy"), "sec-admins",
		`{"references":[{"kind":"secret","name":"DB_PASS","delivery":"file"}]}`)
	var e struct{ Code string }
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	if rec.Code != http.StatusUnprocessableEntity || e.Code != "file_delivery_local_only" {
		t.Errorf("a shell run's own file reference: %d %s", rec.Code, rec.Body.String())
	}
	var n int
	_ = pool.QueryRow(`SELECT COUNT(*) FROM runs WHERE job_name = 'deploy'`).Scan(&n)
	if n != 0 {
		t.Errorf("%d runs written", n)
	}
}

// TestARunThatWouldStartWithoutItsPasswordIsRefusedAtTheTrigger: 2.5.7 RK-22
// at the manual trigger. With the injection switch off, a job that names its
// become password is 422 secrets_injection_disabled and writes no run.
func TestARunThatWouldStartWithoutItsPasswordIsRefusedAtTheTrigger(t *testing.T) {
	h, pool := secretRBACServer(t, map[string]string{"operator": "tax"})
	if _, err := pool.Exec(`INSERT INTO jobs (name, source, run_type, scope, executor, enabled, become_password_secret) VALUES ('esc','git','ansible','tax','runner',1,'SUDO_PW')`); err != nil {
		t.Fatal(err)
	}
	execspec.SetInjectionGateArmed(false)
	t.Cleanup(func() { execspec.SetInjectionGateArmed(true) })
	rec := reqAs(t, h, http.MethodPost, runPath(t, pool, "esc"), "sec-operators", "")
	var e struct{ Code string }
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	if rec.Code != http.StatusUnprocessableEntity || e.Code != "secrets_injection_disabled" {
		t.Errorf("the switch off: %d %s", rec.Code, rec.Body.String())
	}
	var n int
	_ = pool.QueryRow(`SELECT COUNT(*) FROM runs WHERE job_name = 'esc'`).Scan(&n)
	if n != 0 {
		t.Errorf("%d runs written", n)
	}
}

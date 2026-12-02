package runner

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// conntestFixture: an agent of the fixtures' agency that can test (the
// feature, the injection flag, the kill switch armed), a key of the agency
// with material, a host record of the agency. Returns the runner id, its token
// and the key's id.
func conntestFixture(t *testing.T) (*Service, string, string, string) {
	t.Helper()
	svc := newTestService(t)
	enableInjection(svc)
	runnerID, tok := "runner-ct", "crn_run_ct"
	insertRunner(t, svc, runnerID, "ct", "online", []string{"bash"})
	bindRunnerToken(t, svc, tok, runnerID)
	keyID := opsKey(t, svc, "deploy_key", "PEM-CONNTEST-MATERIAL")
	mustExec(t, svc, `UPDATE runners SET owner_agency = ?, allow_secret_injection = 1, features = '["test-connection"]' WHERE id = ?`, opsAgencyID, runnerID)
	opsHost(t, svc, "web01", "127.0.0.1:2222")
	return svc, runnerID, tok, keyID
}

// fetchMaterial asks for a test's material as the runner whose token is given.
func fetchMaterial(t *testing.T, svc *Service, runnerID, tok, testID string) (int, string) {
	t.Helper()
	h := authSvc(t, svc).RequireRunner(http.HandlerFunc(svc.HandleConnectionTestMaterial))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/runners/"+runnerID+"/connection-tests/"+testID+"/material", nil)
	req.SetPathValue("id", runnerID)
	req.SetPathValue("testId", testID)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func postResult(t *testing.T, svc *Service, runnerID, tok, testID, body string) int {
	t.Helper()
	h := authSvc(t, svc).RequireRunner(http.HandlerFunc(svc.HandleConnectionTestResult))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/runners/"+runnerID+"/connection-tests/"+testID+"/result", strings.NewReader(body))
	req.SetPathValue("id", runnerID)
	req.SetPathValue("testId", testID)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func countRows(t *testing.T, svc *Service, q string, args ...any) int {
	t.Helper()
	var n int
	if err := svc.db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestConnectionTestRefusesAKeyTheRunnerMayNotHold: the plan's O4 test. A
// restricted key not assigned to the runner is refused at the route; once
// assigned it is asked for, and if its assignment is taken away before the
// agent fetches the material, the fetch is refused too: nothing is handed
// over, nothing is recorded as used, and the test ends refused.
func TestConnectionTestRefusesAKeyTheRunnerMayNotHold(t *testing.T) {
	svc, runnerID, tok, keyID := conntestFixture(t)
	mustExec(t, svc, `UPDATE ssh_credentials SET runner_restricted = 1 WHERE id = ?`, keyID)
	body := `{"credentialId":"` + keyID + `","host":"web01"}`
	if code, _, b := requestTest(t, svc, runnerID, body); code != http.StatusUnprocessableEntity || !strings.Contains(b, "key_not_assigned") {
		t.Fatalf("unassigned: %d %s, want 422 key_not_assigned", code, b)
	}

	mustExec(t, svc, `INSERT INTO runner_keys (credential_id, runner_id, granted_at) VALUES (?, ?, ?)`, keyID, runnerID, now())
	code, ct, b := requestTest(t, svc, runnerID, body)
	if code != http.StatusAccepted {
		t.Fatalf("assigned: %d %s", code, b)
	}
	if ids := svc.takeConnectionTests(context.Background(), runnerID); len(ids) != 1 || ids[0] != ct.ID {
		t.Fatalf("delivered %v, want [%s]", ids, ct.ID)
	}
	mustExec(t, svc, `DELETE FROM runner_keys WHERE credential_id = ?`, keyID)

	code, b = fetchMaterial(t, svc, runnerID, tok, ct.ID)
	if code != http.StatusConflict || !strings.Contains(b, "key_not_assigned") || strings.Contains(b, "PEM-CONNTEST") {
		t.Fatalf("material after the assignment went: %d %s, want 409 key_not_assigned and no material", code, b)
	}
	got, _ := svc.readTest(context.Background(), runnerID, ct.ID)
	if got.Status != "refused" {
		t.Errorf("test status %s, want refused", got.Status)
	}
	if n := countRows(t, svc, `SELECT COUNT(*) FROM secret_uses WHERE via = 'test'`); n != 0 {
		t.Errorf("%d uses recorded for a key that was not handed over", n)
	}
	if n := countRows(t, svc, `SELECT COUNT(*) FROM change_log WHERE action = 'connection test'`); n != 0 {
		t.Errorf("%d change-log rows for a key that was not handed over", n)
	}
}

// TestAConnectionTestsMaterialIsHandedOverOnce: RK-8. The poll hands the id
// over once; the material goes once, to the runner the test is for, recorded
// once; the answer is taken once.
func TestAConnectionTestsMaterialIsHandedOverOnce(t *testing.T) {
	svc, runnerID, tok, keyID := conntestFixture(t)
	insertRunner(t, svc, "runner-other", "other", "online", []string{"bash"})
	bindRunnerToken(t, svc, "crn_run_other", "runner-other")
	_, ct, _ := requestTest(t, svc, runnerID, `{"credentialId":"`+keyID+`","host":"web01","user":"deployer"}`)

	if code, _ := fetchMaterial(t, svc, runnerID, tok, ct.ID); code != http.StatusConflict {
		t.Errorf("material before the poll handed the id over: %d, want 409", code)
	}
	if ids := svc.takeConnectionTests(context.Background(), runnerID); len(ids) != 1 {
		t.Fatalf("delivered %v", ids)
	}
	if ids := svc.takeConnectionTests(context.Background(), runnerID); len(ids) != 0 {
		t.Errorf("delivered again: %v", ids)
	}
	if code, _ := fetchMaterial(t, svc, "runner-other", "crn_run_other", ct.ID); code != http.StatusConflict {
		t.Errorf("another runner fetched it: %d, want 409", code)
	}
	// A key moved to another agency after the request is not handed over (the
	// key is unrestricted, so its assignment alone would not stop it).
	mustExec(t, svc, `INSERT INTO agencies (id, name, created_at) VALUES ('ag-moved', 'Moved', ?)`, now())
	mustExec(t, svc, `UPDATE ssh_credentials SET owner_agency = 'ag-moved' WHERE id = ?`, keyID)
	if code, b := fetchMaterial(t, svc, runnerID, tok, ct.ID); code != http.StatusConflict || !strings.Contains(b, "unknown_credential") {
		t.Errorf("a key moved away since the request: %d %s, want 409 unknown_credential", code, b)
	}
	mustExec(t, svc, `UPDATE ssh_credentials SET owner_agency = ? WHERE id = ?`, opsAgencyID, keyID)
	_, ct, _ = requestTest(t, svc, runnerID, `{"credentialId":"`+keyID+`","host":"web01","user":"deployer"}`)
	if ids := svc.takeConnectionTests(context.Background(), runnerID); len(ids) != 1 {
		t.Fatalf("delivered %v", ids)
	}
	code, b := fetchMaterial(t, svc, runnerID, tok, ct.ID)
	if code != http.StatusOK || !strings.Contains(b, "PEM-CONNTEST-MATERIAL") || !strings.Contains(b, `"user":"deployer"`) ||
		!strings.Contains(b, `"authKeyEnvVar":"CRONOMICON_KEY_deploy_key"`) {
		t.Fatalf("material: %d %s", code, b)
	}
	if code, _ := fetchMaterial(t, svc, runnerID, tok, ct.ID); code != http.StatusConflict {
		t.Errorf("material fetched twice: %d, want 409", code)
	}
	if n := countRows(t, svc, `SELECT COUNT(*) FROM secret_uses WHERE via = 'test' AND trace_id = ? AND scope IS NULL`, "test:"+ct.ID); n != 1 {
		t.Errorf("%d use rows, want 1", n)
	}
	if code := postResult(t, svc, runnerID, tok, ct.ID, `{"result":"bogus"}`); code != http.StatusUnprocessableEntity {
		t.Errorf("an answer that is not one: %d", code)
	}
	if code := postResult(t, svc, runnerID, tok, ct.ID, `{"result":"connected"}`); code != http.StatusNoContent {
		t.Errorf("the answer: %d", code)
	}
	if code := postResult(t, svc, runnerID, tok, ct.ID, `{"result":"unreachable"}`); code != http.StatusConflict {
		t.Errorf("a second answer: %d, want 409", code)
	}
	if got, _ := svc.readTest(context.Background(), runnerID, ct.ID); got.Status != runnerproto.TestConnected {
		t.Errorf("status %s", got.Status)
	}
}

// TestAConnectionTestIsAskedForOnlyWhenItCanBeHandedOver: what the request
// checks before anything is queued, one test at a time, and the minute.
func TestAConnectionTestIsAskedForOnlyWhenItCanBeHandedOver(t *testing.T) {
	svc, runnerID, tok, keyID := conntestFixture(t)
	body := `{"credentialId":"` + keyID + `","host":"web01"}`
	want := func(what string, code int, errCode string) {
		t.Helper()
		got, _, b := requestTest(t, svc, runnerID, body)
		if got != code || !strings.Contains(b, errCode) {
			t.Errorf("%s: %d %s, want %d %s", what, got, b, code, errCode)
		}
	}
	mustExec(t, svc, `UPDATE runners SET features = '[]' WHERE id = ?`, runnerID)
	want("an agent without the feature", http.StatusConflict, "runner_feature_missing")
	mustExec(t, svc, `UPDATE runners SET features = '["test-connection"]', allow_secret_injection = 0 WHERE id = ?`, runnerID)
	want("a runner not flagged", http.StatusConflict, "secret_injection_not_allowed")
	mustExec(t, svc, `UPDATE runners SET allow_secret_injection = 1 WHERE id = ?`, runnerID)
	svc.cfg.SecretsInjectionEnabled = false
	want("the kill switch", http.StatusConflict, "secrets_injection_disabled")
	svc.cfg.SecretsInjectionEnabled = true

	mustExec(t, svc, `INSERT INTO agencies (id, name, created_at) VALUES ('ag-else', 'Else', ?)`, now())
	mustExec(t, svc, `UPDATE ssh_credentials SET owner_agency = 'ag-else' WHERE id = ?`, keyID)
	want("another agency's key", http.StatusUnprocessableEntity, "unknown_credential")
	mustExec(t, svc, `UPDATE ssh_credentials SET owner_agency = ? WHERE id = ?`, opsAgencyID, keyID)
	if code, _, b := requestTest(t, svc, runnerID, `{"credentialId":"`+keyID+`","host":"nowhere"}`); code != http.StatusUnprocessableEntity || !strings.Contains(b, "unknown_host") {
		t.Errorf("an unknown host: %d %s", code, b)
	}
	if code, _, b := requestTest(t, svc, runnerID, `{"credentialId":"`+keyID+`"}`); code != http.StatusUnprocessableEntity {
		t.Errorf("no host: %d %s", code, b)
	}

	code, ct, _ := requestTest(t, svc, runnerID, body)
	if code != http.StatusAccepted || ct.Status != "queued" {
		t.Fatalf("the test: %d %+v", code, ct)
	}
	want("a second while one is in flight", http.StatusConflict, "test_in_flight")

	// The minute counts from the poll that told the agent, not from the
	// request: an idle agent may not poll for a minute (a 90-second interval,
	// its last 30 held), so a test asked for 90 seconds ago and delivered just
	// now is still open.
	ago := func(d time.Duration) string { return time.Now().UTC().Add(-d).Format(time.RFC3339) }
	mustExec(t, svc, `UPDATE runner_tests SET requested_at = ? WHERE id = ?`, ago(90*time.Second), ct.ID)
	if ids := svc.takeConnectionTests(context.Background(), runnerID); len(ids) != 1 {
		t.Fatalf("a test asked for 90 seconds ago was not delivered: %v", ids)
	}
	if code, b := fetchMaterial(t, svc, runnerID, tok, ct.ID); code != http.StatusOK {
		t.Fatalf("material just after delivery: %d %s", code, b)
	}
	if code := postResult(t, svc, runnerID, tok, ct.ID, `{"result":"unreachable"}`); code != http.StatusNoContent {
		t.Fatalf("its answer: %d", code)
	}

	// Not picked up within two minutes: timed out, saying so.
	_, queued, _ := requestTest(t, svc, runnerID, body)
	mustExec(t, svc, `UPDATE runner_tests SET requested_at = ? WHERE id = ?`, ago(3*time.Minute), queued.ID)
	if ids := svc.takeConnectionTests(context.Background(), runnerID); len(ids) != 0 {
		t.Errorf("a test three minutes old was delivered: %v", ids)
	}
	if err := svc.expireTests(context.Background(), runnerID); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.readTest(context.Background(), runnerID, queued.ID); got.Status != runnerproto.TestTimedOut ||
		got.Detail == nil || !strings.Contains(*got.Detail, "did not ask for its work") {
		t.Errorf("a test no poll picked up: %+v", got)
	}

	// Delivered and not fetched within the minute: timed out, and answers nothing.
	_, ct, _ = requestTest(t, svc, runnerID, body)
	svc.takeConnectionTests(context.Background(), runnerID)
	mustExec(t, svc, `UPDATE runner_tests SET delivered_at = ? WHERE id = ?`, ago(2*time.Minute), ct.ID)
	if code, _ := fetchMaterial(t, svc, runnerID, tok, ct.ID); code != http.StatusConflict {
		t.Errorf("material after the minute: %d, want 409", code)
	}
	if err := svc.expireTests(context.Background(), runnerID); err != nil {
		t.Fatal(err)
	}
	got, _ := svc.readTest(context.Background(), runnerID, ct.ID)
	if got.Status != runnerproto.TestTimedOut || got.Detail == nil || !strings.Contains(*got.Detail, "did not fetch it") {
		t.Errorf("after the minute: %+v", got)
	}
	if code, _, b := requestTest(t, svc, runnerID, body); code != http.StatusAccepted {
		t.Errorf("a new test once the last timed out: %d %s", code, b)
	}
}

package runner

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/runnerproto"
	"github.com/ResetSmith/cronomicon/internal/settings"
	"github.com/ResetSmith/cronomicon/internal/sshca"
)

// certTestFixture is newCertFixture with hosts on the scope web: web01
// and web02 reachable (web02 was behind a bastion until 2.6.0), web03 with no
// host record (the server answers for it); and
// a scope "solo" with web01 alone. Both runners declare test-connection.
func certTestFixture(t *testing.T) *certFixture {
	t.Helper()
	f := newCertFixture(t)
	f.exec(t, `UPDATE runners SET features = '["test-connection","ssh-certificates"]'`)
	f.exec(t, `INSERT INTO scopes (id, name, source, created_at, owner_agency) VALUES ('sc-solo', 'solo', 'cronomicon', 't', 'a1')`)
	f.exec(t, `INSERT INTO scope_hosts (scope_id, host) VALUES ('sc-web', 'web01'), ('sc-web', 'web02'), ('sc-web', 'web03'), ('sc-solo', 'web01')`)
	f.exec(t, `INSERT INTO ssh_hosts (id, hostname, address, port, username, owner_agency, created_at)
	           VALUES ('h1', 'web01', '192.0.2.1', 22, 'deploy', 'a1', 't'), ('h2', 'web02', '192.0.2.2', 22, 'deploy', 'a1', 't')`)
	return f
}

func (f *certFixture) askTest(t *testing.T, runnerID, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/runners/"+runnerID+"/connection-tests", strings.NewReader(body))
	req.SetPathValue("id", runnerID)
	req = req.WithContext(auth.WithIdentity(req.Context(), auth.Identity{Email: "ops@example.com"}))
	rec := httptest.NewRecorder()
	f.svc.HandleRequestConnectionTest(rec, req)
	return rec
}

func (f *certFixture) agent(t *testing.T, h http.HandlerFunc, method, path, runnerID, testID, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.SetPathValue("id", runnerID)
	req.SetPathValue("testId", testID)
	req.Header.Set("Authorization", "Bearer crn_run_"+runnerID)
	rec := httptest.NewRecorder()
	f.as.RequireRunner(h).ServeHTTP(rec, req)
	return rec
}

func (f *certFixture) material(t *testing.T, runnerID, testID string) *httptest.ResponseRecorder {
	return f.agent(t, f.svc.HandleConnectionTestMaterial, http.MethodGet, "/material", runnerID, testID, "")
}

func (f *certFixture) testCert(t *testing.T, runnerID, testID string, pub ssh.PublicKey) *httptest.ResponseRecorder {
	body, _ := json.Marshal(runnerproto.RunCertificateRequest{PublicKey: string(ssh.MarshalAuthorizedKey(pub))})
	return f.agent(t, f.svc.HandleConnectionTestCertificate, http.MethodPost, "/ssh-certificate", runnerID, testID, string(body))
}

func (f *certFixture) answer(t *testing.T, runnerID, testID, body string) *httptest.ResponseRecorder {
	return f.agent(t, f.svc.HandleConnectionTestResult, http.MethodPost, "/result", runnerID, testID, body)
}

func asTest(t *testing.T, rec *httptest.ResponseRecorder) connectionTest {
	t.Helper()
	var ct connectionTest
	if err := json.Unmarshal(rec.Body.Bytes(), &ct); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return ct
}

// 2.5.8 SC-14: a certificate test, from the request to its answer, on a scope
// still set to keys. The hosts a certificate cannot reach are answered by the
// server; the certificate is signed once, for the granted logins, to the end
// of the window; the answer is per host and login, and a pair not answered is
// timed out.
func TestACertificateConnectionTest(t *testing.T) {
	f := certTestFixture(t)
	f.exec(t, `UPDATE scopes SET ssh_auth = 'key' WHERE id = 'sc-web'`)

	rec := f.askTest(t, "r1", `{"auth":"certificate","scope":"web"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("ask: %d %s", rec.Code, rec.Body)
	}
	ct := asTest(t, rec)
	if ct.Auth != "certificate" || strings.Join(ct.Logins, ",") != "deploy,ops" || ct.IssuerSlot == nil || *ct.IssuerSlot != "active" ||
		ct.CAFingerprint == nil || !strings.HasPrefix(*ct.CAFingerprint, "SHA256:") || ct.AnswerWindowSeconds != 75 ||
		ct.CredentialID != nil || ct.Host != nil {
		t.Errorf("the test as asked: %s", rec.Body)
	}
	if rec := f.askTest(t, "r1", `{"auth":"certificate","scope":"web"}`); rec.Code != http.StatusConflict {
		t.Errorf("a second test in flight: %d", rec.Code)
	}
	if ids := f.svc.takeConnectionTests(f.ctx, "r1"); len(ids) != 1 || ids[0] != ct.ID {
		t.Fatalf("delivered: %v", ids)
	}

	rec = f.material(t, "r1", ct.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("material: %d %s", rec.Code, rec.Body)
	}
	var m runnerproto.ConnectionTestMaterial
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	if m.Auth != "certificate" || m.Key != nil || m.Target != nil || len(m.Targets) != 2 || m.Targets[0].Name != "web01" ||
		m.Targets[1].Name != "web02" || m.Targets[0].Auth != "certificate" || m.KeyType != sshca.KeyEd25519 || m.AnswerWindowSeconds != 75 ||
		strings.Join(m.Logins, ",") != "deploy,ops" {
		t.Errorf("material: %s", rec.Body)
	}
	if rec := f.material(t, "r1", ct.ID); rec.Code != http.StatusConflict {
		t.Errorf("material twice: %d", rec.Code)
	}

	// Another type of key: wrong_key_type, and nothing is used up.
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecPub, _ := ssh.NewPublicKey(&ec.PublicKey)
	if rec := f.testCert(t, "r1", ct.ID, ecPub); rec.Code != http.StatusUnprocessableEntity || code(rec) != "wrong_key_type" {
		t.Errorf("an ECDSA key: %d %s", rec.Code, rec.Body)
	}
	if rec := f.testCert(t, "r2", ct.ID, edKey(t)); rec.Code != http.StatusNotFound && rec.Code != http.StatusConflict {
		t.Errorf("another runner asks: %d %s", rec.Code, rec.Body)
	}
	out, c := readCert(t, f.testCert(t, "r1", ct.ID, edKey(t)))
	var changeLog int
	_ = f.svc.db.QueryRow(`SELECT COUNT(*) FROM change_log WHERE action = 'connection test' AND actor = 'ops@example.com'`).Scan(&changeLog)
	if changeLog != 1 {
		t.Errorf("change-log rows for the signed test: %d (the review of SC3f, M2)", changeLog)
	}
	if out.Purpose != "test" || out.KeyID != "crn:test:"+ct.ID+":r1" || strings.Join(c.ValidPrincipals, ",") != "deploy,ops" ||
		len(c.Extensions) != 0 {
		t.Errorf("the test's certificate: %+v %v", out, c.Extensions)
	}
	var delivered string
	_ = f.svc.db.QueryRow(`SELECT delivered_at FROM runner_tests WHERE id = ?`, ct.ID).Scan(&delivered)
	if d, _ := time.Parse(time.RFC3339, delivered); int64(c.ValidBefore) != d.Add(75*time.Second).Unix() {
		t.Errorf("valid before %d, want the window's end", c.ValidBefore)
	}
	var purpose, testID, scopeID string
	if err := f.svc.db.QueryRow(`SELECT purpose, test_id, scope_id FROM ssh_cert_issuances WHERE key_id = ?`, out.KeyID).
		Scan(&purpose, &testID, &scopeID); err != nil || purpose != "test" || testID != ct.ID || scopeID != "sc-web" {
		t.Errorf("ledger: %v %q %q %q", err, purpose, testID, scopeID)
	}
	if rec := f.testCert(t, "r1", ct.ID, edKey(t)); rec.Code != http.StatusConflict {
		t.Errorf("a second certificate: %d %s", rec.Code, rec.Body)
	}

	// An answer may name only what was handed over.
	if rec := f.answer(t, "r1", ct.ID, `{"hosts":[{"host":"web99","login":"deploy","result":"connected"}]}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("an answer for a host not handed over: %d", rec.Code)
	}
	// A pair the server answered (web03, which has no host record; web02 was
	// behind a bastion until 2.6.0) is the server's: an agent's answer for it
	// is ignored, not taken over it.
	if rec := f.answer(t, "r1", ct.ID, `{"hosts":[{"host":"web01","login":"deploy","result":"connected"},
		{"host":"web03","login":"deploy","result":"connected"}]}`); rec.Code != http.StatusNoContent {
		t.Fatalf("answer: %d %s", rec.Code, rec.Body)
	}
	got, err := f.svc.readTest(f.ctx, "r1", ct.ID)
	if err != nil || got == nil {
		t.Fatal(err)
	}
	if got.Status != runnerproto.TestFailed || len(got.Hosts) != 6 {
		t.Fatalf("after the answer: %s, %d rows", got.Status, len(got.Hosts))
	}
	want := map[string]string{
		"web01/deploy": "connected", "web01/ops": "timed_out",
		"web02/deploy": "timed_out", "web02/ops": "timed_out", "web03/deploy": "refused", "web03/ops": "refused",
	}
	for _, h := range got.Hosts {
		if want[h.Host+"/"+h.Login] != h.Result || h.RunnerID != "r1" {
			t.Errorf("%s/%s: %s by %s", h.Host, h.Login, h.Result, h.RunnerID)
		}
		if h.Host == "web03" && (h.Detail == nil || *h.Detail == "") {
			t.Errorf("web03's reason: %v", h.Detail)
		}
	}
	// SC-19: the scope's readiness for the CA the test was signed by.
	readiness := map[string]string{}
	rows, err := f.svc.db.Query(`SELECT host, state FROM scope_readiness WHERE scope_id = 'sc-web' AND ca_fingerprint = ?`, got.CAFingerprint)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var h, st string
		_ = rows.Scan(&h, &st)
		readiness[h] = st
	}
	rows.Close()
	if readiness["web01"] != "ready" || readiness["web02"] != "unreachable" || readiness["web03"] != "unreachable" {
		t.Errorf("readiness %v", readiness)
	}
	if rec := f.answer(t, "r1", ct.ID, `{"result":"connected"}`); rec.Code != http.StatusConflict {
		t.Errorf("answered twice: %d", rec.Code)
	}

	// Every pair connected: connected. One answer for all, here.
	rec = f.askTest(t, "r1", `{"auth":"certificate","scope":"solo","logins":["ops"]}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("ask solo: %d %s", rec.Code, rec.Body)
	}
	solo := asTest(t, rec)
	f.svc.takeConnectionTests(f.ctx, "r1")
	if rec := f.material(t, "r1", solo.ID); rec.Code != http.StatusOK {
		t.Fatalf("material solo: %d %s", rec.Code, rec.Body)
	}
	// Connected with no certificate signed: refused (the review of SC3f, S1).
	if rec := f.answer(t, "r1", solo.ID, `{"result":"connected"}`); rec.Code != http.StatusUnprocessableEntity || code(rec) != "no_certificate_signed" {
		t.Errorf("connected with no certificate: %d %s", rec.Code, rec.Body)
	}
	readCert(t, f.testCert(t, "r1", solo.ID, edKey(t)))
	if rec := f.answer(t, "r1", solo.ID, `{"result":"connected"}`); rec.Code != http.StatusNoContent {
		t.Fatalf("answer solo: %d %s", rec.Code, rec.Body)
	}
	if got, _ := f.svc.readTest(f.ctx, "r1", solo.ID); got.Status != runnerproto.TestConnected || len(got.Hosts) != 1 {
		t.Errorf("solo: %s %+v", got.Status, got.Hosts)
	}
}

// What a certificate test refuses, when asked and later.
func TestACertificateConnectionTestsRefusals(t *testing.T) {
	f := certTestFixture(t)
	cases := []struct{ name, runner, body, code string }{
		{"a key with it", "r1", `{"auth":"certificate","scope":"web","credentialId":"k"}`, "validation_failed"},
		{"no scope", "r1", `{"auth":"certificate"}`, "validation_failed"},
		{"an unknown scope", "r1", `{"auth":"certificate","scope":"nope"}`, "unknown_scope"},
		{"a login not granted", "r1", `{"auth":"certificate","scope":"web","logins":["root"]}`, "login_not_granted"},
		{"no grant", "r2", `{"auth":"certificate","scope":"web"}`, "no_certificate_grant"},
		{"an empty slot", "r1", `{"auth":"certificate","scope":"web","slot":"next"}`, "no_ssh_issuer"},
		{"a bad auth", "r1", `{"auth":"password","scope":"web"}`, "validation_failed"},
	}
	f.exec(t, `INSERT INTO scopes (id, name, source, created_at, owner_agency) VALUES ('sc-empty', 'empty', 'cronomicon', 't', 'a1')`)
	cases = append(cases, struct{ name, runner, body, code string }{"a scope with no hosts", "r1", `{"auth":"certificate","scope":"empty"}`, "scope_lists_no_hosts"})
	for _, c := range cases {
		if rec := f.askTest(t, c.runner, c.body); code(rec) != c.code {
			t.Errorf("%s: %d %s, want %s", c.name, rec.Code, rec.Body, c.code)
		}
	}
	f.exec(t, `UPDATE runners SET features = '["test-connection"]' WHERE id = 'r1'`)
	if rec := f.askTest(t, "r1", `{"auth":"certificate","scope":"web"}`); code(rec) != "runner_feature_missing" {
		t.Errorf("no ssh-certificates feature: %d %s", rec.Code, rec.Body)
	}
	f.exec(t, `UPDATE runners SET features = '["test-connection","ssh-certificates"]' WHERE id = 'r1'`)

	// The grant goes between the handover and the signature: nothing is
	// signed, and the test ends refused.
	ct := asTest(t, f.askTest(t, "r1", `{"auth":"certificate","scope":"web"}`))
	f.svc.takeConnectionTests(f.ctx, "r1")
	if rec := f.material(t, "r1", ct.ID); rec.Code != http.StatusOK {
		t.Fatalf("material: %d %s", rec.Code, rec.Body)
	}
	f.exec(t, `DELETE FROM runner_cert_grants WHERE runner_id = 'r1'`)
	if rec := f.testCert(t, "r1", ct.ID, edKey(t)); rec.Code != http.StatusForbidden || code(rec) != "no_certificate_grant" {
		t.Errorf("a grant gone: %d %s", rec.Code, rec.Body)
	}
	if got, _ := f.svc.readTest(f.ctx, "r1", ct.ID); got.Status != "refused" {
		t.Errorf("the test after: %s", got.Status)
	}
	var n int
	_ = f.svc.db.QueryRow(`SELECT COUNT(*) FROM ssh_cert_issuances`).Scan(&n)
	if n != 0 {
		t.Errorf("%d certificates signed", n)
	}

	// The slot's CA changes between the request and the handover.
	f.exec(t, `INSERT INTO runner_cert_grants (runner_id, scope_id, principal, agency_id, granted_by, granted_at)
	           VALUES ('r1', 'sc-web', 'deploy', 'a1', 't', 't')`)
	ct = asTest(t, f.askTest(t, "r1", `{"auth":"certificate","scope":"web"}`))
	f.svc.takeConnectionTests(f.ctx, "r1")
	f.exec(t, `UPDATE runner_tests SET ca_fingerprint = 'SHA256:another' WHERE id = ?`, ct.ID)
	if rec := f.material(t, "r1", ct.ID); rec.Code != http.StatusConflict || code(rec) != "ssh_ca_changed" {
		t.Errorf("a changed CA: %d %s", rec.Code, rec.Body)
	}
}

// The rebuilt table holds a test to one kind; a certificate test's results go
// with it; the key-test readers are not upset by a certificate row; and the
// answer window grows with the hosts, never past the agency's maximum.
func TestRunnerTestsRebuild(t *testing.T) {
	f := certTestFixture(t)
	for name, q := range map[string]string{
		"a certificate test with a key": `INSERT INTO runner_tests (id, runner_id, runner_name, owner_agency, auth, credential_id, credential_label,
		        scope, issuer_slot, ca_fingerprint, login_names, status, requested_by, requested_at)
		        VALUES ('x', 'r1', 'r1', 'a1', 'certificate', 'k', 'k', 'web', 'active', 'fp', '[]', 'queued', 't', 't')`,
		"a key test with a slot": `INSERT INTO runner_tests (id, runner_id, runner_name, owner_agency, credential_id, credential_label, host,
		        issuer_slot, status, requested_by, requested_at)
		        VALUES ('y', 'r1', 'r1', 'a1', 'k', 'k', 'web01', 'active', 'queued', 't', 't')`,
	} {
		if _, err := f.svc.db.Exec(q); err == nil {
			t.Errorf("%s was stored", name)
		}
	}
	ct := asTest(t, f.askTest(t, "r1", `{"auth":"certificate","scope":"web"}`))
	f.svc.takeConnectionTests(f.ctx, "r1")
	f.material(t, "r1", ct.ID) // the server's rows for web03
	sealTestKey(t, f.svc, "deploy_key")
	var keyID string
	_ = f.svc.db.QueryRow(`SELECT id FROM ssh_credentials WHERE label = 'deploy_key'`).Scan(&keyID)
	if _, _, err := settings.KeyRunners(context.Background(), f.svc.db, keyID); err != nil {
		t.Errorf("KeyRunners beside a certificate test: %v", err)
	}
	f.exec(t, `DELETE FROM runner_tests WHERE id = ?`, ct.ID)
	var n int
	_ = f.svc.db.QueryRow(`SELECT COUNT(*) FROM runner_test_hosts`).Scan(&n)
	if n != 0 {
		t.Errorf("%d result rows outlived their test", n)
	}
	for _, c := range []struct {
		n    int
		max  time.Duration
		want int
	}{{1, time.Hour, 60}, {3, time.Hour, 66}, {2000, time.Hour, 3600}, {500, 10 * time.Minute, 600}} {
		if got := certTestWindow(c.n, c.max); got != c.want {
			t.Errorf("window for %d hosts under %s: %d, want %d", c.n, c.max, got, c.want)
		}
	}
}

// The review of SC3f, S3: what the first tests left unproved. The re-check
// after a test's signature (its grant, its runner); the CA check at the
// signature; the window on every route and in the expiry; duplicate pairs and
// the per-pair results; a test of the next slot.
func TestACertificateConnectionTestsEdges(t *testing.T) {
	f := certTestFixture(t)
	t.Cleanup(func() { testHookAfterTestCertificateSigned = nil })
	handed := func(body string) string {
		t.Helper()
		f.exec(t, `UPDATE runner_tests SET status = 'timed_out' WHERE status IN ('queued', 'delivered', 'handed')`)
		rec := f.askTest(t, "r1", body)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("ask: %d %s", rec.Code, rec.Body)
		}
		id := asTest(t, rec).ID
		f.svc.takeConnectionTests(f.ctx, "r1")
		if rec := f.material(t, "r1", id); rec.Code != http.StatusOK {
			t.Fatalf("material: %d %s", rec.Code, rec.Body)
		}
		return id
	}
	status := func(id string) string {
		got, _ := f.svc.readTest(f.ctx, "r1", id)
		return got.Status
	}

	// A grant removed, or the runner deregistered, while the store signed:
	// revoked as not handed out, and the test refused.
	stoppedWhileSigning := func(name, q string) {
		t.Helper()
		id := handed(`{"auth":"certificate","scope":"web"}`)
		testHookAfterTestCertificateSigned = func() { f.exec(t, q) }
		if rec := f.testCert(t, "r1", id, edKey(t)); rec.Code/100 == 2 {
			t.Errorf("%s: handed out (%d)", name, rec.Code)
		}
		testHookAfterTestCertificateSigned = nil
		var revokedBy string
		_ = f.svc.db.QueryRow(`SELECT COALESCE(revoked_by, '') FROM ssh_cert_issuances WHERE test_id = ?`, id).Scan(&revokedBy)
		if !strings.HasPrefix(revokedBy, notHandedOut) || status(id) != "refused" {
			t.Errorf("%s: revoked by %q, test %s", name, revokedBy, status(id))
		}
	}
	stoppedWhileSigning("a grant removed", `DELETE FROM runner_cert_grants WHERE runner_id = 'r1' AND principal = 'ops'`)
	f.exec(t, `INSERT INTO runner_cert_grants (runner_id, scope_id, principal, agency_id, granted_by, granted_at)
	           VALUES ('r1', '', 'ops', 'a1', 't', 't')`)

	// The slot's CA moved between the handover and the signature.
	id := handed(`{"auth":"certificate","scope":"web"}`)
	f.exec(t, `UPDATE runner_tests SET ca_fingerprint = 'SHA256:another' WHERE id = ?`, id)
	if rec := f.testCert(t, "r1", id, edKey(t)); rec.Code != http.StatusConflict || code(rec) != "ssh_ca_changed" || status(id) != "refused" {
		t.Errorf("a CA changed at the signature: %d %s, test %s", rec.Code, rec.Body, status(id))
	}

	// Past its window: no certificate, no answer, and the expiry closes it.
	id = handed(`{"auth":"certificate","scope":"web"}`)
	var window int
	_ = f.svc.db.QueryRow(`SELECT answer_window_seconds FROM runner_tests WHERE id = ?`, id).Scan(&window)
	f.exec(t, `UPDATE runner_tests SET delivered_at = ? WHERE id = ?`,
		time.Now().UTC().Add(-time.Duration(window+1)*time.Second).Format(time.RFC3339), id)
	if rec := f.testCert(t, "r1", id, edKey(t)); rec.Code != http.StatusConflict {
		t.Errorf("a certificate past the window: %d", rec.Code)
	}
	if rec := f.answer(t, "r1", id, `{"result":"unreachable"}`); rec.Code != http.StatusConflict {
		t.Errorf("an answer past the window: %d", rec.Code)
	}
	if err := f.svc.expireTests(f.ctx, "r1"); err != nil || status(id) != "timed_out" {
		t.Errorf("expired: %v %s", err, status(id))
	}
	// Inside it, to the second: the window's last second still counts.
	id = handed(`{"auth":"certificate","scope":"web"}`)
	f.exec(t, `UPDATE runner_tests SET delivered_at = ?, answer_window_seconds = 66 WHERE id = ?`,
		time.Now().UTC().Add(-65*time.Second).Format(time.RFC3339), id)
	readCert(t, f.testCert(t, "r1", id, edKey(t)))

	// Duplicates and results outside the list.
	for name, body := range map[string]string{
		"a pair twice":       `{"hosts":[{"host":"web01","login":"deploy","result":"unreachable"},{"host":"web01","login":"deploy","result":"unreachable"}]}`,
		"a bad result":       `{"hosts":[{"host":"web01","login":"deploy","result":"refused"}]}`,
		"a login not handed": `{"hosts":[{"host":"web01","login":"root","result":"unreachable"}]}`,
	} {
		if rec := f.answer(t, "r1", id, body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}

	// The next slot: an ECDSA CA, an ECDSA per-run key, signed by it.
	next, err := settings.CreateBuiltinSSHCA(f.ctx, f.svc.db, f.svc.cfg, "a1",
		settings.BuiltinSSHCAInput{Slot: sshca.SlotNext, Algorithm: "ecdsa-p256", AcknowledgeCustody: true}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	id = handed(`{"auth":"certificate","scope":"solo","slot":"next"}`)
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecPub, _ := ssh.NewPublicKey(&ec.PublicKey)
	if _, c := readCert(t, f.testCert(t, "r1", id, ecPub)); ssh.FingerprintSHA256(c.SignatureKey) != next.Fingerprint {
		t.Errorf("the next slot's test was signed by %s, want %s", ssh.FingerprintSHA256(c.SignatureKey), next.Fingerprint)
	}

	// Last, since it takes the runner away.
	stoppedWhileSigning("the runner deregistered", `DELETE FROM runners WHERE id = 'r1'`)
}

// The review of SC3g, finding 3 (M1): the window judged directly, at its edge,
// for the windows the floating point misjudged: elapsed = window is in,
// window + 1 is out, from many starting seconds.
func TestTheAnswerWindowsEdge(t *testing.T) {
	svc := newTestService(t)
	q := `SELECT EXISTS (SELECT 1 FROM (SELECT ? AS delivered_at, ? AS answer_window_seconds) WHERE ` + inWindowSQL + `)`
	base := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	for _, window := range []int{60, 66, 75, 300, 657} {
		for i := range 200 {
			delivered := base.Add(time.Duration(i*7919) * time.Second)
			for gap, want := range map[int]bool{window - 1: true, window: true, window + 1: false} {
				var in bool
				at := delivered.Add(time.Duration(gap) * time.Second).Format(time.RFC3339)
				if err := svc.db.QueryRow(q, delivered.Format(time.RFC3339), window, at).Scan(&in); err != nil {
					t.Fatal(err)
				}
				if in != want {
					t.Fatalf("window %d, %d s after %s: in=%v, want %v", window, gap, delivered.Format(time.RFC3339), in, want)
				}
			}
		}
	}
}

// The review of SC3g: the window follows what is handed over (M7), never
// shorter; a login whose grant went before the signature is answered by the
// server and an agent's answer for it is refused (finding 2); two answers at
// once, one taken (M6).
func TestACertificateTestFollowsWhatItHands(t *testing.T) {
	f := certTestFixture(t)
	window := func(id string) int {
		var w int
		_ = f.svc.db.QueryRow(`SELECT answer_window_seconds FROM runner_tests WHERE id = ?`, id).Scan(&w)
		return w
	}
	// Asked for web (3 hosts, deploy only: 66 s); five reachable hosts added
	// before the handover: 7 handed (web01, web02 and the five), 78 s.
	ct := asTest(t, f.askTest(t, "r1", `{"auth":"certificate","scope":"web","logins":["deploy"]}`))
	if w := window(ct.ID); w != 66 {
		t.Fatalf("asked: %d", w)
	}
	for _, h := range []string{"web04", "web05", "web06", "web07", "web08"} {
		f.exec(t, `INSERT INTO scope_hosts (scope_id, host) VALUES ('sc-web', ?)`, h)
		f.exec(t, `INSERT INTO ssh_hosts (id, hostname, address, port, username, owner_agency, created_at) VALUES (?, ?, '192.0.2.9', 22, 'deploy', 'a1', 't')`, "h-"+h, h)
	}
	f.svc.takeConnectionTests(f.ctx, "r1")
	if rec := f.material(t, "r1", ct.ID); rec.Code != http.StatusOK {
		t.Fatalf("material: %d %s", rec.Code, rec.Body)
	}
	if w := window(ct.ID); w != 78 {
		t.Errorf("handed 7: %d, want 78", w)
	}
	f.exec(t, `UPDATE runner_tests SET status = 'timed_out' WHERE id = ?`, ct.ID)
	// Fewer at the handover than asked: the window stays.
	f.exec(t, `DELETE FROM scope_hosts WHERE host IN ('web04', 'web05', 'web06', 'web07', 'web08')`)
	ct = asTest(t, f.askTest(t, "r1", `{"auth":"certificate","scope":"web"}`))
	f.exec(t, `DELETE FROM scope_hosts WHERE host = 'web03'`)
	f.svc.takeConnectionTests(f.ctx, "r1")
	f.material(t, "r1", ct.ID)
	if w := window(ct.ID); w != 75 {
		t.Errorf("handed fewer: %d, want the asked 75", w)
	}

	// The ops grant goes after the handover: the certificate carries deploy
	// only, and the ops pairs are the server's. An agent's answer for them is
	// ignored, never a refusal of the whole answer (the review of SC3h,
	// finding 4), and never an overwrite.
	f.exec(t, `DELETE FROM runner_cert_grants WHERE principal = 'ops'`)
	if _, c := readCert(t, f.testCert(t, "r1", ct.ID, edKey(t))); strings.Join(c.ValidPrincipals, ",") != "deploy" {
		t.Fatalf("principals %v", c.ValidPrincipals)
	}
	if rec := f.answer(t, "r1", ct.ID, `{"hosts":[{"host":"web01","login":"deploy","result":"connected"},
		{"host":"web01","login":"ops","result":"connected"},{"host":"web02","login":"ops","result":"auth_refused"}]}`); rec.Code != http.StatusNoContent {
		t.Fatalf("answer: %d %s", rec.Code, rec.Body)
	}
	read, _ := f.svc.readTest(f.ctx, "r1", ct.ID)
	results := map[string]string{}
	for _, h := range read.Hosts {
		results[h.Host+"/"+h.Login] = h.Result
	}
	if results["web01/deploy"] != "connected" || results["web01/ops"] != "refused" || results["web02/ops"] != "refused" ||
		strings.Join(read.Logins, ",") != "deploy" {
		t.Errorf("after: logins %v, results %v", read.Logins, results)
	}
}

// The review of SC3h, finding 3: two answers at once, the second arriving
// while the first is on its way in; one is taken, the other told the test
// is closed, never a key conflict.
func TestTwoCertificateTestAnswersAtOnce(t *testing.T) {
	f := certTestFixture(t)
	ct := asTest(t, f.askTest(t, "r1", `{"auth":"certificate","scope":"solo","logins":["ops"]}`))
	f.svc.takeConnectionTests(f.ctx, "r1")
	f.material(t, "r1", ct.ID)
	readCert(t, f.testCert(t, "r1", ct.ID, edKey(t)))
	body := `{"hosts":[{"host":"web01","login":"ops","result":"connected"}]}`
	var second int
	testHookBeforeTestAnswerTaken = func() {
		testHookBeforeTestAnswerTaken = nil
		second = f.answer(t, "r1", ct.ID, body).Code
	}
	t.Cleanup(func() { testHookBeforeTestAnswerTaken = nil })
	first := f.answer(t, "r1", ct.ID, body)
	if second != http.StatusNoContent || first.Code != http.StatusConflict || code(first) != "test_closed" {
		t.Errorf("second %d, first %d %s", second, first.Code, first.Body)
	}
}

// The review of SC3h, finding 2: an answer is judged by the certificate the
// ledger holds for the test, login by login; a stamp with no certificate is
// none; a revoked one counts no connection (finding 5).
func TestACertificateTestsAnswerIsJudgedByItsCertificate(t *testing.T) {
	f := certTestFixture(t)
	f.exec(t, `INSERT INTO runner_cert_grants (runner_id, scope_id, principal, agency_id, granted_by, granted_at) VALUES ('r1', 'sc-solo', 'deploy', 'a1', 't', 't')`)
	handed := func(logins string) connectionTest {
		t.Helper()
		ct := asTest(t, f.askTest(t, "r1", `{"auth":"certificate","scope":"solo","logins":`+logins+`}`))
		f.svc.takeConnectionTests(f.ctx, "r1")
		if rec := f.material(t, "r1", ct.ID); rec.Code != http.StatusOK {
			t.Fatalf("material: %d %s", rec.Code, rec.Body)
		}
		return ct
	}
	results := func(id string) (string, map[string]string) {
		t.Helper()
		read, _ := f.svc.readTest(f.ctx, "r1", id)
		m := map[string]string{}
		for _, h := range read.Hosts {
			m[h.Host+"/"+h.Login] = h.Result
		}
		return read.Status, m
	}

	// The certificate carries deploy only, and the narrowing is undone (as
	// though its write had failed): ops connected is refused by name; ops not
	// answered is the server's refusal, not a time-out.
	ct := handed(`["deploy","ops"]`)
	f.exec(t, `DELETE FROM runner_cert_grants WHERE principal = 'ops'`)
	readCert(t, f.testCert(t, "r1", ct.ID, edKey(t)))
	f.exec(t, `UPDATE runner_tests SET login_names = '["deploy","ops"]' WHERE id = ?`, ct.ID)
	f.exec(t, `DELETE FROM runner_test_hosts WHERE test_id = ?`, ct.ID)
	if rec := f.answer(t, "r1", ct.ID, `{"hosts":[{"host":"web01","login":"ops","result":"connected"}]}`); rec.Code != http.StatusUnprocessableEntity || code(rec) != "login_not_certified" {
		t.Errorf("ops connected: %d %s", rec.Code, rec.Body)
	}
	if rec := f.answer(t, "r1", ct.ID, `{"hosts":[{"host":"web01","login":"deploy","result":"connected"}]}`); rec.Code != http.StatusNoContent {
		t.Fatalf("deploy: %d %s", rec.Code, rec.Body)
	}
	if st, m := results(ct.ID); st != runnerproto.TestFailed || m["web01/deploy"] != "connected" || m["web01/ops"] != "refused" {
		t.Errorf("narrowing undone: %s %v", st, m)
	}

	// The claim's stamp with no certificate behind it is no certificate.
	f.exec(t, `INSERT INTO runner_cert_grants (runner_id, scope_id, principal, agency_id, granted_by, granted_at) VALUES ('r1', '', 'ops', 'a1', 't', 't')`)
	ct = handed(`["deploy"]`)
	f.exec(t, `UPDATE runner_tests SET cert_issued_at = ? WHERE id = ?`, time.Now().UTC().Format(time.RFC3339), ct.ID)
	if rec := f.answer(t, "r1", ct.ID, `{"result":"connected"}`); rec.Code != http.StatusUnprocessableEntity || code(rec) != "no_certificate_signed" {
		t.Errorf("stamp alone: %d %s", rec.Code, rec.Body)
	}
	f.exec(t, `UPDATE runner_tests SET status = 'timed_out' WHERE id = ?`, ct.ID)

	// A revoked certificate: the answer is taken, its connection not counted.
	ct = handed(`["deploy"]`)
	readCert(t, f.testCert(t, "r1", ct.ID, edKey(t)))
	f.exec(t, `UPDATE ssh_cert_issuances SET revoked_at = 't', revoked_by = 'someone' WHERE test_id = ?`, ct.ID)
	if rec := f.answer(t, "r1", ct.ID, `{"result":"connected"}`); rec.Code != http.StatusNoContent {
		t.Fatalf("revoked: %d %s", rec.Code, rec.Body)
	}
	if st, m := results(ct.ID); st != runnerproto.TestFailed || m["web01/deploy"] != "refused" {
		t.Errorf("revoked: %s %v", st, m)
	}
}

// The review of SC4: a blanket answer does not reach a pair the server has
// answered, and a narrowing does not rewrite a test that closed meanwhile.
func TestTheServersAnswersStand(t *testing.T) {
	f := certTestFixture(t)
	ct := asTest(t, f.askTest(t, "r1", `{"auth":"certificate","scope":"solo","logins":["ops"]}`))
	f.svc.takeConnectionTests(f.ctx, "r1")
	f.material(t, "r1", ct.ID)
	readCert(t, f.testCert(t, "r1", ct.ID, edKey(t)))
	// A server answer for a handed pair (as a narrowing whose login list was
	// read before it committed would leave): the blanket answer keeps off it.
	f.exec(t, `INSERT INTO runner_test_hosts (test_id, host, login, runner_id, result, detail, at) VALUES (?, 'web01', 'ops', 'r1', 'refused', 'the server', 't')`, ct.ID)
	if rec := f.answer(t, "r1", ct.ID, `{"result":"connected"}`); rec.Code != http.StatusNoContent {
		t.Fatalf("answer: %d %s", rec.Code, rec.Body)
	}
	read, _ := f.svc.readTest(f.ctx, "r1", ct.ID)
	if read.Status != runnerproto.TestFailed || len(read.Hosts) != 1 || read.Hosts[0].Result != "refused" {
		t.Errorf("after a blanket answer: %s %+v", read.Status, read.Hosts)
	}
	// The test is closed: a narrowing now changes nothing.
	if err := f.svc.narrowTestLogins(f.ctx, ct.ID, "r1", []string{"ops", "deploy"}, []string{"deploy"}, `["web01"]`); err != nil {
		t.Fatal(err)
	}
	var logins string
	var rows int
	_ = f.svc.db.QueryRow(`SELECT login_names FROM runner_tests WHERE id = ?`, ct.ID).Scan(&logins)
	_ = f.svc.db.QueryRow(`SELECT COUNT(*) FROM runner_test_hosts WHERE test_id = ?`, ct.ID).Scan(&rows)
	if logins != `["ops"]` || rows != 1 {
		t.Errorf("a closed test narrowed: %s, %d rows", logins, rows)
	}
}

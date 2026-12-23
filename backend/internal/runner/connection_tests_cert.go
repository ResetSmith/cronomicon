package runner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/auditlog"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/runnerproto"
	"github.com/ResetSmith/cronomicon/internal/settings"
	"github.com/ResetSmith/cronomicon/internal/sshca"
	"github.com/ResetSmith/cronomicon/internal/timetext"
)

// Certificate connection tests (2.5.8 SC-14): an agent logs in to every host
// of a scope with a certificate the agency's issuer signs for the test, for
// each login the runner is granted on the scope. It may run on a scope still
// set to keys (that is how the readiness test runs before the switch, SC-19)
// and names the slot it tests ("next" for SC-16's test of the next CA).
//
//	POST …/runners/{id}/connection-tests                       a person asks, auth "certificate" (queued)
//	poll                                                       hands the agent the id (delivered)
//	GET  …/runners/{id}/connection-tests/{testId}/material     the agent: hosts, logins, key type (handed)
//	POST …/runners/{id}/connection-tests/{testId}/ssh-certificate  the agent's per-run key, signed once
//	POST …/runners/{id}/connection-tests/{testId}/result       a result per host and login
//
// Nothing secret leaves the server (the per-run key is the agent's, made in
// memory, and a certificate is not a secret), so neither the injection kill
// switch nor the runner's allow_secret_injection gates a certificate test, as
// the claim's disarmed form lets certificate runs through. The runner must
// declare test-connection and ssh-certificates (FX-7: the screen disables the
// action with the reason). The logins are the runner's grants on the scope,
// narrowed to those asked for, and judged again at the handover and at the
// signature (revoke is "stop signing"). A host behind a bastion, or one that
// does not resolve, is not handed over: the server records its answer.

// testHookAfterTestCertificateSigned runs between a test's signature and its
// re-check, in tests only.
var testHookAfterTestCertificateSigned func()

// testHookBeforeTestCertificateSigned runs between a test's own checks and
// its signature: a test changes the slot's CA there.
var testHookBeforeTestCertificateSigned func()

// testHookBeforeTestAnswerTaken runs as a certificate test's answer arrives,
// before its transaction, in tests only (two answers at once, the review of
// SC3h, finding 3).
var testHookBeforeTestAnswerTaken func()

// certTestPerHost is how much a certificate test's answer window grows per
// host and login beyond the first (one test covers the whole scope, each host
// tried once per login).
const certTestPerHost = 3 * time.Second

// certTestWindow is a certificate test's answer window for n host and login
// pairs: a key test's for one, longer for a batch, never past the agency's
// maximum validity (the certificate lasts the window; a scope too large for
// it is tested in part, and the rest times out: the agency raises its maximum
// or tests fewer logins).
func certTestWindow(n int, maxValidity time.Duration) int {
	w := runnerproto.ConnectionTestTimeout
	if n > 1 {
		w += time.Duration(n-1) * certTestPerHost
	}
	if maxValidity > 0 && w > maxValidity {
		w = maxValidity
	}
	return int(w / time.Second)
}

// certTestScopeID is the id of the agency's scope of that name, "" for none.
func certTestScopeID(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, owner, scope string) (string, error) {
	var id string
	err := q.QueryRowContext(ctx, `SELECT id FROM scopes WHERE name = ? AND owner_agency = ?`, scope, owner).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// intersectLogins keeps the logins that are granted, in order, each once.
func intersectLogins(asked, granted []string) []string {
	var out []string
	for _, l := range asked {
		if slices.Contains(granted, l) && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

func (s *Service) requestCertificateTest(w http.ResponseWriter, r *http.Request, idn auth.Identity, runnerID string, req connectionTestRequest) {
	t, refusal := s.queueCertificateTest(r.Context(), idn, runnerID, req)
	if refusal != nil {
		if refusal.status == http.StatusInternalServerError {
			httpx.Fail500(w, s.log, refusal.code, refusal.err)
			return
		}
		httpx.Fail(w, refusal.status, refusal.code, refusal.msg)
		return
	}
	httpx.JSON(w, http.StatusAccepted, t)
}

// testRefusal is why a certificate test was not queued.
type testRefusal struct {
	status    int
	code, msg string
	err       error
}

// queueCertificateTest queues a certificate connection test (SC-14): for the
// route, and for the server after a setup run (SC-19, the readiness test).
func (s *Service) queueCertificateTest(ctx context.Context, idn auth.Identity, runnerID string, req connectionTestRequest) (*connectionTest, *testRefusal) {
	if req.CredentialID != "" || req.Host != "" || req.User != "" {
		return nil, &testRefusal{status: http.StatusUnprocessableEntity, code: "validation_failed", msg: "a certificate test names a scope, a slot and logins, never a key, a host or a user"}
	}
	if req.Scope == "" {
		return nil, &testRefusal{status: http.StatusUnprocessableEntity, code: "validation_failed", msg: "scope is required"}
	}
	// Off for the installation, nothing is signed ("Answers" row 28).
	if on, err := settings.SSHCertificatesEnabled(ctx, s.db); err != nil {
		return nil, &testRefusal{status: http.StatusInternalServerError, code: "db_error", err: err}
	} else if !on {
		return nil, &testRefusal{status: http.StatusConflict, code: "ssh_certificates_off", msg: settings.ErrSSHCertificatesOff.Error()}
	}
	slot := req.Slot
	if slot == "" {
		slot = sshca.SlotActive
	}
	if slot != sshca.SlotActive && slot != sshca.SlotNext {
		return nil, &testRefusal{status: http.StatusUnprocessableEntity, code: "validation_failed", msg: "slot is active or next"}
	}

	var name, owner, features string
	if err := s.db.QueryRowContext(ctx,
		`SELECT name, COALESCE(owner_agency, ''), features FROM runners WHERE id = ?`, runnerID).
		Scan(&name, &owner, &features); err != nil {
		return nil, &testRefusal{status: http.StatusNotFound, code: "not_found", msg: "runner not found"}
	}
	if !hasFeature(features, runnerproto.FeatureTestConnection) || !hasFeature(features, runnerproto.FeatureSSHCertificates) {
		return nil, &testRefusal{status: http.StatusConflict, code: "runner_feature_missing", msg: "this runner's agent cannot test a connection with a certificate: upgrade it to this server's version (the Runners view builds the upgrade command)"}
	}
	scopeID, err := certTestScopeID(ctx, s.db, owner, req.Scope)
	if err != nil {
		return nil, &testRefusal{status: http.StatusInternalServerError, code: "db_error", err: err}
	}
	if scopeID == "" {
		return nil, &testRefusal{status: http.StatusUnprocessableEntity, code: "unknown_scope", msg: "no scope of this runner's agency is named " + req.Scope}
	}
	hosts, err := execspec.ScopeHosts(ctx, s.db, owner, req.Scope)
	if err != nil {
		return nil, &testRefusal{status: http.StatusInternalServerError, code: "db_error", err: err}
	}
	if len(hosts) == 0 {
		return nil, &testRefusal{status: http.StatusUnprocessableEntity, code: "scope_lists_no_hosts", msg: "the scope " + req.Scope + " lists no hosts, so there is nothing to test"}
	}
	caFP, _, err := settings.SSHSlotCA(ctx, s.db, owner, slot)
	if errors.Is(err, settings.ErrNoSSHIssuer) {
		return nil, &testRefusal{status: http.StatusConflict, code: "no_ssh_issuer", msg: "the agency has no SSH certificate issuer in the " + slot + " slot"}
	}
	if err != nil {
		return nil, &testRefusal{status: http.StatusBadGateway, code: "issuer_failed", msg: "the agency's SSH certificate issuer cannot be read: " + err.Error()}
	}

	granted, err := execspec.ScopeCertLogins(ctx, s.db, runnerID, scopeID)
	if err != nil {
		return nil, &testRefusal{status: http.StatusInternalServerError, code: "db_error", err: err}
	}
	logins := granted
	if len(req.Logins) > 0 {
		for _, l := range req.Logins {
			if !slices.Contains(granted, l) {
				return nil, &testRefusal{status: http.StatusUnprocessableEntity, code: "login_not_granted", msg: fmt.Sprintf("runner %s is not granted the login %q on the scope %s", name, l, req.Scope)}
			}
		}
		logins = intersectLogins(req.Logins, granted)
	}
	if len(logins) == 0 {
		return nil, &testRefusal{status: http.StatusUnprocessableEntity, code: "no_certificate_grant", msg: fmt.Sprintf("runner %s holds no certificate grant for the scope %s: grant it a login first", name, req.Scope)}
	}
	maxValidity, err := settings.AgencySSHMaxValidity(ctx, s.db, owner)
	if err != nil {
		return nil, &testRefusal{status: http.StatusInternalServerError, code: "db_error", err: err}
	}
	loginsJSON, _ := json.Marshal(logins)

	if err := s.expireTests(ctx, runnerID); err != nil {
		return nil, &testRefusal{status: http.StatusInternalServerError, code: "db_error", err: err}
	}
	testID := db.NewID()
	relation := idn.RelationTo(owner)
	if req.afterSetupRun {
		relation = auditlog.RelationSystem
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO runner_tests (id, runner_id, runner_name, owner_agency, auth, scope, issuer_slot, ca_fingerprint,
		                          login_names, answer_window_seconds, actor_relation, status, requested_by, requested_at)
		SELECT ?, ?, ?, ?, 'certificate', ?, ?, ?, ?, ?, ?, 'queued', ?, ?
		 WHERE NOT EXISTS (SELECT 1 FROM runner_tests WHERE runner_id = ? AND status IN ('queued', 'delivered', 'handed'))`,
		testID, runnerID, name, owner, req.Scope, slot, caFP, string(loginsJSON), certTestWindow(len(hosts)*len(logins), maxValidity),
		relation, idn.Email, timetext.Now(), runnerID)
	if err != nil {
		return nil, &testRefusal{status: http.StatusInternalServerError, code: "db_error", err: err}
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, &testRefusal{status: http.StatusConflict, code: "test_in_flight", msg: "this runner is already testing a connection; wait for its answer"}
	}
	t, err := s.readTest(ctx, runnerID, testID)
	if err != nil || t == nil {
		return nil, &testRefusal{status: http.StatusInternalServerError, code: "db_error", err: err}
	}
	return t, nil
}

// handCertificateTest hands a delivered certificate test to its agent: the
// hosts it is to try, the logins, the per-run key's type. Judged again here:
// the scope, the slot's CA (a test is of the CA it was asked for) and the
// logins (narrowed to the runner's grants now).
func (s *Service) handCertificateTest(w http.ResponseWriter, r *http.Request, runnerID, testID, owner, scope string) {
	ctx := r.Context()
	refuse := func(code, why string) {
		if _, err := s.db.ExecContext(ctx,
			`UPDATE runner_tests SET status = 'refused', detail = ?, finished_at = ? WHERE id = ? AND runner_id = ? AND status = 'delivered'`,
			why, timetext.Now(), testID, runnerID); err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		httpx.Fail(w, http.StatusConflict, code, why)
	}
	var slot, caFP, loginsJSON string
	var window int
	if err := s.db.QueryRowContext(ctx, `
		SELECT issuer_slot, ca_fingerprint, login_names, answer_window_seconds FROM runner_tests WHERE id = ?`, testID).
		Scan(&slot, &caFP, &loginsJSON, &window); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if on, err := settings.SSHCertificatesEnabled(ctx, s.db); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	} else if !on {
		refuse("ssh_certificates_off", settings.ErrSSHCertificatesOff.Error())
		return
	}
	scopeID, err := certTestScopeID(ctx, s.db, owner, scope)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if scopeID == "" {
		refuse("unknown_scope", "the scope "+scope+" is no longer this runner's agency's")
		return
	}
	fp, keyType, err := settings.SSHSlotCA(ctx, s.db, owner, slot)
	switch {
	case errors.Is(err, settings.ErrNoSSHIssuer):
		refuse("no_ssh_issuer", "the agency no longer has an SSH certificate issuer in the "+slot+" slot")
		return
	case err != nil:
		refuse("issuer_failed", "the agency's SSH certificate issuer cannot be read: "+err.Error())
		return
	case fp != caFP:
		refuse("ssh_ca_changed", "the "+slot+" slot's CA changed after the test was asked: ask again to test the new one")
		return
	}
	var asked []string
	_ = json.Unmarshal([]byte(loginsJSON), &asked)
	granted, err := execspec.ScopeCertLogins(ctx, s.db, runnerID, scopeID)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	logins := intersectLogins(asked, granted)
	if len(logins) == 0 {
		refuse("no_certificate_grant", "this runner no longer holds a certificate grant for any of the test's logins on "+scope)
		return
	}
	targets, err := execspec.ResolveTargets(ctx, s.db, owner, scope, "", nil)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	type answered struct{ host, why string }
	var handed []runnerproto.ManifestTarget
	var names []string
	var server []answered
	for _, t := range targets {
		switch {
		case t.ResolveErr != "":
			server = append(server, answered{t.Name, t.ResolveErr})
		default:
			handed = append(handed, runnerproto.ManifestTarget{Name: t.Name, Address: t.Address, Port: t.Port, Auth: "certificate"})
			names = append(names, t.Name)
		}
	}

	// The window follows what is handed (the hosts now, each once per
	// login), never shorter than it was (the review of SC3f, M7).
	maxValidity, err := settings.AgencySSHMaxValidity(ctx, s.db, owner)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	window = max(window, certTestWindow(len(handed)*len(logins), maxValidity))

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit
	loginsOut, _ := json.Marshal(logins)
	hostsOut, _ := json.Marshal(names)
	if hostsOut == nil || string(hostsOut) == "null" {
		hostsOut = []byte("[]")
	}
	ts := timetext.Now()
	res, err := tx.ExecContext(ctx, `
		UPDATE runner_tests SET status = 'handed', handed_at = ?, login_names = ?, hosts_json = ?, answer_window_seconds = ?
		 WHERE id = ? AND runner_id = ? AND status = 'delivered' AND `+inWindowSQL,
		ts, string(loginsOut), string(hostsOut), window, testID, runnerID, ts)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		httpx.Fail(w, http.StatusConflict, "test_not_available",
			"this connection test is not waiting for its material: it was handed over already, has timed out, or is not this runner's")
		return
	}
	for _, a := range server {
		for _, l := range logins {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO runner_test_hosts (test_id, host, login, runner_id, result, detail, at)
				VALUES (?, ?, ?, ?, 'refused', ?, ?)`, testID, a.host, l, runnerID, a.why, ts); err != nil {
				httpx.Fail500(w, s.log, "db_error", err)
				return
			}
		}
	}
	if len(handed) == 0 {
		// Nothing for the agent to try: the test ends here, with the server's
		// answer for every host.
		if _, err := tx.ExecContext(ctx, `
			UPDATE runner_tests SET status = 'failed', finished_at = ?,
			       detail = 'no host of the scope can be reached with a certificate'
			 WHERE id = ?`, ts, testID); err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		if err := tx.Commit(); err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		httpx.Fail(w, http.StatusConflict, "no_host_to_test", "no host of the scope "+scope+" can be reached with a certificate")
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	httpx.JSON(w, http.StatusOK, runnerproto.ConnectionTestMaterial{
		TestID:              testID,
		Auth:                runnerproto.TestAuthCertificate,
		Targets:             handed,
		Logins:              logins,
		KeyType:             keyType,
		AnswerWindowSeconds: window,
	})
}

// HandleConnectionTestCertificate signs a certificate test's per-run key,
// once, for the test's logins the runner is still granted, lasting to the end
// of the test's answer window.
// POST /api/v1/runners/{id}/connection-tests/{testId}/ssh-certificate
func (s *Service) HandleConnectionTestCertificate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	runnerID, testID := r.PathValue("id"), r.PathValue("testId")
	if caller, ok := auth.RunnerIDFrom(ctx); !ok || caller != runnerID {
		httpx.Fail(w, http.StatusNotFound, "not_found", "runner not found")
		return
	}
	var owner, scope, slot, caFP, loginsJSON, deliveredAt, runnerName, requestedBy string
	var relation, handedHosts sql.NullString
	var window int
	err := s.db.QueryRowContext(ctx, `
		SELECT owner_agency, scope, issuer_slot, ca_fingerprint, login_names, delivered_at, answer_window_seconds, runner_name,
		       requested_by, actor_relation, hosts_json
		  FROM runner_tests
		 WHERE id = ? AND runner_id = ? AND auth = 'certificate' AND status = 'handed' AND cert_issued_at IS NULL
		   AND `+inWindowSQL, testID, runnerID, timetext.Now()).
		Scan(&owner, &scope, &slot, &caFP, &loginsJSON, &deliveredAt, &window, &runnerName, &requestedBy, &relation, &handedHosts)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusConflict, "test_not_available",
			"this connection test is not waiting for a certificate: it was signed one already, has timed out, or is not this runner's")
		return
	}
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	var in runnerproto.RunCertificateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid request body")
		return
	}
	pub, _, _, rest, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(in.PublicKey)))
	if err != nil || len(strings.TrimSpace(string(rest))) > 0 {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "publicKey is not one public key in the authorized_keys form")
		return
	}
	if _, isCert := pub.(*ssh.Certificate); isCert {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "publicKey is a certificate, not a public key")
		return
	}

	// closeTest ends the test refused with why, if it is still waiting.
	closeTest := func(why string) {
		if _, err := s.db.ExecContext(context.WithoutCancel(ctx),
			`UPDATE runner_tests SET status = 'refused', detail = ?, finished_at = ? WHERE id = ? AND status = 'handed'`,
			why, timetext.Now(), testID); err != nil {
			s.log.Error("connection test: close it", "test_id", testID, "error", err)
		}
	}
	fp, wanted, err := settings.SSHSlotCA(ctx, s.db, owner, slot)
	switch {
	case errors.Is(err, settings.ErrNoSSHIssuer):
		closeTest("the agency no longer has an SSH certificate issuer in the " + slot + " slot")
		httpx.Fail(w, http.StatusConflict, "no_ssh_issuer", "the agency no longer has an SSH certificate issuer in the "+slot+" slot")
		return
	case err != nil:
		httpx.Fail(w, http.StatusBadGateway, "issuer_failed", "the agency's SSH certificate issuer cannot be read: "+err.Error())
		return
	case fp != caFP:
		closeTest("the " + slot + " slot's CA changed during the test")
		httpx.Fail(w, http.StatusConflict, "ssh_ca_changed", "the "+slot+" slot's CA changed during the test: ask again to test the new one")
		return
	}
	if got := sshca.KeyTypeOf(pub); got != wanted {
		httpx.JSON(w, http.StatusUnprocessableEntity, runnerproto.WrongKeyTypeResponse{
			Code:    "wrong_key_type",
			Message: fmt.Sprintf("the %s slot's CA signs %s per-run keys; make a key of that type and ask again", slot, wanted),
			KeyType: wanted,
		})
		return
	}
	scopeID, err := certTestScopeID(ctx, s.db, owner, scope)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	var asked []string
	_ = json.Unmarshal([]byte(loginsJSON), &asked)
	var logins []string
	if scopeID != "" {
		granted, err := execspec.ScopeCertLogins(ctx, s.db, runnerID, scopeID)
		if err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		logins = intersectLogins(asked, granted)
	}
	if len(logins) == 0 {
		closeTest("this runner no longer holds a certificate grant for any of the test's logins on " + scope)
		httpx.Fail(w, http.StatusForbidden, "no_certificate_grant",
			"this runner no longer holds a certificate grant for any of the test's logins on "+scope)
		return
	}
	delivered, err := time.Parse(time.RFC3339, deliveredAt)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	validBefore := delivered.Add(time.Duration(window) * time.Second)

	// One certificate per test: claimed before the signature, so two requests
	// cannot both be signed.
	claim, err := s.db.ExecContext(ctx, `
		UPDATE runner_tests SET cert_issued_at = ? WHERE id = ? AND status = 'handed' AND cert_issued_at IS NULL`, timetext.Now(), testID)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if n, _ := claim.RowsAffected(); n != 1 {
		httpx.Fail(w, http.StatusConflict, "test_not_available", "this connection test was signed its certificate already")
		return
	}
	sources, err := settings.RunnerCertSourceAddresses(ctx, s.db, runnerID)
	if err != nil {
		closeTest("the runner's source addresses could not be read")
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	var opts map[string]string
	if len(sources) > 0 {
		opts = map[string]string{sshca.OptSourceAddress: strings.Join(sources, ",")}
	}
	if testHookBeforeTestCertificateSigned != nil {
		testHookBeforeTestCertificateSigned()
	}
	cert, _, err := settings.IssueSSHCertificate(ctx, s.db, s.cfg, owner, slot, sshca.Request{
		PublicKey:       pub,
		KeyID:           "crn:test:" + testID + ":" + runnerID,
		Principals:      logins,
		ValidBefore:     validBefore,
		CriticalOptions: opts,
	}, settings.SSHIssuanceFor{
		Purpose: settings.SSHIssuanceTest, TestID: testID, RunnerID: runnerID, RunnerName: runnerName,
		ScopeID: scopeID, ScopeName: scope,
	})
	if err != nil {
		// A key of another type than the slot's CA now signs means the slot
		// holds another CA than the one this test was handed (the type is the
		// CA's): the test is of that CA and closes, as when the fingerprint
		// check above sees the change. Answered ssh_ca_changed, not
		// wrong_key_type, which would send the agent to make a key of the new
		// type for a test that is closed (SC7f's review, carried to 2.5.9's
		// FOa).
		if errors.As(err, new(*settings.ErrWrongSSHKeyType)) {
			closeTest("the " + slot + " slot's CA changed during the test")
			httpx.Fail(w, http.StatusConflict, "ssh_ca_changed", "the "+slot+" slot's CA changed during the test: ask again to test the new one")
			return
		}
		why := "the agency's SSH certificate issuer did not sign: " + err.Error()
		if errors.Is(err, settings.ErrSSHCertificatesOff) {
			why = err.Error()
		}
		closeTest(why)
		s.failRunCertificate(w, "test:"+testID, err)
		return
	}
	// As a run's: a grant removed while the store signed is seen here.
	// And the runner and its test: a deregister deletes the runner, and grants
	// outlive it (the review of SC3e, finding 1, as for a run).
	if testHookAfterTestCertificateSigned != nil {
		testHookAfterTestCertificateSigned()
	}
	still, err := execspec.ScopeCertLogins(ctx, s.db, runnerID, scopeID)
	alive := false
	if err == nil {
		err = s.db.QueryRowContext(ctx, `
			SELECT EXISTS (SELECT 1 FROM runners WHERE id = ?)
			   AND EXISTS (SELECT 1 FROM runner_tests WHERE id = ? AND status = 'handed')`, runnerID, testID).Scan(&alive)
	}
	if err != nil || !alive || len(intersectLogins(cert.Cert.ValidPrincipals, still)) != len(cert.Cert.ValidPrincipals) {
		why := notHandedOut + "(the runner's grant, the runner or its test went while it was signed)"
		if err != nil {
			why = notHandedOut + "(its grant could not be read again)"
		}
		if rerr := settings.RevokeSSHIssuance(context.WithoutCancel(ctx), s.db, cert.Cert.KeyId, cert.Cert.Serial, why); rerr != nil {
			s.log.Error("connection test: revoke one not handed out", "test_id", testID, "error", rerr)
		}
		closeTest("the runner's certificate grant was removed while the certificate was signed")
		if err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		httpx.Fail(w, http.StatusForbidden, "no_certificate_grant",
			"this runner's certificate grant was removed while the certificate was signed; it is revoked")
		return
	}
	// The CA that signed is the one the test was asked for: the slot is read
	// again by IssueSSHCertificate, and a promote in between would file this
	// certificate's results under a CA that did not sign it (the review of
	// SC3f, S2).
	if ssh.FingerprintSHA256(cert.Cert.SignatureKey) != caFP {
		if rerr := settings.RevokeSSHIssuance(context.WithoutCancel(ctx), s.db, cert.Cert.KeyId, cert.Cert.Serial,
			notHandedOut+"(the slot's CA changed during the test)"); rerr != nil {
			s.log.Error("connection test: revoke one not handed out", "test_id", testID, "error", rerr)
		}
		closeTest("the " + slot + " slot's CA changed during the test")
		httpx.Fail(w, http.StatusConflict, "ssh_ca_changed", "the "+slot+" slot's CA changed during the test: ask again to test the new one")
		return
	}
	// The test is now of the logins the certificate carries: a login whose
	// grant went since the handover is answered here, refused, and an agent's
	// answer for it is not taken (the review of SC3g, finding 2).
	if err := s.narrowTestLogins(ctx, testID, runnerID, asked, cert.Cert.ValidPrincipals, handedHosts.String); err != nil {
		s.log.Error("connection test: narrow its logins", "test_id", testID, "error", err)
	}
	// Who asked for a test that made a real certificate, kept where retention
	// of runner_tests does not reach (the review of SC3f, M2).
	auditCtx := auditlog.WithActorRelation(ctx, func(string) string { return relation.String })
	if err := auditlog.WriteChangeLog(auditCtx, s.db, owner, requestedBy, "Runners", "connection test", runnerName,
		fmt.Sprintf("runner %s was signed an SSH certificate (key id %s, serial %d) to log in to the scope %s as %s",
			runnerName, cert.Cert.KeyId, cert.Cert.Serial, scope, strings.Join(cert.Cert.ValidPrincipals, ", "))); err != nil {
		s.log.Error("connection test: change log", "test_id", testID, "error", err)
	}
	c := cert.Cert
	httpx.JSON(w, http.StatusOK, runnerproto.RunCertificateResponse{
		Certificate: cert.AuthorizedLine(),
		KeyID:       c.KeyId,
		Serial:      strconv.FormatUint(c.Serial, 10),
		Principals:  c.ValidPrincipals,
		ValidAfter:  time.Unix(int64(c.ValidAfter), 0).UTC().Format(time.RFC3339),
		ValidBefore: time.Unix(int64(c.ValidBefore), 0).UTC().Format(time.RFC3339),
		Purpose:     settings.SSHIssuanceTest,
	})
}

// narrowTestLogins writes a test's logins as those its certificate carries,
// and records the pairs of the logins it dropped as refused by the server.
func (s *Service) narrowTestLogins(ctx context.Context, testID, runnerID string, asked, signed []string, hostsJSON string) error {
	var dropped []string
	for _, l := range asked {
		if !slices.Contains(signed, l) {
			dropped = append(dropped, l)
		}
	}
	if len(dropped) == 0 {
		return nil
	}
	var hosts []string
	_ = json.Unmarshal([]byte(hostsJSON), &hosts)
	// Not the request's: an agent that hangs up must not leave the test half
	// narrowed (the review of SC3h, finding 6).
	ctx = context.WithoutCancel(ctx)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit
	out, _ := json.Marshal(signed)
	upd, err := tx.ExecContext(ctx, `UPDATE runner_tests SET login_names = ? WHERE id = ? AND runner_id = ? AND status = 'handed' AND finished_at IS NULL`,
		string(out), testID, runnerID)
	if err != nil {
		return err
	}
	if n, _ := upd.RowsAffected(); n != 1 {
		return nil // answered, timed out or closed meanwhile: its record stands
	}
	ts := timetext.Now()
	for _, h := range hosts {
		for _, l := range dropped {
			// ON CONFLICT, never OR IGNORE: a CHECK's refusal must be an error.
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO runner_test_hosts (test_id, host, login, runner_id, result, detail, at)
				VALUES (?, ?, ?, ?, 'refused', 'the runner''s grant for this login was removed before its certificate was signed', ?)
				ON CONFLICT (test_id, host, login) DO NOTHING`,
				testID, h, l, runnerID, ts); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// takeCertificateTestResult takes an agent's answers for a certificate test:
// one per host and login it was handed, none other. A pair the server has
// answered already (a login its certificate does not carry, refused at the
// signature) is the server's: an agent's answer for it is ignored. A pair it
// does not answer is recorded timed_out, or refused when no certificate of
// the test carried its login; an answer with no hosts and a Result is that
// Result for every pair (the agent could try none). The test is connected
// when every pair, the server's own answers included, connected, and failed
// otherwise.
//
// Everything is read and judged inside the transaction that takes the test
// (the review of SC3h, finding 6): a signature narrowing the test's logins
// commits before it or after it, never in between.
func (s *Service) takeCertificateTestResult(w http.ResponseWriter, r *http.Request, runnerID, testID string, res runnerproto.ConnectionTestResult) {
	ctx := r.Context()
	if testHookBeforeTestAnswerTaken != nil {
		testHookBeforeTestAnswerTaken()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit, and what a refusal below undoes
	ts := timetext.Now()
	// Taken first: a second answer arriving at once finds the test taken and
	// is told so (M6). A refusal below rolls the taking back.
	taken, err := tx.ExecContext(ctx, `
		UPDATE runner_tests SET finished_at = ?
		 WHERE id = ? AND runner_id = ? AND auth = 'certificate' AND status = 'handed' AND finished_at IS NULL AND `+inWindowSQL,
		ts, testID, runnerID, ts)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if n, _ := taken.RowsAffected(); n != 1 {
		httpx.Fail(w, http.StatusConflict, "test_closed", "this connection test is not waiting for an answer (answered already, or timed out)")
		return
	}
	var hostsJSON, loginsJSON sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT hosts_json, login_names FROM runner_tests WHERE id = ?`, testID).
		Scan(&hostsJSON, &loginsJSON); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	var hosts, logins []string
	_ = json.Unmarshal([]byte(hostsJSON.String), &hosts)
	_ = json.Unmarshal([]byte(loginsJSON.String), &logins)
	type pair struct{ host, login string }
	// The server's answers so far: hosts it would not hand, and the logins
	// the signature dropped.
	servers := map[pair]bool{}
	srows, err := tx.QueryContext(ctx, `SELECT host, login FROM runner_test_hosts WHERE test_id = ?`, testID)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	for srows.Next() {
		var p pair
		if err := srows.Scan(&p.host, &p.login); err != nil {
			srows.Close()
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		servers[p] = true
	}
	srows.Close()
	if err := srows.Err(); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	// The certificate the ledger holds for the test, revoked or not: a login
	// no certificate was signed for is no evidence that the CA is trusted
	// (SC-19's readiness reads this; the review of SC3f, S1), judged login by
	// login (the review of SC3g, finding 2), never against the claim's stamp,
	// which is set before the signature.
	var principalsJSON, revokedAt sql.NullString
	if err := tx.QueryRowContext(ctx, `
		SELECT principals, revoked_at FROM ssh_cert_issuances
		 WHERE test_id = ? AND purpose = 'test' ORDER BY at DESC LIMIT 1`, testID).
		Scan(&principalsJSON, &revokedAt); err != nil && !errors.Is(err, sql.ErrNoRows) {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	signed := principalsJSON.Valid
	revoked := revokedAt.Valid
	var certified []string
	_ = json.Unmarshal([]byte(principalsJSON.String), &certified)

	clip := func(d string) any {
		d = strings.ToValidUTF8(d, "")
		if utf8.RuneCountInString(d) > maxTestDetail {
			d = string([]rune(d)[:maxTestDetail])
		}
		if d == "" {
			return nil
		}
		return d
	}
	answers := map[pair]runnerproto.ConnectionTestHostResult{}
	if len(res.Hosts) == 0 && res.Result != "" {
		if !agentAnswers[res.Result] {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed",
				"result must be connected, host_key_untrusted, auth_refused, unreachable or timed_out")
			return
		}
		for _, h := range hosts {
			for _, l := range logins {
				answers[pair{h, l}] = runnerproto.ConnectionTestHostResult{Host: h, Login: l, Result: res.Result, Detail: res.Detail}
			}
		}
	}
	seen := map[pair]bool{}
	for _, a := range res.Hosts {
		p := pair{a.Host, a.Login}
		if seen[p] {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed",
				fmt.Sprintf("host %q with login %q is answered twice", a.Host, a.Login))
			return
		}
		seen[p] = true
		if !agentAnswers[a.Result] {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed",
				"result must be connected, host_key_untrusted, auth_refused, unreachable or timed_out")
			return
		}
		if servers[p] {
			continue // the server's answer stands (the review of SC3h, finding 4)
		}
		if !slices.Contains(hosts, a.Host) || !slices.Contains(logins, a.Login) {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed",
				fmt.Sprintf("the test did not hand over host %q with login %q", a.Host, a.Login))
			return
		}
		answers[p] = a
	}
	for p, a := range answers {
		if servers[p] {
			delete(answers, p) // a blanket answer does not reach the server's pairs either
			continue
		}
		if a.Result != runnerproto.TestConnected || (signed && slices.Contains(certified, a.Login)) {
			continue
		}
		if !signed {
			httpx.Fail(w, http.StatusUnprocessableEntity, "no_certificate_signed",
				"no certificate was signed for this test, so no host can have been reached with one")
			return
		}
		httpx.Fail(w, http.StatusUnprocessableEntity, "login_not_certified",
			fmt.Sprintf("the test's certificate does not carry the login %q, so it cannot have connected as it", a.Login))
		return
	}

	for _, h := range hosts {
		for _, l := range logins {
			p := pair{h, l}
			if servers[p] {
				continue
			}
			a, ok := answers[p]
			switch {
			case ok && revoked && a.Result == runnerproto.TestConnected:
				// A grant the certificate carried went (or the runner's owner
				// changed) before the answer came: the connection is not
				// counted, and the agent is not told it lied (the review of
				// SC3h, finding 5).
				a = runnerproto.ConnectionTestHostResult{Result: "refused",
					Detail: "the test's certificate was revoked before the answer came, so this connection is not counted"}
			case ok:
			case signed && !slices.Contains(certified, l):
				a = runnerproto.ConnectionTestHostResult{Result: "refused", Detail: "the test's certificate does not carry this login"}
			default:
				a = runnerproto.ConnectionTestHostResult{Result: runnerproto.TestTimedOut, Detail: "the runner did not report it"}
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO runner_test_hosts (test_id, host, login, runner_id, result, detail, at)
				VALUES (?, ?, ?, ?, ?, ?, ?)`, testID, h, l, runnerID, a.Result, clip(a.Detail), ts); err != nil {
				httpx.Fail500(w, s.log, "db_error", err)
				return
			}
		}
	}
	var total, ok int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(result = 'connected'), 0) FROM runner_test_hosts WHERE test_id = ?`, testID).
		Scan(&total, &ok); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	status := runnerproto.TestConnected
	if ok != total || total == 0 {
		status = runnerproto.TestFailed
	}
	out, err := tx.ExecContext(ctx, `
		UPDATE runner_tests SET status = ?, detail = ?, finished_at = ?
		 WHERE id = ? AND runner_id = ? AND status = 'handed'`,
		status, fmt.Sprintf("%d of %d host and login pairs connected", ok, total), ts, testID, runnerID)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if n, _ := out.RowsAffected(); n != 1 {
		httpx.Fail(w, http.StatusConflict, "test_closed", "this connection test is not waiting for an answer (answered already, or timed out)")
		return
	}
	// SC-19: what the test showed is the scope's readiness for its CA.
	if err := settings.RecordCertTestReadiness(ctx, tx, testID); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

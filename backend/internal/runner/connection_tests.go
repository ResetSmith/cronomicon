package runner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/auditlog"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/envref"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/runnerproto"
	"github.com/ResetSmith/cronomicon/internal/runref"
	"github.com/ResetSmith/cronomicon/internal/timetext"
)

// Connection tests (2.5.7 RK-8): an agent's login attempt to one host with one
// key it may hold, asked for by a person who manages the runner.
//
//	POST …/runners/{id}/connection-tests                  a person asks (queued)
//	poll                                                  hands the agent the id only (delivered)
//	GET  …/runners/{id}/connection-tests/{testId}/material  the agent, once (handed)
//	POST …/runners/{id}/connection-tests/{testId}/result    the agent's answer
//	GET  …/runners/{id}/connection-tests/{testId}           the person reads it
//
// The key leaves the server where a manifest's keys do: on the agent's own
// authenticated request, under the same checks (the kill switch, the runner's
// injection flag, the key's assignment), and its use is recorded there, in the
// same transaction as the handover (secret_uses with via 'test', and the
// change log). A test is picked up by a poll within
// runnerproto.ConnectionTestQueueTimeout and answered within
// runnerproto.ConnectionTestTimeout of that, or it is timed out; one runner has
// one test in flight at a time.

// testFinal are the statuses a test ends in.
var testFinal = map[string]bool{
	"refused":                        true,
	runnerproto.TestConnected:        true,
	runnerproto.TestHostKeyUntrusted: true,
	runnerproto.TestAuthRefused:      true,
	runnerproto.TestUnreachable:      true,
	runnerproto.TestTimedOut:         true,
}

// agentAnswers are the statuses an agent may answer with.
var agentAnswers = map[string]bool{
	runnerproto.TestConnected:        true,
	runnerproto.TestHostKeyUntrusted: true,
	runnerproto.TestAuthRefused:      true,
	runnerproto.TestUnreachable:      true,
	runnerproto.TestTimedOut:         true,
}

// maxTestDetail bounds an agent's detail.
const maxTestDetail = 500

// inWindowSQL: the test was told to its agent within its own answer window
// (runner_tests.answer_window_seconds: runnerproto.ConnectionTestTimeout for a
// key test, more for a certificate test's batch, 2.5.8 SC-14). Binds timetext.Now().
// Whole seconds, as the timestamps are: julianday's floating point judged the
// window's last second out about one time in eight (the review of SC3f, M1).
const inWindowSQL = `CAST(strftime('%s', delivered_at) AS INTEGER) >= CAST(strftime('%s', ?) AS INTEGER) - answer_window_seconds`

// queueCutoff is the requested_at before which a test no poll picked up is
// timed out (runnerproto.ConnectionTestQueueTimeout).
func queueCutoff() string {
	return time.Now().UTC().Add(-runnerproto.ConnectionTestQueueTimeout).Format(time.RFC3339)
}

// expireTests closes this runner's tests that were not picked up, or not
// answered, in time.
func (s *Service) expireTests(ctx context.Context, runnerID string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE runner_tests SET status = 'timed_out', finished_at = ?,
		       detail = COALESCE(detail, CASE status
		           WHEN 'queued' THEN 'the runner did not ask for its work for two minutes (is it online?)'
		           WHEN 'delivered' THEN 'the runner was told of the test and did not fetch it'
		           ELSE 'the runner did not answer' END)
		 WHERE runner_id = ?
		   AND ((status = 'queued' AND requested_at < ?)
		     OR (status IN ('delivered', 'handed') AND NOT (`+inWindowSQL+`)))`,
		timetext.Now(), runnerID, queueCutoff(), timetext.Now())
	return err
}

// connectionTest is a test as the routes answer it. A key test names its key
// and host; a certificate test (2.5.8 SC-14) its issuer slot, CA, logins and,
// once answered, a result per host and login.
type connectionTest struct {
	ID                  string               `json:"id"`
	RunnerID            string               `json:"runnerId"`
	RunnerName          string               `json:"runnerName"`
	Auth                string               `json:"auth"`
	CredentialID        *string              `json:"credentialId,omitempty"`
	CredentialLabel     *string              `json:"credentialLabel,omitempty"`
	Scope               *string              `json:"scope,omitempty"`
	Host                *string              `json:"host,omitempty"`
	User                *string              `json:"user,omitempty"`
	IssuerSlot          *string              `json:"issuerSlot,omitempty"`
	CAFingerprint       *string              `json:"caFingerprint,omitempty"`
	Logins              []string             `json:"logins,omitempty"`
	AnswerWindowSeconds int                  `json:"answerWindowSeconds"`
	CertificateIssuedAt *string              `json:"certificateIssuedAt,omitempty"`
	Hosts               []connectionTestHost `json:"hosts,omitempty"`
	Status              string               `json:"status"`
	Detail              *string              `json:"detail,omitempty"`
	RequestedBy         string               `json:"requestedBy"`
	RequestedAt         string               `json:"requestedAt"`
	DeliveredAt         *string              `json:"deliveredAt,omitempty"`
	HandedAt            *string              `json:"handedAt,omitempty"`
	FinishedAt          *string              `json:"finishedAt,omitempty"`
}

// connectionTestHost is one host and login of a certificate test, and the
// runner that tried it (SC-14).
type connectionTestHost struct {
	Host     string  `json:"host"`
	Login    string  `json:"login"`
	RunnerID string  `json:"runnerId"`
	Result   string  `json:"result"`
	Detail   *string `json:"detail,omitempty"`
	At       string  `json:"at"`
}

func (s *Service) readTest(ctx context.Context, runnerID, testID string) (*connectionTest, error) {
	var t connectionTest
	var logins sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT id, runner_id, runner_name, auth, credential_id, credential_label, scope, host, login_user,
		       issuer_slot, ca_fingerprint, login_names, answer_window_seconds, cert_issued_at, status, detail,
		       requested_by, requested_at, delivered_at, handed_at, finished_at
		  FROM runner_tests WHERE id = ? AND runner_id = ?`, testID, runnerID).
		Scan(&t.ID, &t.RunnerID, &t.RunnerName, &t.Auth, &t.CredentialID, &t.CredentialLabel, &t.Scope, &t.Host, &t.User,
			&t.IssuerSlot, &t.CAFingerprint, &logins, &t.AnswerWindowSeconds, &t.CertificateIssuedAt, &t.Status,
			&t.Detail, &t.RequestedBy, &t.RequestedAt, &t.DeliveredAt, &t.HandedAt, &t.FinishedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if logins.Valid {
		_ = json.Unmarshal([]byte(logins.String), &t.Logins)
	}
	if t.Auth == runnerproto.TestAuthCertificate {
		rows, err := s.db.QueryContext(ctx, `
			SELECT host, login, runner_id, result, detail, at FROM runner_test_hosts
			 WHERE test_id = ? ORDER BY host, login`, testID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var h connectionTestHost
			if err := rows.Scan(&h.Host, &h.Login, &h.RunnerID, &h.Result, &h.Detail, &h.At); err != nil {
				return nil, err
			}
			t.Hosts = append(t.Hosts, h)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return &t, nil
}

// connectionTestRequest is the POST body. Host is a host record's name: one of
// the scope's when Scope is given, else one the runner's agency wrote by hand,
// resolved as a run's target is. User, when given, replaces the record's login.
//
// Auth "certificate" (2.5.8 SC-14) asks for a certificate test instead: Scope
// is required, Slot is the issuer slot to test ("active" when absent, "next"
// for SC-16's test of the next CA), Logins narrow the runner's granted logins
// (all of them when absent); CredentialID, Host and User are refused.
type connectionTestRequest struct {
	Auth         string   `json:"auth"`
	CredentialID string   `json:"credentialId"`
	Host         string   `json:"host"`
	Scope        string   `json:"scope"`
	User         string   `json:"user"`
	Slot         string   `json:"slot"`
	Logins       []string `json:"logins"`
	// afterSetupRun: queued by the server after a setup run, for the person
	// who started it (never decoded from a request). Recorded as the system
	// acting for them, since no request carries their grants then (2.5.8
	// SC5g; the review of SC5, kept).
	afterSetupRun bool
}

// HandleRequestConnectionTest asks a runner to test a login. The route is
// configureApp on the runner's owner and agents only (the local runner tests a
// host record from the server, POST /ssh/hosts/{id}/test).
// POST /api/v1/runners/{id}/connection-tests
func (s *Service) HandleRequestConnectionTest(w http.ResponseWriter, r *http.Request) {
	idn, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	runnerID := r.PathValue("id")
	var req connectionTestRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	req.Host, req.Scope, req.User = strings.TrimSpace(req.Host), strings.TrimSpace(req.Scope), strings.TrimSpace(req.User)
	switch req.Auth {
	case "", "key":
	case runnerproto.TestAuthCertificate:
		s.requestCertificateTest(w, r, idn, runnerID, req)
		return
	default:
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "auth is key or certificate")
		return
	}
	if req.CredentialID == "" || req.Host == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "credentialId and host are required")
		return
	}
	if req.User != "" && !execspec.ValidSSHUser(req.User) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "user is not a valid login name")
		return
	}

	var name, owner, features string
	var allowInjection bool
	if err := s.db.QueryRowContext(r.Context(),
		`SELECT name, COALESCE(owner_agency, ''), features, allow_secret_injection FROM runners WHERE id = ?`, runnerID).
		Scan(&name, &owner, &features, &allowInjection); err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "runner not found")
		return
	}
	if owner == "" {
		owner = agencyid.Global
	}
	if !hasFeature(features, runnerproto.FeatureTestConnection) {
		httpx.Fail(w, http.StatusConflict, "runner_feature_missing",
			"this runner's agent cannot test a connection: upgrade it to this server's version (the Runners view builds the upgrade command)")
		return
	}
	if !s.cfg.SecretsInjectionEnabled {
		httpx.Fail(w, http.StatusConflict, "secrets_injection_disabled",
			"this installation hands no secret or key to any runner (CRONOMICON_SECRETS_INJECTION), so a runner cannot be given a key to test")
		return
	}
	if !allowInjection {
		httpx.Fail(w, http.StatusConflict, "secret_injection_not_allowed",
			"this runner is not allowed to receive secrets and keys; allow it on the runner's row first")
		return
	}

	// The key: its agency's own, the runner's agency (an agent serves exactly
	// its owner), and one the runner may hold. Anything else is not named.
	var label, keyOwner string
	err := s.db.QueryRowContext(r.Context(),
		`SELECT label, COALESCE(owner_agency, '') FROM ssh_credentials WHERE id = ?`, req.CredentialID).Scan(&label, &keyOwner)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && keyOwner != owner) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "unknown_credential", "no such SSH key of this runner's agency")
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "db error")
		return
	}
	may, err := execspec.RunnerMayHoldKey(r.Context(), s.db, runnerID, req.CredentialID)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "db error")
		return
	}
	if !may {
		httpx.Fail(w, http.StatusUnprocessableEntity, "key_not_assigned",
			fmt.Sprintf("the SSH key %q is not assigned to runner %s, so it is not handed to it: assign it first", label, name))
		return
	}

	// The host, as a run's target is resolved (the agency's own records only).
	targets, err := execspec.ResolveTargets(r.Context(), s.db, owner, req.Scope, req.Host, nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "target resolution failed")
		return
	}
	if len(targets) != 1 || targets[0].ResolveErr != "" {
		why := "no host record of this runner's agency is named " + req.Host
		if len(targets) == 1 && targets[0].ResolveErr != "" {
			why = targets[0].ResolveErr
		}
		httpx.Fail(w, http.StatusUnprocessableEntity, "unknown_host", why)
		return
	}

	if err := s.expireTests(r.Context(), runnerID); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "db error")
		return
	}
	testID := db.NewID()
	var scope, user any
	if req.Scope != "" {
		scope = req.Scope
	}
	if req.User != "" {
		user = req.User
	}
	// One in flight per runner: the insert is conditional, so two requests
	// cannot both get in.
	res, err := s.db.ExecContext(r.Context(), `
		INSERT INTO runner_tests (id, runner_id, runner_name, owner_agency, credential_id, credential_label, scope, host,
		                          login_user, actor_relation, status, requested_by, requested_at)
		SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'queued', ?, ?
		 WHERE NOT EXISTS (SELECT 1 FROM runner_tests WHERE runner_id = ? AND status IN ('queued', 'delivered', 'handed'))`,
		testID, runnerID, name, owner, req.CredentialID, label, scope, req.Host, user, idn.RelationTo(keyOwner),
		idn.Email, timetext.Now(), runnerID)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "db error")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusConflict, "test_in_flight",
			"this runner is already testing a connection; wait for its answer")
		return
	}
	t, err := s.readTest(r.Context(), runnerID, testID)
	if err != nil || t == nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "db error")
		return
	}
	httpx.JSON(w, http.StatusAccepted, t)
}

// HandleGetConnectionTest reads a test, as its runner's managers see it.
// GET /api/v1/runners/{id}/connection-tests/{testId}
func (s *Service) HandleGetConnectionTest(w http.ResponseWriter, r *http.Request) {
	runnerID := r.PathValue("id")
	if err := s.expireTests(r.Context(), runnerID); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "db error")
		return
	}
	t, err := s.readTest(r.Context(), runnerID, r.PathValue("testId"))
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "db error")
		return
	}
	if t == nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "connection test not found")
		return
	}
	httpx.JSON(w, http.StatusOK, t)
}

// HandleConnectionTestMaterial hands an agent its test's host and key, once.
// The agent's own key authenticates it, and only the runner the test is for
// may ask. Everything the request checked is asked again here, where the key
// leaves: the kill switch, the runner's flag, the key's owner and its
// assignment may have changed since. A refusal closes the test (refused, with
// the reason). The checks and the read of the key (a network call for a key
// in an external store) come first; the handover itself, its use and its
// change-log row are one short transaction after them, so a slow store never
// holds the database's write lock.
// GET /api/v1/runners/{id}/connection-tests/{testId}/material
func (s *Service) HandleConnectionTestMaterial(w http.ResponseWriter, r *http.Request) {
	runnerID := r.PathValue("id")
	if caller, ok := auth.RunnerIDFrom(r.Context()); !ok || caller != runnerID {
		httpx.Fail(w, http.StatusNotFound, "not_found", "runner not found")
		return
	}
	testID := r.PathValue("testId")
	ctx := r.Context()

	notAvailable := func() {
		httpx.Fail(w, http.StatusConflict, "test_not_available",
			"this connection test is not waiting for its material: it was handed over already, has timed out, or is not this runner's")
	}
	var auth, owner, requestedBy, runnerName string
	var credIDn, labelN, hostN, scope, user, relation sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT auth, credential_id, credential_label, owner_agency, host, scope, login_user, requested_by, runner_name, actor_relation
		  FROM runner_tests
		 WHERE id = ? AND runner_id = ? AND status = 'delivered' AND `+inWindowSQL,
		testID, runnerID, timetext.Now()).
		Scan(&auth, &credIDn, &labelN, &owner, &hostN, &scope, &user, &requestedBy, &runnerName, &relation)
	if errors.Is(err, sql.ErrNoRows) {
		notAvailable()
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "db error")
		return
	}
	if auth == runnerproto.TestAuthCertificate {
		s.handCertificateTest(w, r, runnerID, testID, owner, scope.String)
		return
	}
	credID, label, host := credIDn.String, labelN.String, hostN.String

	// refuse closes the test, if it is still the one read above.
	refuse := func(code, why string) {
		if _, err := s.db.ExecContext(ctx,
			`UPDATE runner_tests SET status = 'refused', detail = ?, finished_at = ? WHERE id = ? AND status = 'delivered'`,
			why, timetext.Now(), testID); err != nil {
			httpx.Fail(w, http.StatusInternalServerError, "internal", "db error")
			return
		}
		httpx.Fail(w, http.StatusConflict, code, why)
	}
	var allowInjection bool
	var keyOwner sql.NullString
	if err := s.db.QueryRowContext(ctx, `
		SELECT rn.allow_secret_injection, (SELECT COALESCE(owner_agency, '') FROM ssh_credentials WHERE id = ?)
		  FROM runners rn WHERE rn.id = ?`, credID, runnerID).Scan(&allowInjection, &keyOwner); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "db error")
		return
	}
	switch {
	case !s.cfg.SecretsInjectionEnabled:
		refuse("secrets_injection_disabled", "this installation hands no secret or key to any runner")
		return
	case !allowInjection:
		refuse("secret_injection_not_allowed", "this runner is no longer allowed to receive secrets and keys")
		return
	case !keyOwner.Valid || keyOwner.String != owner:
		refuse("unknown_credential", "the SSH key "+label+" is no longer this runner's agency's")
		return
	}
	may, err := execspec.RunnerMayHoldKey(ctx, s.db, runnerID, credID)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "db error")
		return
	}
	if !may {
		refuse("key_not_assigned", fmt.Sprintf("the SSH key %q is not assigned to this runner, so it is not handed to it", label))
		return
	}
	targets, err := execspec.ResolveTargets(ctx, s.db, owner, scope.String, host, nil)
	if err != nil || len(targets) != 1 || targets[0].ResolveErr != "" {
		why := "the host " + host + " no longer resolves for this runner's agency"
		if err == nil && len(targets) == 1 && targets[0].ResolveErr != "" {
			why = targets[0].ResolveErr
		}
		refuse("unknown_host", why)
		return
	}
	material, err := s.resolver.KeyMaterialByID(ctx, credID)
	if err != nil {
		s.log.Error("connection test: read the key", "test_id", testID, "error", err)
		refuse("key_unreadable", "the SSH key "+label+" could not be read from its store")
		return
	}

	// The handover: the test moves to handed only if it is still the one read
	// above, and its use and its change-log row go with it, or nothing does.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "db error")
		return
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit
	res, err := tx.ExecContext(ctx, `
		UPDATE runner_tests SET status = 'handed', handed_at = ?
		 WHERE id = ? AND runner_id = ? AND status = 'delivered' AND `+inWindowSQL,
		timetext.Now(), testID, runnerID, timetext.Now())
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "db error")
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		notAvailable()
		return
	}
	if err := runref.RecordTestUse(ctx, tx, runref.TestUse{
		TestID: testID, CredentialID: credID, Label: label, Owner: owner,
		RunnerID: runnerID, RunnerName: runnerName, Scope: scope.String,
	}); err != nil {
		s.log.Error("connection test: record the use — withholding the key", "test_id", testID, "error", err)
		httpx.Fail(w, http.StatusInternalServerError, "audit_failed", "could not record the key's use; nothing was handed over")
		return
	}
	where := host
	if scope.String != "" {
		where += " (scope " + scope.String + ")"
	}
	// "id=<key>" first, as every change-log row about a key since 2.5.1, so the
	// key's Usage view lists it.
	auditCtx := auditlog.WithActorRelation(ctx, func(string) string { return relation.String })
	if err := auditlog.WriteChangeLog(auditCtx, tx, owner, requestedBy, "SSH Keys", "connection test", label,
		"id="+credID+" runner "+runnerName+" was handed the key to log in to "+where); err != nil {
		s.log.Error("connection test: change log — withholding the key", "test_id", testID, "error", err)
		httpx.Fail(w, http.StatusInternalServerError, "audit_failed", "could not record the key's use; nothing was handed over")
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "db error")
		return
	}

	t := targets[0]
	ref := envref.KeyReference(label)
	login := t.User
	if user.String != "" {
		login = user.String
	}
	httpx.JSON(w, http.StatusOK, runnerproto.ConnectionTestMaterial{
		TestID: testID,
		Target: &runnerproto.ManifestTarget{Name: t.Name, Address: t.Address, Port: t.Port, User: login, AuthKeyEnvVar: ref},
		Key:    &runnerproto.ManifestKey{Name: label, Reference: ref, Material: material},
	})
}

// HandleConnectionTestResult takes an agent's answer to a test it was handed.
// POST /api/v1/runners/{id}/connection-tests/{testId}/result
func (s *Service) HandleConnectionTestResult(w http.ResponseWriter, r *http.Request) {
	runnerID := r.PathValue("id")
	if caller, ok := auth.RunnerIDFrom(r.Context()); !ok || caller != runnerID {
		httpx.Fail(w, http.StatusNotFound, "not_found", "runner not found")
		return
	}
	var res runnerproto.ConnectionTestResult
	// A certificate test answers per host and login: a scope of thousands of
	// hosts with full details is megabytes (the review of SC3f, M5).
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&res); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid request body")
		return
	}
	var auth string
	err := s.db.QueryRowContext(r.Context(), `SELECT auth FROM runner_tests WHERE id = ? AND runner_id = ?`,
		r.PathValue("testId"), runnerID).Scan(&auth)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "db error")
		return
	}
	if auth == runnerproto.TestAuthCertificate {
		s.takeCertificateTestResult(w, r, runnerID, r.PathValue("testId"), res)
		return
	}
	if !agentAnswers[res.Result] {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed",
			"result must be connected, host_key_untrusted, auth_refused, unreachable or timed_out")
		return
	}
	detail := strings.ToValidUTF8(res.Detail, "")
	if utf8.RuneCountInString(detail) > maxTestDetail {
		detail = string([]rune(detail)[:maxTestDetail])
	}
	var detailArg any
	if detail != "" {
		detailArg = detail
	}
	out, err := s.db.ExecContext(r.Context(), `
		UPDATE runner_tests SET status = ?, detail = ?, finished_at = ?
		 WHERE id = ? AND runner_id = ? AND status = 'handed' AND auth = 'key' AND `+inWindowSQL,
		res.Result, detailArg, timetext.Now(), r.PathValue("testId"), runnerID, timetext.Now())
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "db error")
		return
	}
	if n, _ := out.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusConflict, "test_closed", "this connection test is not waiting for an answer (answered already, or timed out)")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// takeConnectionTests marks this runner's queued tests delivered and returns
// their ids (deliver-once, as the host-key ops are). Called from the poll.
func (s *Service) takeConnectionTests(ctx context.Context, runnerID string) []string {
	rows, err := s.db.QueryContext(ctx, `
		UPDATE runner_tests SET status = 'delivered', delivered_at = ?
		 WHERE runner_id = ? AND status = 'queued' AND requested_at >= ?
		RETURNING id`, timetext.Now(), runnerID, queueCutoff())
	if err != nil {
		s.log.Error("deliver connection tests", "runner_id", runnerID, "error", err)
		return nil
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// hasFeature: the runner's features (a JSON list) include f.
func hasFeature(featuresJSON, f string) bool {
	var fs []string
	_ = json.Unmarshal([]byte(featuresJSON), &fs)
	for _, x := range fs {
		if x == f {
			return true
		}
	}
	return false
}

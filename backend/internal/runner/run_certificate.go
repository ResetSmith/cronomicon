package runner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/runnerproto"
	"github.com/ResetSmith/cronomicon/internal/settings"
	"github.com/ResetSmith/cronomicon/internal/sshca"
)

// A run's SSH certificate (2.5.8 SC-10).
//
//	POST /api/v1/runs/{traceId}/ssh-certificate   the agent, for the run it holds
//
// The run must be this runner's and running, of a scope that logs in with
// certificates; asking again while it runs is a renewal, which is honoured
// after a switch of the scope back to keys for a run that already had one (a
// long run is not cut off by the switch, SC-8). Every request is judged
// afresh against the runner's grants (revoke is "stop signing", SC-15): the
// principals are the grants' that cover the run, by the claim's own arm
// (execspec.RunCertGrants), narrowed to the run's login where it is known. The
// active slot's CA signs; the per-run key must be the type that CA wants
// (SC-13). The certificate lasts from a minute ago (the built-in issuer's
// backdating; a store's role sets its own start) to the run's timeout, capped
// by the agency's maximum validity (IssueSSHCertificate); it carries the
// runner's source addresses (SC-25), permit-pty for an Ansible run and no
// extension for a shell run, and the key id crn:<trace>:<runner>:<job uid>.
// IssueSSHCertificate checks what was signed (SC-6) and records it (SC-11)
// before it is handed out.
//
// A setup run (SC-19) is certified as any run, for the setup run's own
// timeout, its key id naming its action.

// runCertificateGrace is added to a run's timeout for its certificate: the
// agent's own timeout starts when it executes, after the claim, the manifest
// and any checkout (the review of SC3e, finding 4). Still capped by the
// agency's maximum validity.
const runCertificateGrace = 2 * time.Minute

// notHandedOut begins the revoked_by of a certificate signed and then not
// handed out (its grant or its run went while it was signed): it is not
// evidence that a run had a certificate (the review of SC3e, finding 2).
const notHandedOut = settings.SSHNotHandedOut

// testHookAfterRunCertificateSigned runs between the signature and the
// re-check, in tests only.
var testHookAfterRunCertificateSigned func()

// testHookBeforeRunCertificateSigned runs between the route's own key-type
// check and the signature: what a test changes there happens after the route
// judged the request (the review of 2.5.8, item 8).
var testHookBeforeRunCertificateSigned func()

// runCertificateNoJob is the key id's last field for a run that records no
// job uid (a run from before R2 still running is not possible, but the key id
// must never be empty, question 259).
const runCertificateNoJob = "-"

// HandleRunCertificate signs the run's per-run key.
// POST /api/v1/runs/{traceId}/ssh-certificate
func (s *Service) HandleRunCertificate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	traceID := r.PathValue("traceId")
	callerRunnerID, ok := auth.RunnerIDFrom(ctx)
	if !ok {
		httpx.Fail(w, http.StatusNotFound, "not_found", "run not found")
		return
	}

	var (
		status, runType, jobName string
		runnerID, jobUID, jobSrc sql.NullString
		startedAt, setupAction   sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT status, run_type, job_name, runner_id, job_uid, job_source, started_at, setup_action
		  FROM runs WHERE id = ?`, traceID).
		Scan(&status, &runType, &jobName, &runnerID, &jobUID, &jobSrc, &startedAt, &setupAction)
	// Not this runner's: 404, as the manifest answers, so a runner cannot
	// probe for another's runs (R1.4).
	if errors.Is(err, sql.ErrNoRows) || (err == nil && runnerID.String != callerRunnerID) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "run not found")
		return
	}
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if status != "running" {
		httpx.Fail(w, http.StatusConflict, "run_not_running",
			fmt.Sprintf("run is in status %q, not running: a certificate is signed only for a run that runs", status))
		return
	}
	if runType == "terraform" {
		// The claim exempts it (CertificateRuleSQL): it never logs in over SSH.
		httpx.Fail(w, http.StatusUnprocessableEntity, "run_takes_no_certificate",
			"a Terraform run does not log in over SSH, so it is not given a certificate")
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

	// The scope: certificate now, or certificate when the run had its first
	// one (the ledger's row is the evidence, SC-8's switch back to keys).
	certNow, err := execspec.RunScopeIsCertificate(ctx, s.db, traceID)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	issuedBefore, err := s.runHadCertificate(ctx, traceID, callerRunnerID)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if !certNow && !issuedBefore {
		httpx.Fail(w, http.StatusConflict, "scope_not_certificate",
			"this run's scope logs in with SSH keys, not certificates: no certificate is signed for its runs")
		return
	}
	purpose := settings.SSHIssuanceRun
	if issuedBefore {
		purpose = settings.SSHIssuanceRenewal
	}

	grants, err := execspec.RunCertGrants(ctx, s.db, traceID, callerRunnerID)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if len(grants) == 0 {
		// Never sign with no principal (SC-6: an empty list is the widest).
		httpx.Fail(w, http.StatusForbidden, "no_certificate_grant",
			"this runner holds no certificate grant that covers this run's scope and login (a grant removed is signing stopped)")
		return
	}
	agency, scopeID, scopeName := grants[0].AgencyID, grants[0].ScopeID, grants[0].ScopeName
	principals := make([]string, 0, len(grants))
	for _, g := range grants {
		principals = append(principals, g.Principal)
	}

	// The key's type follows the CA that signs: the active slot's (SC-13).
	wanted, err := settings.SSHPerRunKeyType(ctx, s.db, agency, "active")
	if errors.Is(err, settings.ErrNoSSHIssuer) {
		httpx.Fail(w, http.StatusConflict, "no_ssh_issuer",
			"the scope's agency has no SSH certificate issuer, so nothing can sign this run's certificate")
		return
	}
	if err != nil {
		s.log.Error("run certificate: the CA's key type", "trace_id", traceID, "error", err)
		httpx.Fail(w, http.StatusBadGateway, "issuer_failed", "the agency's SSH certificate issuer cannot be read: "+err.Error())
		return
	}
	if got := sshca.KeyTypeOf(pub); got != wanted {
		httpx.JSON(w, http.StatusUnprocessableEntity, runnerproto.WrongKeyTypeResponse{
			Code:    "wrong_key_type",
			Message: fmt.Sprintf("the agency's CA signs %s per-run keys; make a key of that type and ask again", wanted),
			KeyType: wanted,
		})
		return
	}

	// Validity: to the run's timeout (from its start, with runCertificateGrace
	// for the agent's own clock, which starts later), else as long as the
	// agency allows (IssueSSHCertificate caps it either way).
	now := time.Now()
	validBefore := now.Add(settings.MaxSSHMaxValidity)
	secs, terr := setupRunTimeoutSeconds, error(nil) // a setup run has no job: its own bound (the review of SC5e, finding 9)
	if !setupAction.Valid {
		secs, terr = s.runTimeoutSeconds(ctx, jobUID.String, jobSrc.String, jobName)
	}
	if terr != nil {
		httpx.Fail500(w, s.log, "db_error", terr)
		return
	} else if secs > 0 {
		// An unreadable start fails closed: read as now, every renewal would
		// slide a whole timeout (the review of SC3e, finding 3).
		started, perr := time.Parse(time.RFC3339, startedAt.String)
		if perr != nil {
			httpx.Fail500(w, s.log, "db_error", fmt.Errorf("the run's start %q: %w", startedAt.String, perr))
			return
		}
		validBefore = started.Add(time.Duration(secs)*time.Second + runCertificateGrace)
		if !validBefore.After(now) {
			httpx.Fail(w, http.StatusConflict, "run_past_timeout",
				"this run has passed its timeout: no certificate is signed for it")
			return
		}
	}

	sources, err := settings.RunnerCertSourceAddresses(ctx, s.db, callerRunnerID)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	var opts map[string]string
	if len(sources) > 0 {
		opts = map[string]string{sshca.OptSourceAddress: strings.Join(sources, ",")}
	}
	var exts []string
	if runType == "ansible" {
		exts = []string{sshca.ExtPermitPTY} // Ansible's -tt (SC-10, SC0 item 4)
	}
	jobPart := jobUID.String
	if jobPart == "" {
		jobPart = runCertificateNoJob
	}
	// A setup run names what it is for (SC-10): crn:<trace>:<runner>:setup:<action>.
	if setupAction.Valid {
		jobPart = "setup:" + setupAction.String
	}
	keyID := "crn:" + traceID + ":" + callerRunnerID + ":" + jobPart

	var runnerName string
	_ = s.db.QueryRowContext(ctx, `SELECT name FROM runners WHERE id = ?`, callerRunnerID).Scan(&runnerName)
	if testHookBeforeRunCertificateSigned != nil {
		testHookBeforeRunCertificateSigned()
	}
	cert, _, err := settings.IssueSSHCertificate(ctx, s.db, s.cfg, agency, "active", sshca.Request{
		PublicKey:       pub,
		KeyID:           keyID,
		Principals:      principals,
		ValidBefore:     validBefore,
		Extensions:      exts,
		CriticalOptions: opts,
	}, settings.SSHIssuanceFor{
		Purpose: purpose, TraceID: traceID, RunnerID: callerRunnerID, RunnerName: runnerName,
		JobUID: jobUID.String, JobName: jobName, ScopeID: scopeID, ScopeName: scopeName,
	})
	if errors.Is(err, settings.ErrSSHIssuanceRevokedMeanwhile) {
		// Another stamp revoked it while it was signed: the run ended (a
		// deregister), or the grant went. Said as the route's own re-check
		// below says each (the review of SC7f, finding 2).
		var running bool
		if rerr := s.db.QueryRowContext(ctx, `SELECT COUNT(*) > 0 FROM runs WHERE id = ? AND status = 'running' AND runner_id = ?`,
			traceID, callerRunnerID).Scan(&running); rerr == nil && !running {
			httpx.Fail(w, http.StatusConflict, "run_not_running",
				"the run ended, or its runner was deregistered, while the certificate was signed; it is revoked")
			return
		}
	}
	if err != nil {
		s.failRunCertificate(w, traceID, err)
		return
	}

	// A store's signature is a network call: a grant removed while it was
	// out stamped the certificates the ledger held then, and this one was not
	// among them. Judged again now that it is recorded, so either the removal
	// saw it or this sees the removal (SC-15).
	// The run is read again too: a deregister ends the runner's runs in the
	// transaction that deletes it, and grants outlive their runner (the
	// review of SC3e, finding 1).
	if testHookAfterRunCertificateSigned != nil {
		testHookAfterRunCertificateSigned()
	}
	still, err := execspec.RunCertGrants(ctx, s.db, traceID, callerRunnerID)
	stillRuns := false
	if err == nil {
		err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) > 0 FROM runs WHERE id = ? AND status = 'running' AND runner_id = ?`,
			traceID, callerRunnerID).Scan(&stillRuns)
	}
	if err != nil || !stillRuns || !coversAll(still, cert.Cert.ValidPrincipals) {
		// Not handed out: stamped revoked, so the ledger does not show a
		// certificate in force that nobody holds (fails closed on a read
		// error). The words begin notHandedOut, which runHadCertificate
		// does not count as a run's earlier certificate.
		why := notHandedOut + "(the runner's grant was removed, or its run ended, while it was signed)"
		if err != nil {
			why = notHandedOut + "(its grant could not be read again)"
		}
		if rerr := settings.RevokeSSHIssuance(context.WithoutCancel(ctx), s.db, cert.Cert.KeyId, cert.Cert.Serial, why); rerr != nil {
			s.log.Error("run certificate: revoke one not handed out", "trace_id", traceID, "error", rerr)
		}
		if err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		if !stillRuns {
			httpx.Fail(w, http.StatusConflict, "run_not_running",
				"the run ended, or its runner was deregistered, while the certificate was signed; it is revoked")
			return
		}
		httpx.Fail(w, http.StatusForbidden, "no_certificate_grant",
			"this runner's certificate grant for the run was removed while the certificate was signed; it is revoked")
		return
	}

	c := cert.Cert
	httpx.JSON(w, http.StatusOK, runnerproto.RunCertificateResponse{
		Certificate: cert.AuthorizedLine(),
		KeyID:       c.KeyId,
		Serial:      strconv.FormatUint(c.Serial, 10),
		Principals:  c.ValidPrincipals,
		ValidAfter:  time.Unix(int64(c.ValidAfter), 0).UTC().Format(time.RFC3339),
		ValidBefore: time.Unix(int64(c.ValidBefore), 0).UTC().Format(time.RFC3339),
		Purpose:     purpose,
	})
}

// coversAll: every principal is among the grants'.
func coversAll(grants []execspec.RunCertGrant, principals []string) bool {
	have := make(map[string]bool, len(grants))
	for _, g := range grants {
		have[g.Principal] = true
	}
	for _, p := range principals {
		if !have[p] {
			return false
		}
	}
	return len(principals) > 0
}

// runHadCertificate: the ledger holds a run or renewal certificate of this
// run, issued to this runner (what makes a later request a renewal, honoured
// after the scope switched back to keys).
func (s *Service) runHadCertificate(ctx context.Context, traceID, runnerID string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM ssh_cert_issuances
		 WHERE trace_id = ? AND runner_id = ? AND purpose IN ('run', 'renewal')
		   AND COALESCE(revoked_by, '') NOT LIKE ? || '%'`, traceID, runnerID, notHandedOut).Scan(&n)
	return n > 0, err
}

// runTimeoutSeconds is the run's job's timeout, read as the manifest reads it
// (by uid, else by name); 0 for none.
func (s *Service) runTimeoutSeconds(ctx context.Context, jobUID, jobSource, jobName string) (int64, error) {
	if jobSource == "" {
		jobSource = "git"
	}
	var secs sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT timeout_seconds FROM jobs
		 WHERE CASE WHEN ? != '' THEN uid = ? ELSE source = ? AND name = ? END`,
		jobUID, jobUID, jobSource, jobName).Scan(&secs)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return secs.Int64, err
}

// failRunCertificate answers a signature that did not happen. The agent ends
// what needs the certificate with the answer in its log.
func (s *Service) failRunCertificate(w http.ResponseWriter, traceID string, err error) {
	var wrongType *settings.ErrWrongSSHKeyType
	switch {
	case errors.Is(err, settings.ErrSSHCertificatesOff):
		// The installation's stop for signing ("Answers" row 28).
		httpx.Fail(w, http.StatusConflict, "ssh_certificates_off", err.Error())
	case errors.As(err, &wrongType):
		// The slot's CA changed type between the route's check and the
		// signature (the review of 2.5.8, item 8): the agent makes a key of
		// this type and asks again.
		httpx.JSON(w, http.StatusUnprocessableEntity, runnerproto.WrongKeyTypeResponse{
			Code: "wrong_key_type", Message: err.Error(), KeyType: wrongType.Wanted,
		})
	case errors.Is(err, settings.ErrSSHCARetiredDuringSigning):
		httpx.Fail(w, http.StatusConflict, "ssh_ca_retired", err.Error())
	case errors.Is(err, settings.ErrSSHIssuanceRevokedMeanwhile):
		httpx.Fail(w, http.StatusForbidden, "no_certificate_grant", err.Error())
	case errors.Is(err, settings.ErrNoSSHIssuer):
		httpx.Fail(w, http.StatusConflict, "no_ssh_issuer",
			"the scope's agency has no SSH certificate issuer, so nothing can sign this run's certificate")
	case errors.Is(err, sshca.ErrInvalidRequest):
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", err.Error())
	default:
		// The issuer's failure (a store that refused, a certificate wider than
		// asked, a CA that is not the slot's): raised as
		// agency_ssh_issuer_failing by IssueSSHCertificate (SC-7).
		s.log.Error("run certificate: the issuer", "trace_id", traceID, "error", err)
		httpx.Fail(w, http.StatusBadGateway, "issuer_failed", "the agency's SSH certificate issuer did not sign: "+err.Error())
	}
}

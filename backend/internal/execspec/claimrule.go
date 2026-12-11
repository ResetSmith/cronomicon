package execspec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/calendar"
)

// The rules a runner's claim applies are written three times: the claim query
// itself (runner/poll.go, which sees them from one runner's side, for every
// queued run), EligibleOnlineRunnerForRun (one run's side, for every online
// runner) and UnclaimableReason (the same, one gate at a time, to name the first
// that fails). They are three statements because they answer three questions,
// and three statements drift: by 2.3.0 the two mirrors matched a runner's
// DECLARED capabilities where the claim subtracts the mask, keyed the injection
// gate on a job's name where the claim uses its uid, ignored a run's own SSH
// credential, and did not know the injection kill switch existed — each one a
// way for "why can't this run be claimed" to name a reason that is not the
// reason, or to stay silent about the one that is.
//
// This file holds every piece the three can share, so a rule has one spelling
// even where it has three call sites. A new claim rule goes here first.

// EffectiveCaps subtracts a runner's server-managed capability mask from the
// capability tokens it declared. The mask is subtract-only (it lists run types
// the operator has switched off for this runner). Order-preserving; an empty
// mask returns caps unchanged. The claim calls this; EffectiveCapsSQL is the
// same rule for the two mirrors, and a test holds them to one answer.
func EffectiveCaps(caps, mask []string) []string {
	if len(mask) == 0 {
		return caps
	}
	masked := make(map[string]bool, len(mask))
	for _, m := range mask {
		masked[m] = true
	}
	out := make([]string, 0, len(caps))
	for _, c := range caps {
		if !masked[c] {
			out = append(out, c)
		}
	}
	return out
}

// EffectiveCapsSQL is EffectiveCaps as a one-column subquery over the runners
// row aliased `alias`: the declared tokens that the mask does not list. A
// managed_settings blob that is absent, not JSON, or carries no mask subtracts
// nothing — as LoadManagedSettings reads it.
//
// Exported for the questions that must give the claim's answer about what an
// agent can take: runref.CheckoutNeedsAgent and the notice that mirrors it.
func EffectiveCapsSQL(alias string) string {
	return `(SELECT ec.value FROM json_each(COALESCE(` + alias + `.capabilities, '[]')) ec
	          WHERE ec.value NOT IN (
	                SELECT em.value FROM json_each(
	                       CASE WHEN json_valid(` + alias + `.managed_settings)
	                             AND json_type(` + alias + `.managed_settings, '$.capabilityMask') = 'array'
	                            THEN json_extract(` + alias + `.managed_settings, '$.capabilityMask')
	                            ELSE '[]' END) em))`
}

// RunBindsKeySQL is the question "does this run's job or script declare an SSH
// key binding", as a boolean SQL expression over the runs row aliased `alias`.
// The local runner cannot take such a run (LR-47): an agent is handed key
// material as files on its own disk, and the server connects FROM itself TO the
// target, so it would have to place a key on the target host — delivery that was
// dropped in KB and is not rebuilt. The claim binds it in for the local runner;
// the two mirrors ask it through runBindsKey.
//
// A key added to ONE run (the Run dialog's references, stored in the run's
// override envelope) counts like a declared one. Left out, such a run could be
// taken by either kind of runner, and would succeed on an agent and fail on the
// server according to which asked first.
//
// A per-run SSH credential (connect-as) is NOT a key binding here, although the
// injection gate treats it as one for an agent: on the server it is a credential
// the engine dials with directly, and excluding it would strand every
// connect-as run.
func RunBindsKeySQL(alias string) string {
	// 2.5.8 SC-23: on a certificate scope no key is delivered, whatever names
	// it (a declared binding, a per-run reference: the review of SC3d,
	// finding 5).
	return `(NOT ` + RunScopeIsCertificateSQL(alias) + ` AND (EXISTS (
	       SELECT 1 FROM json_each(CASE WHEN json_valid(` + alias + `.override_json)
	                                    THEN ` + alias + `.override_json ELSE '{}' END, '$.references') pr
	        WHERE json_extract(pr.value, '$.kind') = 'key')
	    OR ` + runBindingExistsSQL("kb", alias, "kb.ref_kind = 'key'") + `))`
}

// connectAsKeySQL: the run carries a connect-as key that will be delivered:
// on a certificate scope connect-as names a login and never a key (2.5.8
// SC-23), so a key frozen from the job is not handed over there.
func connectAsKeySQL(r string) string {
	return `(COALESCE(` + r + `.ssh_credential, '') <> '' AND NOT ` + RunScopeIsCertificateSQL(r) + `)`
}

// RunScopeIsCertificateSQL: the run's scope, looked for where its runs look
// for it (its name in the agency agencyid.RunScopeOwnerSQL gives), logs in
// with SSH certificates (2.5.8 SC-8, scopes.ssh_auth). Read at claim time, as
// the scope's runners are: a queued run follows a switch.
//
// A Prepare new hosts run (2.5.8 SC-19, setup_action 'prepare_new') is the
// one run of a certificate scope that logs in with a key, for hosts that do
// not trust the CA yet: for it this is false, so the claim, both mirrors, the
// manifest and the certificate route treat it as a key scope's run (a key
// delivered, no certificate).
func RunScopeIsCertificateSQL(r string) string {
	return `(COALESCE(` + r + `.setup_action, '') <> 'prepare_new' AND EXISTS (SELECT 1 FROM scopes ccs
	                 WHERE ccs.name = ` + r + `.scope AND ccs.owner_agency = ` + agencyid.RunScopeOwnerSQL(r+".agencies_json") + `
	                   AND ccs.ssh_auth = 'certificate'))`
}

// RunScopeIsCertificateStartedSQL is RunScopeIsCertificateSQL for a run that
// has started (its manifest, its certificate, its handover): the run's agency
// is found by its stamped owner first, so a rename after the claim does not
// lose the scope (the review of 2.5.8, item 7). Before a rename it answers as
// RunScopeIsCertificateSQL.
func RunScopeIsCertificateStartedSQL(r string) string {
	return `(COALESCE(` + r + `.setup_action, '') <> 'prepare_new' AND EXISTS (SELECT 1 FROM scopes ccs
	                 WHERE ccs.name = ` + r + `.scope AND ccs.owner_agency = ` + agencyid.RunScopeOwnerStampedSQL(r+".agencies_json", r+".owner_agency") + `
	                   AND ccs.ssh_auth = 'certificate'))`
}

// CertificateRuleSQL (2.5.8 SC-12): a run of a certificate scope is an
// agent's (never the local runner's in 2.5.8) that declares the feature
// ssh-certificates and holds a grant for the scope: a grant of the scope's
// CURRENT agency (scope_agencies; the row's agency_id alone is not trusted,
// the review of SC3b, finding 6) on that scope or on every scope of the
// agency, and, where the run's login is known (runs.ssh_user: connect-as, or
// the job's own user), for that login. A run of any other scope passes, and
// so does a Terraform run, which never logs in over SSH (the review of SC3d,
// finding 6). With certificates off for the installation (SC-18, "Answers"
// row 28) a certificate run waits.
// Binds the runner's id twice.
func CertificateRuleSQL(r, runnerID string) string {
	return `(NOT ` + RunScopeIsCertificateSQL(r) + `
	    OR ` + r + `.run_type = 'terraform'
	    OR (` + SSHCertificatesOnSQL + `
	        AND EXISTS (SELECT 1 FROM runners ckr WHERE ckr.id = ` + runnerID + ` AND ckr.kind <> 'server'
	                 AND EXISTS (SELECT 1 FROM json_each(CASE WHEN json_valid(ckr.features) THEN ckr.features ELSE '[]' END) ckf
	                              WHERE ckf.value = '` + FeatureSSHCertificatesName + `'))
	        AND EXISTS (SELECT 1 FROM ` + runCertGrantsSQL(r, runnerID) + `)))`
}

// runCertGrantsSQL is the FROM and WHERE of a runner's grants that cover a
// run (2.5.8 SC-9, SC-12): the run's scope, in the agency its runs look for it
// in, a grant of the scope's CURRENT agency on that scope or on every scope of
// the agency, and the run's login where it is known. Written once, for the
// claim (CertificateRuleSQL) and for the principals a run's certificate names
// (RunCertPrincipalsSQL), so what the claim let through always has a
// principal to sign. Binds the runner's id once; aliases cg (the grant) and
// cgs (the scope).
func runCertGrantsSQL(r, runnerID string) string {
	return runCertGrantsSQLIn(r, runnerID, agencyid.RunScopeOwnerSQL(r+".agencies_json"))
}

// runCertGrantsSQLIn is runCertGrantsSQL with the run's agency given as an
// expression: RunCertGrants, for a run that has started, finds it by the
// stamped owner when a rename has left the snapshot's name behind (the review
// of 2.5.8, item 7).
func runCertGrantsSQLIn(r, runnerID, owner string) string {
	return `runner_cert_grants cg
	          JOIN scopes cgs ON cgs.name = ` + r + `.scope AND cgs.owner_agency = ` + owner + `
	         WHERE cg.runner_id = ` + runnerID + `
	           AND ` + grantCoversScopeSQL + `
	           AND (COALESCE(` + r + `.ssh_user, '') = '' OR cg.principal = ` + r + `.ssh_user)`
}

// grantCoversScopeSQL: grant cg covers scope cgs (on that scope, or on every
// scope of the agency) and is of the scope's CURRENT agency (scope_agencies;
// the grant's agency_id alone is not trusted, the review of SC3b, finding 6).
// The one statement of it, for a run and for a connection test.
const grantCoversScopeSQL = `(cg.scope_id = '' OR cg.scope_id = cgs.id)
	           AND EXISTS (SELECT 1 FROM scope_agencies cga WHERE cga.scope_id = cgs.id AND cga.agency_id = cg.agency_id)`

// ScopeGrantedLogins are the logins any runner is granted on the scope (by
// id), by a grant of the scope's current agency, sorted and each once: what
// the Run dialog offers as connect-as on a certificate scope (2.5.8 SC6d; the
// review of SC3d, finding 9). A login none covers is not refused at the Run:
// the run waits, saying why.
func ScopeGrantedLogins(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, scopeID string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT DISTINCT cg.principal FROM runner_cert_grants cg JOIN scopes cgs ON cgs.id = ?
		 WHERE `+grantCoversScopeSQL+`
		 ORDER BY cg.principal`, scopeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ScopeCertLogins are the logins runnerID is granted on the scope (by id),
// sorted and each once: what a certificate connection test may try (SC-14).
func ScopeCertLogins(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, runnerID, scopeID string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT DISTINCT cg.principal FROM runner_cert_grants cg JOIN scopes cgs ON cgs.id = ?
		 WHERE cg.runner_id = ? AND `+grantCoversScopeSQL+`
		 ORDER BY cg.principal`, scopeID, runnerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SSHCertificatesEnabledKey is the installation's setting that turns SSH
// certificates on (2.5.8 SC-18; settings reads and writes it under this name).
const SSHCertificatesEnabledKey = "sshCertificatesEnabled"

// SSHCertificatesOnSQL: the installation has SSH certificates on (SC-18;
// absent, or any value but "true", is off). Off, nothing is signed anywhere
// and a certificate run waits ("Answers" row 28, the owner's stop for
// certificates): the claim and both mirrors ask it through
// CertificateRuleSQL.
const SSHCertificatesOnSQL = `EXISTS (SELECT 1 FROM settings WHERE key = '` + SSHCertificatesEnabledKey + `' AND value = 'true')`

// RunCertGrant is one principal a runner is granted for a run, with the scope
// it was found on (SC-10, SC-11).
type RunCertGrant struct {
	Principal string
	ScopeID   string
	ScopeName string
	AgencyID  string
}

// RunCertGrants are the principals runnerID is granted for the run (the
// claim's own arm, runCertGrantsSQL), sorted and each once: a certificate's
// principals (SC-9, narrowed to the run's login where the server knows it).
// None means the runner may not be certified for the run. The run's agency is
// found as the claim finds it, or by its stamped owner when a rename has left
// the snapshot's name behind: a started run keeps its renewals (the review of
// 2.5.8, item 7).
func RunCertGrants(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, runID, runnerID string) ([]RunCertGrant, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT DISTINCT cg.principal, cgs.id, cgs.name, cgs.owner_agency
		  FROM runs r, `+runCertGrantsSQLIn("r", "?", agencyid.RunScopeOwnerStampedSQL("r.agencies_json", "r.owner_agency"))+`
		   AND r.id = ?
		 ORDER BY cg.principal`, runnerID, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunCertGrant
	for rows.Next() {
		var g RunCertGrant
		if err := rows.Scan(&g.Principal, &g.ScopeID, &g.ScopeName, &g.AgencyID); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// RunScopeIsCertificate is RunScopeIsCertificateStartedSQL for one run: its
// callers (the manifest, the certificate route) judge a run that has started.
func RunScopeIsCertificate(ctx context.Context, database *sql.DB, runID string) (bool, error) {
	var cert bool
	err := database.QueryRowContext(ctx, `SELECT `+RunScopeIsCertificateStartedSQL("r")+` FROM runs r WHERE r.id = ?`, runID).Scan(&cert)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return cert, err
}

// ScopeIsCertificate reports whether the agency's scope of that name logs in
// with SSH certificates (2.5.8 SC-8), for a producer that has the scope and
// agency rather than a run.
func ScopeIsCertificate(ctx context.Context, database *sql.DB, agency, scope string) (bool, error) {
	if scope == "" {
		return false, nil
	}
	var n int
	err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM scopes WHERE name = ? AND owner_agency = ? AND ssh_auth = 'certificate'`,
		scope, agency).Scan(&n)
	return n > 0, err
}

// FeatureSSHCertificatesName is runnerproto.FeatureSSHCertificates (execspec
// does not import runnerproto; a test holds the two equal).
const FeatureSSHCertificatesName = "ssh-certificates"

// runBindsKey is RunBindsKeySQL for one run.
func runBindsKey(ctx context.Context, database *sql.DB, runID string) (bool, error) {
	var binds bool
	err := database.QueryRowContext(ctx,
		`SELECT `+RunBindsKeySQL("r")+` FROM runs r WHERE r.id = ?`, runID).Scan(&binds)
	return binds, err
}

// localRunnerCannotSQL is the clause that keeps the local runner (the runners
// row aliased `alias`, kind 'server') away from a run that binds a key. It takes
// one parameter: whether the run binds one.
func localRunnerCannotSQL(alias string) string {
	return `(? = 0 OR ` + alias + `.kind <> 'server')`
}

// injectionGateArmed mirrors config.SecretsInjectionEnabled for the two
// mirrors, which are called from places that hold no configuration (the run
// writer, the workflow engine). True — the configuration's own default — until
// the server says otherwise at boot.
var injectionGateArmed atomic.Bool

func init() { injectionGateArmed.Store(true) }

// SetInjectionGateArmed tells the claim mirrors whether the secret-injection
// fence is in force. With the kill switch off the claim query lets any runner
// take a run that declares bindings (nothing is injected, so nothing needs
// fencing), and a mirror that still applied the gate would report such a run
// as waiting for an injection-flagged runner while an ordinary one claimed it.
func SetInjectionGateArmed(armed bool) { injectionGateArmed.Store(armed) }

// InjectionGateArmed reports the secret-injection kill switch as the mirrors
// see it: for a question asked outside the claim that must agree with it
// (runref.KeyBindingsNeedAgent's assignment clause, 2.5.7 RK-7).
func InjectionGateArmed() bool { return injectionGateArmed.Load() }

// runNeedsInjectionRunner reports whether the claim query's injection gate
// applies to this run: the kill switch is on, and the run delivers material
// (RunDeliversMaterialSQL). Until 2.5.7 it asked about declared bindings and a
// per-run SSH credential only, so a run whose one secret was a per-run
// reference or a become password was claimed by an unflagged runner and then
// failed at its manifest (RK0 item 3).
func runNeedsInjectionRunner(ctx context.Context, database *sql.DB, runID string) (bool, error) {
	if !injectionGateArmed.Load() {
		return false, nil
	}
	var needs bool
	err := database.QueryRowContext(ctx,
		`SELECT `+RunDeliversMaterialSQL("r")+` FROM runs r WHERE r.id = ?`, runID).Scan(&needs)
	return needs, err
}

// ── The delivery rule (2.5.7 RK2: RK-6, RK-10, RK-21) ───────────────────────
//
// "May this runner receive what this run delivers?" in one spelling for the
// claim and both mirrors: the material the run delivers (for the injection
// flag), the SSH keys it names (each a restricted key must be assigned to the
// runner, RK-6), and the files it writes on the runner (memory-backed storage
// when the run's agency or the installation refuses disk, RK-10). Each fragment
// is SQL over a runs row aliased by the caller and a runner named by an id
// EXPRESSION (`rn.id` in a mirror; `?` in the claim, which binds the claiming
// runner's id once per occurrence: RunnerIDPlaceholders counts them). None
// carries a bound parameter of its own.
//
// The claim may be LOOSER than delivery and never stricter: a label it cannot
// resolve to one row (missing, or ambiguous between two of the run's agencies)
// passes here and fails at the manifest with the resolver's error, so a run
// never waits for ever with a reason that is not the reason.
//
// The Ansible Vault password names (jobs.vault_passwords_json) join "delivers
// material" and "delivers files" in RK5, when they are delivered; until then
// runner/dispatch_reads_no_vault_passwords_test.go keeps them out of this file.

// RefuseDiskStorageKey is the settings row of the installation's override
// (RK-10, question 233): "true" refuses runners without memory-backed storage
// for every agency, whatever its own switch says.
const RefuseDiskStorageKey = "runners.refuseDiskStorage"

// bindingArmsSQL is "the reference_bindings row aliased b is the run's" as
// three arms, each a condition SQLite answers with a keyed seek: the run's job
// by its frozen uid (uq_reference_bindings_job), a run from before the uid by
// source and name (idx_reference_bindings_owner), and its script by its frozen
// script_uid only (1290). Written as one CASE (as until 2.5.7) the job arm
// sought by owner_kind alone and walked every job binding for every candidate
// run of every claim (RK2's query plan).
func bindingArmsSQL(b, r string) []string {
	return []string{
		b + `.owner_kind = 'job' AND COALESCE(` + r + `.job_uid, '') <> '' AND ` + b + `.owner_uid = ` + r + `.job_uid`,
		// By name only for a run of a job: a setup run (2.5.8 SC-19) has
		// no job, and is told by setup_action, never by its name.
		b + `.owner_kind = 'job' AND COALESCE(` + r + `.job_uid, '') = '' AND ` + r + `.setup_action IS NULL AND ` + b + `.owner_source = COALESCE(NULLIF(` + r + `.job_source, ''), 'git') AND ` + b + `.owner_name = ` + r + `.job_name`,
		b + `.owner_kind = 'script' AND ` + b + `.owner_uid = ` + r + `.script_uid`,
	}
}

// runBindingExistsSQL: some binding of the run's job or script, aliased b,
// satisfies cond (a condition over b; "1" for any).
func runBindingExistsSQL(b, r, cond string) string {
	arms := bindingArmsSQL(b, r)
	out := make([]string, len(arms))
	for i, arm := range arms {
		out[i] = `EXISTS (SELECT 1 FROM reference_bindings ` + b + ` WHERE ` + arm + ` AND ` + cond + `)`
	}
	return `(` + strings.Join(out, ` OR `) + `)`
}

// runBindingNamesSQL is the ref_name of every binding of the run's job or
// script that satisfies cond, as a compound SELECT (for a cold path).
func runBindingNamesSQL(b, r, cond string) string {
	arms := bindingArmsSQL(b, r)
	out := make([]string, len(arms))
	for i, arm := range arms {
		out[i] = `SELECT ` + b + `.ref_name FROM reference_bindings ` + b + ` WHERE ` + arm + ` AND ` + cond
	}
	return strings.Join(out, ` UNION `)
}

// runReferencesSQL is the run's own references (the Run dialog's, in its
// override envelope) as a table-valued json_each; value is one reference.
func runReferencesSQL(r string) string {
	return `json_each(CASE WHEN json_valid(` + r + `.override_json) THEN ` + r + `.override_json ELSE '{}' END, '$.references')`
}

// runHasBecomeSQL: the run's job names a become-password secret (RA-12, an
// implicit file-delivered secret), found as the manifest's becomeSecretFor
// finds it: by the run's frozen uid, else by source and name. Two arms, each a
// keyed seek (idx_jobs_uid, idx_jobs_source_name); one CASE scanned jobs.
//
// A setup run (2.5.8 SC-19, question 258) has no job: its become password is
// the one frozen on the run (runs.become_secret), and the job arms are not
// asked for it.
func runHasBecomeSQL(r string) string {
	return `((` + r + `.setup_action IS NOT NULL AND COALESCE(` + r + `.become_secret, '') <> '')
	    OR EXISTS (SELECT 1 FROM jobs bj WHERE COALESCE(` + r + `.job_uid, '') <> '' AND bj.uid = ` + r + `.job_uid
	                  AND COALESCE(bj.become_password_secret, '') <> '')
	    OR EXISTS (SELECT 1 FROM jobs bj WHERE COALESCE(` + r + `.job_uid, '') = '' AND ` + r + `.setup_action IS NULL
	                  AND bj.source = COALESCE(NULLIF(` + r + `.job_source, ''), 'git') AND bj.name = ` + r + `.job_name
	                  AND COALESCE(bj.become_password_secret, '') <> ''))`
}

// runHasVaultPasswordSQL: the run's Ansible job names an Ansible Vault password
// (2.5.7 RK-20, implicit file-delivered secrets), found as the manifest's
// vaultPasswordsFor finds them: by the frozen uid, else by source and name.
// The become password's two keyed arms.
func runHasVaultPasswordSQL(r string) string {
	has := `bj.run_type = 'ansible' AND COALESCE(bj.vault_passwords_json, '[]') NOT IN ('', '[]')`
	return `(EXISTS (SELECT 1 FROM jobs bj WHERE COALESCE(` + r + `.job_uid, '') <> '' AND bj.uid = ` + r + `.job_uid
	                  AND ` + has + `)
	    OR EXISTS (SELECT 1 FROM jobs bj WHERE COALESCE(` + r + `.job_uid, '') = '' AND ` + r + `.setup_action IS NULL
	                  AND bj.source = COALESCE(NULLIF(` + r + `.job_source, ''), 'git') AND bj.name = ` + r + `.job_name
	                  AND ` + has + `))`
}

// RunDeliversMaterialSQL: the manifest would hand this run secret material or
// key material, so only a runner flagged allow_secret_injection may take it: a
// declared binding of the job or script (any kind), a per-run reference, a
// per-run SSH credential (connect-as, CA-3b), a become password, or (2.5.7) an
// Ansible Vault password.
func RunDeliversMaterialSQL(r string) string {
	return `(` + connectAsKeySQL(r) + `
	    OR ` + runBindingExistsSQL("mb", r, "(mb.ref_kind <> 'key' OR NOT "+RunScopeIsCertificateSQL(r)+")") + `
	    OR EXISTS (SELECT 1 FROM ` + runReferencesSQL(r) + ` mr
	                WHERE (json_extract(mr.value, '$.kind') IN ('secret', 'var')
	                       OR (json_extract(mr.value, '$.kind') = 'key' AND NOT ` + RunScopeIsCertificateSQL(r) + `))
	                  AND COALESCE(json_extract(mr.value, '$.name'), '') <> '')
	    OR ` + runHasBecomeSQL(r) + `
	    OR ` + runHasVaultPasswordSQL(r) + `)`
}

// RunDeliversFileSQL: the run writes key or secret FILES on the runner: an SSH
// key (declared, per-run or connect-as), a become password, an Ansible Vault
// password (2.5.7), or a secret bound
// for file delivery (reference_bindings.delivery, or "delivery": "file" on a
// per-run reference; written from RK5).
func RunDeliversFileSQL(r string) string {
	return `(` + RunBindsKeySQL(r) + `
	    OR ` + connectAsKeySQL(r) + `
	    OR ` + runHasBecomeSQL(r) + `
	    OR ` + runHasVaultPasswordSQL(r) + `
	    OR ` + runBindingExistsSQL("fb", r, "fb.ref_kind = 'secret' AND fb.delivery = 'file'") + `
	    OR EXISTS (SELECT 1 FROM ` + runReferencesSQL(r) + ` fr
	                WHERE json_extract(fr.value, '$.kind') = 'secret' AND json_extract(fr.value, '$.delivery') = 'file'))`
}

// RunRefusesDiskSQL: the installation's override, or the run's agency's own
// switch, refuses runners without memory-backed storage for this run.
func RunRefusesDiskSQL(r string) string {
	return `(COALESCE((SELECT value FROM settings WHERE key = '` + RefuseDiskStorageKey + `'), '') = 'true'
	    OR EXISTS (SELECT 1 FROM agencies da WHERE da.id = ` + r + `.owner_agency AND da.refuse_disk_storage = 1))`
}

// StorageRuleSQL (RK-10): the runner may receive this run's files. The local
// runner writes none (it dials from the server's memory), an agent that reports
// memory-backed storage may, and otherwise only when neither the run's agency
// nor the installation refuses disk, or the run writes no file. An agent that
// has not reported (NULL) is disk.
func StorageRuleSQL(r, runnerID string) string {
	return `(NOT EXISTS (SELECT 1 FROM runners sr WHERE sr.id = ` + runnerID + `
	                       AND sr.kind <> 'server' AND COALESCE(sr.secret_storage, '') <> 'memory')
	    OR NOT (` + RunRefusesDiskSQL(r) + ` AND ` + RunDeliversFileSQL(r) + `))`
}

// runNamesSQL is the run's agency NAMES as the resolver reads them
// (runref.RunAgencies, then marshalNames): its frozen agencies_json, and the
// built-in agency's name when that is empty.
func runNamesSQL(r string) string {
	return `(CASE WHEN COALESCE(` + r + `.agencies_json, '') IN ('', '[]')
	              THEN json_array((SELECT name FROM agencies WHERE id = 'global'))
	              ELSE ` + r + `.agencies_json END)`
}

// keyCandidateSQL: the ssh_credentials row aliased c is one the resolver
// (runref.lookupKeyID, pickOwned) would consider for this run: a member of one
// of the run's agencies, and owned by one of them (the built-in agency's own
// only for the built-in agency's run; a dangling owner by nobody's). Keys have
// no scope, so pickOwned's tier is this set and nothing narrows it further.
func keyCandidateSQL(c, r string) string {
	names := runNamesSQL(r)
	return `EXISTS (SELECT 1 FROM ssh_credential_agencies km JOIN agencies ka ON ka.id = km.agency_id
	                 WHERE km.credential_id = ` + c + `.id AND ka.name IN (SELECT value FROM json_each(` + names + `)))
	    AND (SELECT name FROM agencies WHERE id = ` + c + `.owner_agency) IN (SELECT value FROM json_each(` + names + `))`
}

// keyMissingSQL: label resolves, for this run, to exactly ONE key, and that key
// is restricted and not assigned to the runner. A label that resolves to none
// or to several is not this rule's (the manifest refuses it).
func keyMissingSQL(label, r, runnerID string) string {
	return `(SELECT CASE WHEN COUNT(*) = 1
	                     THEN MAX(kc.runner_restricted = 1 AND NOT EXISTS (
	                              SELECT 1 FROM runner_keys rk WHERE rk.credential_id = kc.id AND rk.runner_id = ` + runnerID + `))
	                     ELSE 0 END
	     FROM ssh_credentials kc WHERE kc.label = ` + label + ` AND ` + keyCandidateSQL("kc", r) + `) = 1`
}

// AssignmentRuleSQL (RK-6): no SSH key the run names — a declared binding of
// its job or script, a per-run reference, or connect-as — resolves to a
// restricted key the runner is not assigned. execspec.RunnerMayHoldKey is the
// same question asked of one row at delivery.
func AssignmentRuleSQL(r, runnerID string) string {
	return noKeyNamedSQL(r, func(label string) string { return keyMissingSQL(label, r, runnerID) })
}

// noKeyNamedSQL: none of the keys the run names — a declared binding of its
// job or script, a per-run reference, or connect-as — is one that missing
// says is missing. The three ways a run names a key, written once. On a
// certificate scope none is delivered (2.5.8 SC-23), so none is asked.
func noKeyNamedSQL(r string, missing func(label string) string) string {
	return `(` + RunScopeIsCertificateSQL(r) + ` OR (NOT ` + runBindingExistsSQL("ab", r, "ab.ref_kind = 'key' AND "+missing("ab.ref_name")) + `
	    AND NOT EXISTS (SELECT 1 FROM ` + runReferencesSQL(r) + ` ar
	                     WHERE json_extract(ar.value, '$.kind') = 'key'
	                       AND ` + missing("json_extract(ar.value, '$.name')") + `)
	    AND NOT (` + connectAsKeySQL(r) + ` AND ` + missing(r+".ssh_credential") + `)))`
}

// RunNamesUnheldKeySQL: the run aliased r names the key aliased c (a binding,
// a per-run reference or connect-as), its label resolves for the run to that
// one key as the claim resolves it, and c is restricted and assigned to no
// runner that exists. No runner can claim such a run (RK-7's notice,
// key_unassigned_in_use). Selected as unassignedKeysReason selects.
func RunNamesUnheldKeySQL(c, r string) string {
	return `NOT ` + RunScopeIsCertificateSQL(r) + ` AND ` + c + `.runner_restricted = 1
	   AND NOT EXISTS (SELECT 1 FROM runner_keys rk JOIN runners hr ON hr.id = rk.runner_id WHERE rk.credential_id = ` + c + `.id)
	   AND ` + c + `.label IN (` + runBindingNamesSQL("ab", r, "ab.ref_kind = 'key'") + `
	                    UNION SELECT json_extract(ar.value, '$.name') FROM ` + runReferencesSQL(r) + ` ar WHERE json_extract(ar.value, '$.kind') = 'key'
	                    UNION SELECT ` + r + `.ssh_credential WHERE COALESCE(` + r + `.ssh_credential, '') <> '')
	   AND ` + keyCandidateSQL(c, r) + `
	   AND (SELECT COUNT(*) FROM ssh_credentials k2 WHERE k2.label = ` + c + `.label AND ` + keyCandidateSQL("k2", r) + `) = 1`
}

// DeliveryRuleSQL is the whole rule. With the injection kill switch off an
// agent is handed nothing, so nothing is asked of it; the local runner still
// loads a connect-as key itself, and the assignment part still holds for it.
//
// 2.5.8 SC-12: the certificate rule is part of it in both forms. A
// certificate is not secret material handed over by injection (the agent
// makes the key; the server signs its public half), so the kill switch does
// not lift it.
//
// 2.5.8 SC5g: so is the setup run's (SetupRunRuleSQL), which is not about
// delivery either, but is read wherever the claim's rule is, in all three
// copies, from here.
func DeliveryRuleSQL(r, runnerID string, armed bool) string {
	return `(` + DeliveryCoreSQL(r, runnerID, armed) + ` AND ` + CertificateRuleSQL(r, runnerID) + ` AND ` + SetupRunRuleSQL(r, runnerID) + `)`
}

// SetupRunRuleSQL (2.5.8 SC-19; the review of SC5e, finding 12): a setup run
// (runs.setup_action) is handed the inventory Cronomicon builds from the
// scope's host records ("Answers" row 30) and a login, and an agent on its own
// inventory (runners.inventory 'local') is refused both by the manifest, so
// the run would fail there. The claim never hands it one; the setup route's
// no_ansible_runner counts the same agents. Binds the runner's id once.
func SetupRunRuleSQL(r, runnerID string) string {
	return `(` + r + `.setup_action IS NULL
	    OR NOT EXISTS (SELECT 1 FROM runners sir WHERE sir.id = ` + runnerID + ` AND sir.inventory = 'local'))`
}

// DeliveryCoreSQL is DeliveryRuleSQL without the certificate rule: the key
// assignments and, armed, the storage rule. UnclaimableReason asks the two
// apart, to name the one that fails (the review of SC3d, finding 1).
func DeliveryCoreSQL(r, runnerID string, armed bool) string {
	if armed {
		return `(` + AssignmentRuleSQL(r, runnerID) + ` AND ` + StorageRuleSQL(r, runnerID) + `)`
	}
	return `(NOT EXISTS (SELECT 1 FROM runners kr WHERE kr.id = ` + runnerID + ` AND kr.kind = 'server')
	    OR ` + AssignmentRuleSQL(r, runnerID) + `)`
}

// RunnerIDPlaceholders is how many times a fragment built with runnerID "?"
// binds it: the claim appends the claiming runner's id that many times.
func RunnerIDPlaceholders(fragment string) int { return strings.Count(fragment, "?") }

// RetiredRequirementTokens are requirement tokens no runner is asked for any
// more (RK-21: `vault`, the runner-local password file, which 2.5.7 removes).
// A run may still carry one (Git, or queued across the upgrade); the claim and
// both mirrors leave it out of "requires ⊆ capabilities".
var RetiredRequirementTokens = []string{"vault"}

// RequirementCountsSQL: the requirement token expr is one a runner is asked for.
func RequirementCountsSQL(expr string) string {
	quoted := make([]string, len(RetiredRequirementTokens))
	for i, t := range RetiredRequirementTokens {
		quoted[i] = "'" + t + "'"
	}
	return expr + ` NOT IN (` + strings.Join(quoted, ", ") + `)`
}

// RequirementCounts is RequirementCountsSQL in Go.
func RequirementCounts(tok string) bool { return !slices.Contains(RetiredRequirementTokens, tok) }

// FreezeRuleSQL (2.5.9 FO-13): no freeze in force stops the run aliased r
// from being taken. A freeze is judged at production only until 2.5.9; a run
// already queued when one came into force was taken by the next runner. Since
// then the claim, its two mirrors and the scheduler's freeze tick (which ends
// such a run, skipped) read this one rule. Exempt: a step of a workflow run
// already running (question 267: it finishes), and a run started through a
// freeze (it carries runs.freeze_override): once a person has started a run
// during a freeze it goes ahead, whatever happens while it waits for a
// runner: midnight, the freeze lifted or saved again, another freeze (the
// owner, 2026-12-10, replacing "a freeze that comes into force after the
// override stops it"). The run's agency is its stamped owner
// (runs.owner_agency).
//
// Binds two values, FreezeArgs's, in order: 1 when the installation freeze is
// in effect, and the JSON list of every agency's freeze calendars holding
// today ([{"a": agency id, "u": uid, "d": day}]; only "a" is read). Values,
// never text: the claim's statement is prepared once.
func FreezeRuleSQL(r string) string {
	return `(` + r + `.workflow_run_id IS NOT NULL OR COALESCE(` + r + `.freeze_override, '') <> '' OR (
	    ? = 0
	    AND NOT EXISTS (SELECT 1 FROM json_each(?) fzc
	                     WHERE json_extract(fzc.value, '$.a') = COALESCE(` + r + `.owner_agency, 'global'))))`
}

// FreezeArgs are FreezeRuleSQL's values for the freezes in force.
func FreezeArgs(f calendar.FreezesNow) []any {
	on := 0
	if f.Installation != nil {
		on = 1
	}
	type cal struct {
		A string `json:"a"`
		U string `json:"u"`
		D string `json:"d"`
	}
	cals := make([]cal, 0, len(f.Calendars))
	for _, c := range f.Calendars {
		cals = append(cals, cal{A: c.AgencyID, U: c.UID, D: c.Day})
	}
	b, _ := json.Marshal(cals)
	return []any{on, string(b)}
}

// FreezesNowForClaim is the freezes in force now, as the claim, its mirrors
// and the tick judge them. A read that fails is none, logged by the caller
// (fail-open, as at production, FO-13): a freeze the process cannot read
// must not stop every run.
func FreezesNowForClaim(ctx context.Context, database *sql.DB) (calendar.FreezesNow, error) {
	return calendar.ReadFreezesNow(ctx, database, time.Now(), nil)
}

// Reasons a run a freeze stops waits (2.5.9 FO-13), for the run's hint until
// the freeze tick ends it.
const (
	ReasonFrozenInstallation = "the installation freeze came into force before a runner took it: it is not started, and is ended as skipped"
	ReasonFrozenCalendar     = "a freeze calendar of its agency holds today, and it came into force before a runner took it: it is not started, and is ended as skipped"
)

// RunFrozen reports whether the freezes in force stop run runID (the rule
// above, over its row), and which reason says so: the installation's when it
// is the one not overridden, else the calendar's.
func RunFrozen(ctx context.Context, database *sql.DB, runID string, f calendar.FreezesNow) (bool, string, error) {
	if !f.Any() {
		return false, "", nil
	}
	var allowed, instAllowed bool
	args := append(FreezeArgs(f), runID)
	none := FreezeArgs(calendar.FreezesNow{Installation: f.Installation})
	args = append(none, args...)
	err := database.QueryRowContext(ctx, `SELECT `+FreezeRuleSQL("r")+`, `+FreezeRuleSQL("r")+` FROM runs r WHERE r.id = ?`,
		args...).Scan(&instAllowed, &allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	if err != nil || allowed {
		return false, "", err
	}
	if !instAllowed {
		return true, ReasonFrozenInstallation, nil
	}
	return true, ReasonFrozenCalendar, nil
}

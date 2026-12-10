package settings

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ResetSmith/cronomicon/internal/execspec"
)

// A scope's choice of how its hosts are reached (2.5.8 SC-8): "key", the
// default, or "certificate". An operator overlay like its runners and tags,
// changed by configureApp on the scope's agency.
//
// The switch to certificates is refused while the installation has them off
// (SC-18), while the scope's agency has no active issuer, when the scope lists
// no hosts (every host being ready would hold with nothing tested), when a
// host names a bastion (bastions go in 2.6.0, and a hop is offered what the
// target is offered, SC-22), and when a runner bound to the scope holds no
// grant for it (its runs would wait for ever). That every host is READY is
// SC5's (the readiness table). Switching back to "key" is allowed at any time.
// A certificate scope stays in its agency, and is not renamed while runs wait
// under its name (a run carries its scope by name).

const (
	SSHAuthKey         = "key"
	SSHAuthCertificate = "certificate"
)

var (
	// ErrScopeListsNoHosts: 422 scope_lists_no_hosts.
	ErrScopeListsNoHosts = errors.New("the scope lists no hosts: a scope switches to certificates once its hosts are listed and ready")
	// ErrCertificateScopeFixed: 409 certificate_scope_fixed.
	ErrCertificateScopeFixed = errors.New("a scope that logs in with certificates stays in its agency (its CA and grants are the agency's): switch it back to keys before moving it")
	// ErrSetupRunBusy: 409 setup_run_busy. The scope has a setup run waiting
	// or running: one at a time, and no switch between keys and certificates
	// under one (the review of 2.5.8, item 1: a Retire started for
	// certificates and taken after a switch back to keys would log in with
	// the agent account's own identity and remove the keys the scope uses).
	ErrSetupRunBusy = errors.New("the scope has a setup run waiting or running: cancel it or let it finish first")
)

// ScopeSetupRunBusy reports whether the scope (by name, in its owner agency,
// an id) has a setup run queued or running. Read by the agency's id on the
// run (runs.owner_agency, stamped from the scope's one agency), which a
// rename of the agency does not change. The setup route and the switch ask it.
func ScopeSetupRunBusy(ctx context.Context, q rowQuerier, scopeName, owner string) (bool, error) {
	var busy int
	if err := q.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM runs WHERE scope = ? AND owner_agency = ? AND setup_action IS NOT NULL
		                  AND status IN ('queued', 'running'))`, scopeName, owner).Scan(&busy); err != nil {
		return false, err
	}
	return busy == 1, nil
}

// ActiveSetupRun is the setup run holding a scope's one setup slot (queued
// or running), as its panel shows it with a Stop (2.5.9 FOa).
type ActiveSetupRun struct {
	TraceID      string `json:"traceId"`
	Action       string `json:"action"`
	Status       string `json:"status"`
	TriggeredBy  string `json:"triggeredBy,omitempty"`
	CreatedAt    string `json:"createdAt,omitempty"`
	StartedAt    string `json:"startedAt,omitempty"`
	RunnerName   string `json:"runnerName,omitempty"`
	QueuedReason string `json:"queuedReason,omitempty"`
}

// setupRunOfScopeSQL: the setup run aliased r is of the scope (?1 its id, ?2
// its name, ?3 its owner): by the id it recorded (2.5.9 FOa, the review of
// 2.5.8, item 12), else, for a run that recorded none, by name and owner as
// ScopeSetupRunBusy reads it.
const setupRunOfScopeSQL = `r.setup_action IS NOT NULL
	   AND (CASE WHEN json_valid(r.override_json) THEN COALESCE(json_extract(r.override_json, '$.setup.scopeId'), '') ELSE '' END = ?1
	        OR (r.scope = ?2 AND r.owner_agency = ?3))`

// ScopeActiveSetupRun is the scope's waiting or running setup run, nil for none.
func ScopeActiveSetupRun(ctx context.Context, q rowQuerier, scopeID, scopeName, owner string) (*ActiveSetupRun, error) {
	var a ActiveSetupRun
	err := q.QueryRowContext(ctx, `
		SELECT r.id, r.setup_action, r.status, COALESCE(r.triggered_by, ''), COALESCE(r.created_at, ''), COALESCE(r.started_at, ''),
		       COALESCE(r.runner_name, ''), COALESCE(r.queued_reason, '')
		  FROM runs r
		 WHERE r.status IN ('queued', 'running') AND `+setupRunOfScopeSQL+`
		 ORDER BY r.created_at, r.id LIMIT 1`, scopeID, scopeName, owner).
		Scan(&a.TraceID, &a.Action, &a.Status, &a.TriggeredBy, &a.CreatedAt, &a.StartedAt, &a.RunnerName, &a.QueuedReason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// SetupRunOfScope reports whether run traceID is a setup run of the scope
// (whatever its status), with its status and started_at.
func SetupRunOfScope(ctx context.Context, q rowQuerier, traceID, scopeID, scopeName, owner string) (ok bool, a ActiveSetupRun, err error) {
	err = q.QueryRowContext(ctx, `
		SELECT r.id, r.setup_action, r.status, COALESCE(r.started_at, ''), COALESCE(r.runner_name, '')
		  FROM runs r WHERE r.id = ?4 AND `+setupRunOfScopeSQL, scopeID, scopeName, owner, traceID).
		Scan(&a.TraceID, &a.Action, &a.Status, &a.StartedAt, &a.RunnerName)
	if errors.Is(err, sql.ErrNoRows) {
		return false, a, nil
	}
	return err == nil, a, err
}

// ErrBastionHostNeedsKey names the scope's hosts behind a bastion: 422
// bastion_host_needs_key (SC-22).
type ErrBastionHostNeedsKey struct{ Hosts []string }

func (e *ErrBastionHostNeedsKey) Error() string {
	return fmt.Sprintf("hosts %s are reached through a bastion, which is never offered a certificate (bastions are removed in 2.6.0): "+
		"move them to a scope that logs in with keys, or place an agent inside their network", strings.Join(e.Hosts, ", "))
}

// ErrBoundRunnerWithoutGrant names the scope's bound runners that hold no
// grant for it: 422 bound_runner_without_grant.
type ErrBoundRunnerWithoutGrant struct{ Runners []string }

func (e *ErrBoundRunnerWithoutGrant) Error() string {
	return fmt.Sprintf("runners %s are bound to the scope and hold no certificate grant for it: its runs would wait for ever. "+
		"Grant them a login on the scope first, or unbind them", strings.Join(e.Runners, ", "))
}

// SetScopeSSHAuth switches a scope between keys and certificates (SC-8). The
// caller has authorized configureApp on the scope's agency.
func SetScopeSSHAuth(ctx context.Context, database *sql.DB, scopeID, auth, actor string) (*Scope, error) {
	if auth != SSHAuthKey && auth != SSHAuthCertificate {
		return nil, fmt.Errorf("%w: sshAuth is %q or %q", ErrValidation, SSHAuthKey, SSHAuthCertificate)
	}
	var name, owner, current string
	err := database.QueryRowContext(ctx, `SELECT name, owner_agency, ssh_auth FROM scopes WHERE id = ?`, scopeID).Scan(&name, &owner, &current)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read scope: %w", err)
	}
	if current == auth {
		return GetScope(ctx, database, scopeID)
	}
	// Said first, before the switch's other refusals: whatever else holds, a
	// waiting setup run must be dealt with (asked again in the transaction).
	if busy, err := ScopeSetupRunBusy(ctx, database, name, owner); err != nil {
		return nil, fmt.Errorf("read the scope's setup runs: %w", err)
	} else if busy {
		return nil, ErrSetupRunBusy
	}
	if auth == SSHAuthCertificate {
		if err := certificateSwitchAllowed(ctx, database, scopeID, name, owner); err != nil {
			return nil, err
		}
	}
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// Read in the transaction that writes the switch, so a setup run that is
	// queued now is seen (the review of 2.5.8, item 1). A run whose route read
	// the scope before this commits is refused at its handover instead
	// (runref.RefuseDispatch).
	if busy, err := ScopeSetupRunBusy(ctx, tx, name, owner); err != nil {
		return nil, fmt.Errorf("read the scope's setup runs: %w", err)
	} else if busy {
		return nil, ErrSetupRunBusy
	}
	if _, err := tx.ExecContext(ctx, `UPDATE scopes SET ssh_auth = ?, last_modified_by = ?, last_modified_at = ? WHERE id = ?`,
		auth, actor, time.Now().UTC().Format(time.RFC3339), scopeID); err != nil {
		return nil, fmt.Errorf("set the scope's SSH authentication: %w", err)
	}
	// A switch back to keys clears the scope's retired keys ("Answers" row
	// 21): putting them back raises no "retired key present again".
	if auth == SSHAuthKey {
		for _, q := range []string{`DELETE FROM scope_retired_keys WHERE scope_id = ?`,
			`DELETE FROM scope_host_readings WHERE scope_id = ? AND kind IN ('retire', 'retired_key')`} {
			if _, err := tx.ExecContext(ctx, q, scopeID); err != nil {
				return nil, fmt.Errorf("set the scope's SSH authentication: %w", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("set the scope's SSH authentication: %w", err)
	}
	audit(ctx, database, owner, actor, "Scopes", "ssh-auth", name, "from="+current+" to="+auth)
	return GetScope(ctx, database, scopeID)
}

// runnerMayServeCertificateScope refuses binding a runner to a certificate
// scope when it could never take its runs: the local runner, or a runner with
// no grant for the scope (the review of SC3c, finding 2: the switch refused
// this state, and a later bind or Replace recreated it).
func runnerMayServeCertificateScope(ctx context.Context, q rowQuerier, scopeID, runnerID, runnerName string) error {
	var cert, ok int
	if err := q.QueryRowContext(ctx, `
		SELECT sc.ssh_auth = 'certificate',
		       EXISTS (SELECT 1 FROM runners rn WHERE rn.id = ? AND rn.kind <> 'server')
		       AND EXISTS (SELECT 1 FROM runner_cert_grants g
		                    WHERE g.runner_id = ? AND g.agency_id = sc.owner_agency AND (g.scope_id = sc.id OR g.scope_id = ''))
		  FROM scopes sc WHERE sc.id = ?`, runnerID, runnerID, scopeID).Scan(&cert, &ok); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if cert == 1 && ok == 0 {
		return &ErrBoundRunnerWithoutGrant{Runners: []string{runnerName}}
	}
	return nil
}

// certificateSwitchAllowed holds the switch's refusals, in the order a person
// fixes them: the installation, the agency's issuer, the hosts, the runners.
func certificateSwitchAllowed(ctx context.Context, database *sql.DB, scopeID, name, owner string) error {
	on, err := SSHCertificatesEnabled(ctx, database)
	if err != nil {
		return err
	}
	if !on {
		return ErrSSHCertificatesOff
	}
	var issuers int
	if err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM agency_ssh_issuers WHERE agency_id = ? AND slot = 'active'`, owner).
		Scan(&issuers); err != nil {
		return err
	}
	if issuers == 0 {
		return ErrNoSSHIssuer
	}
	hosts, err := execspec.ScopeHosts(ctx, database, owner, name)
	if err != nil {
		return err
	}
	if len(hosts) == 0 {
		return ErrScopeListsNoHosts
	}
	var behind []string
	for _, h := range hosts {
		t, err := execspec.HostByName(ctx, database, owner, name, h)
		if err != nil {
			return err
		}
		if t != nil && strings.TrimSpace(t.Via) != "" {
			behind = append(behind, h)
		}
	}
	if len(behind) > 0 {
		return &ErrBastionHostNeedsKey{Hosts: behind}
	}
	// SC-19: every host ready for the active CA, as its latest certificate
	// connection test showed.
	notReady, err := scopeNotReady(ctx, database, scopeID, owner)
	if err != nil {
		return err
	}
	if len(notReady) > 0 {
		return &ErrHostsNotReady{Hosts: notReady}
	}
	rows, err := database.QueryContext(ctx, `
		SELECT COALESCE(NULLIF(rn.name, ''), NULLIF(sr.runner_name, ''), sr.runner_id)
		  FROM scope_runners sr LEFT JOIN runners rn ON rn.id = sr.runner_id
		 WHERE sr.scope_id = ?
		   AND NOT EXISTS (SELECT 1 FROM runner_cert_grants g
		                    WHERE g.runner_id = sr.runner_id AND g.agency_id = ? AND (g.scope_id = sr.scope_id OR g.scope_id = ''))
		 ORDER BY 1`, scopeID, owner)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ungranted []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			return err
		}
		ungranted = append(ungranted, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(ungranted) > 0 {
		return &ErrBoundRunnerWithoutGrant{Runners: ungranted}
	}
	return nil
}

// CertificateScopeMoving is certificateScopeMoving for the route, which asks
// it before a move's repair step (the review of SC3c, finding 4).
func CertificateScopeMoving(ctx context.Context, database *sql.DB, scopeID, target string) error {
	return certificateScopeMoving(ctx, database, scopeID, target)
}

// certificateScopeUnchanged reports whether a write would leave a certificate
// scope exactly where it is: owned by target, a member of target alone. The
// membership writers then skip it, since their DELETE-and-INSERT passes the
// scope through the built-in agency for a moment, which the trigger
// scopes_certificate_stays refuses (the review of SC3c, finding 1).
func certificateScopeUnchanged(ctx context.Context, q rowQuerier, scopeID, target string) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM scopes sc
		 WHERE sc.id = ? AND sc.ssh_auth = 'certificate' AND sc.owner_agency = ?
		   AND (SELECT COUNT(*) FROM scope_agencies sa WHERE sa.scope_id = sc.id) = 1
		   AND EXISTS (SELECT 1 FROM scope_agencies sa WHERE sa.scope_id = sc.id AND sa.agency_id = ?)`, scopeID, target, target).Scan(&n)
	return n > 0, err
}

// mapCertificateScopeFixed turns the trigger's refusal into the writers' own.
func mapCertificateScopeFixed(err error) error {
	if err != nil && strings.Contains(err.Error(), "certificate_scope_fixed") {
		return ErrCertificateScopeFixed
	}
	return err
}

// certificateScopeMoving refuses moving a certificate scope to another agency.
func certificateScopeMoving(ctx context.Context, q rowQuerier, scopeID, target string) error {
	var owner, auth string
	err := q.QueryRowContext(ctx, `SELECT owner_agency, ssh_auth FROM scopes WHERE id = ?`, scopeID).Scan(&owner, &auth)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if auth == SSHAuthCertificate && owner != target {
		return ErrCertificateScopeFixed
	}
	return nil
}

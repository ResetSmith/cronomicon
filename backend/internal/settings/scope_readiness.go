package settings

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/execspec"
)

// A scope's way to certificates (2.5.8 SC-19 to SC-21): its break-glass key,
// what certificate connection tests showed of its hosts (readiness), and what
// its setup runs read on them. Tables of migration 1850.

// Readiness states of a host (scope_readiness.state, and the derived ones).
const (
	ReadyReady            = "ready"
	ReadyDoesNotTrust     = "does_not_trust"
	ReadyHostKeyUntrusted = "host_key_untrusted"
	ReadyBehindBastion    = "behind_bastion"
	ReadyUnreachable      = "unreachable"
	// Derived, never stored:
	ReadyFIPSEd25519 = "fips_ed25519" // in FIPS mode: not ready for an ed25519 CA
	ReadyNotTested   = "not_tested"
)

// ErrHostsNotReady refuses a scope's switch to certificates while a host is
// not ready for the agency's active CA (SC-19: the switch is offered once
// every host is). Handlers answer 422 `hosts_not_ready` with the hosts.
type ErrHostsNotReady struct {
	Hosts []HostReadiness
}

func (e *ErrHostsNotReady) Error() string {
	names := make([]string, 0, len(e.Hosts))
	for _, h := range e.Hosts {
		names = append(names, h.Host+" ("+h.State+")")
	}
	return "not every host of the scope is ready for the agency's CA: " + strings.Join(names, ", ") +
		": run Prepare hosts, then a connection test with a certificate"
}

// BreakGlassKey is a scope's break-glass public key (SC-21).
type BreakGlassKey struct {
	PublicKey   string `json:"publicKey"`
	Fingerprint string `json:"fingerprint"`
	RecordedBy  string `json:"recordedBy"`
	RecordedAt  string `json:"recordedAt"`
}

// RecordScopeBreakGlass records the public half of a scope's break-glass key
// (configureApp on the scope's agency, the route's). It must be one
// authorized_keys line with no options; private material is refused. The
// previous key is kept as replaced, so the next setup run removes its line.
func RecordScopeBreakGlass(ctx context.Context, database *sql.DB, scopeID, line, actor string) (*BreakGlassKey, error) {
	line = strings.TrimSpace(line)
	if strings.Contains(line, "PRIVATE KEY") {
		return nil, fmt.Errorf("%w: that is a private key: record only the public half (the agency keeps the private half offline)", ErrValidation)
	}
	if strings.ContainsAny(line, "\r\n") {
		return nil, fmt.Errorf("%w: one public key line", ErrValidation)
	}
	pub, comment, options, rest, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return nil, fmt.Errorf("%w: not a public key line: %v", ErrValidation, err)
	}
	if len(options) > 0 || len(rest) > 0 {
		return nil, fmt.Errorf("%w: a break-glass key carries no options", ErrValidation)
	}
	if _, isCert := pub.(*ssh.Certificate); isCert {
		return nil, fmt.Errorf("%w: a break-glass key is a plain public key, not a certificate", ErrValidation)
	}
	// The comment is dropped: it is free text a setup run would carry to
	// every host, and says nothing the fingerprint does not (the review of
	// SC5, finding 2).
	_ = comment
	clean := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
	fp := ssh.FingerprintSHA256(pub)
	now := time.Now().UTC().Format(time.RFC3339)
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var owner, name string
	if err := tx.QueryRowContext(ctx, `SELECT owner_agency, name FROM scopes WHERE id = ?`, scopeID).Scan(&owner, &name); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE scope_break_glass SET replaced_at = ? WHERE scope_id = ? AND replaced_at IS NULL AND fingerprint <> ?`,
		now, scopeID, fp); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO scope_break_glass (scope_id, public_key, fingerprint, recorded_by, recorded_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (scope_id, fingerprint) DO UPDATE SET public_key = excluded.public_key, replaced_at = NULL,
		       recorded_by = excluded.recorded_by, recorded_at = excluded.recorded_at`, scopeID, clean, fp, actor, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	audit(ctx, database, owner, actor, "Scopes", "break-glass-key", name, "fingerprint="+fp)
	return &BreakGlassKey{PublicKey: clean, Fingerprint: fp, RecordedBy: actor, RecordedAt: now}, nil
}

// ScopeBreakGlass is a scope's current break-glass key (nil with none) and the
// public keys of those it replaced.
func ScopeBreakGlass(ctx context.Context, q rowsQuerier, scopeID string) (*BreakGlassKey, []string, error) {
	rows, err := q.QueryContext(ctx, `SELECT public_key, fingerprint, recorded_by, recorded_at, replaced_at IS NOT NULL
		FROM scope_break_glass WHERE scope_id = ? ORDER BY recorded_at`, scopeID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var cur *BreakGlassKey
	var prev []string
	for rows.Next() {
		var k BreakGlassKey
		var replaced bool
		if err := rows.Scan(&k.PublicKey, &k.Fingerprint, &k.RecordedBy, &k.RecordedAt, &replaced); err != nil {
			return nil, nil, err
		}
		if replaced {
			prev = append(prev, k.PublicKey)
		} else {
			cur = &k
		}
	}
	return cur, prev, rows.Err()
}

// RecordCertTestReadiness writes what a finished certificate connection test
// showed of each host of its scope, for the CA it was signed by, in the
// caller's transaction (the test's answer). A host is ready when any login
// connected; behind a bastion when the server refused it for that; otherwise
// its strongest answer.
func RecordCertTestReadiness(ctx context.Context, tx *sql.Tx, testID string) error {
	var scope, owner, caFP, runnerID sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT scope, owner_agency, ca_fingerprint, runner_id FROM runner_tests WHERE id = ? AND auth = 'certificate'`, testID).
		Scan(&scope, &owner, &caFP, &runnerID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	var scopeID string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM scopes WHERE name = ? AND owner_agency = ?`, scope.String, owner.String).Scan(&scopeID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil // the scope went meanwhile
		}
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT host, result, COALESCE(detail, '') FROM runner_test_hosts WHERE test_id = ? ORDER BY host, login`, testID)
	if err != nil {
		return err
	}
	type acc struct {
		results []string
		detail  string
	}
	per := map[string]*acc{}
	var order []string
	for rows.Next() {
		var host, result, detail string
		if err := rows.Scan(&host, &result, &detail); err != nil {
			rows.Close()
			return err
		}
		a := per[host]
		if a == nil {
			a = &acc{}
			per[host] = a
			order = append(order, host)
		}
		a.results = append(a.results, result)
		if detail != "" && a.detail == "" {
			a.detail = detail
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, host := range order {
		a := per[host]
		state := ReadyUnreachable
		switch {
		case slices.Contains(a.results, "connected"):
			state, a.detail = ReadyReady, ""
		case slices.Contains(a.results, "refused") && strings.Contains(a.detail, "bastion"):
			state = ReadyBehindBastion
		case slices.Contains(a.results, "host_key_untrusted"):
			state = ReadyHostKeyUntrusted
		case allAre(a.results, "auth_refused"):
			state = ReadyDoesNotTrust
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO scope_readiness (scope_id, host, ca_fingerprint, state, detail, test_id, runner_id, at)
			VALUES (?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?)
			ON CONFLICT (scope_id, host, ca_fingerprint) DO UPDATE SET state = excluded.state, detail = excluded.detail,
			       test_id = excluded.test_id, runner_id = excluded.runner_id, at = excluded.at`,
			scopeID, host, caFP.String, state, a.detail, testID, runnerID.String, now); err != nil {
			return err
		}
	}
	return nil
}

func allAre(xs []string, v string) bool {
	if len(xs) == 0 {
		return false
	}
	for _, x := range xs {
		if x != v {
			return false
		}
	}
	return true
}

// HostReadiness is one host of a scope's readiness table (SC-19, SC-21).
type HostReadiness struct {
	Host          string `json:"host"`
	State         string `json:"state"`
	Detail        string `json:"detail,omitempty"`
	CAFingerprint string `json:"caFingerprint"`
	TestedAt      string `json:"testedAt,omitempty"`
	// FIPS is the latest setup run's reading of the host (nil: none yet).
	FIPS *bool `json:"fips,omitempty"`
	// BreakGlass is the latest reading of the scope's break-glass key on the
	// host: present / absent, for BreakGlassFingerprint ("" with none).
	BreakGlass            string `json:"breakGlass,omitempty"`
	BreakGlassFingerprint string `json:"breakGlassFingerprint,omitempty"`
	// RetiredPresent are the retired keys a later run found back on the host
	// ("retired key present again"; it does not count against ready).
	RetiredPresent []string `json:"retiredPresent,omitempty"`
	// Retire is Retire's read-back per retired key: gone / present /
	// not_confirmed.
	Retire map[string]string `json:"retire,omitempty"`
	// Notes are what the latest setup run that set the host up noted on it
	// (SC5g): a binary KRL RevokedKeys first, which the screen must not bury.
	Notes []SetupNote `json:"notes,omitempty"`
}

// ScopeReadiness is the readiness table of a scope for the CA of
// caFingerprint (algorithm alg): one row per host the scope lists.
func ScopeReadiness(ctx context.Context, database *sql.DB, scopeID, caFingerprint, alg string) ([]HostReadiness, error) {
	var owner, name string
	if err := database.QueryRowContext(ctx, `SELECT owner_agency, name FROM scopes WHERE id = ?`, scopeID).Scan(&owner, &name); err != nil {
		return nil, err
	}
	hosts, err := execspec.ScopeHosts(ctx, database, owner, name)
	if err != nil {
		return nil, err
	}
	bg, _, err := ScopeBreakGlass(ctx, database, scopeID)
	if err != nil {
		return nil, err
	}
	out := make([]HostReadiness, 0, len(hosts))
	for _, h := range hosts {
		r := HostReadiness{Host: h, State: ReadyNotTested, CAFingerprint: caFingerprint}
		var state, detail, at sql.NullString
		err := database.QueryRowContext(ctx, `SELECT state, detail, at FROM scope_readiness WHERE scope_id = ? AND host = ? AND ca_fingerprint = ?`,
			scopeID, h, caFingerprint).Scan(&state, &detail, &at)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if state.Valid {
			r.State, r.Detail, r.TestedAt = state.String, detail.String, at.String
		}
		t, err := execspec.HostByName(ctx, database, owner, name, h)
		if err != nil {
			return nil, err // fail closed: never "not behind a bastion" on a guess
		}
		if t != nil && strings.TrimSpace(t.Via) != "" {
			r.State, r.Detail = ReadyBehindBastion, "reached through the bastion "+t.Via
		}
		readings, err := database.QueryContext(ctx, `SELECT kind, subject, state, COALESCE(detail, '') FROM scope_host_readings WHERE scope_id = ? AND host = ?
			ORDER BY kind, CASE WHEN subject = '`+NoteRevokedKeysBinary+`' THEN 0 ELSE 1 END, subject`, scopeID, h)
		if err != nil {
			return nil, err
		}
		for readings.Next() {
			var kind, subject, st, detail string
			if err := readings.Scan(&kind, &subject, &st, &detail); err != nil {
				readings.Close()
				return nil, err
			}
			switch kind {
			case "fips":
				on := st == "on"
				r.FIPS = &on
			case "break_glass":
				if bg != nil && subject == bg.Fingerprint {
					r.BreakGlass, r.BreakGlassFingerprint = st, subject
				}
			case "retired_key":
				if st == "present_again" {
					r.RetiredPresent = append(r.RetiredPresent, subject)
				}
			case "note":
				r.Notes = append(r.Notes, SetupNote{Subject: subject, State: st, Detail: detail})
			case "retire":
				if r.Retire == nil {
					r.Retire = map[string]string{}
				}
				r.Retire[subject] = st
			}
		}
		readings.Close()
		if err := readings.Err(); err != nil {
			return nil, err
		}
		if r.FIPS != nil && *r.FIPS && alg == "ed25519" && r.State != ReadyBehindBastion {
			r.State, r.Detail = ReadyFIPSEd25519, "the host is in FIPS mode, and the CA is ed25519"
		}
		out = append(out, r)
	}
	return out, nil
}

// scopeNotReady is the hosts of a scope not ready for the agency's active CA.
func scopeNotReady(ctx context.Context, database *sql.DB, scopeID, owner string) ([]HostReadiness, error) {
	var fp, alg string
	if err := database.QueryRowContext(ctx, `
		SELECT c.fingerprint, c.algorithm FROM agency_ssh_issuers i JOIN agency_ssh_cas c ON c.id = i.ca_id
		 WHERE i.agency_id = ? AND i.slot = 'active'`, owner).Scan(&fp, &alg); err != nil {
		return nil, err
	}
	all, err := ScopeReadiness(ctx, database, scopeID, fp, alg)
	if err != nil {
		return nil, err
	}
	var not []HostReadiness
	for _, h := range all {
		if h.State != ReadyReady {
			not = append(not, h)
		}
	}
	return not, nil
}

// RetiredKey is a static key a Retire run removed from a scope's hosts.
type RetiredKey struct {
	Fingerprint     string `json:"fingerprint"`
	PublicKey       string `json:"publicKey"`
	CredentialLabel string `json:"credentialLabel,omitempty"`
	RetiredBy       string `json:"retiredBy"`
	RetiredAt       string `json:"retiredAt"`
	// Revoked: the key is closed to every runner now (restricted, assigned
	// to none: what Retire's revoke, RK-14, leaves). False for a key Retire
	// kept because something else used it, one assigned again since, or one
	// no longer stored (2.5.8 SC6f; the review of SC6, finding 9).
	Revoked bool `json:"revoked"`
}

// ScopeRetiredKeys lists the keys a scope retired (SC-19, SC-20).
func ScopeRetiredKeys(ctx context.Context, q rowsQuerier, scopeID string) ([]RetiredKey, error) {
	rows, err := q.QueryContext(ctx, `SELECT k.fingerprint, k.public_key, COALESCE(k.credential_label, ''), k.retired_by, k.retired_at,
		       EXISTS (SELECT 1 FROM ssh_credentials c WHERE c.id = k.credential_id AND c.runner_restricted = 1
		                  AND NOT EXISTS (SELECT 1 FROM runner_keys rk WHERE rk.credential_id = c.id))
		  FROM scope_retired_keys k WHERE k.scope_id = ? ORDER BY k.retired_at, k.fingerprint`, scopeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RetiredKey{}
	for rows.Next() {
		var k RetiredKey
		if err := rows.Scan(&k.Fingerprint, &k.PublicKey, &k.CredentialLabel, &k.RetiredBy, &k.RetiredAt, &k.Revoked); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

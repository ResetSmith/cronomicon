package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/timetext"
)

// Certificate grants and source addresses (2.5.8 SC-9, SC-15, SC-25).
//
// A grant says which runner may be certified for which login name (a
// principal) on one scope of its agency, or on every scope of it (scope id
// ""). It is RK's assignment restated for a login name: the record has no
// foreign key to runners (it outlives the runner, and Restore placement
// carries it, SC-9), and a runner's change of owner drops it with a trigger
// (runners_owner_changed_drops_cert_grants, migration 1810). Removing a grant
// is the revoke (SC-15): the runner's unexpired certificates under it are
// stamped revoked, unless a grant it keeps still covers them.

var (
	// ErrRunnerNotFound: no such runner.
	ErrRunnerNotFound = errors.New("runner not found")
	// ErrLocalRunnerNoCertificates refuses a grant to the local runner: it
	// takes no certificate runs in 2.5.8 (SC-12, "Noticed, not planned").
	ErrLocalRunnerNoCertificates = fmt.Errorf("%w: the local runner takes no certificate runs; grant an agent of the agency", ErrValidation)
)

// loginNameRE is a principal: a plain login name (question 240), as Linux
// and the stores take one, and never with a comma or space (a store reads a
// comma as a list separator, SC2a).
var loginNameRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,31}$`)

// ValidLoginName refuses a principal that is not one plain login name.
func ValidLoginName(p string) error {
	if !loginNameRE.MatchString(p) || p == "." || p == ".." {
		return fmt.Errorf("%w: %q is not a login name (letters, digits, '_', '.', '-'; at most 32)", ErrValidation, p)
	}
	return nil
}

// CertGrant is one grant.
type CertGrant struct {
	RunnerID   string `json:"runnerId"`
	RunnerName string `json:"runnerName"`
	ScopeID    string `json:"scopeId"`
	ScopeName  string `json:"scopeName"` // "" for every scope of the agency
	// ScopeGone: the scope is gone, or no longer the grant's agency's (a
	// prune, a move). The grant grants nothing; it is shown so it can be
	// removed (the review of SC3b, finding 5).
	ScopeGone bool   `json:"scopeGone,omitempty"`
	Principal string `json:"principal"`
	AgencyID  string `json:"agencyId"`
	GrantedBy string `json:"grantedBy"`
	GrantedAt string `json:"grantedAt"`
}

// CertGrantInput is one grant asked for: a scope id ("" for every scope of
// the runner's agency) and a principal.
type CertGrantInput struct {
	ScopeID   string `json:"scopeId"`
	Principal string `json:"principal"`
}

// CertGrantsChange is what SetRunnerCertGrants did.
type CertGrantsChange struct {
	Added, Removed []CertGrantInput
	// Revoked is how many of the runner's unexpired certificates the
	// removals stamped revoked (SC-15).
	Revoked int
}

type runnerFacts struct{ name, owner, kind string }

func readRunnerFacts(ctx context.Context, q rowQuerier, runnerID string) (runnerFacts, error) {
	var f runnerFacts
	err := q.QueryRowContext(ctx, `SELECT name, COALESCE(owner_agency, ''), COALESCE(kind, 'agent') FROM runners WHERE id = ?`, runnerID).
		Scan(&f.name, &f.owner, &f.kind)
	if errors.Is(err, sql.ErrNoRows) {
		return f, ErrRunnerNotFound
	}
	return f, err
}

// ListRunnerCertGrants lists a runner's grants, every-scope grants first, then
// by scope name and principal.
func ListRunnerCertGrants(ctx context.Context, database *sql.DB, runnerID string) ([]CertGrant, error) {
	rows, err := database.QueryContext(ctx, `
		SELECT g.runner_id, g.runner_name, g.scope_id, COALESCE(sc.name, ''), g.principal, g.agency_id, g.granted_by, g.granted_at,
		       g.scope_id <> '' AND NOT EXISTS (SELECT 1 FROM scope_agencies sa WHERE sa.scope_id = g.scope_id AND sa.agency_id = g.agency_id)
		  FROM runner_cert_grants g LEFT JOIN scopes sc ON sc.id = g.scope_id AND g.scope_id <> ''
		 WHERE g.runner_id = ?
		 ORDER BY g.scope_id <> '', COALESCE(sc.name, ''), g.principal`, runnerID)
	if err != nil {
		return nil, fmt.Errorf("list certificate grants: %w", err)
	}
	defer rows.Close()
	out := []CertGrant{}
	for rows.Next() {
		var g CertGrant
		if err := rows.Scan(&g.RunnerID, &g.RunnerName, &g.ScopeID, &g.ScopeName, &g.Principal, &g.AgencyID, &g.GrantedBy, &g.GrantedAt, &g.ScopeGone); err != nil {
			return nil, fmt.Errorf("list certificate grants: %w", err)
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// SetRunnerCertGrants replaces a runner's grants with want, in one
// transaction. Each scope must be of the runner's owner agency (the
// same-agency rule, SC-9); the local runner and a runner of the built-in
// agency take none. A removed grant stamps the runner's unexpired
// certificates it covered revoked (SC-15), except those a grant the runner
// keeps still covers. The caller has authorized the change on the runner's
// owner.
//
// A route calls SetRunnerCertGrantsOwnedBy, with the owner it authorized the
// caller on; this form judges no owner, for callers with none to compare.
func SetRunnerCertGrants(ctx context.Context, database *sql.DB, runnerID string, want []CertGrantInput, actor string) (*CertGrantsChange, error) {
	return setRunnerCertGrants(ctx, database, runnerID, "", want, actor)
}

// ErrRunnerOwnerChanged: 409 runner_owner_changed. The runner's owner is not
// the one the caller was authorized on: it changed between the route's gate
// and the write (the review of 2.5.8, item 13), and a grant on every scope of
// "the agency" would otherwise land on the new owner's scopes.
var ErrRunnerOwnerChanged = errors.New("the runner was given to another agency while its grants were being saved: reload and try again")

// SetRunnerCertGrantsOwnedBy is SetRunnerCertGrants for a route: the runner's
// owner, read in the transaction that writes, must still be expectedOwner
// (the agency the caller was authorized on), else ErrRunnerOwnerChanged.
func SetRunnerCertGrantsOwnedBy(ctx context.Context, database *sql.DB, runnerID, expectedOwner string, want []CertGrantInput, actor string) (*CertGrantsChange, error) {
	if expectedOwner == "" {
		return nil, ErrRunnerOwnerChanged // fails closed: no owner to hold it to
	}
	return setRunnerCertGrants(ctx, database, runnerID, expectedOwner, want, actor)
}

func setRunnerCertGrants(ctx context.Context, database *sql.DB, runnerID, expectedOwner string, want []CertGrantInput, actor string) (*CertGrantsChange, error) {
	seen := map[CertGrantInput]bool{}
	for _, g := range want {
		if err := ValidLoginName(g.Principal); err != nil {
			return nil, err
		}
		if seen[g] {
			return nil, fmt.Errorf("%w: the grant of %q on that scope is listed twice", ErrValidation, g.Principal)
		}
		seen[g] = true
	}
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	f, err := readRunnerFacts(ctx, tx, runnerID)
	if err != nil {
		return nil, err
	}
	if f.kind == "server" {
		return nil, ErrLocalRunnerNoCertificates
	}
	if expectedOwner != "" && f.owner != expectedOwner {
		return nil, ErrRunnerOwnerChanged
	}
	if f.owner == "" || f.owner == agencyid.Global {
		return nil, fmt.Errorf("%w: the built-in agency runs nothing; give the runner to an agency first", ErrValidation)
	}
	have := map[CertGrantInput]bool{}
	rows, err := tx.QueryContext(ctx, `SELECT scope_id, principal FROM runner_cert_grants WHERE runner_id = ?`, runnerID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var g CertGrantInput
		if err := rows.Scan(&g.ScopeID, &g.Principal); err != nil {
			rows.Close()
			return nil, err
		}
		have[g] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	scopeNames := map[string]string{"": ""}
	// Only a grant being added is held to its scope: one already held whose
	// scope has since gone or moved is shown as such, and must not block
	// every later edit of the list (the review of SC3b, finding 5).
	for _, g := range want {
		if _, ok := scopeNames[g.ScopeID]; ok || have[g] {
			continue
		}
		var name string
		err := tx.QueryRowContext(ctx, `
			SELECT sc.name FROM scopes sc JOIN scope_agencies sa ON sa.scope_id = sc.id
			 WHERE sc.id = ? AND sa.agency_id = ?`, g.ScopeID, f.owner).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: scope %q is not a scope of the runner's agency", ErrValidation, g.ScopeID)
		}
		if err != nil {
			return nil, err
		}
		scopeNames[g.ScopeID] = name
	}

	ch := &CertGrantsChange{Added: []CertGrantInput{}, Removed: []CertGrantInput{}}
	now := timetext.Now()
	for g := range have {
		if !seen[g] {
			ch.Removed = append(ch.Removed, g)
			if _, err := tx.ExecContext(ctx, `DELETE FROM runner_cert_grants WHERE runner_id = ? AND scope_id = ? AND principal = ?`,
				runnerID, g.ScopeID, g.Principal); err != nil {
				return nil, err
			}
		}
	}
	for _, g := range want {
		if have[g] {
			continue
		}
		ch.Added = append(ch.Added, g)
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO runner_cert_grants (runner_id, scope_id, principal, agency_id, runner_name, granted_by, granted_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, runnerID, g.ScopeID, g.Principal, f.owner, f.name, actor, now); err != nil {
			return nil, err
		}
	}
	if len(ch.Removed) > 0 {
		n, err := stampRevokedByGrantRemoval(ctx, tx, runnerID, ch.Removed, want, actor, now)
		if err != nil {
			return nil, err
		}
		ch.Revoked = n
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	sortGrants(ch.Added)
	sortGrants(ch.Removed)
	if len(ch.Added)+len(ch.Removed) > 0 {
		detail := fmt.Sprintf("runner=%s added=%s removed=%s", runnerID, grantList(ch.Added, scopeNames), grantList(ch.Removed, scopeNames))
		if ch.Revoked > 0 {
			detail += fmt.Sprintf(" certificatesRevoked=%d", ch.Revoked)
		}
		audit(ctx, database, f.owner, actor, "Runners", "certificate grants", f.name, detail)
	}
	return ch, nil
}

func sortGrants(gs []CertGrantInput) {
	sort.Slice(gs, func(i, j int) bool {
		if gs[i].ScopeID != gs[j].ScopeID {
			return gs[i].ScopeID < gs[j].ScopeID
		}
		return gs[i].Principal < gs[j].Principal
	})
}

func grantList(gs []CertGrantInput, names map[string]string) string {
	if len(gs) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(gs))
	for _, g := range gs {
		where := "every scope"
		if g.ScopeID != "" {
			where = names[g.ScopeID]
			if where == "" {
				where = g.ScopeID
			}
		}
		parts = append(parts, g.Principal+"@"+where)
	}
	return strings.Join(parts, ",")
}

// stampRevokedByGrantRemoval stamps the runner's unexpired, unrevoked
// certificates that a removed grant covered (its scope, or any scope for an
// every-scope grant, and its principal among the certificate's), unless the
// grants the runner keeps cover every principal of the certificate on its
// scope (SC-15). Which certificates were "under" a grant is read from the
// ledger's scope and principals.
func stampRevokedByGrantRemoval(ctx context.Context, tx *sql.Tx, runnerID string, removed, kept []CertGrantInput, actor, now string) (int, error) {
	covers := func(gs []CertGrantInput, scopeID, principal string) bool {
		for _, g := range gs {
			if g.Principal == principal && (g.ScopeID == "" || g.ScopeID == scopeID) {
				return true
			}
		}
		return false
	}
	type issued struct {
		id, scopeID string
		principals  []string
		unreadable  bool
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT id, COALESCE(scope_id, ''), principals FROM ssh_cert_issuances
		 WHERE runner_id = ? AND revoked_at IS NULL AND valid_before > ?`, runnerID, now)
	if err != nil {
		return 0, err
	}
	var todo []issued
	for rows.Next() {
		var c issued
		var pj string
		if err := rows.Scan(&c.id, &c.scopeID, &pj); err != nil {
			rows.Close()
			return 0, err
		}
		if err := json.Unmarshal([]byte(pj), &c.principals); err != nil {
			// Unreadable: taken as under the removed grant and covered by
			// nothing kept, so it is stamped (fails closed; finding 7).
			c.principals = nil
			c.unreadable = true
		}
		todo = append(todo, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	n := 0
	for _, c := range todo {
		under, stillCovered := c.unreadable, !c.unreadable
		for _, p := range c.principals {
			if covers(removed, c.scopeID, p) {
				under = true
			}
			if !covers(kept, c.scopeID, p) {
				stillCovered = false
			}
		}
		if !under || stillCovered {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE ssh_cert_issuances SET revoked_at = ?, revoked_by = ? WHERE id = ? AND revoked_at IS NULL`,
			now, actor, c.id); err != nil {
			return 0, err
		}
		n++
	}
	return n, nil
}

// maxCertSourceAddresses bounds a runner's list: sshd reads it as one
// comma-separated option.
const maxCertSourceAddresses = 32

// NormalizeCertSourceAddresses validates a runner's source addresses as sshd
// reads source-address (addresses and CIDR blocks, never a host name) and
// returns them in their canonical spelling, without repeats, in the order
// given (SC-25).
func NormalizeCertSourceAddresses(in []string) ([]string, error) {
	if len(in) > maxCertSourceAddresses {
		return nil, fmt.Errorf("%w: at most %d source addresses", ErrValidation, maxCertSourceAddresses)
	}
	out := []string{}
	for _, raw := range in {
		a := strings.TrimSpace(raw)
		var canon string
		if strings.Contains(a, "/") {
			ip, n, err := net.ParseCIDR(a)
			if err != nil {
				return nil, fmt.Errorf("%w: %q is not an address or a CIDR block", ErrValidation, raw)
			}
			if !ip.Equal(n.IP) {
				return nil, fmt.Errorf("%w: %q has bits set past its prefix; did you mean %s?", ErrValidation, raw, n.String())
			}
			canon = n.String()
		} else {
			ip := net.ParseIP(a)
			if ip == nil {
				return nil, fmt.Errorf("%w: %q is not an address or a CIDR block (a host name is not taken)", ErrValidation, raw)
			}
			canon = ip.String()
		}
		if !slices.Contains(out, canon) {
			out = append(out, canon)
		}
	}
	return out, nil
}

// RunnerCertSourceAddresses reads a runner's source addresses.
func RunnerCertSourceAddresses(ctx context.Context, q rowQuerier, runnerID string) ([]string, error) {
	var raw string
	err := q.QueryRowContext(ctx, `SELECT cert_source_addresses FROM runners WHERE id = ?`, runnerID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrRunnerNotFound
	}
	if err != nil {
		return nil, err
	}
	out := []string{}
	if strings.TrimSpace(raw) == "" {
		return out, nil
	}
	// Fails closed (the review of 2.5.8, item 10): a list that cannot be read
	// is not "none", which would sign with no source-address at all.
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCertSourceAddressesUnreadable, err)
	}
	if out == nil { // JSON null: not a list, so not "none" either
		return nil, fmt.Errorf("%w: not a list", ErrCertSourceAddressesUnreadable)
	}
	return out, nil
}

// ErrCertSourceAddressesUnreadable: the runner's stored source addresses do
// not parse (only a hand edit gets there). Signing refuses; the grants panel
// says so and lets them be replaced (SC7f's review, carried to 2.5.9's FOa).
var ErrCertSourceAddressesUnreadable = errors.New("the runner's certificate source addresses cannot be read")

// SetRunnerCertSourceAddresses replaces a runner's source addresses (SC-25).
// The caller has authorized the change on the runner's owner.
func SetRunnerCertSourceAddresses(ctx context.Context, database *sql.DB, runnerID string, addrs []string, actor string) ([]string, error) {
	norm, err := NormalizeCertSourceAddresses(addrs)
	if err != nil {
		return nil, err
	}
	f, err := readRunnerFacts(ctx, database, runnerID)
	if err != nil {
		return nil, err
	}
	if f.kind == "server" {
		return nil, ErrLocalRunnerNoCertificates // finding 8
	}
	b, _ := json.Marshal(norm)
	if _, err := database.ExecContext(ctx, `UPDATE runners SET cert_source_addresses = ? WHERE id = ?`, string(b), runnerID); err != nil {
		return nil, err
	}
	audit(ctx, database, f.owner, actor, "Runners", "certificate source addresses", f.name,
		"runner="+runnerID+" addresses="+strings.Join(norm, ","))
	return norm, nil
}

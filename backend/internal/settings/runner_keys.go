package settings

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/timetext"
)

// Keys by runner (2.5.7 RK1). An assignment (runner_keys, migration 1740) says
// one runner may be handed one SSH key; a restricted key reaches its assigned
// runners only. SetKeyRunners is the ONE writer of assignments and of the
// restriction; execspec.RunnerMayHoldKey is the one reader that decides a
// delivery.

// ErrKeyNotFound is SetKeyRunners and KeyRunners finding no such key.
var ErrKeyNotFound = errors.New("ssh key not found")

// ErrKeyHeldByAdministration refuses an assignment for a key the built-in
// agency owns (RK-3): the administration runs nothing (2.5.3), so it has no
// runner of its own to assign, and another agency's runner may not be given it.
var ErrKeyHeldByAdministration = errors.New("key_held_by_administration")

// ErrRunnerNotAssignable refuses a runner that is not the key's owner agency's
// (RK-3), and one that does not exist, with ONE answer: two answers would let a
// caller probe which runner ids exist in other agencies.
var ErrRunnerNotAssignable = errors.New("runner_other_agency")

// KeyRunner is one assignment as read back: the runner's name is its current
// one while it exists, else the name it had when granted (Gone).
type KeyRunner struct {
	RunnerID   string `json:"runnerId"`
	RunnerName string `json:"runnerName"`
	GrantedBy  string `json:"grantedBy"`
	GrantedAt  string `json:"grantedAt"`
	Gone       bool   `json:"gone"`
	// RK-19, the key's page: the last run on this runner that was handed the
	// key (from its recorded uses) and the last connection test of the key on
	// it. Empty when there is none.
	LastUsedAt     string `json:"lastUsedAt,omitempty"`
	LastTraceID    string `json:"lastTraceId,omitempty"`
	LastTestStatus string `json:"lastTestStatus,omitempty"`
	LastTestAt     string `json:"lastTestAt,omitempty"`
}

// KeyRunnersChange is what SetKeyRunners did.
type KeyRunnersChange struct {
	Restricted bool     `json:"restricted"`
	Added      []string `json:"added"`
	Removed    []string `json:"removed"`
}

type keyRunnerQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// KeyRunners reads a key's restriction and its assignments, ordered by runner
// name. A runner that has gone keeps its row (RK-1) and is marked.
func KeyRunners(ctx context.Context, q keyRunnerQueryer, credentialID string) (restricted bool, list []KeyRunner, err error) {
	var r int
	if err := q.QueryRowContext(ctx, `SELECT runner_restricted FROM ssh_credentials WHERE id = ?`, credentialID).Scan(&r); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil, ErrKeyNotFound
		}
		return false, nil, err
	}
	rows, err := q.QueryContext(ctx, `
		SELECT rk.runner_id, COALESCE(rn.name, rk.runner_name), rk.granted_by, rk.granted_at, rn.id IS NULL,
		       COALESCE((SELECT su.at || char(9) || su.trace_id FROM secret_uses su
		                  WHERE su.kind = 'key' AND su.row_id = rk.credential_id AND su.runner_id = rk.runner_id AND su.via <> 'test'
		                  ORDER BY su.at DESC, su.id DESC LIMIT 1), ''),
		       COALESCE((SELECT rt.status || char(9) || rt.requested_at FROM runner_tests rt
		                  WHERE rt.credential_id = rk.credential_id AND rt.runner_id = rk.runner_id
		                  ORDER BY rt.requested_at DESC LIMIT 1), '')
		  FROM runner_keys rk
		  LEFT JOIN runners rn ON rn.id = rk.runner_id
		 WHERE rk.credential_id = ?
		 ORDER BY COALESCE(rn.name, rk.runner_name), rk.runner_id`, credentialID)
	if err != nil {
		return false, nil, err
	}
	defer rows.Close()
	list = []KeyRunner{}
	for rows.Next() {
		var k KeyRunner
		var use, test string
		if err := rows.Scan(&k.RunnerID, &k.RunnerName, &k.GrantedBy, &k.GrantedAt, &k.Gone, &use, &test); err != nil {
			return false, nil, err
		}
		k.LastUsedAt, k.LastTraceID, _ = strings.Cut(use, "\t")
		k.LastTestStatus, k.LastTestAt, _ = strings.Cut(test, "\t")
		list = append(list, k)
	}
	return r == 1, list, rows.Err()
}

// RunnerKey is one key assigned to a runner, as the runner's page lists it.
type RunnerKey struct {
	CredentialID string `json:"credentialId"`
	Label        string `json:"label"`
	Fingerprint  string `json:"fingerprint"`
	OwnerAgency  string `json:"ownerAgency"` // the owner's id
	GrantedBy    string `json:"grantedBy"`
	GrantedAt    string `json:"grantedAt"`
}

// RunnerKeys lists the keys assigned to one runner, by label.
func RunnerKeys(ctx context.Context, q keyRunnerQueryer, runnerID string) ([]RunnerKey, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT c.id, c.label, COALESCE(c.fingerprint, ''), c.owner_agency, rk.granted_by, rk.granted_at
		  FROM runner_keys rk
		  JOIN ssh_credentials c ON c.id = rk.credential_id
		 WHERE rk.runner_id = ?
		 ORDER BY c.label, c.id`, runnerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RunnerKey{}
	for rows.Next() {
		var k RunnerKey
		if err := rows.Scan(&k.CredentialID, &k.Label, &k.Fingerprint, &k.OwnerAgency, &k.GrantedBy, &k.GrantedAt); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// HeldByAdministration reports whether an owner column's value is the
// built-in agency's (an owner is never '' since 1460's rule; read as Global's
// if it were, as everywhere else).
func HeldByAdministration(owner string) bool {
	return owner == "" || owner == agencyid.Global
}

// CheckKeyRunners applies RK-3 to a list of runner ids for a key owned by
// ownerAgency (an agency id): every runner must exist and be that agency's,
// the local runner included while it is the agency's (2.5.3 CA3). A key the
// administration owns is assigned by nobody. Used by SetKeyRunners and, before
// anything is written, by the key's create.
func CheckKeyRunners(ctx context.Context, q keyRunnerQueryer, ownerAgency string, runnerIDs []string) error {
	if HeldByAdministration(ownerAgency) {
		return ErrKeyHeldByAdministration
	}
	for _, id := range runnerIDs {
		var owner string
		err := q.QueryRowContext(ctx, `SELECT owner_agency FROM runners WHERE id = ?`, id).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && owner != ownerAgency) {
			return fmt.Errorf("%w: %s", ErrRunnerNotAssignable, id)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// NormalizeRunnerIDs trims, drops empties and removes repeats, sorted, so what
// is judged is what is written.
func NormalizeRunnerIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			out = append(out, id)
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(out)))
}

// SetKeyRunners makes runnerIDs a key's assignments (RK-1 to RK-4), in one
// transaction: rows for runners no longer listed are deleted, rows for new ones
// inserted with the runner's current name, and rows that stay keep who granted
// them and when. Naming any runner makes the key restricted; nothing makes it
// unrestricted again (question 231). An empty list therefore closes a
// restricted key to everyone and leaves an unrestricted one as it is (closing
// that is a revoke, RK-14). The change is logged under the key's agency.
func SetKeyRunners(ctx context.Context, database *sql.DB, credentialID string, runnerIDs []string, actor string) (*KeyRunnersChange, error) {
	runnerIDs = NormalizeRunnerIDs(runnerIDs)
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit

	var owner, label string
	var restricted int
	err = tx.QueryRowContext(ctx, `SELECT owner_agency, label, runner_restricted FROM ssh_credentials WHERE id = ?`, credentialID).
		Scan(&owner, &label, &restricted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrKeyNotFound
	}
	if err != nil {
		return nil, err
	}
	current := map[string]bool{}
	rows, err := tx.QueryContext(ctx, `SELECT runner_id FROM runner_keys WHERE credential_id = ?`, credentialID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		current[id] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Only an addition is judged. An assignment the key already has is kept as
	// it is, a gone runner's included: its row has no runner to check (the
	// record outlives its runner, RK-1) and is what Restore placement hands to
	// the runner that replaces it (RK-15), so a list that keeps it must not be
	// refused for naming it. A change of a runner's owner deletes its rows
	// (RK-3), so a kept row is never another agency's.
	var additions []string
	for _, id := range runnerIDs {
		if !current[id] {
			additions = append(additions, id)
		}
	}
	if err := CheckKeyRunners(ctx, tx, owner, additions); err != nil {
		return nil, err
	}

	ch := &KeyRunnersChange{Added: []string{}, Removed: []string{}}
	want := map[string]bool{}
	now := timetext.Now()
	for _, id := range runnerIDs {
		want[id] = true
		if current[id] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO runner_keys (credential_id, runner_id, runner_name, granted_by, granted_at)
			SELECT ?, id, name, ?, ? FROM runners WHERE id = ?`, credentialID, actor, now, id); err != nil {
			return nil, err
		}
		ch.Added = append(ch.Added, id)
	}
	for _, id := range slices.Sorted(maps.Keys(current)) {
		if want[id] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM runner_keys WHERE credential_id = ? AND runner_id = ?`, credentialID, id); err != nil {
			return nil, err
		}
		ch.Removed = append(ch.Removed, id)
	}
	if len(runnerIDs) > 0 && restricted == 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE ssh_credentials SET runner_restricted = 1 WHERE id = ?`, credentialID); err != nil {
			return nil, err
		}
		restricted = 1
	}
	ch.Restricted = restricted == 1
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	// A key becomes restricted only by an addition, so this is every change.
	if len(ch.Added) > 0 || len(ch.Removed) > 0 {
		audit(ctx, database, owner, actor, "SSH Keys", "runners assigned", label,
			fmt.Sprintf("id=%s restricted=%t added=%s removed=%s", credentialID, ch.Restricted,
				strings.Join(ch.Added, ","), strings.Join(ch.Removed, ",")))
	}
	return ch, nil
}

// KeyRevocation is what RevokeKey did and what it cannot do (2.5.7 RK-14).
type KeyRevocation struct {
	Label string
	Owner string
	// Removed are the runners the key was assigned to, every one of them gone.
	Removed []KeyRunner
	// WasRestricted is false for a key every runner of its agency could be
	// handed until now: it is restricted from this revoke on, for good.
	WasRestricted bool
	PublicKey     string
	Fingerprint   string
	// Scopes are the scopes the key was used in, as its uses recorded them
	// (secret_uses.scope, written from 2.5.7: a use from before then names its
	// run only).
	Scopes []string
}

// RevokeKey closes a key to every runner in one act (RK-14): it is restricted
// (never unrestricted again, question 231) and every assignment is deleted, so
// no runner is handed it from now on. It cannot take back what a runner was
// already handed, nor remove the public key from a target's authorized_keys:
// the answer says where the key was used, for the person who must. Change log
// under the key's agency.
func RevokeKey(ctx context.Context, database *sql.DB, credentialID, actor string) (*KeyRevocation, error) {
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit
	out := &KeyRevocation{}
	var restricted int
	var pub, fp sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT owner_agency, label, runner_restricted, public_key, fingerprint FROM ssh_credentials WHERE id = ?`,
		credentialID).Scan(&out.Owner, &out.Label, &restricted, &pub, &fp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrKeyNotFound
	}
	if err != nil {
		return nil, err
	}
	if HeldByAdministration(out.Owner) {
		return nil, ErrKeyHeldByAdministration
	}
	out.WasRestricted, out.PublicKey, out.Fingerprint = restricted == 1, pub.String, fp.String
	if _, out.Removed, err = KeyRunners(ctx, tx, credentialID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM runner_keys WHERE credential_id = ?`, credentialID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE ssh_credentials SET runner_restricted = 1 WHERE id = ?`, credentialID); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT scope FROM secret_uses
		WHERE kind = 'key' AND row_id = ? AND COALESCE(scope, '') <> '' ORDER BY scope`, credentialID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var sc string
		if err := rows.Scan(&sc); err != nil {
			rows.Close()
			return nil, err
		}
		out.Scopes = append(out.Scopes, sc)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(out.Removed))
	for _, r := range out.Removed {
		names = append(names, r.RunnerName)
	}
	audit(ctx, database, out.Owner, actor, "SSH Keys", "revoked", out.Label,
		fmt.Sprintf("id=%s was_restricted=%t removed=%s", credentialID, out.WasRestricted, strings.Join(names, ",")))
	return out, nil
}

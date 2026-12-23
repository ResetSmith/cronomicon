package runner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/auditlog"
	"github.com/ResetSmith/cronomicon/internal/tagutil"
	"github.com/ResetSmith/cronomicon/internal/timetext"
)

// Deregistration reasons recorded on a placement snapshot. The distinction
// matters to whoever reads the history: an operator deregistration is a
// deliberate act, while a reaper sweep means the runner simply stayed offline
// past CRONOMICON_RUNNER_DEREGISTER_AFTER — which during an outage is most of them.
const (
	deregisterViaOperator = "operator"
	deregisterViaReaper   = "reaper"
)

// capturePlacement snapshots a runner's operator-owned placement into
// runner_placement_history (DR-7 / DR-Q6), inside the transaction that is about
// to delete the runner row.
//
// ORDER IS LOAD-BEARING. `runner_agencies` carries ON DELETE CASCADE on
// runner_id (migration 440) and foreign keys are enforced, so the membership
// rows are destroyed by the DELETE. Capturing after it would record an empty
// agency set every single time — and the resulting history would read as "this
// runner had no placement", which is indistinguishable from the truth for a
// runner that genuinely had none. Call this BEFORE the delete, always.
//
// Being in the same transaction is the other half: a crash between capture and
// delete must not be able to destroy placement without recording it.
func capturePlacement(ctx context.Context, tx *sql.Tx, runnerID, name, actor, via, at string) error {
	var tags, caps, lastIP, managed sql.NullString
	var owner, sources string
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(tags,'[]'), COALESCE(capabilities,'[]'), last_client_ip, owner_agency,
		        managed_settings, cert_source_addresses
		   FROM runners WHERE id = ?`, runnerID,
	).Scan(&tags, &caps, &lastIP, &owner, &managed, &sources); err != nil {
		return fmt.Errorf("read runner placement: %w", err)
	}
	// 2.5.8 SC-24, SC-25: what Restore placement carries to a re-enrolled
	// runner: "Allow keys kept on this runner" ('' = no setting) and the
	// certificate source addresses.
	// NULL when the setting cannot be read: an accept then leaves the new
	// runner's own (the review of SC3c, finding 8); '' is "no setting".
	var localKeys any = ""
	if ms, err := parseManagedSettings(managed.String); err != nil {
		localKeys = nil
	} else if ms.LocalKeys != nil {
		localKeys = strconv.FormatBool(*ms.LocalKeys)
	}

	agencies, err := agencyIDsFor(ctx, tx, runnerID)
	if err != nil {
		return err
	}
	agencyJSON, err := json.Marshal(agencies)
	if err != nil {
		return fmt.Errorf("encode agency ids: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO runner_placement_history
			(runner_id, name, agency_ids, tags, capabilities, last_client_ip,
			 deregistered_at, deregistered_by, deregistered_via, owner_agency, local_keys, cert_source_addresses)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		runnerID, name, string(agencyJSON), tags.String, caps.String,
		nullStrOrNil(lastIP.String), at, actor, via, owner, localKeys, sources,
	); err != nil {
		return fmt.Errorf("insert placement history: %w", err)
	}
	return nil
}

// agencyIDsFor reads the agencies a runner SERVED, other than Global. Returns a
// non-nil empty slice for a runner that served Global only, so the stored JSON
// is "[]" rather than "null" — the column is NOT NULL and a reader should never
// have to handle both spellings of empty.
//
// The list is history since 2.3.0: nothing restores it (MA-32). It is kept
// because it says what a deregistered runner was, which the Runners view and an
// operator reading the table still want to know. Global stays left out, as it
// always was, so old and new rows read alike.
func agencyIDsFor(ctx context.Context, tx *sql.Tx, runnerID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT agency_id FROM runner_agencies WHERE runner_id = ? AND agency_id <> ? ORDER BY agency_id`,
		runnerID, agencyid.Global)
	if err != nil {
		return nil, fmt.Errorf("read runner agencies: %w", err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return nil, fmt.Errorf("read runner agencies: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read runner agencies: %w", err)
	}
	return out, nil
}

// placementSuggestion is the offer shown against a re-enrolled runner (DR-7 (c)).
//
// What it restores changed in 2.3.0 (MA-32). An agent's placement is its owner,
// and its owner is its registration token's: a re-enrolled agent already serves
// the right agency, or it was enrolled for the wrong one and no restore may fix
// that by adding a serve row. What a new id still lacks is the SCOPE BINDINGS
// the old id holds (a binding outlives its runner, and keeps its scope closed),
// and the tags. So the offer is: re-point, at this runner, the bindings the
// previous id still holds on scopes of THIS runner's own agency.
//
// DR-Q2 still holds: it is a SUGGESTION AN OPERATOR CONFIRMS, never an automatic
// re-bind. The runner `name` it is looked up by is SELF-DECLARED at
// registration. What makes that safe now is what the restore can reach: only
// scopes of the agency that owns this runner, which that agency's administrator
// could bind to it by hand (LR-62). Claiming another agency's runner name gets
// an agent nothing of that agency's.
type placementSuggestion struct {
	HistoryID        int64  `json:"historyId"`
	PreviousRunnerID string `json:"previousRunnerId"`
	// Agencies is the ONE agency the restore is for: this runner's owner, whose
	// scopes are the ones re-pointed. (A list since DR-7, when a restore put a
	// runner back into every agency it had been in. Nothing does that now.)
	Agencies []agencyRef `json:"agencies"`
	Tags     []string    `json:"tags"`
	// Scopes are the names of the scopes of this runner's agency still bound to
	// the PREVIOUS runner id (SB-1). They are closed until the bindings are
	// re-pointed — accepting does that. Keys (2.5.7 RK-15) are the labels of
	// this runner's agency's SSH keys still assigned to the previous id: closed
	// to this runner until accepting moves the assignments. With Grants
	// below, at least one of the three is not empty: with none there is no
	// offer.
	Scopes []string `json:"scopes"`
	Keys   []string `json:"keys"`
	// Grants (2.5.8 SC-9) are the certificate grants of this runner's agency
	// the previous id still holds, as "login on scope" ("on every scope" for
	// an every-scope grant): accepting moves them. LocalKeys and
	// CertSourceAddresses are what accepting carries over from the previous
	// runner (SC-24, SC-25): its "Allow keys kept on this runner" (absent when
	// it had no setting) and its source addresses, to confirm or change, since
	// a different machine would have every certificate refused.
	Grants    []string `json:"grants"`
	LocalKeys *bool    `json:"localKeys,omitempty"`
	// CarriesLocalKeys says whether accepting sets the runner's "Allow keys
	// kept on this runner" at all: false for a snapshot from before 2.5.8,
	// which did not record it (the runner's own value is then kept).
	CarriesLocalKeys    bool     `json:"carriesLocalKeys"`
	CertSourceAddresses []string `json:"certSourceAddresses"`
	DeregisteredAt      string   `json:"deregisteredAt"`
	DeregisteredVia     string   `json:"deregisteredVia"`
	// DR-Q7: the observed client IP is the ONE signal the agent cannot freely
	// assert, so it carries the security weight. A mismatch does NOT suppress the
	// offer — a host legitimately rebuilt during recovery lands on a new lease —
	// but it is surfaced so the weaker match is visible rather than implied.
	PreviousClientIP *string `json:"previousClientIp"`
	CurrentClientIP  *string `json:"currentClientIp"`
	ClientIPMatches  bool    `json:"clientIpMatches"`
}

// restorableBindingsSQL selects the bindings a restore may re-point from a
// previous runner id (?1) to a live runner (?2): those on a scope of the live
// runner's OWNER, which the runner in fact serves. Both halves matter. The
// first is the limit MA-32 sets (an agency's bindings go to that agency's
// agent and nobody else's). The second keeps a binding from being moved to a
// runner that could not claim the scope's runs: a legacy placement can be
// owned by Global and not serve it.
//
// It is the one statement of the rule, shared by the offer and the accept, so
// the two cannot disagree about what "restorable" means.
// restorableKeysSQL is restorableBindingsSQL for SSH key assignments (2.5.7
// RK-15): those the previous id (?1) holds on keys owned by the live runner's
// (?2) owner, which it in fact serves. A key of another agency stays with the
// previous id: an assignment's runner is always its key's agency's (RK-3).
const restorableKeysSQL = `
	SELECT rk.credential_id, c.label
	  FROM runner_keys rk
	  JOIN ssh_credentials c ON c.id = rk.credential_id
	  JOIN runners rn ON rn.id = ?2
	 WHERE rk.runner_id = ?1
	   AND c.owner_agency = rn.owner_agency
	   AND EXISTS (SELECT 1 FROM runner_agencies ra
	                WHERE ra.runner_id = rn.id AND ra.agency_id = rn.owner_agency)
	 ORDER BY c.label`

// restorableGrantsSQL is restorableBindingsSQL for certificate grants (2.5.8
// SC-9): those the previous id (?1) holds for the live runner's (?2) owner,
// which it in fact serves.
const restorableGrantsSQL = `
	SELECT g.scope_id, g.principal
	  FROM runner_cert_grants g
	  JOIN runners rn ON rn.id = ?2
	 WHERE g.runner_id = ?1
	   AND g.agency_id = rn.owner_agency
	   AND rn.kind <> 'server'
	   AND EXISTS (SELECT 1 FROM runner_agencies ra
	                WHERE ra.runner_id = rn.id AND ra.agency_id = rn.owner_agency)
	 ORDER BY g.scope_id, g.principal`

const restorableBindingsSQL = `
	SELECT sr.scope_id, sc.name
	  FROM scope_runners sr
	  JOIN scopes sc ON sc.id = sr.scope_id
	  JOIN runners rn ON rn.id = ?2
	 WHERE sr.runner_id = ?1
	   AND EXISTS (SELECT 1 FROM scope_agencies sa
	                WHERE sa.scope_id = sr.scope_id AND sa.agency_id = rn.owner_agency)
	   AND EXISTS (SELECT 1 FROM runner_agencies ra
	                WHERE ra.runner_id = rn.id AND ra.agency_id = rn.owner_agency)
	 ORDER BY sc.name`

// suggestionsFor resolves a placement offer for each live runner that has one,
// keyed by runner id. Structured as grouped queries rather than a per-row
// lookup for the same reason HandleListRunners attaches agencies that way: a
// nested cursor on a shared SQLite connection deadlocks.
//
// A runner gets an offer when a snapshot that has not been dismissed carries its
// name, the snapshot's runner id is gone, and that id still holds a binding on
// a scope of this runner's own agency (restorableBindingsSQL, evaluated here in
// memory). The newest such snapshot wins.
func suggestionsFor(ctx context.Context, q queryer) (map[string]*placementSuggestion, error) {
	// Bindings held by a runner id that has no row, by that id and by each
	// agency of the bound scope.
	type orphanKey struct{ runnerID, agencyID string }
	orphan := map[orphanKey][]string{}
	orphanIDs := map[string]bool{}
	rows, err := q.QueryContext(ctx, `
		SELECT sr.runner_id, sa.agency_id, sc.name
		  FROM scope_runners sr
		  JOIN scopes sc ON sc.id = sr.scope_id
		  JOIN scope_agencies sa ON sa.scope_id = sr.scope_id
		 WHERE NOT EXISTS (SELECT 1 FROM runners rn WHERE rn.id = sr.runner_id)
		 ORDER BY sc.name`)
	if err != nil {
		return nil, fmt.Errorf("read orphaned bindings: %w", err)
	}
	for rows.Next() {
		var k orphanKey
		var scope string
		if err := rows.Scan(&k.runnerID, &k.agencyID, &scope); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read orphaned bindings: %w", err)
		}
		orphan[k] = append(orphan[k], scope)
		orphanIDs[k.runnerID] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("read orphaned bindings: %w", err)
	}
	rows.Close()
	// RK-15: key assignments held by a runner id that has no row, by the key's
	// agency (an assignment's runner is always its key's agency's).
	orphanKeys := map[orphanKey][]string{}
	rows, err = q.QueryContext(ctx, `
		SELECT rk.runner_id, c.owner_agency, c.label
		  FROM runner_keys rk JOIN ssh_credentials c ON c.id = rk.credential_id
		 WHERE NOT EXISTS (SELECT 1 FROM runners rn WHERE rn.id = rk.runner_id)
		 ORDER BY c.label`)
	if err != nil {
		return nil, fmt.Errorf("read orphaned key assignments: %w", err)
	}
	for rows.Next() {
		var k orphanKey
		var label string
		if err := rows.Scan(&k.runnerID, &k.agencyID, &label); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read orphaned key assignments: %w", err)
		}
		orphanKeys[k] = append(orphanKeys[k], label)
		orphanIDs[k.runnerID] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("read orphaned key assignments: %w", err)
	}
	rows.Close()
	// SC-9: certificate grants held by a runner id that has no row, by the
	// grant's agency.
	orphanGrants := map[orphanKey][]string{}
	rows, err = q.QueryContext(ctx, `
		SELECT g.runner_id, g.agency_id,
		       g.principal || ' on ' || CASE WHEN g.scope_id = '' THEN 'every scope' ELSE COALESCE(sc.name, g.scope_id) END
		  FROM runner_cert_grants g LEFT JOIN scopes sc ON sc.id = g.scope_id
		 WHERE NOT EXISTS (SELECT 1 FROM runners rn WHERE rn.id = g.runner_id)
		 ORDER BY 3`)
	if err != nil {
		return nil, fmt.Errorf("read orphaned certificate grants: %w", err)
	}
	for rows.Next() {
		var k orphanKey
		var label string
		if err := rows.Scan(&k.runnerID, &k.agencyID, &label); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read orphaned certificate grants: %w", err)
		}
		orphanGrants[k] = append(orphanGrants[k], label)
		orphanIDs[k.runnerID] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("read orphaned certificate grants: %w", err)
	}
	rows.Close()
	if len(orphanIDs) == 0 {
		return nil, nil // nothing anywhere is waiting to be re-pointed
	}

	// Snapshots that could be the source of an offer, newest first per name. id
	// is AUTOINCREMENT, so descending id is "latest" without relying on
	// timestamp formatting.
	type snap struct {
		s                  placementSuggestion
		tags               string
		localKeys, sources sql.NullString
	}
	byName := map[string][]snap{}
	rows, err = q.QueryContext(ctx, `
		SELECT name, id, runner_id, tags, last_client_ip, deregistered_at, deregistered_via, local_keys, cert_source_addresses
		  FROM runner_placement_history
		 WHERE dismissed_at IS NULL
		 ORDER BY id DESC`)
	if err != nil {
		return nil, fmt.Errorf("read placement history: %w", err)
	}
	for rows.Next() {
		var name string
		var sn snap
		var prevIP sql.NullString
		if err := rows.Scan(&name, &sn.s.HistoryID, &sn.s.PreviousRunnerID, &sn.tags,
			&prevIP, &sn.s.DeregisteredAt, &sn.s.DeregisteredVia, &sn.localKeys, &sn.sources); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan placement history: %w", err)
		}
		if !orphanIDs[sn.s.PreviousRunnerID] {
			continue // its bindings are gone or were never there: nothing to restore
		}
		if prevIP.Valid && prevIP.String != "" {
			v := prevIP.String
			sn.s.PreviousClientIP = &v
		}
		byName[name] = append(byName[name], sn)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("read placement history: %w", err)
	}
	rows.Close()
	if len(byName) == 0 {
		return nil, nil
	}

	// The live runners, each with its owner, whether it serves that owner, and
	// the address it was last seen at.
	out := map[string]*placementSuggestion{}
	rows, err = q.QueryContext(ctx, `
		SELECT rn.id, rn.name, rn.owner_agency, COALESCE(ag.name, ''), rn.last_client_ip,
		       EXISTS (SELECT 1 FROM runner_agencies ra
		                WHERE ra.runner_id = rn.id AND ra.agency_id = rn.owner_agency)
		  FROM runners rn LEFT JOIN agencies ag ON ag.id = rn.owner_agency
		 -- An offer is made to an agent that re-enrolled. The local runner
		 -- never enrols, so a snapshot of an agent that was called what it is
		 -- called is not an offer to it.
		 WHERE rn.kind <> 'server'`)
	if err != nil {
		return nil, fmt.Errorf("read runners: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, name, owner, ownerName string
		var ip sql.NullString
		var servesOwner bool
		if err := rows.Scan(&id, &name, &owner, &ownerName, &ip, &servesOwner); err != nil {
			return nil, fmt.Errorf("read runners: %w", err)
		}
		if !servesOwner {
			continue
		}
		for _, sn := range byName[name] {
			scopes := orphan[orphanKey{sn.s.PreviousRunnerID, owner}]
			keys := orphanKeys[orphanKey{sn.s.PreviousRunnerID, owner}]
			grants := orphanGrants[orphanKey{sn.s.PreviousRunnerID, owner}]
			if len(scopes) == 0 && len(keys) == 0 && len(grants) == 0 {
				continue
			}
			s := sn.s // copy: one snapshot may match several same-named runners
			s.Scopes, s.Keys, s.Grants = scopes, keys, grants
			if s.Grants == nil {
				s.Grants = []string{}
			}
			s.CarriesLocalKeys = sn.localKeys.Valid
			s.LocalKeys = carriedLocalKeys(sn.localKeys.String)
			s.CertSourceAddresses = carriedSources(sn.sources.String)
			if s.Scopes == nil {
				s.Scopes = []string{}
			}
			if s.Keys == nil {
				s.Keys = []string{}
			}
			s.Agencies = []agencyRef{{ID: owner, Name: ownerName}}
			s.Tags = []string{}
			_ = json.Unmarshal([]byte(sn.tags), &s.Tags)
			if ip.Valid && ip.String != "" {
				v := ip.String
				s.CurrentClientIP = &v
			}
			s.ClientIPMatches = s.PreviousClientIP != nil && s.CurrentClientIP != nil &&
				*s.PreviousClientIP == *s.CurrentClientIP
			out[id] = &s
			break
		}
	}
	return out, rows.Err()
}

// carriedLocalKeys reads a snapshot's "Allow keys kept on this runner":
// nil for no setting.
func carriedLocalKeys(v string) *bool {
	if b, err := strconv.ParseBool(v); err == nil {
		return &b
	}
	return nil
}

// carriedSources reads a snapshot's certificate source addresses.
func carriedSources(v string) []string {
	out := []string{}
	_ = json.Unmarshal([]byte(v), &out)
	return out
}

// queryer is the read seam shared by *sql.DB and *sql.Tx.
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// carryRunnerValues gives the accepting runner the previous one's "Allow keys
// kept on this runner" and certificate source addresses (SC-24, SC-25), over
// what a fresh enrolment wrote. A value the snapshot did not record (NULL: a
// snapshot from before 2.5.8) leaves the runner's own, and an empty address
// list never replaces one the runner has (the review of SC3b, finding 3). The
// managed setting is rewritten through its own normalisation and its version
// bumped, so the next poll delivers it.
func carryRunnerValues(ctx context.Context, tx *sql.Tx, runnerID string, localKeys, sources sql.NullString) error {
	if localKeys.Valid {
		var managed sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT managed_settings FROM runners WHERE id = ?`, runnerID).Scan(&managed); err != nil {
			return fmt.Errorf("read managed settings: %w", err)
		}
		ms, err := parseManagedSettings(managed.String)
		if err != nil {
			return fmt.Errorf("read managed settings: %w", err)
		}
		ms.LocalKeys = carriedLocalKeys(localKeys.String)
		norm, err := validateAndNormalize(ms)
		if err != nil {
			return fmt.Errorf("carry managed settings: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE runners SET managed_settings = ?, settings_version = settings_version + 1 WHERE id = ?`,
			nullStrOrNil(norm), runnerID); err != nil {
			return fmt.Errorf("carry runner settings: %w", err)
		}
	}
	if len(carriedSources(sources.String)) > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE runners SET cert_source_addresses = ? WHERE id = ?`, sources.String, runnerID); err != nil {
			return fmt.Errorf("carry runner settings: %w", err)
		}
	}
	return nil
}

// ErrPlacementTags is returned when the union of current and restored tags
// violates the tag rules (count cap, length). Mapped to 422: the operator must
// trim before restoring, since a silent truncation would drop tags unseen.
var ErrPlacementTags = errors.New("placement tags invalid")

// ErrPlacementGone is returned when the suggestion no longer applies — it was
// already accepted, the bindings were re-pointed by hand, or the snapshot aged
// out of the retention window. Mapped to 409: the operator's view is simply
// stale.
var ErrPlacementGone = errors.New("placement no longer applicable")

// ApplyPlacement accepts a suggestion: it re-points, at this runner, the scope
// bindings the previous runner id still holds on scopes of this runner's own
// agency (SB-1, MA-32), and merges the recorded tags.
//
// IT NEVER WRITES A SERVE ROW. Until 2.3.0 this is where a re-enrolled runner
// got its agencies back, every one the snapshot named. An agent serves exactly
// the agency that owns it now, set by its token; a restore that re-created an
// old list would make a new shared agent, which nothing may (MA-11). So a
// snapshot of a runner that served several agencies restores only what belongs
// to the agency of the runner it is applied to, and the bindings the previous
// id holds on other agencies' scopes stay where they are: those scopes stay
// closed until their own agency re-points them.
//
// Authority is the caller's over this runner (the route's owner gate). The
// owner is the agency whose scopes are touched, so the accept reaches nothing a
// hand-made binding by the same person could not (LR-62).
//
// DRF-1: the activity row is written INSIDE the transaction, so a restore
// without its audit row cannot exist. DRF-2 / DRF-Q3: restored tags are
// UNIONED with the runner's current ones (current first), normalised by the
// same rules the tag editor applies, so the result is one that editor could
// have produced.
func (s *Service) ApplyPlacement(ctx context.Context, runnerID string, historyID int64, actor string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck

	// Re-read inside the transaction: the list that produced the offer is a
	// snapshot of a moment, and two operators may be looking at the same screen.
	var curName, curTagsJSON string
	if err := tx.QueryRowContext(ctx,
		`SELECT name, COALESCE(tags,'[]') FROM runners WHERE id = ?`, runnerID).Scan(&curName, &curTagsJSON); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPlacementGone
		}
		return err
	}

	var tagsJSON, snapName, prevRunnerID string
	var dismissed, snapLocalKeys, snapSources sql.NullString
	if err := tx.QueryRowContext(ctx,
		`SELECT tags, name, runner_id, dismissed_at, local_keys, cert_source_addresses FROM runner_placement_history WHERE id = ?`, historyID,
	).Scan(&tagsJSON, &snapName, &prevRunnerID, &dismissed, &snapLocalKeys, &snapSources); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPlacementGone
		}
		return err
	}
	if dismissed.Valid {
		return ErrPlacementGone
	}
	// The snapshot must belong to this runner's name. Without this an operator
	// could paste any historyId and take over the bindings of a runner this one
	// was never associated with — the offer would be honest and the endpoint
	// would not.
	if curName != snapName || prevRunnerID == "" || prevRunnerID == runnerID {
		return ErrPlacementGone
	}
	// A snapshot is of a runner that was deleted. Its id is never reused, so a
	// live row under it means the table was edited by hand; do not move the
	// bindings of a runner that is there.
	var prevLive int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM runners WHERE id = ?`, prevRunnerID).Scan(&prevLive); err != nil {
		return err
	}
	if prevLive > 0 {
		return ErrPlacementGone
	}

	type binding struct{ scopeID, scopeName string }
	var restore []binding
	rows, err := tx.QueryContext(ctx, restorableBindingsSQL, prevRunnerID, runnerID)
	if err != nil {
		return fmt.Errorf("read scope bindings: %w", err)
	}
	for rows.Next() {
		var b binding
		if err := rows.Scan(&b.scopeID, &b.scopeName); err != nil {
			rows.Close()
			return fmt.Errorf("read scope bindings: %w", err)
		}
		restore = append(restore, b)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("read scope bindings: %w", err)
	}
	rows.Close()
	// RK-15: the key assignments of this runner's agency, the same way.
	type keyAssignment struct{ credentialID, label string }
	var restoreKeys []keyAssignment
	rows, err = tx.QueryContext(ctx, restorableKeysSQL, prevRunnerID, runnerID)
	if err != nil {
		return fmt.Errorf("read key assignments: %w", err)
	}
	for rows.Next() {
		var k keyAssignment
		if err := rows.Scan(&k.credentialID, &k.label); err != nil {
			rows.Close()
			return fmt.Errorf("read key assignments: %w", err)
		}
		restoreKeys = append(restoreKeys, k)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("read key assignments: %w", err)
	}
	rows.Close()
	// 2.5.8 SC-9: the certificate grants of this runner's agency, the same way.
	type certGrant struct{ scopeID, principal string }
	var restoreGrants []certGrant
	rows, err = tx.QueryContext(ctx, restorableGrantsSQL, prevRunnerID, runnerID)
	if err != nil {
		return fmt.Errorf("read certificate grants: %w", err)
	}
	for rows.Next() {
		var g certGrant
		if err := rows.Scan(&g.scopeID, &g.principal); err != nil {
			rows.Close()
			return fmt.Errorf("read certificate grants: %w", err)
		}
		restoreGrants = append(restoreGrants, g)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("read certificate grants: %w", err)
	}
	rows.Close()
	if len(restore) == 0 && len(restoreKeys) == 0 && len(restoreGrants) == 0 {
		return ErrPlacementGone // nothing of this runner's agency is left to restore
	}

	// DRF-Q3: current ∪ restored, current first. Normalize de-dupes
	// case-insensitively (first casing wins) and enforces the caps; a violation
	// is the operator's to resolve, not ours to truncate silently.
	merged, err := tagutil.Normalize(append(tagutil.Parse(curTagsJSON), tagutil.Parse(tagsJSON)...))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPlacementTags, err)
	}
	mergedJSON, _ := json.Marshal(merged)
	if _, err := tx.ExecContext(ctx,
		`UPDATE runners SET tags = ? WHERE id = ?`, string(mergedJSON), runnerID); err != nil {
		return fmt.Errorf("restore tags: %w", err)
	}

	// The bindings, scope by scope. OR IGNORE then delete, as ReplaceScopeRunner
	// does: a scope an operator has already bound to this runner by hand would
	// collide on the primary key, and the old row is then simply dropped.
	ts := timetext.Now()
	scopeNames := make([]string, 0, len(restore))
	for _, b := range restore {
		if _, err := tx.ExecContext(ctx, `
			UPDATE OR IGNORE scope_runners
			   SET runner_id = ?, runner_name = ?, bound_by = ?, bound_at = ?
			 WHERE runner_id = ? AND scope_id = ?`, runnerID, curName, actor, ts, prevRunnerID, b.scopeID); err != nil {
			return fmt.Errorf("restore scope bindings: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM scope_runners WHERE runner_id = ? AND scope_id = ?`, prevRunnerID, b.scopeID); err != nil {
			return fmt.Errorf("restore scope bindings: %w", err)
		}
		scopeNames = append(scopeNames, b.scopeName)
	}

	// The key assignments, key by key, each with its change-log row under the
	// key's agency: a key reaching another runner is a change to who holds it.
	keyLabels := make([]string, 0, len(restoreKeys))
	for _, k := range restoreKeys {
		if _, err := tx.ExecContext(ctx, `
			UPDATE OR IGNORE runner_keys
			   SET runner_id = ?, runner_name = ?, granted_by = ?, granted_at = ?
			 WHERE runner_id = ? AND credential_id = ?`, runnerID, curName, actor, ts, prevRunnerID, k.credentialID); err != nil {
			return fmt.Errorf("restore key assignments: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM runner_keys WHERE runner_id = ? AND credential_id = ?`, prevRunnerID, k.credentialID); err != nil {
			return fmt.Errorf("restore key assignments: %w", err)
		}
		if err := auditlog.WriteChangeLog(ctx, tx, runnerAgency(ctx, tx, runnerID), actor, "SSH Keys", "runners assigned", k.label,
			"id="+k.credentialID+" moved from the previous enrolment "+prevRunnerID+" to runner "+curName+" (placement restored)"); err != nil {
			return fmt.Errorf("record key assignment: %w", err)
		}
		keyLabels = append(keyLabels, k.label)
	}

	// The certificate grants (SC-9), and what is carried with them: the
	// previous runner's "Allow keys kept on this runner" (SC-24) and its
	// source addresses (SC-25).
	grantLabels := make([]string, 0, len(restoreGrants))
	for _, g := range restoreGrants {
		if _, err := tx.ExecContext(ctx, `
			UPDATE OR IGNORE runner_cert_grants
			   SET runner_id = ?, runner_name = ?, granted_by = ?, granted_at = ?
			 WHERE runner_id = ? AND scope_id = ? AND principal = ?`, runnerID, curName, actor, ts, prevRunnerID, g.scopeID, g.principal); err != nil {
			return fmt.Errorf("restore certificate grants: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM runner_cert_grants WHERE runner_id = ? AND scope_id = ? AND principal = ?`,
			prevRunnerID, g.scopeID, g.principal); err != nil {
			return fmt.Errorf("restore certificate grants: %w", err)
		}
		grantLabels = append(grantLabels, g.principal)
	}
	if err := carryRunnerValues(ctx, tx, runnerID, snapLocalKeys, snapSources); err != nil {
		return err
	}

	summary := "placement restored: scopes " + strings.Join(scopeNames, ", ") +
		"; certificate grants for " + strings.Join(grantLabels, ", ") +
		"; SSH keys " + strings.Join(keyLabels, ", ") +
		" re-pointed from this runner's previous enrolment (tags: " + strings.Join(merged, ", ") + ")"
	if err := auditlog.WriteActivity(ctx, tx, auditlog.ActivityParams{
		AgencyID:   runnerAgency(ctx, tx, runnerID),
		At:         ts,
		Kind:       "config",
		Actor:      actor,
		Target:     "runner:" + curName,
		RunnerName: curName,
		Summary:    summary,
	}); err != nil {
		return fmt.Errorf("record placement: %w", err)
	}
	return tx.Commit()
}

// ErrPlacementShared is returned when a dismissal would withdraw an offer that
// is another agency's as well. Mapped 409 `placement_shared`.
var ErrPlacementShared = errors.New("the snapshot also holds bindings that are not this runner's agency's")

// DismissPlacement records that a snapshot is not to be restored (DRF-3,
// DRF-Q4). The mark goes on the snapshot, so it is withdrawn from every runner
// it could have been offered to; the row itself is kept as history.
//
// Because the mark is on the snapshot, who may set it is narrower than "anyone
// with a runner of that name" — the name is the agent's own word, and since
// 2.3.0 any agency can enrol an agent under any name. A dismissal is accepted
// only for a snapshot that is on offer to THIS runner (something of its own
// agency's is restorable, the accept's own test), and only when that is all
// the snapshot still holds. One that also holds another agency's bindings is
// that agency's offer too: dismissing it here would close their one-click way
// back, so it is refused (ErrPlacementShared), and this agency settles its own
// scopes by accepting or by re-binding them, after which the offer is gone for
// it anyway.
func (s *Service) DismissPlacement(ctx context.Context, runnerID string, historyID int64, actor string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck

	var curName string
	if err := tx.QueryRowContext(ctx, `SELECT name FROM runners WHERE id = ?`, runnerID).Scan(&curName); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPlacementGone
		}
		return err
	}
	var prevRunnerID string
	if err := tx.QueryRowContext(ctx,
		`SELECT runner_id FROM runner_placement_history WHERE id = ? AND name = ? AND dismissed_at IS NULL`,
		historyID, curName).Scan(&prevRunnerID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPlacementGone
		}
		return err
	}
	var restorable, held int
	if err := tx.QueryRowContext(ctx,
		`SELECT (SELECT COUNT(*) FROM (`+restorableBindingsSQL+`)) + (SELECT COUNT(*) FROM (`+restorableKeysSQL+`))
		      + (SELECT COUNT(*) FROM (`+restorableGrantsSQL+`))`,
		prevRunnerID, runnerID).Scan(&restorable); err != nil {
		return err
	}
	// Held: the scope bindings and key assignments the previous id keeps, of
	// every agency (RK-15 counts keys as SB counts scopes).
	if err := tx.QueryRowContext(ctx,
		`SELECT (SELECT COUNT(*) FROM scope_runners WHERE runner_id = ?1) + (SELECT COUNT(*) FROM runner_keys WHERE runner_id = ?1)
		      + (SELECT COUNT(*) FROM runner_cert_grants WHERE runner_id = ?1)`,
		prevRunnerID).Scan(&held); err != nil {
		return err
	}
	if restorable == 0 || prevRunnerID == runnerID {
		return ErrPlacementGone // not on offer to this runner: not its to dismiss
	}
	if held > restorable {
		return ErrPlacementShared
	}
	ts := timetext.Now()
	// Guarded on dismissed_at IS NULL so a double-click is a clean 409, not a
	// second audit row.
	res, err := tx.ExecContext(ctx,
		`UPDATE runner_placement_history SET dismissed_at = ?, dismissed_by = ?
		  WHERE id = ? AND name = ? AND dismissed_at IS NULL`, ts, actor, historyID, curName)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrPlacementGone
	}
	if err := auditlog.WriteActivity(ctx, tx, auditlog.ActivityParams{
		AgencyID:   runnerAgency(ctx, tx, runnerID),
		At:         ts,
		Kind:       "config",
		Actor:      actor,
		Target:     "runner:" + curName,
		RunnerName: curName,
		Summary:    "placement suggestion dismissed",
	}); err != nil {
		return fmt.Errorf("record dismissal: %w", err)
	}
	return tx.Commit()
}

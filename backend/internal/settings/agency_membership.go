package settings

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/secretstore"
	"slices"
	"sort"
	"strings"
)

// Agency membership across the four entity types that carry isolation
// (the agencies plan Phase 2, T2.6/T2.7 — migration 670).
//
// Runners already have this (SetRunnerAgencies, M2); scopes, secrets, variables
// and SSH keys get the same shape here, so "what belongs to DSS?" becomes one
// question with one answer instead of four mechanisms on two axes.
//
// THESE TABLES ARE NOW LOAD-BEARING (Phase 3). claimRun intersects a run's agency
// snapshot against runner_agencies, and reference resolution applies the AG-Q1(b)
// clause using secret_agencies / env_var_agencies / ssh_credential_agencies. A
// membership edit therefore changes which runs can reach which secrets — which is
// why every write here is audited, and why the endpoints are ConfigureApp-gated
// rather than sitting behind the weaker env-var permission.
//
// The governing convention was, until v2.3.0: an EMPTY membership set means "no
// agency restriction", NOT "reachable from nowhere". Global is an agency now
// (migration 1220): "no restriction" is a row that names Global, every entity is
// born with one, and an empty set is not a meaning but an error — the setters
// here refuse to produce it (ValidateAgencySet), and naming Global beside
// another agency is refused with it.

// ErrUnknownMember is returned when membership references an entity id that is not
// in the corresponding catalog — the write-time integrity guard, mirroring
// ErrUnknownRunner on the runner side (mapped 422).
var ErrUnknownMember = errors.New("unknown membership target")

// ErrOwnerRemoval is returned when a membership write would drop an entity's OWNING
// agency from its own visibility set (RA-15). Mapped 422 by the API.
var ErrOwnerRemoval = errors.New("cannot remove an entity's owning agency from its membership")

// MemberKind selects which entity type a membership assignment targets. The wire
// value is the kind segment of the endpoint path (scope / secret / env-var /
// ssh-credential), so the API layer never maps strings to tables itself.
type MemberKind string

const (
	MemberScope         MemberKind = "scope"
	MemberSecret        MemberKind = "secret"
	MemberEnvVar        MemberKind = "env-var"
	MemberSSHCredential MemberKind = "ssh-credential"
)

// memberTables maps a kind to its join table, the join table's entity column, and
// the catalog table the entity must exist in. Every value here is a compile-time
// constant — none of it is ever built from user input.
type memberTable struct {
	join    string // the membership join table
	col     string // its entity-id column
	catalog string // the table the entity id must exist in
	label   string // audit/display noun
}

func memberTableFor(k MemberKind) (memberTable, bool) {
	switch k {
	case MemberScope:
		return memberTable{"scope_agencies", "scope_id", "scopes", "scope"}, true
	case MemberSecret:
		return memberTable{"secret_agencies", "secret_id", "secrets", "secret"}, true
	case MemberEnvVar:
		return memberTable{"env_var_agencies", "env_var_id", "env_vars", "variable"}, true
	case MemberSSHCredential:
		return memberTable{"ssh_credential_agencies", "credential_id", "ssh_credentials", "SSH key"}, true
	}
	return memberTable{}, false
}

// AgencyMembership is one entity's agency set. The matrix endpoint is a list of
// these; PUT replaces the set for each posted entity and leaves the rest alone —
// the replace-per-row model of the scope-restrictions and runner-agencies matrices.
type AgencyMembership struct {
	ID        string   `json:"id"`
	AgencyIDs []string `json:"agencyIds"`
}

// ListAgencyMembership returns the entity→agency grid for one kind. Only entities
// with at least one agency appear — an absent row means "no membership", which
// under AG-Q1(b) is what keeps a global secret visible everywhere.
func ListAgencyMembership(ctx context.Context, database *sql.DB, kind MemberKind) ([]AgencyMembership, error) {
	t, ok := memberTableFor(kind)
	if !ok {
		return nil, fmt.Errorf("invalid membership kind %q", string(kind))
	}
	rows, err := database.QueryContext(ctx,
		`SELECT `+t.col+`, agency_id FROM `+t.join+` ORDER BY `+t.col+`, agency_id`)
	if err != nil {
		// Best-effort on a pre-670 schema, matching ListRunnerAgencies.
		return []AgencyMembership{}, nil
	}
	defer rows.Close()
	byEntity := map[string][]string{}
	var order []string
	for rows.Next() {
		var eid, aid string
		if err := rows.Scan(&eid, &aid); err != nil {
			return nil, err
		}
		if _, seen := byEntity[eid]; !seen {
			order = append(order, eid)
		}
		byEntity[eid] = append(byEntity[eid], aid)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]AgencyMembership, 0, len(order))
	for _, eid := range order {
		out = append(out, AgencyMembership{ID: eid, AgencyIDs: byEntity[eid]})
	}
	return out, nil
}

// SetAgencyMembership sets the ONE agency of each posted entity (LR-7, LR-54).
// Every entity and agency id is validated against its catalog FIRST — fail
// closed, no partial write — so a typo cannot leave half a batch applied.
//
// The body is still a list of agency ids per entity, because that is the route's
// shape and a row from before 2.3.0 may hold several. A write names exactly one:
// an agency, or Global. Several is refused (ErrOneAgency), none is refused
// (ErrAgencyRequired), and an entity that held several is narrowed to the one
// named.
//
// For a secret, a variable or an SSH key the agency IS the owner, so setting it
// moves the owner in the same transaction. That is the "transfer" RA-15 said
// did not exist: until 2.3.0 an owned row could not leave its owner at all, and
// the only way to move one was to delete and re-create it. A move that would
// land on a name the target already owns is refused (ErrOwnerConflict), since
// two rows of one agency with one name is the ambiguity the resolver refuses to
// pick between.
//
// A move that would take a Vault-backed row to an owner on another Vault is
// refused with a *VaultChangesError unless opts confirms it (2.5.1 SG6.2).
func SetAgencyMembership(ctx context.Context, database *sql.DB, kind MemberKind, assignments []AgencyMembership, actor string, opts ...MoveOptions) error {
	// LR-78: this changes what an access grant reaches (or what it is shown as),
	// so the grant snapshot is told on the way out — after the write, on every
	// return path, a failed half-write included.
	defer auth.GrantsChanged()
	t, ok := memberTableFor(kind)
	if !ok {
		return fmt.Errorf("invalid membership kind %q", string(kind))
	}
	targets := make([]string, len(assignments))
	for i, a := range assignments {
		var ec int
		if err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+t.catalog+` WHERE id=?`, a.ID).Scan(&ec); err != nil {
			return err
		}
		if ec == 0 {
			return ErrUnknownMember
		}
		ids := dedupeIDs(a.AgencyIDs)
		if err := ValidateAgencySet(ids); err != nil {
			return err
		}
		if len(ids) > 1 {
			return fmt.Errorf("%w: %s %s was given %d", ErrOneAgency, t.label, a.ID, len(ids))
		}
		var ac int
		if err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM agencies WHERE id=?`, ids[0]).Scan(&ac); err != nil {
			return err
		}
		if ac == 0 {
			return ErrUnknownAgency
		}
		targets[i] = ids[0]
		if kind == MemberScope {
			if fixed, err := ScopeAgencyFixedTo(ctx, database, a.ID); err != nil {
				return err
			} else if fixed != "" && fixed != ids[0] {
				return fmt.Errorf("%w (scope %s)", ErrScopeAgencyFixed, a.ID)
			}
			if err := certificateScopeMoving(ctx, database, a.ID, ids[0]); err != nil {
				return fmt.Errorf("%w (scope %s)", err, a.ID)
			}
		}
	}
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	var cms []catalogMove
	for i, a := range assignments {
		if kind == MemberScope {
			// A certificate scope left exactly where it is: nothing to write
			// (the review of SC3c, finding 1).
			if same, err := certificateScopeUnchanged(ctx, tx, a.ID, targets[i]); err != nil {
				return err
			} else if same {
				continue
			}
		}
		mv, err := moveOwner(ctx, tx, t, a.ID, targets[i])
		if err != nil {
			return err
		}
		if mv != nil {
			cms = append(cms, catalogMove{catalog: t.catalog, mv: *mv})
		}
		if kind == MemberScope {
			if err := presetScopeOwner(ctx, tx, a.ID, targets[i]); err != nil {
				return mapCertificateScopeFixed(err)
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+t.join+` WHERE `+t.col+`=?`, a.ID); err != nil {
			return mapCertificateScopeFixed(err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO `+t.join+` (`+t.col+`, agency_id) VALUES (?, ?)`, a.ID, targets[i]); err != nil {
			return mapCertificateScopeFixed(err)
		}
	}
	if err := checkVaultMoves(ctx, tx, cms, moveOptions(opts)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// T2.7 — membership is an ACCESS-CONTROL fact (it decides which runs can reach
	// which secrets), so every change belongs in change_log alongside the agency CRUD
	// it sits beside. The detail names the entities touched, never a value.
	//
	// Whose (C1, D2): the one agency every entity was given, else Global's,
	// with the entities in the detail.
	agency := agencyid.Global
	for i, tgt := range targets {
		if i == 0 {
			agency = ownerOrGlobalAgency(tgt)
		} else if ownerOrGlobalAgency(tgt) != agency {
			agency = agencyid.Global
			break
		}
	}
	audit(ctx, database, agency, actor, "Agencies", "membership-updated",
		t.label+" agencies", membershipAuditDetail(assignments))
	// 2.5.1 SG-12: a secret or an SSH key that changed hands is written in its
	// own category, once in the agency it left and once in the one it reached,
	// so each side's review shows it (a membership row is filed under one).
	auditMoves(ctx, database, actor, cms)
	return nil
}

// ownerMove is one row moveOwner gave to another agency.
type ownerMove struct{ id, name, from, to string }

// movedCategory is the change-log category a move of a row of catalog is
// written in, or "" for a kind whose moves are recorded as membership only.
func movedCategory(catalog string) string {
	switch catalog {
	case "secrets":
		return "Secrets"
	case "ssh_credentials":
		return "SSH Keys"
	}
	return ""
}

// presetScopeOwner makes agencyID the owner of a scope whose membership is
// about to be rewritten to that one agency (I2, migration 1440). The rewrite
// deletes the membership and inserts the new row, and the owner triggers
// follow each step with UPDATE OR IGNORE; the step between the two would make
// the scope Global's, which a name Global holds refuses, and the ignored step
// must never be the last. Setting the owner first makes the last step a
// no-op, and a name the target agency already has is refused here, as
// ErrScopeNameTaken, rather than as a constraint failure half-way through.
func presetScopeOwner(ctx context.Context, tx *sql.Tx, scopeID, agencyID string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE scopes SET owner_agency = ? WHERE id = ?`, agencyID, scopeID); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return fmt.Errorf("%w in that agency", ErrScopeNameTaken)
		}
		return fmt.Errorf("set the scope's owner: %w", err)
	}
	return nil
}

// MemberOwner reads an entity of a membership kind: whether it exists, and
// its owner_agency ("" for a kind whose catalog has none to compare: a
// scope's is its membership). For the move gate (2.4.0 Phase I4): a write
// that leaves the membership as it is still changes the row's agency when it
// changes its owner, which the setter does (moveOwner).
func MemberOwner(ctx context.Context, database *sql.DB, kind MemberKind, id string) (exists bool, owner string, err error) {
	t, ok := memberTableFor(kind)
	if !ok {
		return false, "", fmt.Errorf("unknown member kind %q", kind)
	}
	col := "''"
	if _, _, owned := ownedCatalog(t.catalog); owned {
		col = "owner_agency"
	}
	err = database.QueryRowContext(ctx, `SELECT `+col+` FROM `+t.catalog+` WHERE id = ?`, id).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	return err == nil, owner, err
}

// dedupeIDs drops repeats and blanks, keeping first-seen order.
func dedupeIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// vaultRowFits reports whether an entity may be OWNED by an agency as far as its
// Vault path goes (LR-80): true for anything that is not a Vault-backed secret
// or SSH key, for Global, and for a path inside one of the agency's prefixes.
// "Vault-backed" is each store's own question (a secret: any source that is not
// exactly "stored"; a key: a source that is exactly "vault"; either: a ref).
func vaultRowFits(ctx context.Context, tx *sql.Tx, t memberTable, entityID, agencyID string) (bool, error) {
	if agencyID == agencyid.Global || (t.catalog != "secrets" && t.catalog != "ssh_credentials") {
		return true, nil
	}
	var source string
	var ref sql.NullString
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(source, ''), vault_ref FROM `+t.catalog+` WHERE id = ?`, entityID).Scan(&source, &ref); err != nil {
		return false, err
	}
	vault := ref.String != ""
	if t.catalog == "secrets" {
		vault = vault || source != "stored"
	} else {
		vault = vault || source == "vault"
	}
	if !vault {
		return true, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT prefix FROM agency_vault_prefixes WHERE agency_id = ?`, agencyID)
	if err != nil {
		return false, err
	}
	var prefixes []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			return false, err
		}
		prefixes = append(prefixes, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	rows.Close()
	// The TARGET's provider judges: the row is to be read there (SM-9).
	p, err := StoreProviderOf(ctx, tx, agencyID)
	if err != nil {
		return false, err
	}
	ok, err := secretstore.Allowed(p, ref.String, prefixes)
	return err == nil && ok, nil
}

// ownedCatalog reports whether a membership table's entity has an owner (a
// secret, a variable, an SSH key) and how its name is spelled: the column that
// holds it, and whether a scope is part of its identity.
func ownedCatalog(catalog string) (nameCol string, scoped, owned bool) {
	switch catalog {
	case "secrets", "env_vars":
		return "key", true, true
	case "ssh_credentials":
		return "label", false, true
	}
	return "", false, false
}

// moveOwner makes agencyID the owner of an owned entity, inside the caller's
// transaction, and refuses when the agency already owns a row of that name: in
// the entity's own table (the UNIQUE would refuse a scoped one; a global-scoped
// pair is the hole migration 830 left, and is refused here), and for a secret
// or a variable in the other's table too, since the two share one namespace per
// owner. A no-op for a scope, which has no owner, and for a row already owned
// by agencyID.
func moveOwner(ctx context.Context, tx *sql.Tx, t memberTable, entityID, agencyID string) (*ownerMove, error) {
	nameCol, scoped, owned := ownedCatalog(t.catalog)
	if !owned {
		return nil, nil
	}
	var name, scope, owner string
	scopeExpr := "''"
	if scoped {
		scopeExpr = "COALESCE(scope, '')"
	}
	if err := tx.QueryRowContext(ctx,
		`SELECT `+nameCol+`, `+scopeExpr+`, owner_agency FROM `+t.catalog+` WHERE id = ?`, entityID).
		Scan(&name, &scope, &owner); err != nil {
		return nil, err
	}
	if owner == agencyID {
		return nil, nil
	}
	tables := []string{t.catalog}
	if scoped {
		tables = []string{"secrets", "env_vars"}
	}
	for _, table := range tables {
		q := `SELECT COUNT(*) FROM ` + table + ` WHERE ` + nameCol + ` = ? AND owner_agency = ? AND id <> ?`
		args := []any{name, agencyID, entityID}
		if scoped {
			q += ` AND COALESCE(scope, '') = ?`
			args = append(args, scope)
		}
		var n int
		if err := tx.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, fmt.Errorf("%w: %s %s", ErrOwnerConflict, t.label, name)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE `+t.catalog+` SET owner_agency = ? WHERE id = ?`, agencyID, entityID); err != nil {
		return nil, err
	}
	return &ownerMove{id: entityID, name: name, from: owner, to: agencyID}, nil
}

// membershipAuditDetail summarizes an assignment batch for the audit row: entity
// ids and their resulting agency counts. Ids only — no names, no values — and
// capped so a bulk matrix save cannot write an unbounded row.
func membershipAuditDetail(assignments []AgencyMembership) string {
	const cap = 20
	parts := make([]string, 0, len(assignments))
	for i, a := range assignments {
		if i == cap {
			parts = append(parts, fmt.Sprintf("… and %d more", len(assignments)-cap))
			break
		}
		parts = append(parts, fmt.Sprintf("%s=%d", a.ID, len(a.AgencyIDs)))
	}
	return strings.Join(parts, " ")
}

// AgencyMemberCounts returns, per agency id, how many rows of each entity kind
// belong to it. Used by the delete guard (T2.8) and, later, the Phase-4 matrix.
func AgencyMemberCounts(ctx context.Context, database *sql.DB, agencyID string) (map[MemberKind]int, error) {
	out := map[MemberKind]int{}
	for _, k := range []MemberKind{MemberScope, MemberSecret, MemberEnvVar, MemberSSHCredential} {
		t, _ := memberTableFor(k)
		var n int
		// A table that cannot be read fails the count. It used to report zero,
		// which the delete guard read as "nothing here references this agency".
		if err := database.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM `+t.join+` WHERE agency_id=?`, agencyID).Scan(&n); err != nil {
			return nil, fmt.Errorf("count %s members: %w", k, err)
		}
		out[k] = n
	}
	return out, nil
}

// ── The at-a-glance surface (Phase 4, T4.1/T4.2) ────────────────────────────
//
// The originating debugging session was lost because no surface answered "what
// belongs to DSS?" in one view — the operator had to hold five facts across four
// mechanisms at once. These two reads are that view's data.

// MatrixRow is one entity in the membership matrix: which kind it is, what it is
// called, and which agencies it belongs to. Scope is the entity's own scope where
// it has one ("" = global), so the matrix can show WHY two same-named rows differ.
type MatrixRow struct {
	Kind      string   `json:"kind"`
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Scope     string   `json:"scope"`
	AgencyIDs []string `json:"agencyIds"`
}

// AgencyMatrix is the whole grid: the agency columns plus every row that could
// belong to one, INCLUDING rows with no membership. That inclusion is the point —
// an empty row is not missing information, it is the statement "unrestricted,
// reachable from everywhere", which is exactly the fact an operator needs when
// deciding whether assigning membership will break something.
type AgencyMatrix struct {
	Agencies []Agency    `json:"agencies"`
	Rows     []MatrixRow `json:"rows"`
}

// BuildAgencyMatrix assembles the grid. Every catalog is read in full and joined
// in Go against one membership query per kind — never a query inside an open
// cursor (the pool deadlock in db.maxOpenConns).
func BuildAgencyMatrix(ctx context.Context, database *sql.DB) (*AgencyMatrix, error) {
	out := &AgencyMatrix{Agencies: []Agency{}, Rows: []MatrixRow{}}
	agencies, err := ListAgencies(ctx, database)
	if err != nil {
		return nil, err
	}
	out.Agencies = agencies

	// kind → (entity id → agency ids), one query per kind.
	membership := map[string]map[string][]string{}
	for _, k := range []MemberKind{MemberScope, MemberSecret, MemberEnvVar, MemberSSHCredential} {
		list, err := ListAgencyMembership(ctx, database, k)
		if err != nil {
			return nil, err
		}
		m := map[string][]string{}
		for _, a := range list {
			m[a.ID] = a.AgencyIDs
		}
		membership[string(k)] = m
	}
	runnerMembers, err := ListRunnerAgencies(ctx, database)
	if err != nil {
		return nil, err
	}
	runnerMap := map[string][]string{}
	for _, r := range runnerMembers {
		runnerMap[r.RunnerID] = r.AgencyIDs
	}

	add := func(kind, query string, member map[string][]string) error {
		rows, err := database.QueryContext(ctx, query)
		if err != nil {
			return nil // best-effort per catalog: one missing table must not blank the grid
		}
		defer rows.Close()
		for rows.Next() {
			var r MatrixRow
			var scope sql.NullString
			if err := rows.Scan(&r.ID, &r.Name, &scope); err != nil {
				return err
			}
			r.Kind, r.Scope = kind, scope.String
			r.AgencyIDs = member[r.ID]
			if r.AgencyIDs == nil {
				r.AgencyIDs = []string{}
			}
			out.Rows = append(out.Rows, r)
		}
		return rows.Err()
	}
	if err := add("scope", `SELECT id, name, '' FROM scopes ORDER BY name`, membership["scope"]); err != nil {
		return nil, err
	}
	if err := add("secret", `SELECT id, key, COALESCE(scope,'') FROM secrets ORDER BY key, scope`, membership["secret"]); err != nil {
		return nil, err
	}
	if err := add("env-var", `SELECT id, key, COALESCE(scope,'') FROM env_vars ORDER BY key, scope`, membership["env-var"]); err != nil {
		return nil, err
	}
	if err := add("ssh-credential", `SELECT id, label, '' FROM ssh_credentials ORDER BY label`, membership["ssh-credential"]); err != nil {
		return nil, err
	}
	if err := add("runner", `SELECT id, name, '' FROM runners ORDER BY name`, runnerMap); err != nil {
		return nil, err
	}
	return out, nil
}

// AgencyMember is one entity inside an agency, for the per-agency detail view.
type AgencyMember struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Name   string `json:"name"`
	Scope  string `json:"scope,omitempty"`
	Status string `json:"status,omitempty"` // runners only
}

// AgencyDetail answers "what is in this agency, and will anything actually run
// here?" (T4.2/T4.3).
type AgencyDetail struct {
	Agency  Agency         `json:"agency"`
	Members []AgencyMember `json:"members"`
	// OnlineRunners is the count of ONLINE members of this agency. ZERO is the trap
	// from the originating investigation: every run targeting this agency queues
	// forever, and until now that was visible only on the run, one run at a time.
	OnlineRunners int `json:"onlineRunners"`
	// QueuedRuns is how many runs are waiting on this agency right now. Read
	// together with OnlineRunners it turns "runs will queue forever" from a
	// prediction into a count.
	QueuedRuns int `json:"queuedRuns"`
}

// BuildAgencyDetail loads one agency's contents. Returns (nil, nil) when the
// agency does not exist.
func BuildAgencyDetail(ctx context.Context, database *sql.DB, agencyID string) (*AgencyDetail, error) {
	ag, err := GetAgency(ctx, database, agencyID)
	if err != nil || ag == nil {
		return nil, err
	}
	d := &AgencyDetail{Agency: *ag, Members: []AgencyMember{}}

	collect := func(kind, query string) error {
		rows, err := database.QueryContext(ctx, query, agencyID)
		if err != nil {
			return nil // best-effort, as above
		}
		defer rows.Close()
		for rows.Next() {
			var m AgencyMember
			var scope, status sql.NullString
			if err := rows.Scan(&m.ID, &m.Name, &scope, &status); err != nil {
				return err
			}
			m.Kind, m.Scope, m.Status = kind, scope.String, status.String
			d.Members = append(d.Members, m)
		}
		return rows.Err()
	}
	if err := collect("scope", `
		SELECT s.id, s.name, '', '' FROM scope_agencies sa
		JOIN scopes s ON s.id = sa.scope_id WHERE sa.agency_id = ? ORDER BY s.name`); err != nil {
		return nil, err
	}
	if err := collect("secret", `
		SELECT s.id, s.key, COALESCE(s.scope,''), '' FROM secret_agencies m
		JOIN secrets s ON s.id = m.secret_id WHERE m.agency_id = ? ORDER BY s.key`); err != nil {
		return nil, err
	}
	if err := collect("env-var", `
		SELECT v.id, v.key, COALESCE(v.scope,''), '' FROM env_var_agencies m
		JOIN env_vars v ON v.id = m.env_var_id WHERE m.agency_id = ? ORDER BY v.key`); err != nil {
		return nil, err
	}
	if err := collect("ssh-credential", `
		SELECT c.id, c.label, '', '' FROM ssh_credential_agencies m
		JOIN ssh_credentials c ON c.id = m.credential_id WHERE m.agency_id = ? ORDER BY c.label`); err != nil {
		return nil, err
	}
	if err := collect("runner", `
		SELECT r.id, r.name, '', r.status FROM runner_agencies m
		JOIN runners r ON r.id = m.runner_id WHERE m.agency_id = ? ORDER BY r.name`); err != nil {
		return nil, err
	}
	for _, m := range d.Members {
		if m.Kind == "runner" && m.Status == "online" {
			d.OnlineRunners++
		}
	}
	// Queued runs targeting this agency, from the migration-690 index (the same
	// structure claimRun probes, so this count and dispatch cannot disagree).
	_ = database.QueryRowContext(ctx, `
		SELECT COUNT(DISTINCT r.id) FROM run_agencies rag
		JOIN runs r     ON r.id = rag.run_id
		JOIN agencies a ON a.name = rag.agency
		WHERE a.id = ? AND r.status = 'queued'`, agencyID).Scan(&d.QueuedRuns)
	return d, nil
}

// entityOwner reads an entity's owning agency id, or "" when unowned / unknown /
// on a pre-830 schema (where the column does not exist yet). `table` is a
// compile-time constant from memberTableFor, never input.
func entityOwner(ctx context.Context, database *sql.DB, table, id string) string {
	if table == "scopes" {
		// A scope's owner_agency (1410) is its membership, kept equal to it by
		// triggers, not an owner of its own: taking an agency out of a scope is
		// the membership change itself, which LR-26 governs.
		return ""
	}
	var owner string
	if err := database.QueryRowContext(ctx,
		`SELECT COALESCE(owner_agency,'') FROM `+table+` WHERE id = ?`, id).Scan(&owner); err != nil {
		return ""
	}
	return owner
}

// ── Agency-scoped membership (RB-22) ─────────────────────────────────────────
//
// The inverse write axis. SetAgencyMembership replaces ONE ENTITY's agency list;
// SetAgencyMembers replaces ONE AGENCY's member list. The distinction is not
// cosmetic — it is what makes concurrent administration safe. Under the
// entity-centric setter, an agency-centric editor would have to read an entity's
// full agencyIds, modify it, and write it back: two admins editing two DIFFERENT
// departments would race on the same rows, and the loser's change silently
// vanishes. This setter touches only rows WHERE agency_id = this agency, so edits
// to different agencies cannot interact by construction.

// AgencyMemberRef names one entity for the agency-scoped setter. Kind takes the
// same wire values as AgencyMember/MatrixRow ("scope", "secret", "env-var",
// "ssh-credential", "runner").
type AgencyMemberRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// agencyMemberTables extends memberTableFor with the runner kind, which predates
// the unified membership machinery and keeps its own join table.
func agencyMemberTableFor(kind string) (memberTable, bool) {
	if kind == "runner" {
		return memberTable{"runner_agencies", "runner_id", "runners", "runner"}, true
	}
	return memberTableFor(MemberKind(kind))
}

// ValidAgencyMemberKind reports whether k is a kind the agency-scoped setter
// accepts — the four unified kinds plus runner.
func ValidAgencyMemberKind(k string) bool {
	_, ok := agencyMemberTableFor(k)
	return ok
}

// AgencyMembersDelta is what a SetAgencyMembers call would change, computed
// against the same rows the setter deletes and inserts. The API layer needs it
// BEFORE writing: the RF-1b re-homing guard authorizes each ADDED entity
// individually, and a denial must name the entity rather than fail the batch
// opaquely.
type AgencyMembersDelta struct {
	Added   []AgencyMemberRef
	Removed []AgencyMemberRef
}

// ComputeAgencyMembersDelta diffs the desired member set against the agency's
// current rows. Order is deterministic (kind, then id) so audit rows and error
// messages are stable.
func ComputeAgencyMembersDelta(ctx context.Context, database *sql.DB, agencyID string, desired []AgencyMemberRef) (*AgencyMembersDelta, error) {
	current := map[string]bool{}
	for _, kind := range []string{"scope", "secret", "env-var", "ssh-credential", "runner"} {
		t, _ := agencyMemberTableFor(kind)
		rows, err := database.QueryContext(ctx,
			`SELECT `+t.col+` FROM `+t.join+` WHERE agency_id = ?`, agencyID)
		if err != nil {
			continue // best-effort per catalog, matching AgencyMatrix
		}
		for rows.Next() {
			var eid string
			if err := rows.Scan(&eid); err != nil {
				rows.Close()
				return nil, err
			}
			current[kind+"\x00"+eid] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}

	want := map[string]AgencyMemberRef{}
	for _, m := range desired {
		want[m.Kind+"\x00"+m.ID] = m
	}
	d := &AgencyMembersDelta{Added: []AgencyMemberRef{}, Removed: []AgencyMemberRef{}}
	for key, m := range want {
		if !current[key] {
			d.Added = append(d.Added, m)
		}
	}
	for key := range current {
		if _, keep := want[key]; !keep {
			kind, id, _ := strings.Cut(key, "\x00")
			d.Removed = append(d.Removed, AgencyMemberRef{Kind: kind, ID: id})
		}
	}
	sortRefs := func(refs []AgencyMemberRef) {
		sort.Slice(refs, func(i, j int) bool {
			if refs[i].Kind != refs[j].Kind {
				return refs[i].Kind < refs[j].Kind
			}
			return refs[i].ID < refs[j].ID
		})
	}
	sortRefs(d.Added)
	sortRefs(d.Removed)
	return d, nil
}

// SetAgencyMembers replaces one agency's member set across all five kinds.
//
// Validation is fail-closed and complete before any write, mirroring
// SetAgencyMembership: the agency and every desired entity must exist, and a
// removal may not strip an entity from the agency that OWNS it (RA-15 — ownership
// transfer is a deliberate separate act, and a membership edit that leaves a row
// unreachable by its own department is never what the operator meant).
//
// Only rows with agency_id = agencyID are deleted or inserted. An entity's
// memberships in OTHER agencies are untouched — that isolation is this function's
// reason to exist.
//
// The moves it makes, an addition's and a removal's that settles a held row,
// are held to the Vault rule of SetAgencyMembership (2.5.1 SG6.2).
func SetAgencyMembers(ctx context.Context, database *sql.DB, agencyID string, desired []AgencyMemberRef, actor string, opts ...MoveOptions) (*AgencyMembersDelta, error) {
	// LR-78: this changes what an access grant reaches (or what it is shown as),
	// so the grant snapshot is told on the way out — after the write, on every
	// return path, a failed half-write included.
	defer auth.GrantsChanged()
	var ac int
	_ = database.QueryRowContext(ctx, `SELECT COUNT(*) FROM agencies WHERE id=?`, agencyID).Scan(&ac)
	if ac == 0 {
		return nil, ErrUnknownAgency
	}
	for _, m := range desired {
		t, ok := agencyMemberTableFor(m.Kind)
		if !ok {
			return nil, fmt.Errorf("%w: invalid member kind %q", ErrUnknownMember, m.Kind)
		}
		var ec int
		_ = database.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+t.catalog+` WHERE id=?`, m.ID).Scan(&ec)
		if ec == 0 {
			return nil, fmt.Errorf("%w: %s %s", ErrUnknownMember, t.label, m.ID)
		}
	}

	delta, err := ComputeAgencyMembersDelta(ctx, database, agencyID, desired)
	if err != nil {
		return nil, err
	}
	// GR-18 before the rest: a scope from an agency's repository is that
	// agency's, whichever way this save would move it.
	scopeFixed := func(refs []AgencyMemberRef, refused func(fixed string) bool) error {
		for _, m := range refs {
			if m.Kind != string(MemberScope) {
				continue
			}
			fixed, err := ScopeAgencyFixedTo(ctx, database, m.ID)
			if err != nil {
				return err
			}
			if fixed != "" && refused(fixed) {
				return fmt.Errorf("%w (scope %s)", ErrScopeAgencyFixed, m.ID)
			}
		}
		return nil
	}
	if err := scopeFixed(delta.Removed, func(fixed string) bool { return fixed == agencyID }); err != nil {
		return nil, err
	}
	if err := scopeFixed(delta.Added, func(fixed string) bool { return fixed != agencyID }); err != nil {
		return nil, err
	}
	for _, m := range delta.Removed {
		t, _ := agencyMemberTableFor(m.Kind)
		// RA-15 first, because it is the more specific refusal: an entity this
		// agency OWNS cannot leave it at all.
		if agencyID != agencyid.Global && entityOwner(ctx, database, t.catalog, m.ID) == agencyID {
			return nil, fmt.Errorf("%w: %s %s is owned by this agency, so it cannot be removed from it — to move it, set its agency to the one it should belong to",
				ErrOwnerRemoval, t.label, m.ID)
		}
		// LR-26: removing an entity from this agency must not leave it in none.
		var others int
		if err := database.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM `+t.join+` WHERE `+t.col+` = ? AND agency_id <> ?`, m.ID, agencyID).Scan(&others); err != nil {
			return nil, err
		}
		if others == 0 {
			return nil, fmt.Errorf("%w: %s %s is in no other agency", ErrAgencyRequired, t.label, m.ID)
		}
	}
	// An ADD through this route puts an entity in this agency without touching
	// its others, so it is only ever legal for an entity that has no other NAMED
	// agency: one of Global's, which the add takes out of Global (a trigger) and,
	// for a secret, variable or key, gives to this agency as its owner.
	//
	//   into Global            the entity is in a named agency → global_mixed (LR-25)
	//   into a named agency    the entity is in ANOTHER named agency → one_agency
	//                          (LR-7, LR-54): that is a move, and a move is made
	//                          by setting the entity's agency, with authority on
	//                          both sides
	//
	// A runner is not held to the second: what a runner may serve is a rule of
	// its own, with its own writer.
	for _, m := range delta.Added {
		t, _ := agencyMemberTableFor(m.Kind)
		var named int
		if err := database.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM `+t.join+` WHERE `+t.col+` = ? AND agency_id NOT IN (?, ?)`,
			m.ID, agencyid.Global, agencyID).Scan(&named); err != nil {
			return nil, err
		}
		if named == 0 {
			continue
		}
		if m.Kind == "runner" {
			// The local runner's list is its owner (2.5.3, CA-8); the
			// invariant below judges it (MA-14 let it hold Global beside
			// named agencies until §0a).
			if local, lerr := IsLocalRunner(ctx, database, m.ID); lerr != nil {
				return nil, lerr
			} else if local {
				continue
			}
		}
		if agencyID == agencyid.Global {
			return nil, fmt.Errorf("%w: %s %s belongs to another agency", ErrGlobalMixed, t.label, m.ID)
		}
		if m.Kind != "runner" {
			return nil, fmt.Errorf("%w: %s %s already belongs to another", ErrOneAgency, t.label, m.ID)
		}
	}

	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck
	// MA-11: this route is a writer of a runner's serve list like any other.
	// Adding a runner here would make an agent serve an agency that is not its
	// owner; removing one narrows a legacy placement, or would empty an agent's
	// list. Judged against each runner's list as it stands, before the writes.
	for _, c := range []struct {
		refs []AgencyMemberRef
		add  bool
	}{{delta.Added, true}, {delta.Removed, false}} {
		for _, m := range c.refs {
			if m.Kind != "runner" {
				continue
			}
			owner, before, local, err := runnerPlacement(ctx, tx, m.ID)
			if err != nil {
				return nil, err
			}
			var after []string
			if c.add {
				after = append(slices.Clone(before), agencyID)
			} else {
				for _, a := range before {
					if a != agencyID {
						after = append(after, a)
					}
				}
			}
			if err := CheckRunnerPlacement(local, owner, before, after); err != nil {
				return nil, fmt.Errorf("%w: runner %s", err, m.ID)
			}
		}
	}
	var moved []catalogMove // 2.5.1 SG-12: written after the commit
	for _, m := range delta.Removed {
		t, _ := agencyMemberTableFor(m.Kind)
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM `+t.join+` WHERE `+t.col+` = ? AND agency_id = ?`, m.ID, agencyID); err != nil {
			return nil, err
		}
	}
	for _, m := range delta.Added {
		t, _ := agencyMemberTableFor(m.Kind)
		// The agency is the owner (LR-54): an entity that joins it from Global
		// is its own from here on.
		mv, err := moveOwner(ctx, tx, t, m.ID, agencyID)
		if err != nil {
			return nil, err
		}
		if mv != nil {
			moved = append(moved, catalogMove{catalog: t.catalog, mv: *mv})
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO `+t.join+` (`+t.col+`, agency_id) VALUES (?, ?)`, m.ID, agencyID); err != nil {
			return nil, err
		}
	}
	// LR-7 and LR-54 again, where they cannot be raced: the "is it in another
	// named agency" test above read outside this transaction, so a concurrent
	// move of the same row could land between it and these inserts and leave the
	// row in two. Whatever else happened, nothing this save added may end up in
	// this agency and another.
	for _, m := range delta.Added {
		if m.Kind == "runner" {
			continue
		}
		t, _ := agencyMemberTableFor(m.Kind)
		var others int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM `+t.join+` WHERE `+t.col+` = ? AND agency_id <> ?`, m.ID, agencyID).Scan(&others); err != nil {
			return nil, err
		}
		if others > 0 {
			if agencyID == agencyid.Global {
				return nil, fmt.Errorf("%w: %s %s belongs to another agency", ErrGlobalMixed, t.label, m.ID)
			}
			return nil, fmt.Errorf("%w: %s %s already belongs to another", ErrOneAgency, t.label, m.ID)
		}
	}
	// LR-26 again, where it cannot be raced: the "is it in another agency" test
	// above read outside this transaction, so two editors each removing an entity
	// from a different agency could both pass it and leave the entity in none.
	// Whatever else happened, nothing this save removed may end with no agency.
	for _, m := range delta.Removed {
		t, _ := agencyMemberTableFor(m.Kind)
		var left int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM `+t.join+` WHERE `+t.col+` = ?`, m.ID).Scan(&left); err != nil {
			return nil, err
		}
		if left == 0 {
			return nil, fmt.Errorf("%w: %s %s is in no other agency", ErrAgencyRequired, t.label, m.ID)
		}
		// A row several agencies shared before 2.3.0 is Global-owned with each of
		// them as a member. Removing it from all but one settles it: the one that
		// is left is its agency, so it becomes the owner.
		if _, _, owned := ownedCatalog(t.catalog); owned && left == 1 {
			var last string
			if err := tx.QueryRowContext(ctx,
				`SELECT agency_id FROM `+t.join+` WHERE `+t.col+` = ?`, m.ID).Scan(&last); err != nil {
				return nil, err
			}
			// ...unless the row is Vault-backed and its path is not one the
			// remaining agency may name (LR-80): an agency owns a Vault path only
			// inside its prefixes, and a removal by ANOTHER agency must not be a
			// way round that. The row stays Global-owned with its one member,
			// works as it did, and stays in the inbox until it is settled.
			fits, err := vaultRowFits(ctx, tx, t, m.ID, last)
			if err != nil {
				return nil, err
			}
			if !fits {
				continue
			}
			mv, err := moveOwner(ctx, tx, t, m.ID, last)
			if err != nil {
				return nil, err
			}
			if mv != nil {
				moved = append(moved, catalogMove{catalog: t.catalog, mv: *mv})
			}
		}
	}
	if err := checkVaultMoves(ctx, tx, moved, moveOptions(opts)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	// Membership is an access-control fact (T2.7); the audit names the agency and
	// the ids that moved, never a value. A no-op save writes no row — an audit
	// trail of "nothing changed" entries buries the entries that matter.
	if len(delta.Added)+len(delta.Removed) > 0 {
		audit(ctx, database, agencyID, actor, "Agencies", "membership-updated",
			"agency members: "+agencyID, agencyMembersAuditDetail(delta))
	}
	auditMoves(ctx, database, actor, moved)
	return delta, nil
}

// catalogMove is a moveOwner result with the table it was in.
type catalogMove struct {
	catalog string
	mv      ownerMove
	// vaultConfirmed: the move took a Vault-backed row to another Vault, as
	// the request confirmed (2.5.1 SG6.2).
	vaultConfirmed bool
}

// auditMoves writes 2.5.1 SG-12's "moved" rows for the secrets and keys among
// moves: once in the agency each left, once in the one it reached.
func auditMoves(ctx context.Context, database *sql.DB, actor string, moves []catalogMove) {
	for _, m := range moves {
		cat := movedCategory(m.catalog)
		if cat == "" {
			continue
		}
		from, to := ownerOrGlobalAgency(m.mv.from), ownerOrGlobalAgency(m.mv.to)
		vault := ""
		if m.vaultConfirmed {
			vault = " vault-change=confirmed"
		}
		audit(ctx, database, from, actor, cat, "moved", m.mv.name, "id="+m.mv.id+" to="+to+vault)
		audit(ctx, database, to, actor, cat, "moved", m.mv.name, "id="+m.mv.id+" from="+from+vault)
	}
}

// agencyMembersAuditDetail renders a delta for change_log: ids only, capped like
// membershipAuditDetail so a bulk save cannot write an unbounded row.
func agencyMembersAuditDetail(d *AgencyMembersDelta) string {
	var parts []string
	render := func(verb string, refs []AgencyMemberRef) {
		if len(refs) == 0 {
			return
		}
		names := make([]string, 0, len(refs))
		for i, m := range refs {
			if i == 8 {
				names = append(names, fmt.Sprintf("… %d more", len(refs)-i))
				break
			}
			names = append(names, m.Kind+":"+m.ID)
		}
		parts = append(parts, verb+" "+strings.Join(names, ", "))
	}
	render("added", d.Added)
	render("removed", d.Removed)
	return strings.Join(parts, "; ")
}

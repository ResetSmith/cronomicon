package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"path/filepath"
	"strings"
	"time"

	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/inventory"
	"github.com/ResetSmith/cronomicon/internal/repoid"
	"github.com/ResetSmith/cronomicon/internal/tagutil"
)

// Scope is the wire representation of a scope (both local and git-source).
type Scope struct {
	ID          string   `json:"id"`
	Source      string   `json:"source"`
	Scope       string   `json:"scope"`
	Name        *string  `json:"name,omitempty"`
	Description *string  `json:"description"`
	Hosts       []string `json:"hosts,omitempty"`
	HostCount   int      `json:"hostCount"`
	GitLabURL   *string  `json:"gitlabUrl,omitempty"`
	SidecarPath *string  `json:"sidecarPath,omitempty"`
	// Owner and PragmaErrors are the Git metadata of a git-source scope: the
	// `owner` declared in the inventory's sidecar or pragma (sidecar wins), and
	// the line-numbered errors from the strict pragma parse. Both come from
	// scopes.git_meta_json, written by sync; both are absent on a
	// cronomicon-source scope.
	Owner        *string     `json:"owner,omitempty"`
	PragmaErrors []LineError `json:"pragmaErrors,omitempty"`
	// M2 inventory projection summary (populated for inventory scopes of either
	// source). The full group/host-var tree is served by GET /scopes/{id}/inventory.
	HasInventory     bool         `json:"hasInventory"`
	InventoryFormat  *string      `json:"inventoryFormat,omitempty"`
	ProjectionStatus *string      `json:"projectionStatus,omitempty"` // ok | unavailable (projection is all-or-nothing)
	Groups           []ScopeGroup `json:"groups,omitempty"`           // M3 targetable groups (NAMES only — for the run dialog selector)
	LastChangedAt    *string      `json:"lastChangedAt"`
	CreatedBy        string       `json:"createdBy,omitempty"`
	CreatedAt        string       `json:"createdAt,omitempty"`
	LastModifiedBy   string       `json:"lastModifiedBy,omitempty"`
	LastModifiedAt   string       `json:"lastModifiedAt,omitempty"`
	// Agency is the network-isolation zone this scope's hosts live in (agency-support.md
	// M1). Operator-owned overlay set via PUT /scopes/{id}/agency; survives re-sync.
	// T3.8 — the FULL agency set (migration 670), not a single agency: a scope may
	// belong to several. The scalar `agency` field it replaces was backed by
	// scopes.agency_id, dropped in migration 700.
	Agencies []AgencyRef `json:"agencies"`
	// Tags are the operator-owned labels on this scope (migration 1160, ST band):
	// SQLite-only, written by PUT /scope-tags/{scopeId}, never parsed from Git and
	// absent from the sync upsert, so they survive a re-sync. Always non-nil.
	// Organisational only — nothing dispatches, gates or warns on a scope tag.
	Tags []string `json:"tags"`
	// BoundRunners are the runners this scope is restricted to (migration 1180,
	// SB band). Empty means unrestricted: any runner eligible by agency may serve
	// it. Operator-owned overlay set via PUT /scopes/{id}/runners; never parsed
	// from Git and untouched by sync. Always non-nil. A binding whose runner has
	// been deregistered is still listed (registered=false) and still restricts.
	BoundRunners []execspec.BoundRunner `json:"boundRunners"`
	// SSHAuth is how the scope's hosts are reached (2.5.8 SC-8, migration
	// 1820): "key" or "certificate". An operator overlay, never from Git.
	SSHAuth string `json:"sshAuth"`
	// CertLogins are, on a certificate scope, the logins a runner's grant
	// covers there (execspec.ScopeGrantedLogins): what the Run dialog offers
	// as connect-as (2.5.8 SC6d). Absent on a key scope.
	CertLogins []string `json:"certLogins,omitempty"`
}

// AgencyRef is the lightweight {id,name} of a scope's bound agency.
type AgencyRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ScopeGroup is a targetable inventory group (name + member count) — the
// non-sensitive summary the run dialog's group selector needs (M3). The full
// group tree with vars is served only by the ConfigureApp-gated inventory endpoint.
type ScopeGroup struct {
	Name      string `json:"name"`
	HostCount int    `json:"hostCount"`
}

// LineError represents a 1-based validation error from strict parsing (S10).
type LineError struct {
	File    string `json:"file,omitempty"`
	Line    int    `json:"line,omitempty"`
	Field   string `json:"field,omitempty"`
	Message string `json:"message"`
}

// InventoryValidationError is returned when secret-bearing variables are present
// in the raw inventory supplied at creation/edit time.
type InventoryValidationError struct {
	Errors []LineError
}

func (e InventoryValidationError) Error() string {
	return fmt.Sprintf("inventory validation failed with %d error(s)", len(e.Errors))
}

// LocalScopeInput is the caller-supplied payload for create/update.
type LocalScopeInput struct {
	Scope        string
	Description  *string
	Hosts        []string
	RawInventory *string
	// OwnerAgency is the agency a new scope is created in (I2: its name is
	// unique there). Global's when empty. Read by CreateScope only.
	OwnerAgency string
}

// BrokenReference describes a dangling scope reference after a rename.
type BrokenReference struct {
	Entity string `json:"entity"`
	Name   string `json:"name"`
}

// repoLinkSet is every repository's URL, branch and kind, for building the
// link to a file of one of them (its shape is its host's, 2.6.1 HO-17).
type repoLinkSet map[string]repoLink

type repoLink struct{ base, branch, kind string }

// repoLinks reads them. A read that fails yields none, and no scope gets a
// link: the link is a convenience, and a scope list must not fail for it.
func repoLinks(ctx context.Context, database *sql.DB) repoLinkSet {
	out := repoLinkSet{}
	rows, err := database.QueryContext(ctx, `SELECT id, url, branch, kind FROM git_repos`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, url, branch, kind string
		if rows.Scan(&id, &url, &branch, &kind) == nil {
			out[id] = repoLink{strings.TrimSuffix(strings.TrimSuffix(url, "/"), ".git"), branch, kind}
		}
	}
	return out
}

// fileURL is the address of one file of a repository in its web interface, or
// "" when the repository has no URL. A scope from before a scope recorded its
// repository (none since migration 1310) is Global's.
func (l repoLinkSet) fileURL(repoID, path string) string {
	if repoID == "" {
		repoID = repoid.Global
	}
	r, ok := l[repoID]
	if !ok {
		return ""
	}
	return RepoFileURL(r.kind, r.base, r.branch, path)
}

// ListScopes returns scopes. If sourceFilter is provided, it filters by source ('git' or 'cronomicon').
func ListScopes(ctx context.Context, database *sql.DB, sourceFilter string) ([]Scope, error) {
	// Each repository's URL and branch, to resolve GitLabURL for git-source
	// scopes: a scope's link is to ITS repository (scopes.repo_id, 2.4.0).
	links := repoLinks(ctx, database)

	var query string
	var args []any
	if sourceFilter != "" {
		query = `SELECT id, name, source, description, created_by, created_at,
		                last_modified_by, last_modified_at, source_path, git_meta_json, synced_at, inventory_format, projection_status, CAST((raw_inventory IS NOT NULL AND raw_inventory != '') AS TEXT) AS has_inventory, tags,
		                COALESCE(repo_id, ''), ssh_auth
		         FROM scopes WHERE source=? ORDER BY name`
		args = append(args, sourceFilter)
	} else {
		query = `SELECT id, name, source, description, created_by, created_at,
		                last_modified_by, last_modified_at, source_path, git_meta_json, synced_at, inventory_format, projection_status, CAST((raw_inventory IS NOT NULL AND raw_inventory != '') AS TEXT) AS has_inventory, tags,
		                COALESCE(repo_id, ''), ssh_auth
		         FROM scopes ORDER BY source DESC, name`
	}

	rows, err := database.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list scopes: %w", err)
	}
	defer rows.Close()

	var out []Scope
	for rows.Next() {
		var sc Scope
		var desc, createdBy, lastModBy, lastModAt, sourcePath, gitMeta, syncedAt, invFmt, projStatus, hasInvStr sql.NullString
		var tagsRaw, scopeRepo string
		if err := rows.Scan(
			&sc.ID, &sc.Scope, &sc.Source, &desc,
			&createdBy, &sc.CreatedAt, &lastModBy, &lastModAt,
			&sourcePath, &gitMeta, &syncedAt, &invFmt, &projStatus, &hasInvStr, &tagsRaw,
			&scopeRepo, &sc.SSHAuth,
		); err != nil {
			return nil, err
		}

		if desc.Valid {
			sc.Description = &desc.String
		}
		if createdBy.Valid {
			sc.CreatedBy = createdBy.String
		}
		if lastModBy.Valid {
			sc.LastModifiedBy = lastModBy.String
		}
		if lastModAt.Valid {
			sc.LastModifiedAt = lastModAt.String
		}
		applyInvSummary(&sc, invFmt, projStatus, hasInvStr)
		sc.Tags = tagutil.Parse(tagsRaw)

		if sc.Source == "git" {
			applyGitMeta(&sc, gitMeta)
			if sourcePath.Valid && sourcePath.String != "" {
				filename := filepath.Base(sourcePath.String)
				sc.Name = &filename
				if urlVal := links.fileURL(scopeRepo, sourcePath.String); urlVal != "" {
					sc.GitLabURL = &urlVal
				}
			}
			if syncedAt.Valid && syncedAt.String != "" {
				t := syncedAt.String
				sc.LastChangedAt = &t
			} else {
				t := sc.CreatedAt
				sc.LastChangedAt = &t
			}
		} else {
			// cronomicon source
			t := sc.LastModifiedAt
			sc.LastChangedAt = &t
		}

		out = append(out, sc)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Now fetch hosts for each scope (separate queries, connection released).
	for i := range out {
		hosts, _ := getScopeHosts(ctx, database, out[i].ID)
		out[i].Hosts = hosts
		out[i].HostCount = len(hosts)
		out[i].Groups, _ = getScopeGroups(ctx, database, out[i].ID)
		out[i].Agencies = resolveAgencyRefs(ctx, database, out[i].ID)
		if out[i].BoundRunners, err = resolveBoundRunners(ctx, database, out[i].ID); err != nil {
			return nil, err
		}
		if out[i].SSHAuth == "certificate" {
			if out[i].CertLogins, err = execspec.ScopeGrantedLogins(ctx, database, out[i].ID); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// applyGitMeta unpacks scopes.git_meta_json — the Git metadata sync records
// for a git-source scope: {owner, sidecarPath, errors}. It was capability_json
// until migration 1170 removed the run-type half; `types` and `origin` keys in
// a not-yet-re-synced row are simply not read. A missing or unparsable blob
// leaves the scope with no owner, no sidecar and no pragma errors.
func applyGitMeta(sc *Scope, raw sql.NullString) {
	if !raw.Valid || raw.String == "" {
		return
	}
	var meta struct {
		Owner       string      `json:"owner"`
		SidecarPath string      `json:"sidecarPath"`
		Errors      []LineError `json:"errors"`
	}
	if err := json.Unmarshal([]byte(raw.String), &meta); err != nil {
		return
	}
	if meta.Owner != "" {
		sc.Owner = &meta.Owner
	}
	if meta.SidecarPath != "" {
		sc.SidecarPath = &meta.SidecarPath
	}
	sc.PragmaErrors = meta.Errors
}

// GetScope fetches a single scope by ID (handles both git and cronomicon sources).
func GetScope(ctx context.Context, database *sql.DB, id string) (*Scope, error) {
	// Each repository's URL and branch, to resolve GitLabURL (see ListScopes).
	links := repoLinks(ctx, database)

	row := database.QueryRowContext(ctx,
		`SELECT id, name, source, description, created_by, created_at,
		        last_modified_by, last_modified_at, source_path, git_meta_json, synced_at, inventory_format, projection_status, CAST((raw_inventory IS NOT NULL AND raw_inventory != '') AS TEXT) AS has_inventory, tags,
		        COALESCE(repo_id, ''), ssh_auth
		 FROM scopes WHERE id=?`, id)

	var sc Scope
	var desc, createdBy, lastModBy, lastModAt, sourcePath, gitMeta, syncedAt, invFmt, projStatus, hasInvStr sql.NullString
	var tagsRaw, scopeRepo string
	if err := row.Scan(
		&sc.ID, &sc.Scope, &sc.Source, &desc,
		&createdBy, &sc.CreatedAt, &lastModBy, &lastModAt,
		&sourcePath, &gitMeta, &syncedAt, &invFmt, &projStatus, &hasInvStr, &tagsRaw,
		&scopeRepo, &sc.SSHAuth,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}

	if desc.Valid {
		sc.Description = &desc.String
	}
	if createdBy.Valid {
		sc.CreatedBy = createdBy.String
	}
	if lastModBy.Valid {
		sc.LastModifiedBy = lastModBy.String
	}
	if lastModAt.Valid {
		sc.LastModifiedAt = lastModAt.String
	}
	applyInvSummary(&sc, invFmt, projStatus, hasInvStr)
	sc.Tags = tagutil.Parse(tagsRaw)

	if sc.Source == "git" {
		applyGitMeta(&sc, gitMeta)
		if sourcePath.Valid && sourcePath.String != "" {
			filename := filepath.Base(sourcePath.String)
			sc.Name = &filename
			if urlVal := links.fileURL(scopeRepo, sourcePath.String); urlVal != "" {
				sc.GitLabURL = &urlVal
			}
		}
		if syncedAt.Valid && syncedAt.String != "" {
			t := syncedAt.String
			sc.LastChangedAt = &t
		} else {
			t := sc.CreatedAt
			sc.LastChangedAt = &t
		}
	} else {
		// cronomicon source
		t := sc.LastModifiedAt
		sc.LastChangedAt = &t
	}

	hosts, _ := getScopeHosts(ctx, database, sc.ID)
	sc.Hosts = hosts
	sc.HostCount = len(hosts)
	sc.Groups, _ = getScopeGroups(ctx, database, sc.ID)
	sc.Agencies = resolveAgencyRefs(ctx, database, sc.ID)
	bound, err := resolveBoundRunners(ctx, database, sc.ID)
	if err != nil {
		return nil, err
	}
	sc.BoundRunners = bound
	if sc.SSHAuth == "certificate" {
		if sc.CertLogins, err = execspec.ScopeGrantedLogins(ctx, database, sc.ID); err != nil {
			return nil, err
		}
	}
	return &sc, nil
}

// resolveAgencyRefs resolves a scope's FULL agency membership (migration 670) to
// {id,name} pairs, sorted by name. Best-effort: returns an empty (non-nil) slice
// for an unbound scope or a pre-670 schema, so a scope read never fails on the
// agency lookup — and so the API renders [] rather than null.
func resolveAgencyRefs(ctx context.Context, database *sql.DB, scopeID string) []AgencyRef {
	out := []AgencyRef{}
	rows, err := database.QueryContext(ctx, `
		SELECT a.id, a.name FROM scope_agencies sa
		JOIN agencies a ON a.id = sa.agency_id
		WHERE sa.scope_id = ?
		ORDER BY a.name`, scopeID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var ref AgencyRef
		if err := rows.Scan(&ref.ID, &ref.Name); err != nil {
			return out
		}
		out = append(out, ref)
	}
	return out
}

// resolveBoundRunners resolves a scope's runner bindings (migration 1180). The
// slice is always non-nil.
//
// Unlike resolveAgencyRefs it FAILS the read on an error. An empty list here
// does not mean "unknown", it means "unrestricted" — and PUT /scopes/{id}/runners
// is a full replace, so an editor opened on a scope that merely failed to load
// its bindings would delete every one of them on save.
func resolveBoundRunners(ctx context.Context, database *sql.DB, scopeID string) ([]execspec.BoundRunner, error) {
	out, err := execspec.BoundRunners(ctx, database, scopeID)
	if err != nil {
		return nil, fmt.Errorf("load bound runners: %w", err)
	}
	if out == nil {
		out = []execspec.BoundRunner{}
	}
	return out, nil
}

// CreateScope creates a new local scope.
func CreateScope(ctx context.Context, database *sql.DB, inp LocalScopeInput, actor string) (*Scope, error) {
	// LR-78: this changes what an access grant reaches (or what it is shown as),
	// so the grant snapshot is told on the way out — after the write, on every
	// return path, a failed half-write included.
	defer auth.GrantsChanged()
	if inp.RawInventory != nil && *inp.RawInventory != "" {
		if secErrs := inventory.ValidateSecrets(*inp.RawInventory, "inventory"); len(secErrs) > 0 {
			out := make([]LineError, 0, len(secErrs))
			for _, se := range secErrs {
				out = append(out, LineError{File: se.File, Line: se.Line, Message: se.Message})
			}
			return nil, InventoryValidationError{Errors: out}
		}
	}

	var rawInv, invFmt, projJSON sql.NullString
	projStatus := "ok"
	var p *inventory.Projection
	if inp.RawInventory != nil && *inp.RawInventory != "" {
		raw := *inp.RawInventory
		proj := inventory.ParseProjection(raw)
		p = &proj
		rawInv = sql.NullString{String: raw, Valid: true}
		invFmt = sql.NullString{String: "ini", Valid: true}
		if proj.PreviewUnavailable {
			projStatus = "unavailable"
			if b, e := json.Marshal(map[string]any{"reason": proj.PreviewReason, "line": proj.PreviewLine}); e == nil {
				projJSON = sql.NullString{String: string(b), Valid: true}
			}
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	id := db.NewID()

	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck

	_, err = tx.ExecContext(ctx,
		`INSERT INTO scopes (id, name, source, description, created_by, created_at, last_modified_by, last_modified_at, raw_inventory, inventory_format, projection_status, projection_json, owner_agency)
		 VALUES (?, ?, 'cronomicon', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, inp.Scope, inp.Description, actor, now, actor, now, rawInv, invFmt, projStatus, projJSON, ownerOrGlobalAgency(inp.OwnerAgency))
	if err != nil {
		return nil, fmt.Errorf("create scope: %w", err)
	}

	if p != nil {
		if err := inventory.WriteProjectionTables(ctx, tx, id, *p); err != nil {
			return nil, err
		}
		membership := p.ConnHosts
		if p.PreviewUnavailable {
			membership = p.Hosts
		}
		if err := insertScopeHosts(ctx, tx, id, membership); err != nil {
			return nil, err
		}
	} else {
		if err := insertScopeHosts(ctx, tx, id, inp.Hosts); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	audit(ctx, database, ownerOrGlobalAgency(inp.OwnerAgency), actor, "Scopes", "created", inp.Scope, "")
	return GetScope(ctx, database, id)
}

// UpdateScope updates a local scope. On rename it returns broken references (S9).
func UpdateScope(ctx context.Context, database *sql.DB, id string, inp LocalScopeInput, actor string) (*Scope, []BrokenReference, error) {
	// LR-78: this changes what an access grant reaches (or what it is shown as),
	// so the grant snapshot is told on the way out — after the write, on every
	// return path, a failed half-write included.
	defer auth.GrantsChanged()
	existing, err := GetScope(ctx, database, id)
	if err != nil || existing == nil {
		return nil, nil, err
	}
	if existing.Source != "cronomicon" {
		return nil, nil, fmt.Errorf("only cronomicon-source scopes are editable")
	}

	if inp.RawInventory != nil && *inp.RawInventory != "" {
		if secErrs := inventory.ValidateSecrets(*inp.RawInventory, "inventory"); len(secErrs) > 0 {
			out := make([]LineError, 0, len(secErrs))
			for _, se := range secErrs {
				out = append(out, LineError{File: se.File, Line: se.Line, Message: se.Message})
			}
			return nil, nil, InventoryValidationError{Errors: out}
		}
	}

	var rawInv, invFmt, projJSON sql.NullString
	projStatus := "ok"
	var p *inventory.Projection
	var updateInventoryCols bool

	if inp.RawInventory != nil {
		updateInventoryCols = true
		if *inp.RawInventory != "" {
			raw := *inp.RawInventory
			proj := inventory.ParseProjection(raw)
			p = &proj
			rawInv = sql.NullString{String: raw, Valid: true}
			invFmt = sql.NullString{String: "ini", Valid: true}
			if proj.PreviewUnavailable {
				projStatus = "unavailable"
				if b, e := json.Marshal(map[string]any{"reason": proj.PreviewReason, "line": proj.PreviewLine}); e == nil {
					projJSON = sql.NullString{String: string(b), Valid: true}
				}
			}
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	oldName := existing.Scope
	newName := inp.Scope

	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback() //nolint:errcheck

	// SB-1 — a rename must not strand work on a bound scope (see ErrBoundScopeBusy).
	// Checked inside the transaction that renames, and only for a rename: editing
	// the description or the hosts of a bound scope is unaffected.
	if oldName != newName {
		busy, berr := boundScopeBusy(ctx, tx, id, oldName)
		if berr != nil {
			return nil, nil, berr
		}
		if busy != nil {
			return nil, nil, busy
		}
	}

	if updateInventoryCols {
		_, err = tx.ExecContext(ctx,
			`UPDATE scopes SET name=?, description=?, last_modified_by=?, last_modified_at=?,
			                  raw_inventory=?, inventory_format=?, projection_status=?, projection_json=? WHERE id=?`,
			newName, inp.Description, actor, now, rawInv, invFmt, projStatus, projJSON, id)
	} else {
		_, err = tx.ExecContext(ctx,
			`UPDATE scopes SET name=?, description=?, last_modified_by=?, last_modified_at=? WHERE id=?`,
			newName, inp.Description, actor, now, id)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("update scope: %w", err)
	}

	// Update scope_hosts & projection tables.
	if updateInventoryCols {
		if p != nil {
			if err := inventory.WriteProjectionTables(ctx, tx, id, *p); err != nil {
				return nil, nil, err
			}
			if _, err = tx.ExecContext(ctx, `DELETE FROM scope_hosts WHERE scope_id=?`, id); err != nil {
				return nil, nil, err
			}
			membership := p.ConnHosts
			if p.PreviewUnavailable {
				membership = p.Hosts
			}
			if err := insertScopeHosts(ctx, tx, id, membership); err != nil {
				return nil, nil, err
			}
		} else {
			// Cleared inventory — reset projection tables and write flat hosts.
			if err := inventory.WriteProjectionTables(ctx, tx, id, inventory.Projection{PreviewUnavailable: true}); err != nil {
				return nil, nil, err
			}
			if _, err = tx.ExecContext(ctx, `DELETE FROM scope_hosts WHERE scope_id=?`, id); err != nil {
				return nil, nil, err
			}
			if err := insertScopeHosts(ctx, tx, id, inp.Hosts); err != nil {
				return nil, nil, err
			}
		}
	} else {
		// Non-inventory update: only replace hosts if scope does NOT have an inventory.
		if !existing.HasInventory {
			if _, err = tx.ExecContext(ctx, `DELETE FROM scope_hosts WHERE scope_id=?`, id); err != nil {
				return nil, nil, err
			}
			if err := insertScopeHosts(ctx, tx, id, inp.Hosts); err != nil {
				return nil, nil, err
			}
		}
	}

	// The scope_restrictions cascade that used to live here went with the table
	// (RB-19, v0.57.8). Grants are authored against an AGENCY, not a scope name, so
	// a scope rename cannot orphan one — `scope_agencies` keys on scope_id, which a
	// rename does not touch. The rename is now cascade-free by construction rather
	// than by remembering to write the UPDATE.
	var broken []BrokenReference
	if oldName != newName {
		// The scope's agency: a scope's name is unique within an agency only (I2),
		// so what names the old name in ANOTHER agency is that agency's scope's, and
		// is neither moved nor reported.
		var scopeOwner string
		if err := tx.QueryRowContext(ctx, `SELECT owner_agency FROM scopes WHERE id = ?`, id).Scan(&scopeOwner); err != nil {
			return nil, nil, fmt.Errorf("read the scope's agency: %w", err)
		}
		// A job carries its scope by NAME. The jobs built in the app go with the
		// scope to its new name (present defect 51, the owner's yes to question
		// 26): left on the old one, they belonged to whatever scope took that
		// name next, another agency's included, listed to it and run on its
		// hosts. A job from Git keeps what its file says, and is reported below.
		if _, err := tx.ExecContext(ctx,
			`UPDATE jobs SET scope = ? WHERE source = 'cronomicon' AND scope = ? AND owner_agency = ?`, newName, oldName, scopeOwner); err != nil {
			return nil, nil, fmt.Errorf("move the scope's jobs to its new name: %w", err)
		}
		// Lint: find broken references in env_vars, secrets and Git jobs (scope
		// column). Use the tx (not the pool) to avoid a deadlock on the
		// single-connection pool.
		broken = append(broken, brokenEnvVarRefsTx(ctx, tx, oldName, scopeOwner)...)
		broken = append(broken, brokenSecretRefsTx(ctx, tx, oldName, scopeOwner)...)
		broken = append(broken, brokenGitJobRefs(ctx, tx, oldName, scopeOwner)...)
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	audit(ctx, database, RowAgency(ctx, database, "scopes", "owner_agency", id), actor, "Scopes", "updated", newName, "")
	sc, err := GetScope(ctx, database, id)
	return sc, broken, err
}

// DeleteScope removes an cronomicon-source scope. Returns 409 if jobs reference it.
func DeleteScope(ctx context.Context, database *sql.DB, id, actor string) (bool, error) {
	// LR-78: this changes what an access grant reaches (or what it is shown as),
	// so the grant snapshot is told on the way out — after the write, on every
	// return path, a failed half-write included.
	defer auth.GrantsChanged()
	existing, err := GetScope(ctx, database, id)
	if err != nil || existing == nil {
		return false, err
	}
	if existing.Source != "cronomicon" {
		return false, fmt.Errorf("only cronomicon-source scopes can be deleted")
	}
	// Check job references (jobs table owned by B3/B5). FX-A4: a binned job is not
	// a live reference — it cannot run, and blocking the scope delete on one made
	// the operator empty the recycle bin to proceed.
	// The scope's own agency's jobs (I2): another agency's jobs on its scope of
	// the name are nothing to this one.
	var refCount int
	_ = database.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE scope=? AND deleted_at IS NULL
	      AND COALESCE(`+agencyid.JobSQL("jobs")+`, '`+agencyid.Global+`') = (SELECT owner_agency FROM scopes WHERE id = ?)`,
		existing.Scope, id).Scan(&refCount)
	if refCount > 0 {
		return false, fmt.Errorf("scope is still referenced by %d job(s)", refCount)
	}
	// SB-1 — nor may a delete strand work on a bound scope (see ErrBoundScopeBusy).
	// The job check above does not cover this: a run can outlive the job that
	// queued it, and a per-run scope override names a scope no job references.
	busy, err := boundScopeBusy(ctx, database, id, existing.Scope)
	if err != nil {
		return false, err
	}
	if busy != nil {
		return false, busy
	}

	agency := RowAgency(ctx, database, "scopes", "owner_agency", id) // read while the row is there
	res, err := database.ExecContext(ctx, `DELETE FROM scopes WHERE id=?`, id)
	if err != nil {
		return false, fmt.Errorf("delete scope: %w", err)
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		audit(ctx, database, agency, actor, "Scopes", "deleted", existing.Scope, "")
	}
	return n > 0, nil
}

// applyInvSummary fills the M2 inventory-projection summary fields from the
// scanned columns (shared by ListScopes and GetScope). has_inventory arrives as
// the text '0'/'1' of a CAST boolean so it folds into the NullString scan group.
func applyInvSummary(sc *Scope, invFmt, projStatus, hasInvStr sql.NullString) {
	sc.HasInventory = hasInvStr.String == "1"
	if invFmt.Valid && invFmt.String != "" {
		sc.InventoryFormat = &invFmt.String
	}
	if projStatus.Valid && projStatus.String != "" {
		sc.ProjectionStatus = &projStatus.String
	}
}

// getScopeGroups fetches the targetable groups (name + member count) of a scope's
// projection. Best-effort: callers ignore the error so a pre-360 schema (isolated
// tests) yields no groups rather than failing the scope read.
func getScopeGroups(ctx context.Context, database *sql.DB, scopeID string) ([]ScopeGroup, error) {
	rows, err := database.QueryContext(ctx, `
		SELECT sg.name, COUNT(sgh.host)
		FROM scope_groups sg
		LEFT JOIN scope_group_hosts sgh ON sgh.scope_id = sg.scope_id AND sgh.group_name = sg.name
		WHERE sg.scope_id = ?
		GROUP BY sg.name
		ORDER BY sg.name`, scopeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ScopeGroup
	for rows.Next() {
		var g ScopeGroup
		if err := rows.Scan(&g.Name, &g.HostCount); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// getScopeHosts fetches the host list for a scope.
func getScopeHosts(ctx context.Context, database *sql.DB, scopeID string) ([]string, error) {
	rows, err := database.QueryContext(ctx, `SELECT host FROM scope_hosts WHERE scope_id=? ORDER BY host`, scopeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

type dbExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// insertScopeHosts bulk-inserts scope hosts.
func insertScopeHosts(ctx context.Context, ex dbExecer, scopeID string, hosts []string) error {
	for _, h := range hosts {
		if _, err := ex.ExecContext(ctx,
			`INSERT OR IGNORE INTO scope_hosts (scope_id, host) VALUES (?, ?)`, scopeID, h); err != nil {
			return fmt.Errorf("insert scope host %q: %w", h, err)
		}
	}
	return nil
}

// dbQuerier is a minimal interface satisfied by *sql.DB and *sql.Tx.
type dbQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// brokenEnvVarRefs finds env_vars that still reference oldScope.
func brokenEnvVarRefs(ctx context.Context, q dbQuerier, oldScope, owner string) []BrokenReference {
	rows, _ := q.QueryContext(ctx, `SELECT key FROM env_vars WHERE scope = ? AND owner_agency = ?`, oldScope, owner)
	if rows == nil {
		return nil
	}
	defer rows.Close()
	var out []BrokenReference
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		out = append(out, BrokenReference{Entity: "envVars", Name: k})
	}
	return out
}

// brokenSecretRefs finds secrets that still reference oldScope.
func brokenSecretRefs(ctx context.Context, q dbQuerier, oldScope, owner string) []BrokenReference {
	rows, _ := q.QueryContext(ctx, `SELECT key FROM secrets WHERE scope = ? AND owner_agency = ?`, oldScope, owner)
	if rows == nil {
		return nil
	}
	defer rows.Close()
	var out []BrokenReference
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		out = append(out, BrokenReference{Entity: "secrets", Name: k})
	}
	return out
}

// brokenGitJobRefs finds the jobs from Git that still name oldScope: a rename
// cannot change a file, so each is the repository's to change.
func brokenGitJobRefs(ctx context.Context, q dbQuerier, oldScope, owner string) []BrokenReference {
	rows, _ := q.QueryContext(ctx, `SELECT name FROM jobs WHERE source = 'git' AND scope = ? AND owner_agency = ? ORDER BY name`, oldScope, owner)
	if rows == nil {
		return nil
	}
	defer rows.Close()
	var out []BrokenReference
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		out = append(out, BrokenReference{Entity: "jobs", Name: n})
	}
	return out
}

// ownerOrGlobalAgency is an agency id, Global's for none.
//
// (ScopeNameClaimed and its 409 `scope_name_in_use`, present defect 51 and the
// owner's yes to question 26, went with I2: a job finds its scope in its own
// agency, so another agency's scope of the name takes no job of this one's.)
func ownerOrGlobalAgency(agency string) string {
	if agency == "" {
		return agencyid.Global
	}
	return agency
}

// brokenEnvVarRefsTx is like brokenEnvVarRefs but uses a transaction.
func brokenEnvVarRefsTx(ctx context.Context, tx *sql.Tx, oldScope, owner string) []BrokenReference {
	return brokenEnvVarRefs(ctx, tx, oldScope, owner)
}

// brokenSecretRefsTx is like brokenSecretRefs but uses a transaction.
func brokenSecretRefsTx(ctx context.Context, tx *sql.Tx, oldScope, owner string) []BrokenReference {
	return brokenSecretRefs(ctx, tx, oldScope, owner)
}

package execspec

import (
	"context"
	"database/sql"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
)

// Per-agency name uniqueness (R2-5, the rbac2 plan), across both sources since
// 2.6.0 (DS-3: a name is one definition, per agency and kind).
//
// The invariant: a definition's name must be unique within its agency, whether
// it was built in the app or is a file of the agency's repository, and an
// in-app definition of the built-in agency's must be unique against EVERYTHING
// — Central's in-app name pool overlaps every agency's. That is a set-overlap
// rule, which no SQLite UNIQUE constraint can express, so it lives here and is
// called by every write path that can create a definition or change whose it
// is: compose create, compose edit, restore from the recycle bin, and sync (a
// file whose name the app holds is not synced). Two Git definitions are never
// each other's conflict here: a repository's own names are unique by index
// (1320), and two agencies' repositories may each hold a name.
//
// A row in the recycle bin is a row (a delete is soft): it holds its name
// (question 274), against a Git file too.
//
// Whose a definition is comes from its owner (an in-app job's since 1400, a
// workflow's since 1360) or, for a Git one, its repository's agency.
//
// Schedules are checked by ScheduleNameConflict, not here: they are not in
// the overlapping pool, and the schema holds them (UNIQUE (owner_agency,
// name), migration 1890) beside per-source uniqueness (1300).

// nameQuerier is *sql.DB and *sql.Tx alike.
type nameQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// NameConflicts is the rule itself (DS-3), for a definition of source
// `source` owned by `owner` against an existing one of the same kind and name:
// never between two Git definitions; otherwise when they are the same
// agency's, or either is an in-app definition of the built-in agency's.
func NameConflicts(source, owner, theirSource, theirs string) bool {
	if source == "git" && theirSource == "git" {
		return false
	}
	if owner == "" {
		owner = agencyid.Global
	}
	if theirs == "" {
		theirs = agencyid.Global
	}
	return owner == theirs ||
		(source != "git" && owner == agencyid.Global) ||
		(theirSource != "git" && theirs == agencyid.Global)
}

// NamePoolConflict reports whether a definition named `name` of source
// `source` owned by `owner` (an agency id) would collide with an EXISTING
// definition in the same table, of either source, excluding the row
// identified by excludeUID (pass "" on create).
//
// The table name is interpolated and MUST be one of the two callers' constants
// ("jobs" / "workflows") — never caller input.
func NamePoolConflict(ctx context.Context, db nameQuerier, table, source, name, owner, excludeUID string) (bool, error) {
	ownerOf := agencyid.JobSQL("d")
	if table == "workflows" {
		ownerOf = "(CASE WHEN d.source = 'git' THEN (SELECT g.agency_id FROM git_repos g WHERE g.id = COALESCE(d.repo_id, 'global')) ELSE d.owner_agency END)"
	}
	rows, err := db.QueryContext(ctx,
		`SELECT COALESCE(d.uid, ''), d.source, COALESCE(`+ownerOf+`, '`+agencyid.Global+`') FROM `+table+` d
		  WHERE d.name = ?`, name)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var uid, theirSource, theirs string
		if err := rows.Scan(&uid, &theirSource, &theirs); err != nil {
			return false, err
		}
		if uid == excludeUID {
			continue
		}
		if NameConflicts(source, owner, theirSource, theirs) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// ScheduleNameConflict reports whether a schedule named `name` of source
// `source` owned by `owner` would collide with an existing schedule of the
// same agency, of either source (DS-3; binned rows count, question 274),
// excluding excludeUID. Two Git schedules of one agency are the same file's
// row (the sync's upsert), not a conflict.
func ScheduleNameConflict(ctx context.Context, db nameQuerier, source, name, owner, excludeUID string) (bool, error) {
	if owner == "" {
		owner = agencyid.Global
	}
	rows, err := db.QueryContext(ctx,
		`SELECT COALESCE(uid, ''), source FROM schedules WHERE owner_agency = ? AND name = ?`, owner, name)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var uid, theirSource string
		if err := rows.Scan(&uid, &theirSource); err != nil {
			return false, err
		}
		if uid == excludeUID {
			continue
		}
		if source == "git" && theirSource == "git" {
			continue
		}
		return true, nil
	}
	return false, rows.Err()
}

// NamePoolRefusal is the one wording every refusing surface uses. GENERIC on
// purpose — the AF oracle-hygiene rule: it never names the owning agency and
// never points at the recycle bin for a conflict the caller cannot see, so a
// name-taken answer cannot be used to enumerate another department's catalog.
const NamePoolRefusal = "name already in use"

// WorkflowNamePoolConflict is NamePoolConflict for workflows.
func WorkflowNamePoolConflict(ctx context.Context, db nameQuerier, source, name, owner, excludeUID string) (bool, error) {
	return NamePoolConflict(ctx, db, "workflows", source, name, owner, excludeUID)
}

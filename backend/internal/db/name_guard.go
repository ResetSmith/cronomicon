package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// The 2.6.0 start guard (DS-6, question 273): a name is one definition, per
// agency and kind, across both sources (DS-3). A database that holds a name
// both as a definition built in the app and as a file of a repository is not
// upgraded: 2.6.0 refuses to start and the database is left as it was, until
// the person renames or deletes one of the two on the release they upgrade
// from (an in-app one that is only in the recycle bin is purged). 2.5.9 and
// 2.6.0 were not released on their own (2.6.1 carries them), so the messages
// name no release to go back to.
//
// The guard's test is DS-3's predicate (execspec.NameConflicts) for every pair
// of one in-app and one Git definition, rows in the recycle bin included
// (question 274), so that a database that passes it cannot fail migration
// 1890's index halfway through, and the code's predicate finds no conflict the
// guard let through. Two in-app definitions are the composers' business and
// always were; two Git ones are their repositories'.

// SchemaNameIndex is the migration that makes a schedule's name its agency's
// alone across sources (1890, 2.6.0 DS2). A database at or past it has been
// through the guard.
const SchemaNameIndex = 1890

// nameGuardFloor is the oldest schema the guard reads: every definition has
// its owner (an in-app job's since 1400, a workflow's since 1360, a
// schedule's since 1300; repositories since 1310). An older database is
// brought to 2.5.9's schema (lastSchema259) first, which is the upgrade it
// would make anyway, and the guard asks there.
const nameGuardFloor = 1400

// lastSchema259 is 2.5.9's last migration (1870_fo_freezes).
const lastSchema259 = 1870

// NameCollision is one name an agency holds in both sources.
type NameCollision struct {
	Kind string // job | workflow | schedule
	Name string
	// The in-app definition: its uid, its agency (the built-in agency's
	// in-app definitions overlap every agency's, DS-3), and whether it is in
	// the recycle bin.
	AppUID, AppAgencyID, AppAgencyName string
	AppBinned                          bool
	// The Git definition: its uid and its repository's agency.
	GitUID, GitAgencyID, GitAgencyName string
}

// ErrNameCollisions refuses to migrate a database that holds a name in both
// sources (2.6.0 DS-6).
var ErrNameCollisions = errors.New("refusing to upgrade the database")

// NameCollisions lists every name held in both sources, by DS-3's rule.
// Empty when the schema is at or past 1890, when the database is new, or
// below nameGuardFloor (Migrate brings such a database to 2.5.9's schema
// first). It reads and writes nothing else.
func NameCollisions(ctx context.Context, pool *sql.DB) ([]NameCollision, error) {
	var tables int
	if err := pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'`).Scan(&tables); err != nil || tables == 0 {
		return nil, err
	}
	var version sql.NullInt64
	if err := pool.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		return nil, fmt.Errorf("read the schema version: %w", err)
	}
	if !version.Valid || version.Int64 >= SchemaNameIndex || version.Int64 < nameGuardFloor {
		return nil, nil
	}
	agencyName := `COALESCE((SELECT a.name FROM agencies a WHERE a.id = %s), %s)`
	// The owner rule is written out here, not agencyid.Owner and its
	// siblings (2.7.2 B6): the guard reads every schema from nameGuardFloor up,
	// where today's helpers (agencyid.JobSQL reads git_repos) may not fit. It
	// can import agencyid; it does not, on purpose.
	//
	// An empty owner is the built-in agency's, as execspec.NameConflicts and
	// migration 1460 (which rewrites it, AFTER this asks) read it (the review
	// of DS2, finding 1: at 1400 to 1450 an empty owner passed the guard and
	// then failed 1890's index, or left a conflict the code refuses).
	jobOwner := func(alias string) string {
		return `COALESCE(NULLIF(CASE WHEN ` + alias + `.source = 'git' AND ` + alias + `.repo_id IS NOT NULL
		   THEN (SELECT g.agency_id FROM git_repos g WHERE g.id = ` + alias + `.repo_id)
		   ELSE ` + alias + `.owner_agency END, ''), 'global')`
	}
	wfOwner := func(alias string) string {
		return `COALESCE(NULLIF(CASE WHEN ` + alias + `.source = 'git'
		   THEN (SELECT g.agency_id FROM git_repos g WHERE g.id = COALESCE(` + alias + `.repo_id, 'global'))
		   ELSE ` + alias + `.owner_agency END, ''), 'global')`
	}
	pairs := func(kind, table string, owner func(string) string, overlap bool) string {
		cond := `aown = gown`
		if overlap {
			// The built-in agency's in-app pool overlaps every agency's.
			cond = `(aown = gown OR aown = 'global')`
		}
		return `SELECT '` + kind + `', a.name, COALESCE(a.uid, ''), aown, ` + fmt.Sprintf(agencyName, "aown", "aown") + `,
		               a.deleted_at IS NOT NULL, COALESCE(b.uid, ''), gown, ` + fmt.Sprintf(agencyName, "gown", "gown") + `
		          FROM (SELECT x.*, ` + owner("x") + ` AS aown FROM ` + table + ` x WHERE x.source <> 'git') a
		          JOIN (SELECT y.*, ` + owner("y") + ` AS gown FROM ` + table + ` y WHERE y.source = 'git') b
		            ON b.name = a.name AND ` + cond
	}
	query := pairs("job", "jobs", jobOwner, true) + `
		UNION ALL ` + pairs("workflow", "workflows", wfOwner, true) + `
		UNION ALL ` + pairs("schedule", "schedules", func(alias string) string { return `COALESCE(NULLIF(` + alias + `.owner_agency, ''), 'global')` }, false) + `
		ORDER BY 1, 2, 5`
	rows, err := pool.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("read the definitions' names: %w", err)
	}
	defer rows.Close()
	var out []NameCollision
	for rows.Next() {
		var c NameCollision
		if err := rows.Scan(&c.Kind, &c.Name, &c.AppUID, &c.AppAgencyID, &c.AppAgencyName, &c.AppBinned,
			&c.GitUID, &c.GitAgencyID, &c.GitAgencyName); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// refuseNameCollisions is the guard every migration up to or past 1890 passes
// first. movedTo is the schema Migrate brought an older database to before
// asking (0 when it asked on the database as it found it).
func refuseNameCollisions(pool *sql.DB, movedTo int) error {
	found, err := NameCollisions(context.Background(), pool)
	if err != nil {
		return fmt.Errorf("check the definitions' names before upgrading: %w", err)
	}
	if len(found) == 0 {
		return nil
	}
	list := make([]string, 0, len(found))
	for i, c := range found {
		if i == 10 {
			list = append(list, fmt.Sprintf("and %d more", len(found)-10))
			break
		}
		binned := ""
		if c.AppBinned {
			binned = ", in the recycle bin"
		}
		list = append(list, fmt.Sprintf("the %s %q (in the app: %s%s; in Git: %s)", c.Kind, c.Name, c.AppAgencyName, binned, c.GitAgencyName))
	}
	left := "Nothing was changed."
	if movedTo > 0 {
		left = fmt.Sprintf("The database was brought to 2.5.9's schema (%d) and no further, which the release that "+
			"wrote it does not know: restore the backup taken before this start, resolve the names on that release, "+
			"then start again.", movedTo)
	}
	return fmt.Errorf("%w: from 2.6.0 a name is one definition per agency, and these names are held both by a "+
		"definition built in the app and by a file of a repository: %s. For each pair, on the release you upgrade from, change the name in the "+
		"repository's file (or remove the file), or delete the app's definition and purge it from the recycle bin "+
		"(one built in the app cannot be renamed), then start again. "+
		"%s `cronomicon preflight` lists the same names, with what refers to each",
		ErrNameCollisions, strings.Join(list, "; "), left)
}

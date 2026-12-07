package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// SchemaDropsAppRoleColumns is the migration that drops an agency
// connection's AppRole token columns (1790, 2.5.8 SC2).
const SchemaDropsAppRoleColumns = 1790

// UnconvertedConnection is an agency whose connection is still held only in
// the columns 1790 drops.
type UnconvertedConnection struct{ AgencyID, AgencyName string }

// ErrUnconvertedStoreCredentials refuses to migrate a database that would
// lose those credentials (2.5.8 SC2, the review of 2026-11-25, item 1).
var ErrUnconvertedStoreCredentials = errors.New("refusing to upgrade the database")

// UnconvertedStoreCredentials lists the agencies whose connection has no
// credential_enc: its AppRole credential, address, namespace and CA bundle
// are only in the columns 1790 drops, because 2.5.5's start-up pass, which
// moved them, has not converted it: an installation brought here straight
// from 2.5.4 or earlier, or a pass that failed for the row. A row with no
// tokens at all is listed too, since its address would go (the review of
// 2026-12-07, finding 12). Empty when the schema is at or past 1790, when the
// database has no agency_vaults table (new, or below 1630), and when every
// row is converted. It reads and writes nothing else: no migrator is built,
// so a database it refuses is left exactly as it was.
func UnconvertedStoreCredentials(ctx context.Context, pool *sql.DB) ([]UnconvertedConnection, error) {
	has := func(name string) (bool, error) {
		var n int
		err := pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&n)
		return n > 0, err
	}
	if ok, err := has("schema_migrations"); err != nil || !ok {
		return nil, err
	}
	var version sql.NullInt64
	if err := pool.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		return nil, fmt.Errorf("read the schema version: %w", err)
	}
	if version.Int64 >= SchemaDropsAppRoleColumns {
		return nil, nil
	}
	if ok, err := has("agency_vaults"); err != nil || !ok {
		return nil, err
	}
	var withCredential int
	if err := pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('agency_vaults') WHERE name = 'credential_enc'`).
		Scan(&withCredential); err != nil {
		return nil, fmt.Errorf("read agency_vaults: %w", err)
	}
	converted := "0" // below 1720 no row has a credential_enc
	if withCredential > 0 {
		converted = "COALESCE(v.credential_enc, '') <> ''"
	}
	rows, err := pool.QueryContext(ctx, `
		SELECT v.agency_id, COALESCE(a.name, v.agency_id)
		  FROM agency_vaults v LEFT JOIN agencies a ON a.id = v.agency_id
		 WHERE NOT (`+converted+`)
		 ORDER BY v.agency_id`)
	if err != nil {
		return nil, fmt.Errorf("read agency_vaults: %w", err)
	}
	defer rows.Close()
	var out []UnconvertedConnection
	for rows.Next() {
		var c UnconvertedConnection
		if err := rows.Scan(&c.AgencyID, &c.AgencyName); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// refuseUnconvertedStoreCredentials is the guard every migration up to or
// past 1790 passes first.
func refuseUnconvertedStoreCredentials(pool *sql.DB) error {
	found, err := UnconvertedStoreCredentials(context.Background(), pool)
	if err != nil {
		return fmt.Errorf("check the agencies' secret store connections before upgrading: %w", err)
	}
	if len(found) == 0 {
		return nil
	}
	names := make([]string, len(found))
	for i, c := range found {
		names[i] = fmt.Sprintf("%s (%s)", c.AgencyName, c.AgencyID)
	}
	return fmt.Errorf("%w: the secret store connections of %s are still held only in the columns "+
		"this release removes (their AppRole credential, address and CA), and only the start-up pass of "+
		"2.5.5 to 2.5.7 moves them. Start 2.5.6 or 2.5.7 on this "+
		"database once first (its log names any connection it could not convert, and why), or fix what made that "+
		"pass fail. Nothing was changed. `cronomicon preflight` lists the same connections",
		ErrUnconvertedStoreCredentials, strings.Join(names, ", "))
}

// newDatabaseMark is the SQLite header's user_version while a database this
// start created has not finished its new-installation steps (naming the
// built-in agency, SSH certificates on: 2.5.2 GR, 2.5.8 SC-18). It is written
// BEFORE the migrations run, in the file's header, so a start that dies
// during or after them leaves it for the next (the review of SC3b, finding 4:
// a mark in the settings table could only be written after the migrations).
// Nothing else in Cronomicon or golang-migrate uses user_version.
const newDatabaseMark = 25802

// MarkNewDatabase marks a database the start found at schema 0.
func MarkNewDatabase(pool *sql.DB) error {
	_, err := pool.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, newDatabaseMark))
	return err
}

// NewDatabasePending reports whether the new-installation steps are owed.
func NewDatabasePending(pool *sql.DB) (bool, error) {
	var v int
	err := pool.QueryRow(`PRAGMA user_version`).Scan(&v)
	return v == newDatabaseMark, err
}

// FinishNewDatabase clears the mark once every step has run.
func FinishNewDatabase(pool *sql.DB) error {
	_, err := pool.Exec(`PRAGMA user_version = 0`)
	return err
}

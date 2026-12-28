package db

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"

	"github.com/golang-migrate/migrate/v4"
	sqlite3 "github.com/golang-migrate/migrate/v4/database/sqlite3"
	"github.com/golang-migrate/migrate/v4/source/iofs"
)

// migrationsFS holds the numbered NNN_name.{up,down}.sql files (T4).
//
//go:embed migrations/*.sql
var migrationsFS embed.FS

// Migrate applies all pending up-migrations. Idempotent: a no-op if current.
//
// It first refuses, changing nothing, a database whose agency connections
// would lose their AppRole credential to migration 1790 (2.5.8 SC2), and one
// that holds a name both in the app and in a repository (2.6.0 DS-6): the
// guards are here, not in a caller, so no caller can migrate without them. A
// database older than the name guard can read (nameGuardFloor) is brought to
// 2.5.9's schema first, and asked there.
func Migrate(pool *sql.DB) error {
	if err := refuseUnconvertedStoreCredentials(pool); err != nil {
		return err
	}
	m, err := migrator(pool)
	if err != nil {
		return err
	}
	version, _, verr := m.Version()
	if verr != nil && !errors.Is(verr, migrate.ErrNilVersion) {
		return fmt.Errorf("read the schema version: %w", verr)
	}
	if verr == nil && version < SchemaNameIndex {
		movedTo := 0
		if version < nameGuardFloor {
			if err := m.Migrate(lastSchema259); err != nil && !errors.Is(err, migrate.ErrNoChange) {
				return fmt.Errorf("apply migrations: %w", err)
			}
			movedTo = lastSchema259
		}
		if err := refuseNameCollisions(pool, movedTo); err != nil {
			return err
		}
	}
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("apply migrations: %w", err)
	}
	return nil
}

// MigrateTo brings the schema to exactly `version`, up or down. Nothing in the
// server calls it; `deadcode` lists it when run without the tests, and it stays. It exists for what must be exercised against an OLDER
// schema than the current one: a test that seeds a database at the previous
// schema and then reads or upgrades it — the migration tests here, and the
// pre-upgrade report in internal/preflight, which reads the previous
// release's tables and is tested from its own package.
func MigrateTo(pool *sql.DB, version uint) error {
	if version >= SchemaDropsAppRoleColumns {
		if err := refuseUnconvertedStoreCredentials(pool); err != nil {
			return err
		}
	}
	m, err := migrator(pool)
	if err != nil {
		return err
	}
	if err := m.Migrate(version); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("migrate to %d: %w", version, err)
	}
	return nil
}

// Status returns the current migration version and whether the schema is in a
// dirty (failed-mid-migration) state. Used by the /readyz check (T13).
func Status(pool *sql.DB) (version uint, dirty bool, err error) {
	m, err := migrator(pool)
	if err != nil {
		return 0, false, err
	}
	version, dirty, err = m.Version()
	if errors.Is(err, migrate.ErrNilVersion) {
		return 0, false, nil
	}
	return version, dirty, err
}

func migrator(pool *sql.DB) (*migrate.Migrate, error) {
	src, err := iofs.New(migrationsFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("load embedded migrations: %w", err)
	}
	drv, err := sqlite3.WithInstance(pool, &sqlite3.Config{})
	if err != nil {
		return nil, fmt.Errorf("migrate driver: %w", err)
	}
	m, err := migrate.NewWithInstance("iofs", src, "sqlite3", drv)
	if err != nil {
		return nil, fmt.Errorf("init migrator: %w", err)
	}
	return m, nil
}

// ReadyCheck returns a probe that fails if the DB is unreachable, the schema
// is dirty, or the DB is not writable (e.g. volume full / read-only mount).
// Wired into /readyz (T13). A read-only DB passes ping but silently fails all
// mutations — the write probe catches that before traffic is routed in (PP-M3).
func ReadyCheck(pool *sql.DB) func(context.Context) error {
	return func(ctx context.Context) error {
		if err := pool.PingContext(ctx); err != nil {
			return fmt.Errorf("db unreachable: %w", err)
		}
		_, dirty, err := Status(pool)
		if err != nil {
			return fmt.Errorf("migration status: %w", err)
		}
		if dirty {
			return errors.New("schema is dirty (failed migration)")
		}
		// Write probe: verify the volume is writable and SQLite can commit.
		if _, err := pool.ExecContext(ctx,
			`INSERT INTO settings(key,value) VALUES('_readyz','1')
			 ON CONFLICT(key) DO UPDATE SET value=excluded.value`); err != nil {
			return fmt.Errorf("db not writable: %w", err)
		}
		return nil
	}
}

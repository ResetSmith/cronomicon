package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/config"
	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/preflight"
	"github.com/ResetSmith/cronomicon/internal/timetext"
)

// runPreflight implements `cronomicon preflight` (GC-19): a read-only report of
// what this release changes for the installation the database belongs to. Run
// it with the NEW binary against the EXISTING database, before upgrading. It
// runs no migration and changes no row. It opens the database the way the
// server does (WAL journal mode), which is the mode a server-managed database
// is already in.
//
// Exit status: 0 when the report was produced, 3 when it found that no global
// administrator exists (a finding that makes the upgrade unsafe to take
// unattended), 4 when the new release will refuse to start on this database
// (2.5.8: an agency connection 2.5.5's pass never converted; 2.6.0: a name
// held both in the app and in a repository; it takes precedence over 3), 1 on
// an error, 2 on bad usage.
func runPreflight(args []string) int {
	fs := flag.NewFlagSet("preflight", flag.ContinueOnError)
	dbPath := fs.String("db", "", "database path (default: CRONOMICON_DB_PATH from config)")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, `usage: cronomicon preflight [-db path]

Reports what this release changes for this installation. For 2.2.2 and 2.2.3:
whether a global administrator exists, which agency-scoped grants lose
abilities, which service accounts, Vault-backed secrets and host records are
affected. For 2.3.0: rows and runners in several agencies, where shell jobs may
run once the SSH executor becomes the local runner, hosts with no stored host
key. For 2.5.7: Ansible jobs that would fail without the runner's Vault password
file. For 2.5.8: agency secret store connections that would refuse the start,
and bastions. For 2.5.9: the grants that lose what they could do with freezes
(Manage freezes). For 2.6.0: the names an agency holds both in the app and in a
repository, which refuse the start, and the bastions and the host records that
name one, which 2.6.0 removes. For 2.6.1: the files the repositories' last syncs
refused that 2.6.1 accepts, which start to sync. Read-only; safe to run against a
live database.`)
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	// The configuration is read for two things: the database path when -db is
	// not given, and what the SSH executor's switch says here — the 2.3.0
	// upgrade pass acts on it. A configuration that does not load is fatal only
	// for the first.
	cfg, cfgErr := config.Load()
	target := *dbPath
	if target == "" {
		if cfgErr != nil {
			fmt.Fprintln(os.Stderr, "preflight: load config:", cfgErr)
			return 1
		}
		target = cfg.DBPath
	}
	if _, err := os.Stat(target); err != nil {
		fmt.Fprintln(os.Stderr, "preflight: database not found at", target, "— pass -db")
		return 1
	}
	pool, err := db.Open(target)
	if err != nil {
		fmt.Fprintln(os.Stderr, "preflight: open database:", err)
		return 1
	}
	defer func() { _ = pool.Close() }()
	ctx := context.Background()
	// Belt and braces: nothing below writes, and this makes sure of it. The
	// pragma is per connection, so the pool is held to one.
	pool.SetMaxOpenConns(1)
	if _, err := pool.ExecContext(ctx, `PRAGMA query_only = ON`); err != nil {
		fmt.Fprintln(os.Stderr, "preflight: set read-only:", err)
		return 1
	}
	rep, err := preflight.Build(ctx, pool)
	if err != nil {
		fmt.Fprintln(os.Stderr, "preflight:", err)
		fmt.Fprintln(os.Stderr, "preflight: this report reads the 2.2.x schema; upgrade to 2.2.1 first if the database is older.")
		return 1
	}
	rep.Write(os.Stdout)

	fmt.Println()
	var schema int
	if err := pool.QueryRowContext(ctx, `SELECT version FROM schema_migrations LIMIT 1`).Scan(&schema); err != nil {
		fmt.Fprintln(os.Stderr, "preflight: read schema version:", err)
		return 1
	}
	if schema < lastSchema22 {
		// The section reads tables 2.2 added (scope_runners, for one). An older
		// database is two upgrades away, and the first one changes what this
		// section would report.
		fmt.Printf("Cronomicon 2.3.0 — not reported: this database is on schema v%d, older than 2.2 (v%d).\n", schema, lastSchema22)
		fmt.Println("Upgrade to 2.2.3 first, then run `cronomicon preflight` again before 2.3.0.")
	} else if schema >= firstSchema230 {
		// The section reads the 2.2 tables. On a database already upgraded,
		// what it would say is in the app, and current.
		fmt.Println("Cronomicon 2.3.0 — this database is already on the 2.3.0 schema.")
		fmt.Println("What the upgrade found is in the app under Notices.")
	} else {
		rep230, err := preflight.Build230(ctx, pool)
		if err != nil {
			fmt.Fprintln(os.Stderr, "preflight:", err)
			return 1
		}
		var sshExecutor *bool
		if cfgErr == nil {
			sshExecutor = &cfg.SSHExecutorEnabled
		}
		rep230.Write(os.Stdout, sshExecutor)
	}
	fmt.Println()
	switch {
	case schema >= firstSchema257:
		fmt.Println("Cronomicon 2.5.7 — this database is already on the 2.5.7 schema.")
		fmt.Println("What the upgrade found is in the app under Notices.")
	case schema < preflight.MinSchema257:
		fmt.Println("Cronomicon 2.5.7 — not reported: upgrade to 2.5.6 first, then run `cronomicon preflight` again.")
	default:
		rep257, err := preflight.Build257(ctx, pool, schema)
		if err != nil {
			fmt.Fprintln(os.Stderr, "preflight:", err)
			return 1
		}
		var injectionOn *bool
		if cfgErr == nil {
			injectionOn = &cfg.SecretsInjectionEnabled
		}
		rep257.Write(os.Stdout, injectionOn)
	}
	fmt.Println()
	refused := false
	if schema >= db.SchemaDropsAppRoleColumns {
		fmt.Println("Cronomicon 2.5.8 — this database is already past the 2.5.8 upgrade of the secret store connections.")
	} else {
		rep258, err := preflight.Build258(ctx, pool)
		if err != nil {
			fmt.Fprintln(os.Stderr, "preflight:", err)
			return 1
		}
		rep258.Write(os.Stdout)
		refused = len(rep258.Unconverted) > 0
	}
	fmt.Println()
	switch {
	case schema >= firstSchema259:
		fmt.Println("Cronomicon 2.5.9 — this database is already past the 2.5.9 upgrade of freezes (Manage freezes).")
	case schema < preflight.MinSchema259:
		// Before 2.4.0 a calendar was not its agency's (calendars.owner_agency,
		// 1390): the section has nothing it can say right (the review of FO1,
		// finding 3).
		fmt.Println("Cronomicon 2.5.9 — not reported for a database before 2.4.0: run `cronomicon preflight` again once it is on 2.4.0 or later.")
	default:
		rep259, err := preflight.Build259(ctx, pool)
		if err != nil {
			fmt.Fprintln(os.Stderr, "preflight:", err)
			return 1
		}
		rep259.Write(os.Stdout)
	}
	fmt.Println()
	switch {
	case schema >= db.SchemaNameIndex:
		fmt.Println("Cronomicon 2.6.0 — this database is already past the 2.6.0 upgrade (one name, one definition; bastions removed).")
	case schema < preflight.MinSchema260:
		fmt.Println("Cronomicon 2.6.0 — not reported for a database before 2.4.0: run `cronomicon preflight` again once it is on 2.4.0 or later.")
		fmt.Println("Note: started on this database, 2.6.0 first brings it to 2.5.9's schema (1870), then checks that no agency holds a")
		fmt.Println("name both in the app and in a repository, and stops there if one does: restore the backup taken before that")
		fmt.Println("start and resolve the names on the release that wrote it.")
	default:
		rep260, err := preflight.Build260(ctx, pool)
		if err != nil {
			fmt.Fprintln(os.Stderr, "preflight:", err)
			return 1
		}
		rep260.Write(os.Stdout)
		refused = refused || len(rep260.Collisions) > 0
	}
	fmt.Println()
	switch {
	case schema >= firstSchema261:
		fmt.Println("Cronomicon 2.6.1 — this database is already on the 2.6.1 schema; a sync since then has said what it accepts.")
	case schema < preflight.MinSchema261:
		fmt.Println("Cronomicon 2.6.1 — not reported for a database before 2.4.0: run `cronomicon preflight` again once it is on 2.4.0 or later.")
	default:
		rep261, err := preflight.Build261(ctx, pool)
		if err != nil {
			fmt.Fprintln(os.Stderr, "preflight:", err)
			return 1
		}
		rep261.Write(os.Stdout)
	}
	if refused {
		return 4
	}
	if !rep.HasGlobalAdmin() {
		return 3
	}
	return 0
}

// firstSchema230 is the first migration of 2.3.0 (1220_global_agency). A
// database below it holds the 2.2 tables the 2.3.0 preflight section reads.
const firstSchema230 = 1220

// firstSchema257 is the first migration of 2.5.7 (1740_runner_keys). A
// database below it is what the 2.5.7 section reads.
const firstSchema257 = 1740

// firstSchema259 is the first migration of 2.5.9 (1870_fo_freezes): a
// database at or past it already has Manage freezes.
const firstSchema259 = 1870

// firstSchema261 is the first migration of 2.6.1 (1920_definition_moves): a
// database at or past it is read by 2.6.1's own syncs.
const firstSchema261 = 1920

// acceptsReportMarker records that the 2.6.1 findings have been logged, once,
// at the first start of 2.6.1 (HO-14).
const acceptsReportMarker = "upgradeReport.2.6.1"

// logAcceptsReport says, once, at the first start of 2.6.1, which files the
// repositories' last syncs refused that 2.6.1 accepts (HO-14), as `cronomicon
// preflight` lists them before the upgrade. It reads the problems those syncs
// stored, so it must run before the first 2.6.1 sync replaces them: at start,
// before the server (and with it the repositories' syncs) starts. A failed
// read is said, and the list is lost: the marker is set either way, since the
// next start would read 2.6.1's own problems, which hold none of these.
func logAcceptsReport(ctx context.Context, pool *sql.DB, logger *slog.Logger) {
	var seen string
	if err := pool.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, acceptsReportMarker).Scan(&seen); err == nil {
		return
	}
	defer func() {
		if _, err := pool.ExecContext(ctx, `
			INSERT INTO settings (key, value, last_modified_by, last_modified_at)
			VALUES (?, 'logged', 'upgrade', ?)
			ON CONFLICT(key) DO NOTHING`, acceptsReportMarker, timetext.Now()); err != nil {
			// The next start would read again, from what 2.6.1's own syncs
			// stored, which the report's patterns do not describe: disregard
			// what it logs then.
			logger.Warn("upgrade report (2.6.1) was logged but not marked as logged: if it is logged again at a later start, "+
				"disregard that one", "error", err)
		}
	}()
	rep, err := preflight.Build261(ctx, pool)
	if err != nil {
		logger.Warn("upgrade report (2.6.1) could not be built, and the first sync replaces what it reads: which refused files "+
			"start to sync is not known; read each repository's problems after its first sync", "error", err)
		return
	}
	for _, f := range rep.Files {
		state := "starts to sync, unless something its last sync did not reach refuses it"
		if len(f.Refused) > 0 {
			state = "still refused for: " + strings.Join(f.Refused, "; ")
		}
		logger.Warn("upgrade 2.6.1: a file a sync refused is accepted from 2.6.1, and its definition and schedules start at the next sync",
			"agency", f.Agency, "repository", f.Repository, "file", f.Path, "accepted", strings.Join(f.Accepted, "; "), "now", state)
	}
	for _, k := range rep.PruneBack {
		logger.Warn("upgrade 2.6.1: pruning comes back on for this repository's files of this kind: a definition whose file was "+
			"removed while it was off is deleted at the next sync", "where", k)
	}
	for _, g := range rep.GitHub {
		logger.Warn("upgrade 2.6.1: this repository is recorded as GitHub's (its address is on github.com): its webhook deliveries "+
			"are taken only at /api/v1/webhooks/github/<id>, signed (X-Hub-Signature-256), and a delivery with X-Gitlab-Token to "+
			"/api/v1/webhooks/gitlab/<id> is refused; change its Host on Settings → Repositories if it is not GitHub's",
			"agency", g.Agency, "repository", g.Address, "id", g.ID)
	}
}

// freezeReportMarker records that the 2.5.9 freeze findings have been logged,
// once, at the first start of 2.5.9 (FO-12).
const freezeReportMarker = "upgradeReport.2.5.9"

// logFreezeReport says, once, which grants lost what they could do with
// freezes when 2.5.9 made them Manage freezes's (FO-12). It runs after the
// migration, where only admin holds the permission, and works the losses out
// as `cronomicon preflight` does before the upgrade (from compose,
// configure_app and the role's name). A fresh installation (no access grants)
// has nothing to report: it sets the marker and says nothing.
func logFreezeReport(ctx context.Context, pool *sql.DB, logger *slog.Logger) {
	var seen string
	if err := pool.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, freezeReportMarker).Scan(&seen); err == nil {
		return
	}
	// The marker is set only once the report was built (or there was nothing
	// to report): a failed one is tried again at the next start (the review of
	// FO1, finding 3).
	mark := func() {
		_, _ = pool.ExecContext(ctx, `
			INSERT INTO settings (key, value, last_modified_by, last_modified_at)
			VALUES (?, 'logged', 'upgrade', ?)
			ON CONFLICT(key) DO NOTHING`, freezeReportMarker, timetext.Now())
	}
	var grants int
	if err := pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM access_grants`).Scan(&grants); err != nil {
		logger.Warn("upgrade report (2.5.9) could not be built — run `cronomicon preflight`", "error", err)
		return
	}
	if grants == 0 {
		mark()
		return
	}
	rep, err := preflight.Build259(ctx, pool)
	if err != nil {
		logger.Warn("upgrade report (2.5.9) could not be built — run `cronomicon preflight`", "error", err)
		return
	}
	mark()
	for _, l := range rep.Losses {
		logger.Warn("upgrade 2.5.9: freezes are now the Manage freezes permission, which only the admin role holds; "+
			"this grant lost what it could do with freezes — give its role Manage freezes if it should keep them",
			"ad_group", l.ADGroup, "role", l.Role, "where", l.Agency, "lost", strings.Join(l.Loses, "; "))
	}
}

// lastSchema22 is the schema of the 2.2 line (1210_runner_known_hosts), the
// oldest the 2.3.0 section can read.
const lastSchema22 = 1210

// upgradeReportMarker records that the 2.2.2 report has been logged, so it is
// said once and not on every boot.
const upgradeReportMarker = "upgradeReport.2.2.2"

// logUpgradeReport writes the 2.2.2 preflight findings to the process log the
// first time this release boots against a database (GC-19). A fresh
// installation — no access grants at all — has nothing to report: the existing
// first-boot lockout warning already covers it.
func logUpgradeReport(ctx context.Context, pool *sql.DB, logger *slog.Logger) {
	var seen string
	if err := pool.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, upgradeReportMarker).Scan(&seen); err == nil {
		return
	}
	defer func() {
		_, _ = pool.ExecContext(ctx, `
			INSERT INTO settings (key, value, last_modified_by, last_modified_at)
			VALUES (?, 'logged', 'upgrade', ?)
			ON CONFLICT(key) DO NOTHING`, upgradeReportMarker, timetext.Now())
	}()
	var grants int
	if err := pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM access_grants`).Scan(&grants); err != nil || grants == 0 {
		return
	}
	rep, err := preflight.Build(ctx, pool)
	if err != nil {
		logger.Warn("upgrade report (2.2.2) could not be built — run `cronomicon preflight`", "error", err)
		return
	}
	if rep.Quiet() {
		return
	}
	logger.Warn("upgrade 2.2.2: install-wide changes now need a global administrator (a role on every agency "+
		"that carries the permission) — run `cronomicon preflight` for the full report",
		"global_admin_groups", len(rep.GlobalAdminGroups), "agency_grants_affected", len(rep.AgencyGrants),
		"service_accounts_to_review", len(rep.ServiceAccounts), "agency_vault_secrets", len(rep.VaultSecrets))
	for _, g := range rep.AgencyGrants {
		logger.Warn("upgrade 2.2.2: this agency-scoped grant no longer reaches install-wide surfaces",
			"ad_group", g.ADGroup, "role", g.Role, "agency", g.Agency, "abilities_lost", len(g.Loses))
	}
	for _, s := range rep.ServiceAccounts {
		logger.Warn("upgrade 2.2.2: review this service account — its creator could not mint it under the new rules",
			"name", s.Name, "role", s.Role, "where", s.Where, "created_by", s.CreatedBy, "why", s.Why)
	}
}

// hostKeyReportMarker records that the 2.2.3 host-key findings have been
// logged. It is its own marker: an installation that already ran 2.2.2 has the
// 2.2.2 marker set and would otherwise never hear about this.
const hostKeyReportMarker = "upgradeReport.2.2.3"

// logHostKeyReport says, once, which host records the in-app SSH executor will
// no longer connect for (v2.2.3): a record whose key belongs to an agency other
// than the one whose runs use the host. Silent when there are none, and when
// the SSH executor is off there is nothing to break — it still says so, since
// the switch may be turned on later.
func logHostKeyReport(ctx context.Context, pool *sql.DB, logger *slog.Logger, sshExecutorEnabled bool) {
	var seen string
	if err := pool.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, hostKeyReportMarker).Scan(&seen); err == nil {
		return
	}
	defer func() {
		_, _ = pool.ExecContext(ctx, `
			INSERT INTO settings (key, value, last_modified_by, last_modified_at)
			VALUES (?, 'logged', 'upgrade', ?)
			ON CONFLICT(key) DO NOTHING`, hostKeyReportMarker, timetext.Now())
	}()
	rep, err := preflight.Build(ctx, pool)
	if err != nil {
		logger.Warn("upgrade report (2.2.3) could not be built — run `cronomicon preflight`", "error", err)
		return
	}
	for _, h := range rep.HostKeys {
		where := "scope " + h.Scope
		effect := "runs fail for this host"
		if h.Scope == "" {
			where = "every scope (a manually authored record)"
			effect = "only the key's own agency's runs connect"
		}
		logger.Warn("upgrade 2.2.3: this host record names an agency's SSH key, which the in-app SSH executor "+
			"now loads only for that agency's runs — give the host a key of its own agency, or make the key shared",
			"host", h.Host, "used_by", where, "key", h.Key, "key_agencies", strings.Join(h.KeyAgencies, ", "),
			"effect", effect, "ssh_executor_enabled", sshExecutorEnabled)
	}
}

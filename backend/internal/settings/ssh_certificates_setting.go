package settings

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
)

// SSH certificates on or off for the installation (2.5.8 SC-18): a global
// administrator's boundary, not a CA. One setting, "sshCertificatesEnabled",
// "true" or anything else. ABSENT is off: an installation upgraded to 2.5.8
// starts with certificates off, and a new installation has it written on at
// its first start (EnableSSHCertificatesOnNewInstallation).
//
// Off stops only an agency's FIRST issuer and a scope's switch to
// certificate (the owner, 2026-12-07): everything a switched scope needs
// (signing, renewals, a next slot, rotation, grants, setup runs) goes on,
// since nothing falls back to a key (SC-7) and stopping it would lock
// agencies out of their own hosts.
const sshCertificatesEnabledKey = "sshCertificatesEnabled"

// ErrSSHCertificatesOff refuses an agency's first issuer and a scope's
// switch while the installation has certificates off. Handlers answer 409
// `ssh_certificates_off`.
var ErrSSHCertificatesOff = errors.New("SSH certificates are off for this installation: a global administrator turns them on in Settings → General")

// SSHCertificatesEnabled reports the switch. Absent, or any value but
// "true", is off.
func SSHCertificatesEnabled(ctx context.Context, database rowQuerier) (bool, error) {
	var raw string
	err := database.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, sshCertificatesEnabledKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", sshCertificatesEnabledKey, err)
	}
	return raw == "true", nil
}

func writeSSHCertificatesEnabled(ctx context.Context, database *sql.DB, on bool, actor, now string) error {
	before, err := SSHCertificatesEnabled(ctx, database)
	if err != nil {
		return err
	}
	if _, err := database.ExecContext(ctx, `
		INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, last_modified_by = excluded.last_modified_by,
		  last_modified_at = excluded.last_modified_at`, sshCertificatesEnabledKey, boolStr(on), actor, now); err != nil {
		return fmt.Errorf("upsert setting %q: %w", sshCertificatesEnabledKey, err)
	}
	if before != on {
		action := "ssh-certificates-on"
		if !on {
			action = "ssh-certificates-off"
		}
		audit(ctx, database, agencyid.Global, actor, "Settings", action, "SSH certificates", "")
	}
	return nil
}

// EnableSSHCertificatesOnNewInstallation writes the switch on, for a database
// the server has just created (SC-18: on for a new installation).
func EnableSSHCertificatesOnNewInstallation(ctx context.Context, database *sql.DB) error {
	_, err := database.ExecContext(ctx, `
		INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES (?, 'true', 'system (new installation)', ?)
		ON CONFLICT(key) DO NOTHING`, sshCertificatesEnabledKey, time.Now().UTC().Format(time.RFC3339))
	return err
}

// requireSSHCertificatesForFirstIssuer refuses an agency's first issuer while
// the switch is off: the active slot when the agency has none.
func requireSSHCertificatesForFirstIssuer(ctx context.Context, q rowQuerier, agency, slot string) error {
	if slot != "active" {
		return nil
	}
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM agency_ssh_issuers WHERE agency_id = ? AND slot = 'active'`, agency).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	on, err := SSHCertificatesEnabled(ctx, q)
	if err != nil {
		return err
	}
	if !on {
		return ErrSSHCertificatesOff
	}
	return nil
}

// newInstallationPendingKey marks a database whose first start has not yet
// finished the new-installation steps (naming the built-in agency, SC-18's
// switch on). Written right after the migrations of a start that created the
// database, removed once every step has run, so a start that died between
// the two runs them again (the review of SC3a, finding 1: the steps were
// keyed on the schema version the start found, which a second start no
// longer sees as 0).
const newInstallationPendingKey = "newInstallation.pending"

// MarkNewInstallationPending records that this database is new.
func MarkNewInstallationPending(ctx context.Context, database *sql.DB) error {
	_, err := database.ExecContext(ctx, `
		INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES (?, 'true', 'system (new installation)', ?)
		ON CONFLICT(key) DO NOTHING`, newInstallationPendingKey, time.Now().UTC().Format(time.RFC3339))
	return err
}

// NewInstallationPending reports whether the new-installation steps are owed.
func NewInstallationPending(ctx context.Context, database *sql.DB) (bool, error) {
	var n int
	err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM settings WHERE key = ?`, newInstallationPendingKey).Scan(&n)
	return n > 0, err
}

// FinishNewInstallation clears the mark, once every step has run.
func FinishNewInstallation(ctx context.Context, database *sql.DB) error {
	_, err := database.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, newInstallationPendingKey)
	return err
}

package settings

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/timetext"
)

// SSH certificates on or off for the installation (2.5.8 SC-18): a global
// administrator's boundary, not a CA. One setting, "sshCertificatesEnabled",
// "true" or anything else. ABSENT is off: an installation upgraded to 2.5.8
// starts with certificates off, and a new installation has it written on at
// its first start (EnableSSHCertificatesOnNewInstallation).
//
// Off is also the installation's stop for signing ("Answers" row 28, the
// owner, 2026-12-07, amending SC-18, which first stopped only an agency's
// first issuer and a scope's switch): no certificate is signed for anyone to
// use (a run's, a renewal, a connection test's; IssueSSHCertificate refuses).
// An issuer's Test signing still runs while off: its certificates are signed
// for a key it discards at once, never returned or recorded, and a next slot
// may be prepared while off (the review of SC3g, finding 4). Off, a
// certificate run waits with the reason (execspec.SSHCertificatesOnSQL in the
// claim and both mirrors), and a certificate test is refused. Nothing falls
// back to a key (SC-7). Certificates already signed last until they expire.
// CRONOMICON_SECRETS_INJECTION_ENABLED does not stop certificates: this does.
const sshCertificatesEnabledKey = execspec.SSHCertificatesEnabledKey

// ErrSSHCertificatesOff refuses an agency's first issuer and a scope's
// switch while the installation has certificates off. Handlers answer 409
// `ssh_certificates_off`.
//
// IssueSSHCertificate refuses with it too: signing stops while it is off.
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
		ON CONFLICT(key) DO NOTHING`, sshCertificatesEnabledKey, timetext.Now())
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

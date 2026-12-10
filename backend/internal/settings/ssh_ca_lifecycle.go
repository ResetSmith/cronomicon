package settings

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/sshca"
)

// A CA's life after it is made (2.5.8 SC-3, SC-16): a rotation or a change of
// issuer puts a next CA beside the active one, both are published, the switch
// makes the next one active and retires the other, and a retired CA's line
// stays on the hosts until its key is wiped (30 days, or the next switch if
// sooner), within which it may come back by the next slot. An emergency
// retirement, for a CA believed compromised, wipes it at once and has the
// next setup run remove its line.
//
// "Wiped" is key_wiped_at. A built-in CA's sealed private key goes with it;
// a store's CA has none here, and the stamp is when its line stops being
// trusted. Setup runs remove the line of every wiped CA (SC-17).

// SSHRetiredKeyKeep is how long a retired built-in CA's private key is kept
// sealed, and a retired CA's line kept on the hosts (SC-3).
const SSHRetiredKeyKeep = 30 * 24 * time.Hour

var (
	// ErrNoSSHNext: the switch, or dropping the next CA, needs a next issuer.
	// Handlers answer 409 `no_next_issuer`.
	ErrNoSSHNext = errors.New("the agency has no next SSH certificate issuer")
	// ErrSSHCANotReturnable: only a retired CA whose line is still trusted
	// (not wiped) may come back. Handlers answer 409 `ca_not_returnable`.
	ErrSSHCANotReturnable = errors.New("only a retired CA within its 30 days, and not wiped, can come back")
	// ErrSSHCAUnknown: no such CA of the agency. Handlers answer 404.
	ErrSSHCAUnknown = errors.New("no such SSH CA for this agency")
	// ErrSSHActiveHasNext refuses an emergency retirement of the active CA
	// while a next one exists: switch first, then retire the old one.
	ErrSSHActiveHasNext = errors.New("the active CA has a next one beside it: switch to it first, then retire this one")
)

// SwitchSSHIssuer makes the agency's next issuer the active one (SC-16): the
// next CA becomes active, keeping the active row's maximum validity; the CA
// that was active is retired, its line kept on the hosts until its key is
// wiped; and any CA retired before is wiped now ("or until the next switch,
// if that comes sooner"). One transaction, in the order the triggers of
// migration 1780 allow.
func SwitchSSHIssuer(ctx context.Context, database *sql.DB, agency, actor string) (*SSHIssuerSlot, error) {
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("switch SSH issuer: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var (
		activeCA, nextCA, nextIssuer, nextSettings string
	)
	if err := tx.QueryRowContext(ctx, `SELECT ca_id FROM agency_ssh_issuers WHERE agency_id = ? AND slot = 'active'`, agency).
		Scan(&activeCA); errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoSSHIssuer
	} else if err != nil {
		return nil, fmt.Errorf("switch SSH issuer: %w", err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT ca_id, issuer, settings_json FROM agency_ssh_issuers WHERE agency_id = ? AND slot = 'next'`, agency).
		Scan(&nextCA, &nextIssuer, &nextSettings); errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoSSHNext
	} else if err != nil {
		return nil, fmt.Errorf("switch SSH issuer: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	// Wiped first: CAs retired by an earlier switch (SC-3).
	wiped, err := wipeSSHCAs(ctx, tx, `agency_id = ? AND state = 'retired'`, now, agency)
	if err != nil {
		return nil, fmt.Errorf("switch SSH issuer: %w", err)
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`DELETE FROM agency_ssh_issuers WHERE agency_id = ? AND slot = 'next'`, []any{agency}},
		{`UPDATE agency_ssh_cas SET state = 'active' WHERE id = ?`, []any{nextCA}},
		{`UPDATE agency_ssh_issuers SET issuer = ?, ca_id = ?, settings_json = ?, last_modified_by = ?, last_modified_at = ?
		   WHERE agency_id = ? AND slot = 'active'`, []any{nextIssuer, nextCA, nextSettings, actor, now, agency}},
		{`UPDATE agency_ssh_cas SET state = 'retired', retired_by = ?, retired_at = ? WHERE id = ?`, []any{actor, now, activeCA}},
	} {
		if _, err := tx.ExecContext(ctx, q.sql, q.args...); err != nil {
			return nil, fmt.Errorf("switch SSH issuer: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("switch SSH issuer: %w", err)
	}
	forgetSSHIssuerFailure(agency, sshca.SlotActive)
	forgetSSHIssuerFailure(agency, sshca.SlotNext)
	detail := fmt.Sprintf("active=%s (%s) retired=%s", fingerprintOf(ctx, database, nextCA), nextIssuer, fingerprintOf(ctx, database, activeCA))
	if wiped > 0 {
		detail += fmt.Sprintf(" wiped=%d", wiped)
	}
	audit(ctx, database, agency, actor, "Settings", "ssh-ca-switched", "SSH certificates", detail)
	sl, err := scanSSHIssuerSlot(database.QueryRowContext(ctx,
		`SELECT `+sshIssuerColumns+` FROM agency_ssh_issuers WHERE agency_id = ? AND slot = 'active'`, agency))
	if err != nil {
		return nil, fmt.Errorf("switch SSH issuer: %w", err)
	}
	return &sl, nil
}

// DropSSHNext ends a rotation that will not happen: the next issuer row goes
// and its CA is retired as any other (its line kept, and a built-in key, for
// 30 days or until the next switch; it may come back by the next slot).
func DropSSHNext(ctx context.Context, database *sql.DB, agency, actor string) error {
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("drop next SSH issuer: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var nextCA string
	if err := tx.QueryRowContext(ctx, `SELECT ca_id FROM agency_ssh_issuers WHERE agency_id = ? AND slot = 'next'`, agency).
		Scan(&nextCA); errors.Is(err, sql.ErrNoRows) {
		return ErrNoSSHNext
	} else if err != nil {
		return fmt.Errorf("drop next SSH issuer: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := tx.ExecContext(ctx, `DELETE FROM agency_ssh_issuers WHERE agency_id = ? AND slot = 'next'`, agency); err != nil {
		return fmt.Errorf("drop next SSH issuer: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE agency_ssh_cas SET state = 'retired', retired_by = ?, retired_at = ? WHERE id = ?`,
		actor, now, nextCA); err != nil {
		return fmt.Errorf("drop next SSH issuer: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("drop next SSH issuer: %w", err)
	}
	forgetSSHIssuerFailure(agency, sshca.SlotNext)
	audit(ctx, database, agency, actor, "Settings", "ssh-ca-next-dropped", "SSH certificates", "retired="+fingerprintOf(ctx, database, nextCA))
	return nil
}

// ReturnSSHCA brings a retired built-in CA back into the next slot (SC-3: a
// bad switch rolled back), while its key is still held. The switch then makes
// it active again. A store's CA comes back by saving its mount and role in the
// next slot again (SaveStoreSSHIssuer finds its row by fingerprint).
func ReturnSSHCA(ctx context.Context, database *sql.DB, agency, caID, actor string) error {
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("return SSH CA: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var issuer, state string
	var hasKey bool
	var wiped sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT issuer, state, ciphertext IS NOT NULL, key_wiped_at FROM agency_ssh_cas WHERE id = ? AND agency_id = ?`,
		caID, agency).Scan(&issuer, &state, &hasKey, &wiped); errors.Is(err, sql.ErrNoRows) {
		return ErrSSHCAUnknown
	} else if err != nil {
		return fmt.Errorf("return SSH CA: %w", err)
	}
	if state != "retired" || wiped.Valid || issuer != sshca.KindBuiltin || !hasKey {
		return ErrSSHCANotReturnable
	}
	if err := sshSlotFree(ctx, tx, agency, sshca.SlotNext); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := tx.ExecContext(ctx, `UPDATE agency_ssh_cas SET state = 'next', retired_by = NULL, retired_at = NULL WHERE id = ?`, caID); err != nil {
		return fmt.Errorf("return SSH CA: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO agency_ssh_issuers (agency_id, slot, issuer, ca_id, settings_json, max_validity_seconds,
		                                created_by, created_at, last_modified_by, last_modified_at)
		VALUES (?, 'next', 'builtin', ?, '{}', NULL, ?, ?, ?, ?)`, agency, caID, actor, now, actor, now); err != nil {
		return fmt.Errorf("return SSH CA: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("return SSH CA: %w", err)
	}
	forgetSSHIssuerFailure(agency, sshca.SlotNext)
	audit(ctx, database, agency, actor, "Settings", "ssh-ca-returned", "SSH certificates", "next="+fingerprintOf(ctx, database, caID))
	return nil
}

// EmergencyRetireSSHCA retires a CA believed compromised (SC-3): its private
// key is wiped at once (a store's line stops being trusted at once), the
// next setup run of each scope removes its line, and every unexpired
// certificate it signed is stamped revoked (so the agency's revoked-keys list
// names them). A next CA loses its slot; the active one only when no next CA
// is beside it (switch first), and the agency then has no issuer until it
// makes one: runs that need a certificate wait or fail, never fall back.
func EmergencyRetireSSHCA(ctx context.Context, database *sql.DB, agency, caID, actor string) error {
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("retire SSH CA: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var state, fp string
	if err := tx.QueryRowContext(ctx, `SELECT state, fingerprint FROM agency_ssh_cas WHERE id = ? AND agency_id = ?`, caID, agency).
		Scan(&state, &fp); errors.Is(err, sql.ErrNoRows) {
		return ErrSSHCAUnknown
	} else if err != nil {
		return fmt.Errorf("retire SSH CA: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	switch state {
	case "active":
		var next int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM agency_ssh_issuers WHERE agency_id = ? AND slot = 'next'`, agency).Scan(&next); err != nil {
			return fmt.Errorf("retire SSH CA: %w", err)
		}
		if next > 0 {
			return ErrSSHActiveHasNext
		}
		// The agency's maximum validity is on the active row, which goes:
		// kept on the agency until its next active issuer (SC5g).
		if _, err := tx.ExecContext(ctx, `UPDATE agencies SET ssh_max_validity_kept =
			(SELECT max_validity_seconds FROM agency_ssh_issuers WHERE agency_id = ? AND slot = 'active') WHERE id = ?`, agency, agency); err != nil {
			return fmt.Errorf("retire SSH CA: %w", err)
		}
		fallthrough
	case "next":
		if _, err := tx.ExecContext(ctx, `DELETE FROM agency_ssh_issuers WHERE agency_id = ? AND ca_id = ?`, agency, caID); err != nil {
			return fmt.Errorf("retire SSH CA: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE agency_ssh_cas SET state = 'retired', retired_by = ?, retired_at = ? WHERE id = ?`,
			actor, now, caID); err != nil {
			return fmt.Errorf("retire SSH CA: %w", err)
		}
	}
	if _, err := wipeSSHCAs(ctx, tx, `id = ?`, now, caID); err != nil {
		return fmt.Errorf("retire SSH CA: %w", err)
	}
	revoked, err := tx.ExecContext(ctx, `
		UPDATE ssh_cert_issuances SET revoked_at = ?, revoked_by = ?
		 WHERE agency_id = ? AND ca_fingerprint = ? AND revoked_at IS NULL AND valid_before > ?`,
		now, "emergency retirement of the CA by "+actor, agency, fp, now)
	if err != nil {
		return fmt.Errorf("retire SSH CA: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("retire SSH CA: %w", err)
	}
	forgetSSHIssuerFailure(agency, sshca.SlotActive)
	forgetSSHIssuerFailure(agency, sshca.SlotNext)
	n, _ := revoked.RowsAffected()
	audit(ctx, database, agency, actor, "Settings", "ssh-ca-emergency-retired", "SSH certificates",
		fmt.Sprintf("fingerprint=%s was=%s certificates_revoked=%d", fp, state, n))
	return nil
}

// WipeRetiredSSHCAs wipes every CA retired more than SSHRetiredKeyKeep ago
// (SC-3): a built-in CA's sealed key goes, and setup runs remove the line.
// Run from the periodic refresh.
func WipeRetiredSSHCAs(ctx context.Context, database *sql.DB) error {
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC()
	if _, err := wipeSSHCAs(ctx, tx, `state = 'retired' AND retired_at <= ?`, now.Format(time.RFC3339),
		now.Add(-SSHRetiredKeyKeep).Format(time.RFC3339)); err != nil {
		return err
	}
	return tx.Commit()
}

// wipeSSHCAs wipes the CAs where says (with args), not yet wiped.
func wipeSSHCAs(ctx context.Context, tx *sql.Tx, where, now string, args ...any) (int64, error) {
	res, err := tx.ExecContext(ctx, `
		UPDATE agency_ssh_cas SET ciphertext = NULL, nonce = NULL, wrapped_dek = NULL, kek_version = NULL, seal_format = NULL,
		       key_wiped_at = ?
		 WHERE key_wiped_at IS NULL AND state = 'retired' AND `+where, append([]any{now}, args...)...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func fingerprintOf(ctx context.Context, database *sql.DB, caID string) string {
	var fp string
	_ = database.QueryRowContext(ctx, `SELECT fingerprint FROM agency_ssh_cas WHERE id = ?`, caID).Scan(&fp)
	return fp
}

// SSHCALineComment is the comment every published line, and every line the
// playbook writes, ends with (SC-16, SC-17): the agency and the CA's
// fingerprint, so a host keeps one line per CA however it was set up, and a
// retired CA's line is found either way.
func SSHCALineComment(agency, fingerprint string) string {
	return "cronomicon:" + agency + ":" + fingerprint
}

// TrustedSSHCA is one CA line a host of the agency should trust.
type TrustedSSHCA struct {
	State       string `json:"state"`
	Algorithm   string `json:"algorithm"`
	Fingerprint string `json:"fingerprint"`
	Line        string `json:"line"`
}

// TrustedSSHCAs is what the agency's hosts should trust, in the published
// order (SC-16): the active CA, the next one, then the retired ones not yet
// wiped, with every ed25519 line after every other (an EL9 sshd in FIPS mode
// stops at the first line it cannot load). Wiped are the fingerprints whose
// lines setup runs remove.
func TrustedSSHCAs(ctx context.Context, q rowsQuerier, agency string) (trusted []TrustedSSHCA, wiped []string, err error) {
	rows, err := q.QueryContext(ctx, `
		SELECT state, algorithm, public_key, fingerprint, key_wiped_at IS NOT NULL FROM agency_ssh_cas WHERE agency_id = ?
		 ORDER BY CASE WHEN algorithm = 'ed25519' THEN 1 ELSE 0 END,
		          CASE state WHEN 'active' THEN 0 WHEN 'next' THEN 1 ELSE 2 END, created_at, id`, agency)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	trusted = []TrustedSSHCA{}
	wiped = []string{}
	for rows.Next() {
		var c TrustedSSHCA
		var pub string
		var isWiped bool
		if err := rows.Scan(&c.State, &c.Algorithm, &pub, &c.Fingerprint, &isWiped); err != nil {
			return nil, nil, err
		}
		if isWiped {
			wiped = append(wiped, c.Fingerprint)
			continue
		}
		key, _, _, _, perr := ssh.ParseAuthorizedKey([]byte(pub))
		if perr != nil {
			return nil, nil, fmt.Errorf("the CA %s's public key: %w", c.Fingerprint, perr)
		}
		c.Line = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))) + " " + SSHCALineComment(agency, c.Fingerprint)
		trusted = append(trusted, c)
	}
	return trusted, wiped, rows.Err()
}

// TrustedUserCAKeysFile is the published file (SC-16): the lines of
// TrustedSSHCAs, in order, after a comment that says the order matters.
func TrustedUserCAKeysFile(ctx context.Context, database *sql.DB, agency string) (string, error) {
	trusted, _, err := TrustedSSHCAs(ctx, database, agency)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("# Cronomicon: the SSH certificate authorities agency " + agency + "'s hosts trust (sshd's TrustedUserCAKeys).\n")
	b.WriteString("# The order matters: every ed25519 line comes last. A host in FIPS mode should get no ed25519 line at all:\n")
	b.WriteString("# an EL9 sshd in FIPS mode stops at the first line it cannot load and then refuses every certificate.\n")
	for _, c := range trusted {
		b.WriteString(c.Line + "\n")
	}
	return b.String(), nil
}

// RevokedSSHKeysFile lists the public keys of the agency's revoked
// certificates that have not expired, one per line, the form sshd's
// RevokedKeys reads (SC-15). Distributing it is a job the agency runs.
//
// A certificate revoked as not handed out (SSHNotHandedOut) is left out: it
// never left the server, and its key is the run's per-run key, which a
// certificate the run does hold may carry, so listing it would cut that one
// off (the review of 2.5.8, item 9, brought into SC7f by its review, finding
// 5: a renewal signed while certificates were turned off).
func RevokedSSHKeysFile(ctx context.Context, database *sql.DB, agency string) (string, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	rows, err := database.QueryContext(ctx, `
		SELECT DISTINCT public_key FROM ssh_cert_issuances
		 WHERE agency_id = ? AND revoked_at IS NOT NULL AND valid_before > ?
		   AND COALESCE(revoked_by, '') NOT LIKE ? || '%' ORDER BY public_key`, agency, now, SSHNotHandedOut)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	b.WriteString("# Cronomicon: public keys of agency " + agency + "'s revoked SSH certificates that have not expired (sshd's RevokedKeys).\n")
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return "", err
		}
		b.WriteString(strings.TrimSpace(k) + "\n")
	}
	return b.String(), rows.Err()
}

// rowsQuerier is a *sql.DB or *sql.Tx for a query of many rows.
type rowsQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// firstActiveMaxValiditySeconds is the maximum validity an agency's next
// active issuer starts from, when it has none: the one an emergency
// retirement of its active CA kept (SC5g; the review of SC5, kept), else the
// default (question 238).
func firstActiveMaxValiditySeconds(ctx context.Context, q rowQuerier, agency string) (int64, error) {
	var kept sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT ssh_max_validity_kept FROM agencies WHERE id = ?`, agency).Scan(&kept); err != nil {
		return 0, err
	}
	if kept.Valid && kept.Int64 >= 60 {
		return kept.Int64, nil
	}
	return int64(sshca.DefaultMaxValidity / time.Second), nil
}

// FirstActiveSSHMaxValidity is the maximum validity an agency with no active
// issuer would give its next one (firstActiveMaxValiditySeconds).
func FirstActiveSSHMaxValidity(ctx context.Context, database *sql.DB, agency string) (time.Duration, error) {
	secs, err := firstActiveMaxValiditySeconds(ctx, database, agency)
	return time.Duration(secs) * time.Second, err
}

// takeFirstActiveMaxValidity is firstActiveMaxValiditySeconds for the
// statement that makes the active issuer, in its transaction, clearing what
// was kept.
func takeFirstActiveMaxValidity(ctx context.Context, tx *sql.Tx, agency string) (int64, error) {
	secs, err := firstActiveMaxValiditySeconds(ctx, tx, agency)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE agencies SET ssh_max_validity_kept = NULL WHERE id = ?`, agency); err != nil {
		return 0, err
	}
	return secs, nil
}

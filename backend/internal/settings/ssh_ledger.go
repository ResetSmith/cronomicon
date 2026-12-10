package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/sshca"
)

// The issuance ledger (2.5.8 SC-11, ssh_cert_issuances): every certificate an
// agency's issuer signed, recorded by IssueSSHCertificate after SC-6's check
// and before the certificate is handed to anyone. A certificate that cannot
// be recorded is not handed out.

// The purposes of an issuance (SC-11).
const (
	SSHIssuanceRun     = "run"
	SSHIssuanceRenewal = "renewal"
	SSHIssuanceTest    = "test"
)

// SSHIssuanceFor says what a certificate is for, for its ledger row.
type SSHIssuanceFor struct {
	Purpose    string
	TraceID    string
	RunnerID   string
	RunnerName string
	JobUID     string
	JobName    string
	ScopeID    string
	ScopeName  string
	TestID     string
}

func validIssuancePurpose(p string) bool {
	return p == SSHIssuanceRun || p == SSHIssuanceRenewal || p == SSHIssuanceTest
}

// sshSerialTaken is the built-in issuer's SerialTaken (SC-6): a serial the
// ledger holds is drawn again, so a database restored from before cannot
// issue one a target's log already names.
func sshSerialTaken(database *sql.DB) func(context.Context, uint64) (bool, error) {
	return func(ctx context.Context, serial uint64) (bool, error) {
		var n int
		err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM ssh_cert_issuances WHERE serial = ?`,
			strconv.FormatUint(serial, 10)).Scan(&n)
		return n > 0, err
	}
}

// recordSSHIssuance writes the ledger row for a certificate that passed
// SC-6's check, read from the certificate itself.
func recordSSHIssuance(ctx context.Context, database *sql.DB, sl *SSHIssuerSlot, ca ssh.PublicKey, cert sshca.Certificate, f SSHIssuanceFor) error {
	if !validIssuancePurpose(f.Purpose) {
		return fmt.Errorf("record SSH certificate: purpose %q", f.Purpose)
	}
	c := cert.Cert
	ext := make([]string, 0, len(c.Extensions))
	for k := range c.Extensions {
		ext = append(ext, k)
	}
	sort.Strings(ext)
	var sources []string
	if v := c.CriticalOptions[sshca.OptSourceAddress]; v != "" {
		sources = strings.Split(v, ",")
	}
	j := func(v []string) string {
		if v == nil {
			v = []string{}
		}
		b, _ := json.Marshal(v)
		return string(b)
	}
	null := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	_, err := database.ExecContext(ctx, `
		INSERT INTO ssh_cert_issuances (id, at, agency_id, issuer, slot, ca_fingerprint, serial, store_serial, key_id, public_key,
		       principals, extensions, source_addresses, valid_after, valid_before, purpose,
		       trace_id, runner_id, runner_name, job_uid, job_name, scope_id, scope_name, test_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		db.NewID(), time.Now().UTC().Format(time.RFC3339), sl.AgencyID, sl.Issuer, sl.Slot, ssh.FingerprintSHA256(ca),
		strconv.FormatUint(c.Serial, 10), null(cert.StoreSerial), c.KeyId, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(c.Key))),
		j(c.ValidPrincipals), j(ext), j(sources),
		time.Unix(int64(c.ValidAfter), 0).UTC().Format(time.RFC3339), time.Unix(int64(c.ValidBefore), 0).UTC().Format(time.RFC3339),
		f.Purpose, null(f.TraceID), null(f.RunnerID), null(f.RunnerName), null(f.JobUID), null(f.JobName),
		null(f.ScopeID), null(f.ScopeName), null(f.TestID))
	if err != nil {
		return fmt.Errorf("record SSH certificate: %w", err)
	}
	return nil
}

// RevokeSSHIssuance stamps one recorded certificate revoked as NOT HANDED OUT,
// found by its key id and serial (SC-15): for a certificate signed while what
// allowed it was taken away (a grant removed during a store's signature, an
// emergency retirement, certificates turned off), which nobody holds. actor
// begins SSHNotHandedOut. A row another stamp revoked first (the removal's,
// the retirement's, a deregister's) keeps its time and is re-said as not
// handed out, the first stamp kept inside the text: a ledger reader must not
// count it as a certificate the run held (runner.runHadCertificate), and the
// revoked-keys file must not list its key (the review of SC7f, findings 2
// and 5).
func RevokeSSHIssuance(ctx context.Context, database *sql.DB, keyID string, serial uint64, actor string) error {
	_, err := database.ExecContext(ctx, `
		UPDATE ssh_cert_issuances SET revoked_at = COALESCE(revoked_at, ?),
		       revoked_by = CASE WHEN revoked_by LIKE ? || '%' THEN revoked_by
		                         WHEN revoked_by IS NULL OR revoked_by = '' THEN ?
		                         ELSE ? || ' [first revoked by: ' || revoked_by || ']' END
		 WHERE key_id = ? AND serial = ?`,
		time.Now().UTC().Format(time.RFC3339), SSHNotHandedOut, actor, actor, keyID, strconv.FormatUint(serial, 10))
	return err
}

// StampRunnerCertificatesRevoked stamps every unexpired certificate issued to
// the runner revoked, on every scope (SC-15): a deregister (by the operator,
// or the reaper as "system") does it in the transaction that deletes the
// runner. The ledger has no foreign key, so the stamped rows outlive it.
func StampRunnerCertificatesRevoked(ctx context.Context, tx *sql.Tx, runnerID, actor string) (int64, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.ExecContext(ctx, `
		UPDATE ssh_cert_issuances SET revoked_at = ?, revoked_by = ?
		 WHERE runner_id = ? AND revoked_at IS NULL AND valid_before > ?`, now, actor, runnerID, now)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RunCertificate is one certificate a run was issued, as the ledger
// recorded it (2.5.8 SC6d: History shows them on the run's detail).
type RunCertificate struct {
	At              string   `json:"at"`
	Purpose         string   `json:"purpose"`
	Issuer          string   `json:"issuer"`
	CAFingerprint   string   `json:"caFingerprint"`
	Serial          string   `json:"serial"`
	KeyID           string   `json:"keyId"`
	Principals      []string `json:"principals"`
	SourceAddresses []string `json:"sourceAddresses"`
	ValidAfter      string   `json:"validAfter"`
	ValidBefore     string   `json:"validBefore"`
	RunnerName      string   `json:"runnerName,omitempty"`
	RevokedAt       string   `json:"revokedAt,omitempty"`
	RevokedBy       string   `json:"revokedBy,omitempty"`
}

// RunCertificates lists the certificates issued for the run of traceID (its
// first and its renewals), oldest first; none for a run that logged in with
// keys. Rows the retention pass pruned are gone.
func RunCertificates(ctx context.Context, q rowsQuerier, traceID string) ([]RunCertificate, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT at, purpose, issuer, ca_fingerprint, serial, key_id, principals, source_addresses, valid_after, valid_before,
		       COALESCE(runner_name, ''), COALESCE(revoked_at, ''), COALESCE(revoked_by, '')
		  FROM ssh_cert_issuances WHERE trace_id = ? AND purpose IN ('run', 'renewal') ORDER BY at, id`, traceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunCertificate
	for rows.Next() {
		var c RunCertificate
		var principals, addrs string
		if err := rows.Scan(&c.At, &c.Purpose, &c.Issuer, &c.CAFingerprint, &c.Serial, &c.KeyID, &principals, &addrs,
			&c.ValidAfter, &c.ValidBefore, &c.RunnerName, &c.RevokedAt, &c.RevokedBy); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(principals), &c.Principals)
		_ = json.Unmarshal([]byte(addrs), &c.SourceAddresses)
		if c.Principals == nil {
			c.Principals = []string{}
		}
		if c.SourceAddresses == nil {
			c.SourceAddresses = []string{}
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

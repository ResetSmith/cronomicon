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

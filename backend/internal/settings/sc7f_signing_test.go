package settings

import (
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/sshca"
)

// The review of 2.5.8, item 4: a certificate whose CA is retired in an
// emergency, or whose installation turns certificates off, while the issuer
// signs is stamped revoked and not handed out; a certificate signed with no
// such change is handed out as before.
func TestSC7f_ASignatureInFlightAtAnEmergencyRetirement(t *testing.T) {
	t.Cleanup(func() { testHookAfterSSHSignatureRecorded = nil })
	for _, c := range []struct {
		name    string
		during  func(f *sshCAFix, caID string) error
		wantErr error
	}{
		{"nothing changes", nil, nil},
		{"the CA is retired in an emergency", func(f *sshCAFix, caID string) error {
			return EmergencyRetireSSHCA(f.ctx, f.pool, "ag-a", caID, "bob")
		}, ErrSSHCARetiredDuringSigning},
		{"certificates are turned off", func(f *sshCAFix, _ string) error {
			_, err := f.pool.ExecContext(f.ctx, `UPDATE settings SET value = 'false' WHERE key = 'sshCertificatesEnabled'`)
			return err
		}, ErrSSHCertificatesOff},
		{"another stamp revokes it (a grant removed)", func(f *sshCAFix, _ string) error {
			_, err := f.pool.ExecContext(f.ctx, `UPDATE ssh_cert_issuances SET revoked_at = 't', revoked_by = 'grant removed by carol' WHERE revoked_at IS NULL`)
			return err
		}, ErrSSHIssuanceRevokedMeanwhile},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newSSHCAFix(t)
			ca := f.create(t, "ag-a", sshca.SlotActive, "ed25519")
			testHookAfterSSHSignatureRecorded = nil
			if c.during != nil {
				testHookAfterSSHSignatureRecorded = func() {
					if err := c.during(f, ca.ID); err != nil {
						t.Errorf("during the signature: %v", err)
					}
				}
			}
			r := sshRequest(t)
			cert, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, r, runFor)
			testHookAfterSSHSignatureRecorded = nil
			var revokedBy string
			_ = f.pool.QueryRowContext(f.ctx, `SELECT COALESCE(revoked_by, '') FROM ssh_cert_issuances WHERE key_id = ?`, r.KeyID).Scan(&revokedBy)
			if c.wantErr == nil {
				if err != nil || cert.Cert == nil {
					t.Fatalf("signed with nothing changed: %v", err)
				}
				if revokedBy != "" {
					t.Errorf("revoked by %q", revokedBy)
				}
				return
			}
			if !errors.Is(err, c.wantErr) {
				t.Fatalf("err = %v, want %v", err, c.wantErr)
			}
			if cert.Cert != nil {
				t.Error("a certificate was returned")
			}
			// Revoked, and said as not handed out whoever stamped it first (the
			// review of SC7f, finding 2): no reader counts it as held.
			if !strings.HasPrefix(revokedBy, SSHNotHandedOut) {
				t.Errorf("the ledger row is not stamped not handed out: %q", revokedBy)
			}
			// Nobody holds it, so the revoked-keys file does not list its key,
			// which a certificate the run does hold may carry (finding 5).
			file, err := RevokedSSHKeysFile(f.ctx, f.pool, "ag-a")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(file, strings.Fields(string(ssh.MarshalAuthorizedKey(r.PublicKey)))[1]) {
				t.Errorf("the revoked-keys file lists a key nobody was given a certificate for:\n%s", file)
			}
		})
	}
}

// The review of 2.5.8, item 8: a per-run key of the wrong type, refused by
// the signature itself (the CA changed after the caller's check), is its own
// error, carrying the type the CA signs, and still an invalid request.
func TestSC7f_TheWrongKeyTypeIsSaidAsSuch(t *testing.T) {
	f := newSSHCAFix(t)
	f.create(t, "ag-a", sshca.SlotActive, "ecdsa-p256")
	_, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t), runFor) // an ed25519 key
	var wrong *ErrWrongSSHKeyType
	if !errors.As(err, &wrong) || !errors.Is(err, sshca.ErrInvalidRequest) {
		t.Fatalf("err = %v", err)
	}
	if wrong.Wanted == "" || wrong.Wanted == "ed25519" {
		t.Errorf("wanted %q", wrong.Wanted)
	}
}

// The review of 2.5.8, item 13: a route's write of a runner's grants is held
// to the owner it authorized the caller on; a change of owner in between is
// refused, nothing written.
func TestSC7f_GrantsHeldToTheOwnerTheCallerWasAuthorizedOn(t *testing.T) {
	f := newGrantFix(t)
	want := []CertGrantInput{{ScopeID: "", Principal: "deploy"}}
	if _, err := SetRunnerCertGrantsOwnedBy(f.ctx, f.pool, "rn-1", "ag-a", want, "alice"); err != nil {
		t.Fatalf("the owner as authorized: %v", err)
	}
	// The runner is given to ag-b between the gate and the write.
	if _, err := f.pool.ExecContext(f.ctx, `UPDATE runners SET owner_agency = 'ag-b' WHERE id = 'rn-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := SetRunnerCertGrantsOwnedBy(f.ctx, f.pool, "rn-1", "ag-a", []CertGrantInput{{ScopeID: "", Principal: "ops"}}, "alice"); !errors.Is(err, ErrRunnerOwnerChanged) {
		t.Fatalf("after a change of owner: %v", err)
	}
	var n int
	_ = f.pool.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM runner_cert_grants WHERE runner_id = 'rn-1' AND principal = 'ops'`).Scan(&n)
	if n != 0 {
		t.Error("a grant was written for the new owner")
	}
	if _, err := SetRunnerCertGrantsOwnedBy(f.ctx, f.pool, "rn-1", "", want, "alice"); !errors.Is(err, ErrRunnerOwnerChanged) {
		t.Errorf("no owner to hold it to: %v", err)
	}
}

// The review of 2.5.8, item 10: a runner's source addresses that cannot be
// read are an error, never "none" (which would sign with no source-address).
func TestSC7f_UnreadableSourceAddressesFailClosed(t *testing.T) {
	f := newGrantFix(t)
	if got, err := RunnerCertSourceAddresses(f.ctx, f.pool, "rn-1"); err != nil || len(got) != 0 {
		t.Fatalf("the default: %v %v", got, err)
	}
	if _, err := f.pool.ExecContext(f.ctx, `UPDATE runners SET cert_source_addresses = '["10.0.0.1/32"' WHERE id = 'rn-1'`); err != nil {
		t.Fatal(err)
	}
	if got, err := RunnerCertSourceAddresses(f.ctx, f.pool, "rn-1"); err == nil {
		t.Errorf("a list that does not parse read as %v", got)
	}
	if _, err := f.pool.ExecContext(f.ctx, `UPDATE runners SET cert_source_addresses = 'null' WHERE id = 'rn-1'`); err != nil {
		t.Fatal(err)
	}
	if got, err := RunnerCertSourceAddresses(f.ctx, f.pool, "rn-1"); err == nil {
		t.Errorf("JSON null read as %v", got)
	}
}

// Item 4 with a Vault / OpenBao issuer, where the signature is a round trip
// to the store and the window is real: the store's CA retired in an
// emergency while it signs is not handed out, and its ledger row is stamped
// not handed out.
func TestSC7f_AStoreSignatureInFlightAtAnEmergencyRetirement(t *testing.T) {
	t.Cleanup(func() { testHookAfterSSHSignatureRecorded = nil })
	f := newStoreFix(t)
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-a"), "alice"); err != nil {
		t.Fatal(err)
	}
	var caID string
	if err := f.pool.QueryRowContext(f.ctx, `SELECT ca_id FROM agency_ssh_issuers WHERE agency_id = 'ag-a' AND slot = 'active'`).Scan(&caID); err != nil {
		t.Fatal(err)
	}
	// Signed as before with nothing changed.
	if _, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t), runFor); err != nil {
		t.Fatalf("a store's signature: %v", err)
	}
	testHookAfterSSHSignatureRecorded = func() {
		if err := EmergencyRetireSSHCA(f.ctx, f.pool, "ag-a", caID, "bob"); err != nil {
			t.Errorf("retire during the signature: %v", err)
		}
	}
	r := sshRequest(t)
	r.KeyID = "crn:trace-2:runner-1:job"
	cert, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, r, runFor)
	testHookAfterSSHSignatureRecorded = nil
	if !errors.Is(err, ErrSSHCARetiredDuringSigning) || cert.Cert != nil {
		t.Fatalf("err = %v, certificate returned = %v", err, cert.Cert != nil)
	}
	var revokedBy string
	if err := f.pool.QueryRowContext(f.ctx, `SELECT COALESCE(revoked_by, '') FROM ssh_cert_issuances WHERE key_id = ?`, r.KeyID).Scan(&revokedBy); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(revokedBy, SSHNotHandedOut) {
		t.Errorf("the store's certificate is not stamped not handed out: %q", revokedBy)
	}
}

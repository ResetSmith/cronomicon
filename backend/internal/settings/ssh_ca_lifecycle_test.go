package settings

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/secrets"
	"github.com/ResetSmith/cronomicon/internal/sshca"
)

func (f *sshCAFix) state(t *testing.T, id string) (state string, hasKey, wiped bool) {
	t.Helper()
	if err := f.pool.QueryRowContext(f.ctx, `SELECT state, ciphertext IS NOT NULL, key_wiped_at IS NOT NULL FROM agency_ssh_cas WHERE id = ?`, id).
		Scan(&state, &hasKey, &wiped); err != nil {
		t.Fatal(err)
	}
	return
}

func (f *sshCAFix) signs(t *testing.T, agency, slot string) *ssh.Certificate {
	t.Helper()
	kt, err := SSHPerRunKeyType(f.ctx, f.pool, agency, slot)
	if err != nil {
		t.Fatal(err)
	}
	_, pub, err := sshca.GeneratePerRunKey(kt)
	if err != nil {
		t.Fatal(err)
	}
	r := sshRequest(t)
	r.PublicKey = pub
	cert, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, agency, slot, r, runFor)
	if err != nil {
		t.Fatalf("sign in %s: %v", slot, err)
	}
	return cert.Cert
}

// SC-16: the switch makes the next CA the active one, keeping the maximum
// validity, and retires the old one with its key kept; the next switch wipes
// it (SC-3).
func TestSC5_TheSwitch(t *testing.T) {
	f := newSSHCAFix(t)
	old := f.create(t, "ag-a", sshca.SlotActive, "ed25519")
	if _, err := SwitchSSHIssuer(f.ctx, f.pool, "ag-a", "bob"); !errors.Is(err, ErrNoSSHNext) {
		t.Fatalf("no next: %v", err)
	}
	if _, err := f.pool.Exec(`UPDATE agency_ssh_issuers SET max_validity_seconds = 1800 WHERE agency_id = 'ag-a'`); err != nil {
		t.Fatal(err)
	}
	next := f.create(t, "ag-a", sshca.SlotNext, "ecdsa-p256")
	sl, err := SwitchSSHIssuer(f.ctx, f.pool, "ag-a", "bob")
	if err != nil {
		t.Fatal(err)
	}
	if sl.CAID != next.ID || sl.MaxValidity != 30*time.Minute {
		t.Errorf("active now %+v", sl)
	}
	if st, key, wiped := f.state(t, old.ID); st != "retired" || !key || wiped {
		t.Errorf("the old CA: %s key=%v wiped=%v", st, key, wiped)
	}
	if c := f.signs(t, "ag-a", sshca.SlotActive); ssh.FingerprintSHA256(c.SignatureKey) != next.Fingerprint {
		t.Error("the active slot does not sign with the new CA")
	}
	third := f.create(t, "ag-a", sshca.SlotNext, "ed25519")
	if _, err := SwitchSSHIssuer(f.ctx, f.pool, "ag-a", "bob"); err != nil {
		t.Fatal(err)
	}
	if st, key, wiped := f.state(t, old.ID); st != "retired" || key || !wiped {
		t.Errorf("retired two switches ago: %s key=%v wiped=%v", st, key, wiped)
	}
	if st, key, wiped := f.state(t, next.ID); st != "retired" || !key || wiped {
		t.Errorf("retired by this switch: %s key=%v wiped=%v", st, key, wiped)
	}
	_ = third
}

// SC-3: a retired built-in CA comes back by the next slot while its key is
// held, and not after it is wiped (30 days).
func TestSC5_AReturnAndTheWipe(t *testing.T) {
	f := newSSHCAFix(t)
	old := f.create(t, "ag-a", sshca.SlotActive, "ed25519")
	f.create(t, "ag-a", sshca.SlotNext, "ed25519")
	if _, err := SwitchSSHIssuer(f.ctx, f.pool, "ag-a", "bob"); err != nil {
		t.Fatal(err)
	}
	if err := ReturnSSHCA(f.ctx, f.pool, "ag-b", old.ID, "bob"); !errors.Is(err, ErrSSHCAUnknown) {
		t.Errorf("another agency's: %v", err)
	}
	if err := ReturnSSHCA(f.ctx, f.pool, "ag-a", old.ID, "bob"); err != nil {
		t.Fatal(err)
	}
	if st, _, _ := f.state(t, old.ID); st != "next" {
		t.Fatalf("returned: %s", st)
	}
	if c := f.signs(t, "ag-a", sshca.SlotNext); ssh.FingerprintSHA256(c.SignatureKey) != old.Fingerprint {
		t.Error("the returned CA does not sign")
	}
	if _, err := SwitchSSHIssuer(f.ctx, f.pool, "ag-a", "bob"); err != nil {
		t.Fatal(err)
	}
	// The CA it replaced is retired; 31 days on it is wiped, and cannot come back.
	var retired string
	_ = f.pool.QueryRow(`SELECT id FROM agency_ssh_cas WHERE agency_id = 'ag-a' AND state = 'retired'`).Scan(&retired)
	if _, err := f.pool.Exec(`UPDATE agency_ssh_cas SET retired_at = ? WHERE id = ?`,
		time.Now().Add(-31*24*time.Hour).UTC().Format(time.RFC3339), retired); err != nil {
		t.Fatal(err)
	}
	if err := WipeRetiredSSHCAs(f.ctx, f.pool); err != nil {
		t.Fatal(err)
	}
	if _, key, wiped := f.state(t, retired); key || !wiped {
		t.Errorf("after 31 days: key=%v wiped=%v", key, wiped)
	}
	if err := ReturnSSHCA(f.ctx, f.pool, "ag-a", retired, "bob"); !errors.Is(err, ErrSSHCANotReturnable) {
		t.Errorf("a wiped CA came back: %v", err)
	}
	// One retired 29 days ago is kept.
	f.create(t, "ag-a", sshca.SlotNext, "ed25519")
	var active string
	_ = f.pool.QueryRow(`SELECT ca_id FROM agency_ssh_issuers WHERE agency_id = 'ag-a' AND slot = 'active'`).Scan(&active)
	if err := DropSSHNext(f.ctx, f.pool, "ag-a", "bob"); err != nil {
		t.Fatal(err)
	}
	var dropped string
	_ = f.pool.QueryRow(`SELECT id FROM agency_ssh_cas WHERE agency_id = 'ag-a' AND state = 'retired' AND key_wiped_at IS NULL`).Scan(&dropped)
	if _, err := f.pool.Exec(`UPDATE agency_ssh_cas SET retired_at = ? WHERE id = ?`,
		time.Now().Add(-29*24*time.Hour).UTC().Format(time.RFC3339), dropped); err != nil {
		t.Fatal(err)
	}
	if err := WipeRetiredSSHCAs(f.ctx, f.pool); err != nil {
		t.Fatal(err)
	}
	if _, key, wiped := f.state(t, dropped); !key || wiped {
		t.Errorf("after 29 days: key=%v wiped=%v", key, wiped)
	}
	if err := DropSSHNext(f.ctx, f.pool, "ag-a", "bob"); !errors.Is(err, ErrNoSSHNext) {
		t.Errorf("drop with none: %v", err)
	}
}

// SC-3: an emergency retirement wipes at once and revokes what the CA signed;
// the active CA only when no next one is beside it.
func TestSC5_AnEmergencyRetirement(t *testing.T) {
	f := newSSHCAFix(t)
	active := f.create(t, "ag-a", sshca.SlotActive, "ed25519")
	signed := f.signs(t, "ag-a", sshca.SlotActive)
	next := f.create(t, "ag-a", sshca.SlotNext, "ed25519")
	if err := EmergencyRetireSSHCA(f.ctx, f.pool, "ag-a", active.ID, "bob"); !errors.Is(err, ErrSSHActiveHasNext) {
		t.Fatalf("active with a next: %v", err)
	}
	if err := EmergencyRetireSSHCA(f.ctx, f.pool, "ag-a", next.ID, "bob"); err != nil {
		t.Fatal(err)
	}
	if st, key, wiped := f.state(t, next.ID); st != "retired" || key || !wiped {
		t.Errorf("the next CA: %s key=%v wiped=%v", st, key, wiped)
	}
	if err := EmergencyRetireSSHCA(f.ctx, f.pool, "ag-a", active.ID, "bob"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t), runFor); !errors.Is(err, ErrNoSSHIssuer) {
		t.Errorf("signing after: %v", err)
	}
	revoked, err := RevokedSSHKeysFile(f.ctx, f.pool, "ag-a")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(revoked, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signed.Key)))) {
		t.Errorf("revoked keys:\n%s", revoked)
	}
	if _, wiped, _ := TrustedSSHCAs(f.ctx, f.pool, "ag-a"); len(wiped) != 2 {
		t.Errorf("wiped %v", wiped)
	}
}

// SC-16: the published file lists active, next, then retired lines, every
// ed25519 line last, each with its comment, and no wiped CA.
func TestSC5_ThePublishedFile(t *testing.T) {
	f := newSSHCAFix(t)
	first := f.create(t, "ag-a", sshca.SlotActive, "ed25519")
	f.create(t, "ag-a", sshca.SlotNext, "ecdsa-p256")
	if _, err := SwitchSSHIssuer(f.ctx, f.pool, "ag-a", "bob"); err != nil {
		t.Fatal(err)
	}
	f.create(t, "ag-a", sshca.SlotNext, "ed25519")
	file, err := TrustedUserCAKeysFile(f.ctx, f.pool, "ag-a")
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, l := range strings.Split(strings.TrimSpace(file), "\n") {
		if strings.HasPrefix(l, "#") {
			continue
		}
		f := strings.Fields(l)
		if len(f) != 3 || !strings.HasPrefix(f[2], "cronomicon:ag-a:SHA256:") {
			t.Errorf("line %q", l)
		}
		kinds = append(kinds, f[0])
	}
	// The ECDSA active, then the ed25519 next, then the ed25519 retired.
	if strings.Join(kinds, ",") != "ecdsa-sha2-nistp256,ssh-ed25519,ssh-ed25519" || !strings.Contains(file, first.Fingerprint) {
		t.Errorf("order %v:\n%s", kinds, file)
	}
	trusted, _, _ := TrustedSSHCAs(f.ctx, f.pool, "ag-a")
	if trusted[1].State != "next" || trusted[2].State != "retired" {
		t.Errorf("%+v", trusted)
	}
}

// The review of SC5, finding 9: ed25519 is last whatever the states, an
// active ed25519 CA after a next ECDSA one.
func TestSC5_Ed25519IsLastWhateverItsState(t *testing.T) {
	f := newSSHCAFix(t)
	f.create(t, "ag-a", sshca.SlotActive, "ed25519")
	f.create(t, "ag-a", sshca.SlotNext, "ecdsa-p256")
	trusted, _, err := TrustedSSHCAs(f.ctx, f.pool, "ag-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(trusted) != 2 || trusted[0].Algorithm != "ecdsa-p256" || trusted[1].State != "active" {
		t.Errorf("order %+v", trusted)
	}
}

// 2.5.8 SC5g (the review of SC5, kept): an emergency retirement of the active
// CA keeps the agency's maximum validity, and the agency's next active issuer
// starts from it, not from the default; the kept value is then cleared.
func TestSC5g_AnEmergencyRetirementKeepsTheMaximumValidity(t *testing.T) {
	f := newSSHCAFix(t)
	active := f.create(t, "ag-a", sshca.SlotActive, "ed25519")
	if _, err := SetSSHMaxValidity(f.ctx, f.pool, f.cfg, "ag-a", 2*time.Hour, "", "bob"); err != nil {
		t.Fatal(err)
	}
	if err := EmergencyRetireSSHCA(f.ctx, f.pool, "ag-a", active.ID, "bob"); err != nil {
		t.Fatal(err)
	}
	kept := func() sql.NullInt64 {
		var k sql.NullInt64
		if err := f.pool.QueryRowContext(f.ctx, `SELECT ssh_max_validity_kept FROM agencies WHERE id = 'ag-a'`).Scan(&k); err != nil {
			t.Fatal(err)
		}
		return k
	}
	if k := kept(); !k.Valid || k.Int64 != 7200 {
		t.Fatalf("kept %v, want 7200", k)
	}
	f.create(t, "ag-a", sshca.SlotActive, "ecdsa-p256")
	if got, err := AgencySSHMaxValidity(f.ctx, f.pool, "ag-a"); err != nil || got != 2*time.Hour {
		t.Errorf("the next active issuer's maximum %v (%v), want 2h", got, err)
	}
	if k := kept(); k.Valid {
		t.Errorf("the kept value was not cleared: %v", k)
	}
	// An agency that never retired one starts at the default.
	f.create(t, "ag-b", sshca.SlotActive, "ed25519")
	if got, _ := AgencySSHMaxValidity(f.ctx, f.pool, "ag-b"); got != sshca.DefaultMaxValidity {
		t.Errorf("a first issuer's maximum %v, want the default", got)
	}
}

// 2.5.8 SC6f (the review of SC6, finding 11): with no KEK, making a
// Cronomicon-managed CA fails with secrets.ErrNoKEK through every wrap, which
// the route answers 409 kek_not_configured; nothing is written.
func TestSC6_NoKEKReachesTheCaller(t *testing.T) {
	f := newSSHCAFix(t)
	noKEK := *f.cfg
	noKEK.SecretKEKEnv, noKEK.SecretKEKFile = "", ""
	_, err := CreateBuiltinSSHCA(f.ctx, f.pool, &noKEK, "ag-a",
		BuiltinSSHCAInput{Slot: sshca.SlotActive, Algorithm: "ed25519", AcknowledgeCustody: true}, "alice")
	if !errors.Is(err, secrets.ErrNoKEK) {
		t.Fatalf("no KEK: %v", err)
	}
	var n int
	_ = f.pool.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM agency_ssh_cas WHERE agency_id = 'ag-a'`).Scan(&n)
	if n != 0 {
		t.Errorf("%d CAs written", n)
	}
}

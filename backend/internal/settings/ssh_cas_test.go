package settings

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/config"
	"github.com/ResetSmith/cronomicon/internal/secrets"
	"github.com/ResetSmith/cronomicon/internal/sshca"
)

type sshCAFix struct {
	ctx  context.Context
	pool *sql.DB
	cfg  *config.Config
}

// newSSHCAFix: a migrated database with a KEK and the agencies ag-a and ag-b.
func newSSHCAFix(t *testing.T) *sshCAFix {
	t.Helper()
	f := &sshCAFix{ctx: context.Background(), pool: newTestDB(t)}
	kek := make([]byte, 32)
	_, _ = rand.Read(kek)
	f.cfg = &config.Config{SecretKEKEnv: base64.StdEncoding.EncodeToString(kek), SecretKEKVersion: 1}
	for _, a := range []string{"ag-a", "ag-b"} {
		if _, err := f.pool.ExecContext(f.ctx, `INSERT INTO agencies(id, name, created_at) VALUES(?, ?, 't')`, a, strings.ToUpper(a)); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *sshCAFix) create(t *testing.T, agency, slot, alg string) *SSHCA {
	t.Helper()
	ca, err := CreateBuiltinSSHCA(f.ctx, f.pool, f.cfg, agency, BuiltinSSHCAInput{Slot: slot, Algorithm: alg, AcknowledgeCustody: true}, "alice")
	if err != nil {
		t.Fatalf("create %s %s CA for %s: %v", slot, alg, agency, err)
	}
	return ca
}

func sshRequest(t *testing.T) sshca.Request {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := ssh.NewPublicKey(k.Public())
	return sshca.Request{PublicKey: pub, KeyID: "crn:trace:runner:job", Principals: []string{"deploy"},
		ValidBefore: time.Now().Add(10 * time.Minute)}
}

func (f *sshCAFix) openNotices(t *testing.T, agency string) []string {
	t.Helper()
	rows, err := f.pool.QueryContext(f.ctx, `SELECT subject FROM notices WHERE kind = ? AND agency_id = ? AND resolved_at IS NULL ORDER BY subject`,
		KindAgencySSHIssuerFailing, agency)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		out = append(out, s)
	}
	return out
}

// SC-2, SC-3: a built-in CA is a sealed row bound to itself, named by the
// slot's issuer row; the active row carries the maximum validity.
func TestSC1_ABuiltinCAIsSealedAndNamedByItsSlot(t *testing.T) {
	f := newSSHCAFix(t)
	ca := f.create(t, "ag-a", sshca.SlotActive, "")
	if ca.Issuer != sshca.KindBuiltin || ca.State != sshca.SlotActive || ca.Algorithm != sshca.AlgEd25519 || !ca.HasPrivateKey {
		t.Fatalf("CA %+v", ca)
	}
	if !strings.HasPrefix(ca.PublicKey, "ssh-ed25519 ") || !strings.HasPrefix(ca.Fingerprint, "SHA256:") {
		t.Errorf("public key %q fingerprint %q", ca.PublicKey, ca.Fingerprint)
	}
	var (
		format, kekVer  int
		ct, nonce, wrap []byte
	)
	if err := f.pool.QueryRowContext(f.ctx, `SELECT seal_format, kek_version, ciphertext, nonce, wrapped_dek FROM agency_ssh_cas WHERE id = ?`, ca.ID).
		Scan(&format, &kekVer, &ct, &nonce, &wrap); err != nil {
		t.Fatal(err)
	}
	if format != secrets.SealBound || kekVer != 1 {
		t.Errorf("seal_format %d kek_version %d, want bound under v1", format, kekVer)
	}
	sealer := secrets.NewSealer(f.cfg)
	if _, err := sealer.Open(secrets.RowBinding("agency_ssh_cas", ca.ID), format, ct, nonce, wrap, kekVer); err != nil {
		t.Errorf("opens in its own row: %v", err)
	}
	// Bound: the same envelope does not open as another row's.
	if _, err := sealer.Open(secrets.RowBinding("agency_ssh_cas", "another-id"), format, ct, nonce, wrap, kekVer); err == nil {
		t.Error("the CA's sealed key opened under another row's binding")
	}
	if _, err := sealer.Open(secrets.RowBinding("ssh_credentials", ca.ID), format, ct, nonce, wrap, kekVer); err == nil {
		t.Error("the CA's sealed key opened as an SSH key's row")
	}

	slots, err := ListAgencySSHIssuers(f.ctx, f.pool, "ag-a")
	if err != nil || len(slots) != 1 {
		t.Fatalf("slots %+v %v", slots, err)
	}
	if s := slots[0]; s.Slot != sshca.SlotActive || s.Issuer != sshca.KindBuiltin || s.CAID != ca.ID || s.MaxValidity != time.Hour {
		t.Errorf("active slot %+v", s)
	}
	var changes int
	if err := f.pool.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM change_log WHERE action = 'ssh-ca-created' AND agency_id = 'ag-a'`).Scan(&changes); err != nil || changes != 1 {
		t.Errorf("change log rows %d %v", changes, err)
	}

	next := f.create(t, "ag-a", sshca.SlotNext, "ecdsa-p256")
	slots, _ = ListAgencySSHIssuers(f.ctx, f.pool, "ag-a")
	if len(slots) != 2 || slots[1].Slot != sshca.SlotNext || slots[1].CAID != next.ID || slots[1].MaxValidity != 0 {
		t.Errorf("slots %+v", slots)
	}
	cas, err := ListAgencySSHCAs(f.ctx, f.pool, "ag-a")
	if err != nil || len(cas) != 2 || cas[0].ID != ca.ID || cas[1].ID != next.ID || cas[1].Algorithm != sshca.AlgECDSAP256 {
		t.Errorf("CAs %+v %v", cas, err)
	}
}

func TestSC1_CreateRefuses(t *testing.T) {
	f := newSSHCAFix(t)
	in := func(slot, alg string, ack bool) BuiltinSSHCAInput {
		return BuiltinSSHCAInput{Slot: slot, Algorithm: alg, AcknowledgeCustody: ack}
	}
	for name, c := range map[string]struct {
		agency string
		in     BuiltinSSHCAInput
		want   error
	}{
		"the administration":  {"global", in("active", "", true), ErrValidation},
		"no agency":           {"", in("active", "", true), ErrValidation},
		"an unknown agency":   {"ag-zz", in("active", "", true), ErrValidation},
		"an unknown slot":     {"ag-a", in("standby", "", true), ErrValidation},
		"RSA 2048":            {"ag-a", in("active", "rsa-2048", true), ErrValidation},
		"next with no active": {"ag-a", in("next", "", true), ErrValidation},
		"no custody, no keys": {"ag-a", in("active", "", false), ErrSSHCACustody},
	} {
		if _, err := CreateBuiltinSSHCA(f.ctx, f.pool, f.cfg, c.agency, c.in, "alice"); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	var n int
	_ = f.pool.QueryRowContext(f.ctx, `SELECT (SELECT COUNT(*) FROM agency_ssh_cas) + (SELECT COUNT(*) FROM agency_ssh_issuers)`).Scan(&n)
	if n != 0 {
		t.Fatalf("a refusal left %d rows", n)
	}

	f.create(t, "ag-a", sshca.SlotActive, "")
	if _, err := CreateBuiltinSSHCA(f.ctx, f.pool, f.cfg, "ag-a", in("active", "", true), "alice"); !errors.Is(err, ErrSSHIssuerSlotTaken) {
		t.Errorf("a second active: %v", err)
	}

	// With backups encrypted the acknowledgement is not asked (SC-3).
	if _, err := f.pool.ExecContext(f.ctx, `INSERT INTO settings(key, value, last_modified_by, last_modified_at) VALUES ('backup.recipients', '["age1example"]', 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateBuiltinSSHCA(f.ctx, f.pool, f.cfg, "ag-b", in("active", "", false), "alice"); err != nil {
		t.Errorf("encrypted backups, no acknowledgement: %v", err)
	}
}

// The one signing path checks what was signed and signs with the slot's CA.
func TestSC1_IssueSignsWithTheSlotsCA(t *testing.T) {
	f := newSSHCAFix(t)
	active := f.create(t, "ag-a", sshca.SlotActive, "")
	next := f.create(t, "ag-a", sshca.SlotNext, "ecdsa-p256")
	for slot, ca := range map[string]*SSHCA{sshca.SlotActive: active, sshca.SlotNext: next} {
		r := sshRequest(t)
		cert, sl, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", slot, r)
		if err != nil {
			t.Fatalf("%s: %v", slot, err)
		}
		if sl.Slot != slot || ssh.FingerprintSHA256(cert.Cert.SignatureKey) != ca.Fingerprint {
			t.Errorf("%s: signed by %s, want %s", slot, ssh.FingerprintSHA256(cert.Cert.SignatureKey), ca.Fingerprint)
		}
		if cert.Cert.Serial == 0 || cert.Cert.KeyId != r.KeyID {
			t.Errorf("%s: serial %d key id %q", slot, cert.Cert.Serial, cert.Cert.KeyId)
		}
	}
	// Capped by the agency's maximum validity, the active row's for both
	// slots (question 238): an hour by default, ten minutes once set so.
	for _, c := range []struct {
		secs int64
		want time.Duration
	}{{3600, time.Hour}, {600, 10 * time.Minute}} {
		if _, err := f.pool.ExecContext(f.ctx, `UPDATE agency_ssh_issuers SET max_validity_seconds = ? WHERE agency_id = 'ag-a' AND slot = 'active'`, c.secs); err != nil {
			t.Fatal(err)
		}
		for _, slot := range []string{sshca.SlotActive, sshca.SlotNext} {
			r := sshRequest(t)
			r.ValidBefore = time.Now().Add(48 * time.Hour)
			before := time.Now()
			cert, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", slot, r)
			if err != nil {
				t.Fatalf("%s, %ds: %v", slot, c.secs, err)
			}
			end := time.Unix(int64(cert.Cert.ValidBefore), 0)
			if end.Before(before.Add(c.want-2*time.Second)) || end.After(time.Now().Add(c.want)) {
				t.Errorf("%s, max %s: valid until %s, want about now + %s", slot, c.want, end, c.want)
			}
		}
	}
	if _, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-b", sshca.SlotActive, sshRequest(t)); !errors.Is(err, ErrNoSSHIssuer) {
		t.Errorf("an agency with no issuer: %v", err)
	}
}

// SC-7: an issuer that cannot sign fails, is noticed under its agency, and
// is never replaced by another CA; the next signature that works clears it.
// A request's own fault is not the issuer's and raises nothing.
func TestSC1_AFailingIssuerIsNoticedAndNeverReplaced(t *testing.T) {
	f := newSSHCAFix(t)
	ca := f.create(t, "ag-a", sshca.SlotActive, "")
	f.create(t, "ag-b", sshca.SlotActive, "") // another agency's CA must never sign for ag-a

	var good []byte
	if err := f.pool.QueryRowContext(f.ctx, `SELECT ciphertext FROM agency_ssh_cas WHERE id = ?`, ca.ID).Scan(&good); err != nil {
		t.Fatal(err)
	}
	bad := append([]byte(nil), good...)
	bad[0] ^= 0xff
	if _, err := f.pool.ExecContext(f.ctx, `UPDATE agency_ssh_cas SET ciphertext = ? WHERE id = ?`, bad, ca.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t)); !errors.Is(err, sshca.ErrIssuerUnusable) {
		t.Fatalf("a CA that does not open: %v", err)
	}
	if err := CheckSSHIssuers(f.ctx, f.pool); err != nil {
		t.Fatal(err)
	}
	if got := f.openNotices(t, "ag-a"); len(got) != 1 || got[0] != "ag-a:active" {
		t.Fatalf("notices %v", got)
	}
	if got := f.openNotices(t, "ag-b"); len(got) != 0 {
		t.Errorf("ag-b noticed: %v", got)
	}
	var detail string
	_ = f.pool.QueryRowContext(f.ctx, `SELECT detail FROM notices WHERE kind = ? AND subject = 'ag-a:active'`, KindAgencySSHIssuerFailing).Scan(&detail)
	if !strings.Contains(detail, "AG-A") || !strings.Contains(detail, "never fall back") {
		t.Errorf("detail %q", detail)
	}

	// A bad request is the caller's, not the issuer's: nothing changes.
	r := sshRequest(t)
	r.Principals = nil
	if _, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-b", sshca.SlotActive, r); !errors.Is(err, sshca.ErrInvalidRequest) {
		t.Errorf("no principals: %v", err)
	}

	if _, err := f.pool.ExecContext(f.ctx, `UPDATE agency_ssh_cas SET ciphertext = ? WHERE id = ?`, good, ca.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t)); err != nil {
		t.Fatalf("restored: %v", err)
	}
	if err := CheckSSHIssuers(f.ctx, f.pool); err != nil {
		t.Fatal(err)
	}
	if got := f.openNotices(t, "ag-a"); len(got) != 0 {
		t.Errorf("still noticed after a signature: %v", got)
	}
	if got := f.openNotices(t, "ag-b"); len(got) != 0 {
		t.Errorf("a bad request raised a notice: %v", got)
	}

	// The recorded public key no longer matches the sealed private key: the
	// issuer is not built over it (it would sign as a CA no host was told of).
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	otherPub, _ := ssh.NewPublicKey(other.Public())
	if _, err := f.pool.ExecContext(f.ctx, `UPDATE agency_ssh_cas SET public_key = ? WHERE id = ?`,
		strings.TrimSpace(string(ssh.MarshalAuthorizedKey(otherPub))), ca.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t)); !errors.Is(err, sshca.ErrIssuerUnusable) {
		t.Errorf("a mismatched CA: %v", err)
	}
	// A slot that is gone takes its notice with it.
	if _, err := f.pool.ExecContext(f.ctx, `DELETE FROM agency_ssh_issuers WHERE agency_id = 'ag-a'`); err != nil {
		t.Fatal(err)
	}
	if err := CheckSSHIssuers(f.ctx, f.pool); err != nil {
		t.Fatal(err)
	}
	if got := f.openNotices(t, "ag-a"); len(got) != 0 {
		t.Errorf("noticed with no slot: %v", got)
	}
}

// The schema holds what the writers keep: no CA for the administration, a
// slot names its own agency's CA of its own kind and state, a store's CA
// holds no private key, a built-in CA in use has one; deleting an agency
// takes its CAs and slots.
func TestSC1_TheSchemaHoldsTheSlots(t *testing.T) {
	f := newSSHCAFix(t)
	a := f.create(t, "ag-a", sshca.SlotActive, "")
	exec := func(q string, args ...any) error {
		_, err := f.pool.ExecContext(f.ctx, q, args...)
		return err
	}
	if err := exec(`INSERT INTO agency_ssh_issuers (agency_id, slot, issuer, ca_id, created_by, created_at, last_modified_by, last_modified_at, max_validity_seconds)
		VALUES ('ag-b', 'active', 'builtin', ?, 't', 't', 't', 't', 3600)`, a.ID); err == nil || !strings.Contains(err.Error(), "ssh_issuer_ca_mismatch") {
		t.Errorf("ag-b's slot naming ag-a's CA: %v", err)
	}
	if err := exec(`INSERT INTO agency_ssh_cas (id, agency_id, issuer, state, algorithm, public_key, fingerprint, created_by, created_at)
		VALUES ('g1', 'global', 'hashicorp', 'active', 'ed25519', 'k', 'f', 't', 't')`); err == nil || !strings.Contains(err.Error(), "CHECK") {
		t.Errorf("%s: %v", "a CA for the administration", err)
	}
	if err := exec(`INSERT INTO agency_ssh_cas (id, agency_id, issuer, state, algorithm, public_key, fingerprint, created_by, created_at)
		VALUES ('b1', 'ag-b', 'builtin', 'active', 'ed25519', 'k', 'f', 't', 't')`); err == nil || !strings.Contains(err.Error(), "CHECK") {
		t.Errorf("%s: %v", "a built-in CA in use with no private key", err)
	}
	if err := exec(`INSERT INTO agency_ssh_cas (id, agency_id, issuer, state, algorithm, public_key, fingerprint, ciphertext, nonce, wrapped_dek, kek_version, seal_format, created_by, created_at)
		VALUES ('h1', 'ag-b', 'hashicorp', 'active', 'ed25519', 'k', 'f', x'00', x'00', x'00', 1, 2, 't', 't')`); err == nil || !strings.Contains(err.Error(), "CHECK") {
		t.Errorf("%s: %v", "a store's CA with a private key", err)
	}
	if err := exec(`INSERT INTO agency_ssh_cas (id, agency_id, issuer, state, algorithm, public_key, fingerprint, ciphertext, nonce, wrapped_dek, kek_version, seal_format, created_by, created_at)
		VALUES ('u1', 'ag-b', 'builtin', 'active', 'ed25519', 'k', 'f2', x'00', x'00', x'00', 1, 1, 't', 't')`); err == nil || !strings.Contains(err.Error(), "CHECK") {
		t.Errorf("%s: %v", "an unbound seal", err)
	}
	if err := exec(`INSERT INTO agency_ssh_cas (id, agency_id, issuer, state, algorithm, public_key, fingerprint, created_by, created_at)
		VALUES ('h2', 'ag-b', 'hashicorp', 'next', 'ecdsa-p384', 'k', 'f3', 't', 't')`); err != nil {
		t.Errorf("a store's CA, public key only: %v", err)
	}
	if err := exec(`INSERT INTO agency_ssh_issuers (agency_id, slot, issuer, ca_id, created_by, created_at, last_modified_by, last_modified_at, max_validity_seconds)
		VALUES ('ag-b', 'active', 'hashicorp', 'h2', 't', 't', 't', 't', 3600)`); err == nil || !strings.Contains(err.Error(), "ssh_issuer_ca_mismatch") {
		t.Errorf("an active slot naming a next CA: %v", err)
	}
	if err := exec(`DELETE FROM agencies WHERE id = 'ag-a'`); err != nil {
		t.Fatalf("delete an agency holding only its CA: %v", err)
	}
	var n int
	_ = f.pool.QueryRowContext(f.ctx, `SELECT (SELECT COUNT(*) FROM agency_ssh_cas WHERE agency_id = 'ag-a') + (SELECT COUNT(*) FROM agency_ssh_issuers WHERE agency_id = 'ag-a')`).Scan(&n)
	if n != 0 {
		t.Errorf("%d rows left after the agency went", n)
	}
}

// The review of 2026-12-07, finding 1: a caller that went away is not the
// issuer failing, and raises no notice.
func TestSC1_ACancelledCallerRaisesNoNotice(t *testing.T) {
	f := newSSHCAFix(t)
	f.create(t, "ag-a", sshca.SlotActive, "")
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	if _, _, err := IssueSSHCertificate(ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t)); err == nil {
		t.Fatal("signed under a cancelled context")
	}
	if err := CheckSSHIssuers(f.ctx, f.pool); err != nil {
		t.Fatal(err)
	}
	if got := f.openNotices(t, "ag-a"); len(got) != 0 {
		t.Errorf("a cancelled caller raised %v", got)
	}
}

// Finding 9: a CA a slot names cannot be retired, moved or re-kinded under it.
func TestSC1_ANamedCAStaysMatched(t *testing.T) {
	f := newSSHCAFix(t)
	ca := f.create(t, "ag-a", sshca.SlotActive, "")
	for name, q := range map[string]string{
		"retired": `UPDATE agency_ssh_cas SET state = 'retired', retired_at = 't' WHERE id = ?`,
		"next":    `UPDATE agency_ssh_cas SET state = 'next' WHERE id = ?`,
		"moved":   `UPDATE agency_ssh_cas SET agency_id = 'ag-b' WHERE id = ?`,
	} {
		if _, err := f.pool.ExecContext(f.ctx, q, ca.ID); err == nil || !strings.Contains(err.Error(), "ssh_issuer_ca_mismatch") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The switch's order passes: the slot gone, then the CA.
	if _, err := f.pool.ExecContext(f.ctx, `DELETE FROM agency_ssh_issuers WHERE agency_id = 'ag-a'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.ExecContext(f.ctx, `UPDATE agency_ssh_cas SET state = 'retired', retired_at = 't' WHERE id = ?`, ca.ID); err != nil {
		t.Errorf("retiring a CA no slot names: %v", err)
	}
}

package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/config"
	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/secrets"
	"github.com/ResetSmith/cronomicon/internal/secretstore/hashicorp"
	"github.com/ResetSmith/cronomicon/internal/sshca"
	sshcahc "github.com/ResetSmith/cronomicon/internal/sshca/hashicorp"
	"github.com/ResetSmith/cronomicon/internal/timetext"
)

// The Vault / OpenBao issuer (2.5.8 SC-5, SC-6, SC2): an agency's own
// HashiCorp connection, one mount and role per slot. It is saved only through
// Test signing, which reads the mount's CA, signs twice as the runs will ask
// (a shell run's request with no extensions, an Ansible run's with
// permit-pty, SC-10) and says in words which of the role's limits refused.
// The CA public key it read is what the slot records: every later
// certificate is judged against it (SC-6), and it changes only when a person
// runs Test signing again.

var (
	// ErrIssuerNeedsOwnVault refuses the Vault / OpenBao issuer to an agency
	// without a HashiCorp connection of its own (O7, O8). Handlers answer 422
	// `issuer_needs_own_vault`.
	ErrIssuerNeedsOwnVault = errors.New("the Vault / OpenBao issuer needs the agency's own HashiCorp Vault / OpenBao connection: " +
		"an agency on the installation's Vault, or on another kind of store, uses the Cronomicon-managed CA")
	// ErrSSHIssuerCAChange refuses a save that would put another CA in a
	// slot without the confirmation (the review of 2026-12-07, finding 3):
	// hosts that trust only the slot's current CA refuse every certificate the
	// new one signs. Handlers answer 409 `ssh_ca_change_unconfirmed`; the way
	// that keeps runs working is a next slot and a switch (SC-16).
	ErrSSHIssuerCAChange = errors.New("the store's CA is not the one this slot records: hosts that trust only the recorded CA " +
		"will refuse every certificate the new one signs. Confirm the change, or rotate through the next slot")
	// ErrSSHIssuerWipedCA refuses a save that would bring back a store CA
	// that was wiped (retired in an emergency, or past its 30 days) without
	// its own confirmation (2.5.8 SC5g; the review of SC5, kept): an emergency
	// retirement means the CA was believed compromised, and saving it again
	// makes the hosts trust its line once more. The row does not tell an
	// emergency from the 30 days, so every wiped CA asks. Handlers answer 409
	// `ssh_ca_wiped_unconfirmed`.
	ErrSSHIssuerWipedCA = errors.New("the store's CA was retired and wiped (in an emergency, or after its 30 days): " +
		"saving it makes the hosts trust it again. If it was retired because it was believed compromised, make a new CA in the store instead. " +
		"Confirm to bring it back")
	// ErrSSHIssuerTestFailed refuses to save an issuer whose Test signing
	// found something. Handlers answer 422 `issuer_test_failed` with the
	// findings.
	ErrSSHIssuerTestFailed = errors.New("Test signing did not pass")
)

// StoreSSHIssuerInput names the mount and role of one slot, and the login
// name Test signing asks a certificate for (one the role must allow).
type StoreSSHIssuerInput struct {
	Slot      string `json:"slot"`
	Mount     string `json:"mount"`
	Role      string `json:"role"`
	Principal string `json:"principal"`
	// ReplaceCA confirms that the slot is to record another CA than it
	// does now (SaveStoreSSHIssuer).
	ReplaceCA bool `json:"replaceCA"`
	// ReinstateWipedCA confirms that a store CA that was wiped is to be
	// trusted again (SaveStoreSSHIssuer).
	ReinstateWipedCA bool `json:"reinstateWipedCA"`
}

// SSHIssuerTest is what Test signing found.
type SSHIssuerTest struct {
	OK bool `json:"ok"`
	// Findings say, in words, each thing that would fail a run, and its fix.
	Findings    []string `json:"findings"`
	PublicKey   string   `json:"publicKey,omitempty"`
	Fingerprint string   `json:"fingerprint,omitempty"`
	Algorithm   string   `json:"algorithm,omitempty"`
	// PerRunKey is the type of key a run makes under this CA (SC-13).
	PerRunKey string `json:"perRunKey,omitempty"`
	// ReplacesCA is true when the slot records another CA now: saving needs
	// ReplaceCA.
	ReplacesCA bool `json:"replacesCA,omitempty"`
	// ReinstatesWipedCA is true when the store's CA is one the agency retired
	// and wiped: saving needs ReinstateWipedCA.
	ReinstatesWipedCA bool          `json:"reinstatesWipedCA,omitempty"`
	MaxValidity       time.Duration `json:"-"`

	ca ssh.PublicKey
}

func (t *SSHIssuerTest) find(format string, a ...any) {
	f := fmt.Sprintf(format, a...)
	if !slices.Contains(t.Findings, f) {
		t.Findings = append(t.Findings, f)
	}
}

// ownHashicorpClient is the agency's own HashiCorp connection's client, as a
// signer; ErrIssuerNeedsOwnVault when it has none of that kind.
func ownHashicorpClient(ctx context.Context, database *sql.DB, cfg *config.Config, agency string) (secrets.SSHSigner, error) {
	// The kind first, from the row alone: an agency on another kind of store
	// is refused for that, not for whatever its credential holds.
	provider, exists, err := agencyVaultProvider(ctx, database, agency)
	if err != nil {
		return nil, fmt.Errorf("%w: the agency's connection: %w", errSSHIssuerRead, err)
	}
	if !exists || provider != hashicorp.ID {
		return nil, ErrIssuerNeedsOwnVault
	}
	rt, found, err := ReadAgencyVaultRuntime(ctx, database, cfg, agency)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrIssuerNeedsOwnVault
	}
	vc, err := AgencyVaultClient(ctx, database, cfg, rt)
	if err != nil {
		return nil, err
	}
	s, ok := vc.(secrets.SSHSigner)
	if !ok {
		return nil, errors.New("the agency's secret store client cannot sign SSH certificates")
	}
	return s, nil
}

func validateStoreSSHIssuerInput(agency string, in StoreSSHIssuerInput) error {
	if agency == "" || agency == agencyid.Global {
		return fmt.Errorf("%w: the administration has no SSH CA; each agency has its own", ErrValidation)
	}
	if in.Slot != sshca.SlotActive && in.Slot != sshca.SlotNext {
		return fmt.Errorf("%w: slot %q", ErrValidation, in.Slot)
	}
	if err := secrets.ValidSSHMount(in.Mount); err != nil {
		return fmt.Errorf("%w: %v", ErrValidation, err)
	}
	if err := secrets.ValidSSHRole(in.Role); err != nil {
		return fmt.Errorf("%w: %v", ErrValidation, err)
	}
	p := in.Principal
	if p == "" || strings.ContainsAny(p, " ,\t\n") {
		return fmt.Errorf("%w: Test signing needs a login name the role allows (one name, no spaces or commas)", ErrValidation)
	}
	return nil
}

// storeSlotRules refuses what the slot cannot hold: a built-in issuer is
// there (a change of issuer is the next slot and a switch, SC-16), a next
// slot has no active one, or a next slot names the active one's mount (the
// next CA is always a second mount, SC-2, SC-5).
func storeSlotRules(ctx context.Context, q rowQuerier, agency string, in StoreSSHIssuerInput) error {
	var kind sql.NullString
	err := q.QueryRowContext(ctx, `SELECT issuer FROM agency_ssh_issuers WHERE agency_id = ? AND slot = ?`, agency, in.Slot).Scan(&kind)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read SSH issuers: %w", err)
	}
	if kind.Valid && kind.String != sshca.KindHashicorp {
		return fmt.Errorf("%w (%s, the Cronomicon-managed CA): a change of issuer goes through the next slot", ErrSSHIssuerSlotTaken, in.Slot)
	}
	// The other slot: a next needs an active one, and the two never share a
	// mount, in either direction (SC-2, SC-5).
	other := sshca.SlotActive
	if in.Slot == sshca.SlotActive {
		other = sshca.SlotNext
	}
	var otherKind, otherSettings sql.NullString
	err = q.QueryRowContext(ctx, `SELECT issuer, settings_json FROM agency_ssh_issuers WHERE agency_id = ? AND slot = ?`, agency, other).
		Scan(&otherKind, &otherSettings)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if in.Slot == sshca.SlotNext {
			return fmt.Errorf("%w: a next issuer needs an active one", ErrValidation)
		}
	case err != nil:
		return fmt.Errorf("read SSH issuers: %w", err)
	case otherKind.String == sshca.KindHashicorp:
		var set map[string]string
		_ = json.Unmarshal([]byte(otherSettings.String), &set)
		if set[sshcahc.SettingMount] == in.Mount {
			return fmt.Errorf("%w: the active and next CAs are two mounts; %s is the %s issuer's", ErrValidation, in.Mount, other)
		}
	}
	return nil
}

// TestStoreSSHIssuer is Test signing (SC-5, SC-6, SC-10): it reads the
// mount's CA and signs twice for in.Principal, for the agency's maximum
// validity, as the runs will ask. Nothing is written. An error is returned
// only when the test could not be made (a bad input, no own connection, a
// slot that cannot hold it); everything the store or its answer gets wrong
// is a finding.
func TestStoreSSHIssuer(ctx context.Context, database *sql.DB, cfg *config.Config, agency string, in StoreSSHIssuerInput) (*SSHIssuerTest, error) {
	return testStoreSSHIssuer(ctx, database, cfg, agency, in, 0)
}

// testStoreSSHIssuer is Test signing for a maximum validity: the agency's
// own when maxValidity is 0, else the one given (a raise being judged).
func testStoreSSHIssuer(ctx context.Context, database *sql.DB, cfg *config.Config, agency string, in StoreSSHIssuerInput, maxValidity time.Duration) (*SSHIssuerTest, error) {
	if err := validateStoreSSHIssuerInput(agency, in); err != nil {
		return nil, err
	}
	if err := storeSlotRules(ctx, database, agency, in); err != nil {
		return nil, err
	}
	store, err := ownHashicorpClient(ctx, database, cfg, agency)
	if err != nil {
		return nil, err
	}
	t := &SSHIssuerTest{Findings: []string{}}
	if maxValidity > 0 {
		t.MaxValidity = maxValidity
	} else {
		t.MaxValidity, err = agencySSHMaxValidity(ctx, database, agency)
		if errors.Is(err, sql.ErrNoRows) {
			// The first issuer: what it will be given (the default, or what
			// an emergency retirement kept, SC5g).
			var secs int64
			secs, err = firstActiveMaxValiditySeconds(ctx, database, agency)
			t.MaxValidity = time.Duration(secs) * time.Second
		}
		if err != nil {
			return nil, err
		}
	}

	text, err := store.SSHCAPublicKey(ctx, in.Mount)
	if err != nil {
		t.find("The CA's public key could not be read from %s/public_key: %s. Check the mount's path, and that a CA "+
			"was made there (POST %s/config/ca, with a key_type).", in.Mount, err, in.Mount)
		return t, nil
	}
	ca, _, _, _, err := ssh.ParseAuthorizedKey([]byte(text))
	if err != nil {
		t.find("%s/public_key does not answer an SSH public key: %v.", in.Mount, err)
		return t, nil
	}
	t.ca, t.PublicKey, t.Fingerprint = ca, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(ca))), ssh.FingerprintSHA256(ca)
	if t.Algorithm, err = sshca.AlgorithmOf(ca); err != nil {
		t.find("The CA at %s is of a type Cronomicon does not sign with (%v). Make the CA with key_type ed25519, "+
			"ec with key_bits 256, 384 or 521, or rsa with key_bits 3072 or more.", in.Mount, err)
		return t, nil
	}
	if t.PerRunKey, err = sshca.PerRunKeyType(t.Algorithm); err != nil {
		t.find("%v.", err)
		return t, nil
	}
	if otherSlotHoldsCA(ctx, database, agency, in.Slot, t.Fingerprint) {
		t.find("The CA at %s (%s) is already the agency's other issuer's: the active and next CAs are two keys.", in.Mount, t.Fingerprint)
		return t, nil
	}
	t.ReplacesCA = slotRecordsAnotherCA(ctx, database, agency, in.Slot, t.Fingerprint)
	t.ReinstatesWipedCA = storeCAWiped(ctx, database, agency, t.Fingerprint)

	kind, err := sshca.Lookup(sshca.KindHashicorp)
	if err != nil {
		return nil, err
	}
	iss, err := kind.New(sshca.Config{Agency: agency, Slot: in.Slot, CA: ca, Store: store,
		Settings: map[string]string{sshcahc.SettingMount: in.Mount, sshcahc.SettingRole: in.Role}})
	if err != nil {
		return nil, err
	}
	// SC7 (found writing the manual): a runner with source addresses has every
	// certificate asked with source-address, so a role whose
	// allowed_critical_options leaves it out passed Test signing and then
	// failed each of that runner's signatures. The third request asks with
	// one (a documentation range; the certificate is thrown away).
	for _, c := range []struct {
		what string
		ext  []string
		opts map[string]string
	}{
		{"a shell run's request (no extensions)", nil, nil},
		{"an Ansible run's request (permit-pty)", []string{sshca.ExtPermitPTY}, nil},
		{"a request held to a runner's source addresses (source-address)", nil, map[string]string{sshca.OptSourceAddress: "192.0.2.0/24"}},
	} {
		_, pub, err := sshca.GeneratePerRunKey(t.PerRunKey)
		if err != nil {
			return nil, err
		}
		now := time.Now()
		r := sshca.Request{PublicKey: pub, KeyID: "crn:issuer-test:" + agency + ":" + in.Slot, Principals: []string{in.Principal},
			ValidBefore: now.Add(t.MaxValidity), Extensions: c.ext, CriticalOptions: c.opts}
		cert, err := iss.Sign(ctx, r)
		if err == nil {
			err = sshca.Check(r, ca, cert.Cert, time.Now())
		}
		if err != nil {
			t.find("For %s: %s", c.what, describeSigningFailure(err, in, t.MaxValidity, t.PerRunKey))
		}
	}
	t.OK = len(t.Findings) == 0
	return t, nil
}

// otherSlotHoldsCA reports whether the agency's other slot names the CA.
func otherSlotHoldsCA(ctx context.Context, q rowQuerier, agency, slot, fingerprint string) bool {
	var n int
	_ = q.QueryRowContext(ctx, `SELECT COUNT(*) FROM agency_ssh_issuers i JOIN agency_ssh_cas c ON c.id = i.ca_id
		WHERE i.agency_id = ? AND i.slot <> ? AND c.fingerprint = ?`, agency, slot, fingerprint).Scan(&n)
	return n > 0
}

// slotRecordsAnotherCA reports whether the slot exists and names another CA.
// storeCAWiped: the agency recorded the CA of fingerprint and wiped it (a
// retired CA past its 30 days, or one retired in an emergency). Asked inside
// the save's transaction too; a failed read answers true (ask, never
// reinstate on a guess).
func storeCAWiped(ctx context.Context, q rowQuerier, agency, fingerprint string) bool {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM agency_ssh_cas WHERE agency_id = ? AND fingerprint = ? AND key_wiped_at IS NOT NULL`,
		agency, fingerprint).Scan(&n); err != nil {
		return true
	}
	return n > 0
}

func slotRecordsAnotherCA(ctx context.Context, q rowQuerier, agency, slot, fingerprint string) bool {
	var n int
	_ = q.QueryRowContext(ctx, `SELECT COUNT(*) FROM agency_ssh_issuers i JOIN agency_ssh_cas c ON c.id = i.ca_id
		WHERE i.agency_id = ? AND i.slot = ? AND c.fingerprint <> ?`, agency, slot, fingerprint).Scan(&n)
	return n > 0
}

// describeSigningFailure says, in words, which of the role's limits refused a
// signature or made its answer wider than asked (SC0 item 7), and the fix.
//
// The stores' words are matched without regard to case, in the forms SC0
// item 7 recorded on Vault 1.21.4 and 2.2.2 and OpenBao 2.7.3.
func describeSigningFailure(err error, in StoreSSHIssuerInput, maxValidity time.Duration, perRunKey string) string {
	msg := err.Error()
	lower := strings.ToLower(msg)
	has := func(s string) bool { return strings.Contains(lower, strings.ToLower(s)) }
	switch {
	case has("ttl is larger than maximum allowed"):
		return fmt.Sprintf("the role's max_ttl is below the agency's maximum validity (%s), and the store refuses a longer "+
			"ttl rather than cut it. Set the role's max_ttl to at least %s, or lower the agency's maximum validity.", maxValidity, maxValidity)
	case has("key_id is not allowed"):
		return "the role does not let Cronomicon set the key id (allow_user_key_ids is false), and the key id is what " +
			"names the run in the target's log. Set allow_user_key_ids=true on the role."
	case has("cert_type 'user' is not allowed"), has("user certificates are not allowed"):
		return "the role does not sign user certificates. Set allow_user_certificates=true on the role."
	case has("is not a valid value for valid_principals"):
		return fmt.Sprintf("the role's allowed_users does not include %q. Add the agency's login names to allowed_users.", in.Principal)
	case has("empty valid principals"):
		return "the store refused the principals asked. Check the role's allowed_users."
	case has("extensions") && has("allowed list"):
		return "the role does not allow the permit-pty extension, which an Ansible run needs. Add permit-pty to the role's allowed_extensions."
	case has("failed to meet the key requirements"):
		return fmt.Sprintf("the role's allowed_user_key_lengths refuses the %s key a run makes under this CA (the per-run key follows "+
			"the CA's type). Allow that key type on the role.", perRunKey)
	case has("critical options") && has("allowed list"):
		return "the role does not allow the source-address critical option. Add source-address to the role's allowed_critical_options."
	case has("permission denied"):
		return fmt.Sprintf("the AppRole's policy does not allow signing. Give it create and update on %s/sign/%s.", in.Mount, in.Role)
	case has("unknown role") || has("role not found"):
		return fmt.Sprintf("the mount %s has no role %q.", in.Mount, in.Role)
	case has("no handler for route") || has("status 404"):
		return fmt.Sprintf("there is no SSH secrets engine at %s.", in.Mount)
	case has("extension") && has("was not asked"):
		return "the role added extensions Cronomicon did not ask for (its default_extensions are added to every request " +
			"that names none), and a certificate wider than asked is discarded. Clear the role's default_extensions."
	case has("critical options are not those asked"):
		return "the role's default_critical_options added options Cronomicon did not ask for. Clear them."
	case storeClockAdvice(err) != "":
		return storeClockAdvice(err)
	case has("an RSA CA must sign with"):
		return "the role signs with ssh-rsa (SHA-1), which OpenSSH 8.2 and later and every FIPS host refuse. Set the " +
			"role's algorithm_signer to rsa-sha2-256 or rsa-sha2-512."
	case has("its key id is"):
		return "the role replaced the key id asked, so the target's log would not name the run. Set allow_user_key_ids=true " +
			"on the role and clear its key_id_format."
	case has("principal") && has("was not asked"), has("names no principal"):
		return "the store signed for principals that were not asked. Check the role's default_user and allowed_users."
	case has("signed by another CA"):
		return fmt.Sprintf("the certificate is signed by another CA than %s publishes (a role names another issuer?).", in.Mount)
	case has("serial"):
		return "the serial the store answered is not the certificate's: " + msg
	}
	return "the store's answer could not be used: " + msg
}

// SaveStoreSSHIssuer runs Test signing and, when it passes, records the CA it
// read and names it in the slot (SC-5, SC-6): a new slot, or the same
// store slot again with another mount, role or CA (the published key changes
// only here). A slot held by the built-in CA is not replaced (a change of
// issuer goes through the next slot, SC-16). The test's findings come back
// with ErrSSHIssuerTestFailed when it does not pass.
func SaveStoreSSHIssuer(ctx context.Context, database *sql.DB, cfg *config.Config, agency string, in StoreSSHIssuerInput, actor string) (*SSHIssuerTest, *SSHIssuerSlot, error) {
	// Before Test signing signs in the agency's store (the review of SC3a,
	// finding 5); asked again inside the transaction.
	if err := requireSSHCertificatesForFirstIssuer(ctx, database, agency, in.Slot); err != nil {
		return nil, nil, err
	}
	t, err := TestStoreSSHIssuer(ctx, database, cfg, agency, in)
	if err != nil {
		return nil, nil, err
	}
	if !t.OK {
		return t, nil, ErrSSHIssuerTestFailed
	}
	settingsJSON, err := json.Marshal(map[string]string{sshcahc.SettingMount: in.Mount, sshcahc.SettingRole: in.Role})
	if err != nil {
		return nil, nil, err
	}
	now := timetext.Now()
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("save SSH issuer: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := storeSlotRules(ctx, tx, agency, in); err != nil {
		return nil, nil, err
	}
	if err := requireSSHCertificatesForFirstIssuer(ctx, tx, agency, in.Slot); err != nil {
		return t, nil, err
	}
	if otherSlotHoldsCA(ctx, tx, agency, in.Slot, t.Fingerprint) {
		return t, nil, fmt.Errorf("%w: that CA is the agency's other issuer's", ErrValidation)
	}
	if !in.ReplaceCA && slotRecordsAnotherCA(ctx, tx, agency, in.Slot, t.Fingerprint) {
		return t, nil, ErrSSHIssuerCAChange
	}
	if !in.ReinstateWipedCA && storeCAWiped(ctx, tx, agency, t.Fingerprint) {
		return t, nil, ErrSSHIssuerWipedCA
	}

	// The CA's row: one per key per agency. A key already recorded is that
	// row (a retired CA coming back, or the same CA tested again).
	var prevCA sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT ca_id FROM agency_ssh_issuers WHERE agency_id = ? AND slot = ?`, agency, in.Slot).
		Scan(&prevCA); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, fmt.Errorf("save SSH issuer: %w", err)
	}
	var caID, caIssuer, caState string
	err = tx.QueryRowContext(ctx, `SELECT id, issuer, state FROM agency_ssh_cas WHERE agency_id = ? AND fingerprint = ?`, agency, t.Fingerprint).
		Scan(&caID, &caIssuer, &caState)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		caID = db.NewID()
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO agency_ssh_cas (id, agency_id, issuer, state, algorithm, public_key, fingerprint, created_by, created_at)
			VALUES (?, ?, 'hashicorp', ?, ?, ?, ?, ?, ?)`, caID, agency, in.Slot, t.Algorithm, t.PublicKey, t.Fingerprint, actor, now); err != nil {
			return nil, nil, fmt.Errorf("save SSH issuer: %w", err)
		}
	case err != nil:
		return nil, nil, fmt.Errorf("save SSH issuer: %w", err)
	case caIssuer != sshca.KindHashicorp:
		return nil, nil, fmt.Errorf("%w: the store's CA %s is the agency's Cronomicon-managed CA", ErrValidation, t.Fingerprint)
	default:
		// A retired store CA saved again comes back (SC-3), its line trusted
		// again even when its 30 days had passed: the key is the store's.
		if _, err := tx.ExecContext(ctx, `UPDATE agency_ssh_cas SET state = ?, retired_by = NULL, retired_at = NULL, key_wiped_at = NULL WHERE id = ?`,
			in.Slot, caID); err != nil {
			return nil, nil, fmt.Errorf("save SSH issuer: %w", err)
		}
	}

	if prevCA.Valid {
		if _, err := tx.ExecContext(ctx, `UPDATE agency_ssh_issuers SET settings_json = ?, ca_id = ?, last_modified_by = ?, last_modified_at = ?
			WHERE agency_id = ? AND slot = ?`, string(settingsJSON), caID, actor, now, agency, in.Slot); err != nil {
			return nil, nil, fmt.Errorf("save SSH issuer: %w", err)
		}
		if prevCA.String != caID {
			// The CA the slot named before is no longer signed with; its line
			// stays on the hosts until a setup run removes it (SC5).
			if _, err := tx.ExecContext(ctx, `UPDATE agency_ssh_cas SET state = 'retired', retired_by = ?, retired_at = ? WHERE id = ?`,
				actor, now, prevCA.String); err != nil {
				return nil, nil, fmt.Errorf("save SSH issuer: %w", err)
			}
		}
	} else {
		var maxSecs any
		if in.Slot == sshca.SlotActive {
			if maxSecs, err = takeFirstActiveMaxValidity(ctx, tx, agency); err != nil {
				return nil, nil, fmt.Errorf("save SSH issuer: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO agency_ssh_issuers (agency_id, slot, issuer, ca_id, settings_json, max_validity_seconds,
			                                created_by, created_at, last_modified_by, last_modified_at)
			VALUES (?, ?, 'hashicorp', ?, ?, ?, ?, ?, ?, ?)`,
			agency, in.Slot, caID, string(settingsJSON), maxSecs, actor, now, actor, now); err != nil {
			return nil, nil, fmt.Errorf("save SSH issuer: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, fmt.Errorf("save SSH issuer: %w", err)
	}
	forgetSSHIssuerFailure(agency, in.Slot)
	audit(ctx, database, agency, actor, "Settings", "ssh-issuer-saved", "SSH certificates",
		fmt.Sprintf("slot=%s issuer=hashicorp mount=%s role=%s algorithm=%s fingerprint=%s", in.Slot, in.Mount, in.Role, t.Algorithm, t.Fingerprint))
	slots, err := ListAgencySSHIssuers(ctx, database, agency)
	if err != nil {
		return t, nil, err
	}
	for i := range slots {
		if slots[i].Slot == in.Slot {
			return t, &slots[i], nil
		}
	}
	return t, nil, nil
}

// The bounds of an agency's maximum validity ("Answers" row 25): a run longer
// than it renews (SC-10), and a long certificate is the window a revoke
// leaves open (SC-15).
const (
	MinSSHMaxValidity = 5 * time.Minute
	MaxSSHMaxValidity = 24 * time.Hour
)

// SetSSHMaxValidity sets an agency's maximum validity, on its active issuer
// row (SC-2). Raising it re-runs Test signing for each Vault / OpenBao slot
// at the new maximum (the review of 2026-12-07: a role's max_ttl below it
// fails every signature), which needs a login name the roles allow; a slot
// that does not pass refuses the change with its findings.
func SetSSHMaxValidity(ctx context.Context, database *sql.DB, cfg *config.Config, agency string, maxValidity time.Duration, principal, actor string) (*SSHIssuerTest, error) {
	if maxValidity < MinSSHMaxValidity || maxValidity > MaxSSHMaxValidity || maxValidity%time.Second != 0 {
		return nil, fmt.Errorf("%w: the maximum validity is from %s to %s, in whole seconds", ErrValidation, MinSSHMaxValidity, MaxSSHMaxValidity)
	}
	current, err := agencySSHMaxValidity(ctx, database, agency)
	if errors.Is(err, sql.ErrNoRows) {
		// No active issuer: the value the agency's next one starts from
		// (SC5g; the review of SC5g, finding 1: a kept maximum a store's role
		// refuses would otherwise block the agency's first store issuer, and
		// Test signing's advice to lower it could not be followed). No
		// issuer to test.
		first, ferr := firstActiveMaxValiditySeconds(ctx, database, agency)
		if ferr != nil {
			return nil, ferr
		}
		if _, err := database.ExecContext(ctx, `UPDATE agencies SET ssh_max_validity_kept = ? WHERE id = ?`,
			int64(maxValidity/time.Second), agency); err != nil {
			return nil, fmt.Errorf("set the maximum validity: %w", err)
		}
		audit(ctx, database, agency, actor, "Settings", "ssh-max-validity", "SSH certificates",
			fmt.Sprintf("from=%s to=%s (no active issuer: for the next one)", time.Duration(first)*time.Second, maxValidity))
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if maxValidity > current {
		slots, err := ListAgencySSHIssuers(ctx, database, agency)
		if err != nil {
			return nil, err
		}
		for _, sl := range slots {
			if sl.Issuer != sshca.KindHashicorp {
				continue
			}
			if principal == "" {
				return nil, fmt.Errorf("%w: raising the maximum validity tests each Vault / OpenBao issuer again: name a login its role allows", ErrValidation)
			}
			t, err := testStoreSSHIssuer(ctx, database, cfg, agency, StoreSSHIssuerInput{Slot: sl.Slot,
				Mount: sl.Settings[sshcahc.SettingMount], Role: sl.Settings[sshcahc.SettingRole], Principal: principal}, maxValidity)
			if err != nil {
				return nil, err
			}
			if t.OK && t.ReplacesCA {
				// Every signature of that slot already fails SC-6's CA check;
				// a raise must not read as a pass (the review of SC3a, finding 4).
				t.OK = false
				t.find("The %s slot's store now publishes another CA (%s) than the one recorded: every signature from it "+
					"fails. Save the issuer again (Test signing, confirming the new CA) before raising the maximum.", sl.Slot, t.Fingerprint)
			}
			if !t.OK {
				return t, ErrSSHIssuerTestFailed
			}
		}
	}
	now := timetext.Now()
	if _, err := database.ExecContext(ctx, `UPDATE agency_ssh_issuers SET max_validity_seconds = ?, last_modified_by = ?, last_modified_at = ?
		WHERE agency_id = ? AND slot = 'active'`, int64(maxValidity/time.Second), actor, now, agency); err != nil {
		return nil, fmt.Errorf("set the maximum validity: %w", err)
	}
	audit(ctx, database, agency, actor, "Settings", "ssh-max-validity", "SSH certificates",
		fmt.Sprintf("from=%s to=%s", current, maxValidity))
	return nil, nil
}

// AgencyHasOwnHashicorpStore reports whether the agency has a HashiCorp
// Vault / OpenBao connection of its own: what the Vault / OpenBao issuer
// needs (O7, O8).
func AgencyHasOwnHashicorpStore(ctx context.Context, database *sql.DB, agency string) (bool, error) {
	provider, exists, err := agencyVaultProvider(ctx, database, agency)
	return exists && provider == hashicorp.ID, err
}

// storeClockAdvice is what a store's clock out of step with Cronomicon's does
// to a certificate, in words with the fix, for each of sshca.Check's three
// refusals of the validity window; "" for any other error. A store sets the
// window from its own clock. Test signing's finding, a run's failure and the
// notice agency_ssh_issuer_failing all say it: until 2026-12-15 a run and
// the notice said only "a certificate wider than was asked", which reads as
// a role's policy (found by real runs through a store on the RHEL 8 VM).
func storeClockAdvice(err error) string {
	switch {
	case errors.Is(err, sshca.ErrStartsTooEarly):
		// Either cause gives the same start: a long not_before_duration, or the
		// store's clock BEHIND Cronomicon's (6 minutes behind was told only of
		// the former on the RHEL 8 VM, 2026-12-14).
		return fmt.Sprintf("the certificate starts more than %s back: the role's not_before_duration is longer than %s, "+
			"or the store's clock is behind Cronomicon's. Set not_before_duration to %s or less (the default is 30s), "+
			"and correct the clocks.", sshca.StartTolerance, sshca.StartTolerance, sshca.StartTolerance)
	case errors.Is(err, sshca.ErrStartsLater):
		return "the certificate starts in the future: the store's clock is ahead of Cronomicon's by more than the " +
			"role's not_before_duration, and a host on the right time refuses the certificate until then. Correct the " +
			"clocks, and leave not_before_duration at its default (30s)."
	case errors.Is(err, sshca.ErrEndsAfterAsked):
		return "the certificate ends later than asked: the store's clock is ahead of Cronomicon's. Correct the clocks."
	}
	return ""
}

// storeClockError is a store's certificate refused for its validity window,
// said as the clock advice with Check's own words after it, for a run's log
// and the notice (which add their own full stop). It is still ErrIssued.
type storeClockError struct {
	advice string
	err    error
}

func (e *storeClockError) Error() string {
	return strings.TrimSuffix(e.advice, ".") + " (the certificate as signed: " +
		strings.TrimPrefix(e.err.Error(), sshca.ErrIssued.Error()+": ") + ")"
}

func (e *storeClockError) Unwrap() error { return e.err }

// withStoreClockAdvice names the clock in a store issuer's refused
// certificate; any other issuer's error, or any other error, is as it was.
func withStoreClockAdvice(issuer string, err error) error {
	if issuer != sshca.KindHashicorp {
		return err
	}
	if advice := storeClockAdvice(err); advice != "" {
		return &storeClockError{advice: advice, err: err}
	}
	return err
}

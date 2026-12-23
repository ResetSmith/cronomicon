package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/config"
	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/notices"
	"github.com/ResetSmith/cronomicon/internal/secrets"
	"github.com/ResetSmith/cronomicon/internal/sshca"
	_ "github.com/ResetSmith/cronomicon/internal/sshca/all" // every issuer kind
	"github.com/ResetSmith/cronomicon/internal/sshca/builtin"
	"github.com/ResetSmith/cronomicon/internal/timetext"
)

// SSH certificates (2.5.8 SC): each agency picks who signs its runs'
// certificates (O6), Cronomicon's own CA or its own Vault / OpenBao, in an
// issuer row per slot (agency_ssh_issuers, SC-2). Every CA key its hosts may
// trust is a row of agency_ssh_cas (SC-3); a built-in CA's private key is
// sealed there, bound to its row, and is never revealed or exported. There is
// no installation CA, and an agency whose issuer cannot sign is never signed
// for by another (SC-7).

// sshCATable is the envelope table a built-in CA's private key is sealed in;
// the binding names it (secrets.RowBinding), as rewrap-secrets does.
const sshCATable = "agency_ssh_cas"

// KindAgencySSHIssuerFailing — an agency's SSH certificate issuer could not
// sign (2.5.8 SC-7): its CA could not be opened, its store refused, or it
// returned a certificate wider than was asked or signed by another CA than
// the slot records (SC-6). Runs that need a certificate from it fail; they
// never fall back to another CA. Subject: "<agency id>:<slot>". Filed under
// the agency. It clears when the slot next signs, or when the slot is gone.
const KindAgencySSHIssuerFailing = "agency_ssh_issuer_failing"

// errSSHIssuerRead marks a failure to read Cronomicon's own database while
// resolving or judging an issuer: that is not the issuer failing, and raises
// no agency_ssh_issuer_failing (the review of 2026-12-07, finding 1).
var errSSHIssuerRead = errors.New("the SSH issuer's records could not be read")

var (
	// ErrNoSSHIssuer: the agency has no issuer in that slot (no active one
	// means certificates are off for it).
	ErrNoSSHIssuer = errors.New("the agency has no SSH certificate issuer in that slot")
	// ErrSSHIssuerSlotTaken refuses a new issuer in a slot that has one.
	// Handlers answer 409 `ssh_issuer_slot_taken`.
	ErrSSHIssuerSlotTaken = errors.New("the agency already has an SSH certificate issuer in that slot")
	// ErrSSHCACustody refuses a built-in CA made while backups are written
	// unencrypted, without the acknowledgement (SC-3). Handlers answer 422
	// `acknowledgement_required`.
	ErrSSHCACustody = fmt.Errorf("%w: backups are not encrypted: a backup and the KEK together would sign as the agency on every host that trusts its CA; acknowledge that to create a built-in CA", ErrValidation)
)

// SSHCA is one CA key an agency's hosts may trust (agency_ssh_cas). The
// private key is never part of it.
type SSHCA struct {
	ID            string `json:"id"`
	AgencyID      string `json:"agencyId"`
	Issuer        string `json:"issuer"`
	State         string `json:"state"`
	Algorithm     string `json:"algorithm"`
	PublicKey     string `json:"publicKey"`
	Fingerprint   string `json:"fingerprint"`
	HasPrivateKey bool   `json:"-"`
	CreatedBy     string `json:"createdBy"`
	CreatedAt     string `json:"createdAt"`
	RetiredBy     string `json:"retiredBy,omitempty"`
	RetiredAt     string `json:"retiredAt,omitempty"`
	KeyWipedAt    string `json:"keyWipedAt,omitempty"`
}

// SSHIssuerSlot is one of an agency's issuer rows (agency_ssh_issuers).
type SSHIssuerSlot struct {
	AgencyID       string            `json:"agencyId"`
	Slot           string            `json:"slot"`
	Issuer         string            `json:"issuer"`
	CAID           string            `json:"caId"`
	Settings       map[string]string `json:"settings"`
	MaxValidity    time.Duration     `json:"-"` // the active row's; 0 on next
	CreatedBy      string            `json:"createdBy"`
	CreatedAt      string            `json:"createdAt"`
	LastModifiedBy string            `json:"lastModifiedBy"`
	LastModifiedAt string            `json:"lastModifiedAt"`
}

const sshCAColumns = `id, agency_id, issuer, state, algorithm, public_key, fingerprint, ciphertext IS NOT NULL,
	created_by, created_at, COALESCE(retired_by, ''), COALESCE(retired_at, ''), COALESCE(key_wiped_at, '')`

func scanSSHCA(s interface{ Scan(...any) error }) (SSHCA, error) {
	var c SSHCA
	err := s.Scan(&c.ID, &c.AgencyID, &c.Issuer, &c.State, &c.Algorithm, &c.PublicKey, &c.Fingerprint, &c.HasPrivateKey,
		&c.CreatedBy, &c.CreatedAt, &c.RetiredBy, &c.RetiredAt, &c.KeyWipedAt)
	return c, err
}

// ListAgencySSHCAs lists an agency's CA keys: active, then next, then the
// retired ones newest first.
func ListAgencySSHCAs(ctx context.Context, database *sql.DB, agency string) ([]SSHCA, error) {
	rows, err := database.QueryContext(ctx, `SELECT `+sshCAColumns+` FROM agency_ssh_cas WHERE agency_id = ?
		ORDER BY CASE state WHEN 'active' THEN 0 WHEN 'next' THEN 1 ELSE 2 END, created_at DESC, id`, agency)
	if err != nil {
		return nil, fmt.Errorf("list SSH CAs: %w", err)
	}
	defer rows.Close()
	out := []SSHCA{}
	for rows.Next() {
		c, err := scanSSHCA(rows)
		if err != nil {
			return nil, fmt.Errorf("list SSH CAs: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func scanSSHIssuerSlot(s interface{ Scan(...any) error }) (SSHIssuerSlot, error) {
	var (
		sl      SSHIssuerSlot
		setJSON string
		maxSecs sql.NullInt64
	)
	if err := s.Scan(&sl.AgencyID, &sl.Slot, &sl.Issuer, &sl.CAID, &setJSON, &maxSecs,
		&sl.CreatedBy, &sl.CreatedAt, &sl.LastModifiedBy, &sl.LastModifiedAt); err != nil {
		return sl, err
	}
	sl.Settings = map[string]string{}
	if setJSON != "" {
		if err := json.Unmarshal([]byte(setJSON), &sl.Settings); err != nil {
			return sl, fmt.Errorf("read the %s issuer's settings: %w", sl.Slot, err)
		}
	}
	if maxSecs.Valid {
		sl.MaxValidity = time.Duration(maxSecs.Int64) * time.Second
	}
	return sl, nil
}

const sshIssuerColumns = `agency_id, slot, issuer, ca_id, settings_json, max_validity_seconds,
	created_by, created_at, last_modified_by, last_modified_at`

// ListAgencySSHIssuers lists an agency's issuer rows, active first.
func ListAgencySSHIssuers(ctx context.Context, database *sql.DB, agency string) ([]SSHIssuerSlot, error) {
	rows, err := database.QueryContext(ctx, `SELECT `+sshIssuerColumns+` FROM agency_ssh_issuers WHERE agency_id = ?
		ORDER BY CASE slot WHEN 'active' THEN 0 ELSE 1 END`, agency)
	if err != nil {
		return nil, fmt.Errorf("list SSH issuers: %w", err)
	}
	defer rows.Close()
	out := []SSHIssuerSlot{}
	for rows.Next() {
		sl, err := scanSSHIssuerSlot(rows)
		if err != nil {
			return nil, fmt.Errorf("list SSH issuers: %w", err)
		}
		out = append(out, sl)
	}
	return out, rows.Err()
}

// BuiltinSSHCAInput is a request for a built-in CA in one of an agency's slots.
type BuiltinSSHCAInput struct {
	Slot      string
	Algorithm string // builtin.Algorithms; "" is builtin.Default
	// AcknowledgeCustody is the confirmation SC-3 asks for while backups are
	// written unencrypted. It is not a refusal: an agency starts with no
	// setup (O6).
	AcknowledgeCustody bool
}

// CreateBuiltinSSHCA makes a CA key pair for agency, seals its private key in
// a new agency_ssh_cas row bound to that row, and names it in the slot's
// issuer row, in one transaction (SC-2, SC-3). The active slot is created
// with the default maximum validity (question 238). A next slot needs an
// active one. The private key leaves this function only sealed.
func CreateBuiltinSSHCA(ctx context.Context, database *sql.DB, cfg *config.Config, agency string, in BuiltinSSHCAInput, actor string) (*SSHCA, error) {
	if agency == "" || agency == agencyid.Global {
		return nil, fmt.Errorf("%w: the administration has no SSH CA; each agency has its own", ErrValidation)
	}
	if in.Slot != sshca.SlotActive && in.Slot != sshca.SlotNext {
		return nil, fmt.Errorf("%w: slot %q", ErrValidation, in.Slot)
	}
	alg := in.Algorithm
	if alg == "" {
		alg = builtin.Default
	}
	if !slices.Contains(builtin.Algorithms, alg) {
		return nil, fmt.Errorf("%w: algorithm %q (one of %s)", ErrValidation, alg, strings.Join(builtin.Algorithms, ", "))
	}
	var n int
	if err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM agencies WHERE id = ?`, agency).Scan(&n); err != nil {
		return nil, fmt.Errorf("create SSH CA: %w", err)
	}
	if n == 0 {
		return nil, fmt.Errorf("%w: unknown agency %q", ErrValidation, agency)
	}
	if !in.AcknowledgeCustody {
		recipients, err := BackupRecipients(ctx, database)
		if err != nil {
			return nil, fmt.Errorf("create SSH CA: %w", err)
		}
		if len(recipients) == 0 {
			return nil, ErrSSHCACustody
		}
	}
	// Refused before the key is made: an RSA key takes a while.
	if err := sshSlotFree(ctx, database, agency, in.Slot); err != nil {
		return nil, err
	}
	if err := requireSSHCertificatesForFirstIssuer(ctx, database, agency, in.Slot); err != nil {
		return nil, err
	}

	der, pub, err := builtin.Generate(alg)
	if err != nil {
		return nil, fmt.Errorf("create SSH CA: %w", err)
	}
	id := db.NewID()
	sealed, err := secrets.NewSealer(cfg).Seal(secrets.RowBinding(sshCATable, id), der)
	clear(der)
	if err != nil {
		return nil, fmt.Errorf("seal the CA's private key (is a KEK configured?): %w", err)
	}
	algorithm, err := sshca.AlgorithmOf(pub)
	if err != nil {
		return nil, err
	}
	publicKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
	fingerprint := ssh.FingerprintSHA256(pub)
	now := timetext.Now()

	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("create SSH CA: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := sshSlotFree(ctx, tx, agency, in.Slot); err != nil {
		return nil, err
	}
	if err := requireSSHCertificatesForFirstIssuer(ctx, tx, agency, in.Slot); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO agency_ssh_cas (id, agency_id, issuer, state, algorithm, public_key, fingerprint,
		                            ciphertext, nonce, wrapped_dek, kek_version, seal_format, created_by, created_at)
		VALUES (?, ?, 'builtin', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, agency, in.Slot, algorithm, publicKey, fingerprint,
		sealed.Ciphertext, sealed.Nonce, sealed.WrappedDEK, sealed.KEKVersion, sealed.Format, actor, now); err != nil {
		return nil, fmt.Errorf("create SSH CA: %w", err)
	}
	var maxSecs any
	if in.Slot == sshca.SlotActive {
		if maxSecs, err = takeFirstActiveMaxValidity(ctx, tx, agency); err != nil {
			return nil, fmt.Errorf("create SSH CA: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO agency_ssh_issuers (agency_id, slot, issuer, ca_id, settings_json, max_validity_seconds,
		                                created_by, created_at, last_modified_by, last_modified_at)
		VALUES (?, ?, 'builtin', ?, '{}', ?, ?, ?, ?, ?)`,
		agency, in.Slot, id, maxSecs, actor, now, actor, now); err != nil {
		return nil, fmt.Errorf("create SSH CA: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("create SSH CA: %w", err)
	}
	forgetSSHIssuerFailure(agency, in.Slot)
	detail := fmt.Sprintf("slot=%s algorithm=%s fingerprint=%s", in.Slot, algorithm, fingerprint)
	if in.AcknowledgeCustody {
		detail += " custody=acknowledged"
	}
	audit(ctx, database, agency, actor, "Settings", "ssh-ca-created", "SSH certificates", detail)
	return getSSHCA(ctx, database, id)
}

// sshSlotFree refuses a slot that has an issuer, and a next slot with no
// active one beside it.
func sshSlotFree(ctx context.Context, q rowQuerier, agency, slot string) error {
	var active, inSlot int
	if err := q.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(slot = 'active'), 0), COALESCE(SUM(slot = ?), 0)
		  FROM agency_ssh_issuers WHERE agency_id = ?`, slot, agency).Scan(&active, &inSlot); err != nil {
		return fmt.Errorf("read SSH issuers: %w", err)
	}
	if inSlot > 0 {
		return fmt.Errorf("%w (%s)", ErrSSHIssuerSlotTaken, slot)
	}
	if slot == sshca.SlotNext && active == 0 {
		return fmt.Errorf("%w: a next issuer needs an active one", ErrValidation)
	}
	return nil
}

func getSSHCA(ctx context.Context, database *sql.DB, id string) (*SSHCA, error) {
	c, err := scanSSHCA(database.QueryRowContext(ctx, `SELECT `+sshCAColumns+` FROM agency_ssh_cas WHERE id = ?`, id))
	if err != nil {
		return nil, fmt.Errorf("read SSH CA: %w", err)
	}
	return &c, nil
}

// sshIssuerFor builds the issuer in an agency's slot. Unexported on purpose:
// an issuer's Sign is unchecked, and IssueSSHCertificate (which checks it)
// and Test signing (which checks it too) are its only callers. It answers
// ErrNoSSHIssuer when the slot is empty; otherwise it always returns an
// issuer, and one that cannot be built (its row unreadable, its CA's key not
// opening, its kind not known to this build) is a failing issuer, never
// another agency's or the built-in CA in its place (SC-7).
func sshIssuerFor(ctx context.Context, database *sql.DB, cfg *config.Config, agency, slot string) (sshca.Issuer, *SSHIssuerSlot, error) {
	sl, err := scanSSHIssuerSlot(database.QueryRowContext(ctx,
		`SELECT `+sshIssuerColumns+` FROM agency_ssh_issuers WHERE agency_id = ? AND slot = ?`, agency, slot))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNoSSHIssuer
	}
	if err != nil {
		return sshca.Failing("", fmt.Errorf("%w: its issuer row: %w", errSSHIssuerRead, err)), nil, nil
	}
	iss, err := buildSSHIssuer(ctx, database, cfg, sl)
	if err != nil {
		return sshca.Failing(sl.Issuer, err), &sl, nil
	}
	return iss, &sl, nil
}

func buildSSHIssuer(ctx context.Context, database *sql.DB, cfg *config.Config, sl SSHIssuerSlot) (sshca.Issuer, error) {
	kind, err := sshca.Lookup(sl.Issuer)
	if err != nil {
		return nil, err
	}
	var (
		pubText         string
		ct, nonce, wrap []byte
		kekVer, format  sql.NullInt64
	)
	if err := database.QueryRowContext(ctx, `
		SELECT public_key, ciphertext, nonce, wrapped_dek, kek_version, seal_format
		  FROM agency_ssh_cas WHERE id = ? AND agency_id = ?`, sl.CAID, sl.AgencyID).
		Scan(&pubText, &ct, &nonce, &wrap, &kekVer, &format); err != nil {
		return nil, fmt.Errorf("%w: its CA: %w", errSSHIssuerRead, err)
	}
	ca, err := parseSSHCAKey(pubText)
	if err != nil {
		return nil, err
	}
	c := sshca.Config{Agency: sl.AgencyID, Slot: sl.Slot, Settings: sl.Settings, CA: ca, SerialTaken: sshSerialTaken(database)}
	if sl.Issuer == sshca.KindBuiltin {
		if ct == nil {
			return nil, errors.New("its CA's private key is gone")
		}
		der, err := secrets.NewSealer(cfg).Open(secrets.RowBinding(sshCATable, sl.CAID), int(format.Int64), ct, nonce, wrap, int(kekVer.Int64))
		if err != nil {
			return nil, fmt.Errorf("its CA's private key cannot be opened: %w", err)
		}
		priv, err := builtin.ParsePrivate(der)
		clear(der)
		if err != nil {
			return nil, err
		}
		c.Private = priv
	}
	if sl.Issuer == sshca.KindHashicorp {
		// The agency's OWN connection, never the installation's (O7): an
		// agency without one gets a failing issuer, not another CA (SC-7).
		store, err := ownHashicorpClient(ctx, database, cfg, sl.AgencyID)
		if err != nil {
			return nil, err
		}
		c.Store = store
	}
	return kind.New(c)
}

// IssueSSHCertificate is the one way a certificate is signed (2.5.8): the
// agency's issuer in slot signs r, and what it returns is checked against r
// and the CA the slot records (SC-6) before anyone sees it. A failure that is
// the issuer's, not the request's, raises agency_ssh_issuer_failing (SC-7);
// a signature that passes clears it. r.ValidBefore is capped by the agency's
// maximum validity; the certificate returned says what was signed, and its
// ledger row (SC-11, f says what it is for) is written before it is returned.
func IssueSSHCertificate(ctx context.Context, database *sql.DB, cfg *config.Config, agency, slot string, r sshca.Request, f SSHIssuanceFor) (sshca.Certificate, *SSHIssuerSlot, error) {
	now := time.Now()
	if err := r.Validate(now); err != nil {
		return sshca.Certificate{}, nil, err
	}
	// Before anything is signed: a certificate that could not be recorded
	// would be signed and thrown away (the review of SC3a, finding 7).
	if !validIssuancePurpose(f.Purpose) {
		return sshca.Certificate{}, nil, fmt.Errorf("%w: purpose %q", sshca.ErrInvalidRequest, f.Purpose)
	}
	// Off, nothing is signed ("Answers" row 28): not the issuer's failure,
	// so no notice is raised.
	on, err := SSHCertificatesEnabled(ctx, database)
	if err != nil {
		return sshca.Certificate{}, nil, fmt.Errorf("%w: %w: %w", sshca.ErrIssuerUnusable, errSSHIssuerRead, err)
	}
	if !on {
		return sshca.Certificate{}, nil, ErrSSHCertificatesOff
	}
	iss, sl, err := sshIssuerFor(ctx, database, cfg, agency, slot)
	if err != nil {
		return sshca.Certificate{}, nil, err
	}
	// Capped by the agency's maximum validity, the active row's for both
	// slots (SC-2, SC-10, question 238): no caller signs past it.
	maxValidity, err := agencySSHMaxValidity(ctx, database, agency)
	if err != nil {
		return sshca.Certificate{}, sl, fmt.Errorf("%w: %w: %w", sshca.ErrIssuerUnusable, errSSHIssuerRead, err)
	}
	if limit := now.Add(maxValidity); r.ValidBefore.After(limit) {
		r.ValidBefore = limit
	}
	// Only the issuer's own failures are remembered for the notice: not a
	// bad request, not a read of Cronomicon's database, not a caller that
	// went away (the review of 2026-12-07, finding 1).
	fail := func(err error) (sshca.Certificate, *SSHIssuerSlot, error) {
		if !errors.Is(err, sshca.ErrInvalidRequest) && !errors.Is(err, errSSHIssuerRead) && ctx.Err() == nil {
			rememberSSHIssuerFailure(agency, slot, err)
		}
		return sshca.Certificate{}, sl, err
	}
	// Judged against the CA the slot RECORDS, never the one the issuer
	// reports: a store's CA can be replaced under Cronomicon (SC-6). Read
	// before the signature, so the per-run key's type is held to the CA that
	// signs (SC-13): a caller that read the type, then a promote, would get
	// a certificate its hosts refuse (the review of SC3e, finding 5).
	recorded, err := recordedSSHCA(ctx, database, sl)
	if err != nil {
		return fail(fmt.Errorf("%w: %w", sshca.ErrIssuerUnusable, err))
	}
	alg, err := sshca.AlgorithmOf(recorded)
	if err != nil {
		return fail(fmt.Errorf("%w: %w", sshca.ErrIssuerUnusable, err))
	}
	wanted, err := sshca.PerRunKeyType(alg)
	if err != nil {
		return fail(fmt.Errorf("%w: %w", sshca.ErrIssuerUnusable, err))
	}
	if sshca.KeyTypeOf(r.PublicKey) != wanted {
		// Its own error, so a caller answers wrong_key_type with the type and
		// the agent makes a key of it (the review of 2.5.8, item 8): the
		// slot's CA changed between the caller's check and this one.
		return sshca.Certificate{}, sl, &ErrWrongSSHKeyType{Wanted: wanted}
	}
	cert, err := iss.Sign(ctx, r)
	if err != nil {
		return fail(err)
	}
	if err := sshca.Check(r, recorded, cert.Cert, time.Now()); err != nil {
		// A store sets the validity window from its own clock: a run's log and
		// the notice name the clock, as Test signing does (2026-12-15).
		return fail(withStoreClockAdvice(sl.Issuer, err))
	}
	forgetSSHIssuerFailure(agency, slot)
	// Recorded before it is handed out: a certificate the ledger does not
	// hold is not given to anyone (SC-11).
	if err := recordSSHIssuance(ctx, database, sl, recorded, cert, f); err != nil {
		return sshca.Certificate{}, sl, err
	}
	// Judged again now that it is recorded (the review of 2.5.8, item 4): an
	// emergency retirement that committed while the issuer signed stamped
	// the certificates the ledger held then, and this one was not among them;
	// certificates turned off meanwhile stop signing. Either way it is
	// stamped revoked, not handed out. A routine switch of the slot is not a
	// reason: the CA it signed with stays trusted until its key is wiped.
	if testHookAfterSSHSignatureRecorded != nil {
		testHookAfterSSHSignatureRecorded()
	}
	if err := sshIssuanceStillGood(ctx, database, sl, cert); err != nil {
		if rerr := RevokeSSHIssuance(context.WithoutCancel(ctx), database, cert.Cert.KeyId, cert.Cert.Serial,
			SSHNotHandedOut+"("+err.Error()+")"); rerr != nil {
			return sshca.Certificate{}, sl, fmt.Errorf("%w (and it could not be stamped revoked: %w)", err, rerr)
		}
		return sshca.Certificate{}, sl, err
	}
	return cert, sl, nil
}

// testHookAfterSSHSignatureRecorded runs between a certificate's ledger row
// and the re-check after it: what a test commits there happens "while the
// issuer signed".
var testHookAfterSSHSignatureRecorded func()

// SSHNotHandedOut begins the revoked_by of a certificate that was signed and
// recorded and then not handed out: a ledger reader does not count it as a
// run's earlier certificate (runner.runHadCertificate).
const SSHNotHandedOut = "system: not handed out "

// ErrWrongSSHKeyType: the per-run key is not of the type the slot's CA
// signs (SC-13): 422 wrong_key_type, naming Wanted.
type ErrWrongSSHKeyType struct{ Wanted string }

func (e *ErrWrongSSHKeyType) Error() string {
	return "the agency's CA signs " + e.Wanted + " per-run keys; make a key of that type and ask again"
}

// Is makes it an invalid request for a caller that does not ask for it by
// type: the request, not the issuer, is at fault.
func (e *ErrWrongSSHKeyType) Is(target error) bool { return target == sshca.ErrInvalidRequest }

// ErrSSHCARetiredDuringSigning: 409 ssh_ca_retired. The CA that signed was
// retired in an emergency (its key wiped) while the issuer signed.
var ErrSSHCARetiredDuringSigning = errors.New("the agency's CA was retired in an emergency while it was signed: the certificate is revoked and not handed out")

// ErrSSHIssuanceRevokedMeanwhile: the certificate's own ledger row was
// revoked by another stamp while it was signed (a grant removed, a runner
// deregistered). The caller says which, from its own re-check.
var ErrSSHIssuanceRevokedMeanwhile = errors.New("the certificate was revoked while it was signed (a grant removed, or the runner deregistered): it is not handed out")

// sshIssuanceStillGood re-reads, after the signature, what an emergency
// retirement or the installation's switch changes: certificates are on, the
// CA's key is not wiped, and the certificate's own ledger row is not revoked.
// A read error fails closed.
func sshIssuanceStillGood(ctx context.Context, database *sql.DB, sl *SSHIssuerSlot, cert sshca.Certificate) error {
	on, err := SSHCertificatesEnabled(ctx, database)
	if err != nil {
		return fmt.Errorf("%w: %w", errSSHIssuerRead, err)
	}
	if !on {
		return ErrSSHCertificatesOff
	}
	var caLive, rowRevoked int
	if err := database.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM agency_ssh_cas WHERE id = ? AND agency_id = ? AND key_wiped_at IS NULL),
		       EXISTS (SELECT 1 FROM ssh_cert_issuances WHERE key_id = ? AND serial = ? AND revoked_at IS NOT NULL)`,
		sl.CAID, sl.AgencyID, cert.Cert.KeyId, strconv.FormatUint(cert.Cert.Serial, 10)).Scan(&caLive, &rowRevoked); err != nil {
		return fmt.Errorf("%w: %w", errSSHIssuerRead, err)
	}
	if caLive != 1 {
		return ErrSSHCARetiredDuringSigning
	}
	if rowRevoked == 1 {
		return ErrSSHIssuanceRevokedMeanwhile
	}
	return nil
}

// AgencySSHMaxValidity is agencySSHMaxValidity for the routes.
func AgencySSHMaxValidity(ctx context.Context, database *sql.DB, agency string) (time.Duration, error) {
	return agencySSHMaxValidity(ctx, database, agency)
}

// agencySSHMaxValidity is the agency's maximum validity, kept on its active
// issuer row (SC-2).
func agencySSHMaxValidity(ctx context.Context, database *sql.DB, agency string) (time.Duration, error) {
	var secs int64
	if err := database.QueryRowContext(ctx, `SELECT max_validity_seconds FROM agency_ssh_issuers
		WHERE agency_id = ? AND slot = 'active'`, agency).Scan(&secs); err != nil {
		return 0, fmt.Errorf("the agency's maximum validity cannot be read: %w", err)
	}
	return time.Duration(secs) * time.Second, nil
}

// recordedSSHCA is the CA public key a slot names (agency_ssh_cas).
func recordedSSHCA(ctx context.Context, database *sql.DB, sl *SSHIssuerSlot) (ssh.PublicKey, error) {
	if sl == nil {
		return nil, fmt.Errorf("%w: the slot", errSSHIssuerRead)
	}
	var pubText string
	if err := database.QueryRowContext(ctx, `SELECT public_key FROM agency_ssh_cas WHERE id = ? AND agency_id = ?`,
		sl.CAID, sl.AgencyID).Scan(&pubText); err != nil {
		return nil, fmt.Errorf("%w: its CA: %w", errSSHIssuerRead, err)
	}
	return parseSSHCAKey(pubText)
}

func parseSSHCAKey(text string) (ssh.PublicKey, error) {
	ca, _, _, _, err := ssh.ParseAuthorizedKey([]byte(text))
	if err != nil {
		return nil, fmt.Errorf("its CA's public key cannot be read: %w", err)
	}
	return ca, nil
}

// The last failure of each agency's slot, until it signs again. In memory,
// as the secret stores' read failures are: a restart forgets it, and the
// next signature that fails says it again.
var (
	sshIssuerFailuresMu sync.Mutex
	sshIssuerFailures   = map[[2]string]string{}
)

func rememberSSHIssuerFailure(agency, slot string, err error) {
	sshIssuerFailuresMu.Lock()
	defer sshIssuerFailuresMu.Unlock()
	sshIssuerFailures[[2]string{agency, slot}] = err.Error()
}

func forgetSSHIssuerFailure(agency, slot string) {
	sshIssuerFailuresMu.Lock()
	defer sshIssuerFailuresMu.Unlock()
	delete(sshIssuerFailures, [2]string{agency, slot})
}

// CheckSSHIssuers reconciles agency_ssh_issuer_failing from the failures
// remembered since each slot last signed, for slots that still exist.
func CheckSSHIssuers(ctx context.Context, database *sql.DB) error {
	sshIssuerFailuresMu.Lock()
	failed := make(map[[2]string]string, len(sshIssuerFailures))
	for k, v := range sshIssuerFailures {
		failed[k] = v
	}
	sshIssuerFailuresMu.Unlock()

	var found []notices.Finding
	if len(failed) > 0 {
		rows, err := database.QueryContext(ctx, `
			SELECT i.agency_id, i.slot, i.issuer, COALESCE(a.name, i.agency_id)
			  FROM agency_ssh_issuers i LEFT JOIN agencies a ON a.id = i.agency_id
			 ORDER BY i.agency_id, i.slot`)
		if err != nil {
			return err
		}
		type slotRow struct{ agency, slot, issuer, name string }
		var slots []slotRow
		for rows.Next() {
			var s slotRow
			if err := rows.Scan(&s.agency, &s.slot, &s.issuer, &s.name); err != nil {
				rows.Close()
				return err
			}
			slots = append(slots, s)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, s := range slots {
			why, ok := failed[[2]string{s.agency, s.slot}]
			if !ok {
				continue
			}
			label := s.issuer
			if k, err := sshca.Lookup(s.issuer); err == nil {
				label = k.Label()
			}
			found = append(found, notices.Finding{
				AgencyID: s.agency,
				Subject:  s.agency + ":" + s.slot,
				Detail: fmt.Sprintf("%s's SSH certificate issuer (%s, the %s slot) could not sign: %s. Runs that need a "+
					"certificate from it fail until it signs again; they never fall back to another CA.",
					s.name, label, s.slot, why),
			})
		}
	}
	return notices.Reconcile(ctx, database, KindAgencySSHIssuerFailing, found)
}

// SSHPerRunKeyType is the type of per-run key the agency's CA in slot signs
// (SC-13): read from the CA the slot RECORDS, as SC-6 judges a certificate.
// ErrNoSSHIssuer when the slot is empty.
func SSHPerRunKeyType(ctx context.Context, database *sql.DB, agency, slot string) (string, error) {
	_, keyType, err := SSHSlotCA(ctx, database, agency, slot)
	return keyType, err
}

// SSHSlotCA is the fingerprint of the CA an agency's slot records, and the
// per-run key type it signs (SC-13, SC-14: a connection test records the one
// and hands the other). ErrNoSSHIssuer when the slot is empty.
func SSHSlotCA(ctx context.Context, database *sql.DB, agency, slot string) (fingerprint, keyType string, err error) {
	sl, err := scanSSHIssuerSlot(database.QueryRowContext(ctx,
		`SELECT `+sshIssuerColumns+` FROM agency_ssh_issuers WHERE agency_id = ? AND slot = ?`, agency, slot))
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrNoSSHIssuer
	}
	if err != nil {
		return "", "", err
	}
	ca, err := recordedSSHCA(ctx, database, &sl)
	if err != nil {
		return "", "", err
	}
	alg, err := sshca.AlgorithmOf(ca)
	if err != nil {
		return "", "", err
	}
	keyType, err = sshca.PerRunKeyType(alg)
	if err != nil {
		return "", "", err
	}
	return ssh.FingerprintSHA256(ca), keyType, nil
}

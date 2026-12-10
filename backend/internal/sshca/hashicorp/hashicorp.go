// Package hashicorp is the Vault / OpenBao issuer (2.5.8 SC-5): an agency's
// own HashiCorp connection signs through the store's SSH secrets engine, one
// mount and role per slot (the next CA always a second mount, SC-2, SC-5).
// The agency's connection must be its own and of provider hashicorp (O7, O8);
// Cronomicon never creates, rotates or deletes a CA in the store, and reads
// each CA's public key from where it is told.
package hashicorp

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/secrets"
	"github.com/ResetSmith/cronomicon/internal/sshca"
)

// The issuer's settings (agency_ssh_issuers.settings_json).
const (
	SettingMount = "mount"
	SettingRole  = "role"
)

// clockMargin is taken off the lifetime asked of the store: the store sets
// the end from its own clock, and an end later than asked is refused (SC-6).
// A store whose clock is further ahead than this fails Test signing, in words.
const clockMargin = 30 * time.Second

type kind struct{}

func init() { sshca.Register(kind{}) }

func (kind) ID() string    { return sshca.KindHashicorp }
func (kind) Label() string { return "Vault / OpenBao" }

// Validate refuses settings that are not exactly a mount and a role.
func (kind) Validate(settings map[string]string) error {
	for k := range settings {
		if k != SettingMount && k != SettingRole {
			return fmt.Errorf("the Vault / OpenBao issuer has no setting %q", k)
		}
	}
	if err := secrets.ValidSSHMount(settings[SettingMount]); err != nil {
		return err
	}
	return secrets.ValidSSHRole(settings[SettingRole])
}

func (k kind) New(c sshca.Config) (sshca.Issuer, error) {
	if err := k.Validate(c.Settings); err != nil {
		return nil, err
	}
	signer, ok := c.Store.(secrets.SSHSigner)
	if !ok || signer == nil {
		return nil, errors.New("the agency's secret store cannot sign SSH certificates")
	}
	if c.CA == nil {
		return nil, errors.New("no CA is recorded for the slot: run Test signing")
	}
	return &issuer{store: signer, mount: c.Settings[SettingMount], role: c.Settings[SettingRole], now: time.Now}, nil
}

type issuer struct {
	store       secrets.SSHSigner
	mount, role string
	now         func() time.Time
}

func (*issuer) Kind() string { return sshca.KindHashicorp }

// PublicKeys reads the mount's CA as the store publishes it now. What a
// certificate is judged against is the CA the slot RECORDS (SC-6), not this.
func (i *issuer) PublicKeys(ctx context.Context) ([]ssh.PublicKey, error) {
	text, err := i.store.SSHCAPublicKey(ctx, i.mount)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", sshca.ErrIssuerUnusable, err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(text))
	if err != nil {
		return nil, fmt.Errorf("%w: the public key at %s is not an SSH key: %w", sshca.ErrIssuerUnusable, i.mount, err)
	}
	return []ssh.PublicKey{pub}, nil
}

// Sign asks the store for a lifetime ending at r.ValidBefore (less the clock
// margin), the principals and key id asked, and exactly the extensions and
// critical options asked. The answer is parsed and its serial held to the
// certificate's; the caller then judges it with sshca.Check.
func (i *issuer) Sign(ctx context.Context, r sshca.Request) (sshca.Certificate, error) {
	now := i.now()
	if err := r.Validate(now); err != nil {
		return sshca.Certificate{}, err
	}
	ttl := r.ValidBefore.Sub(now) - clockMargin
	ttl = ttl.Truncate(time.Second)
	if ttl < time.Second {
		return sshca.Certificate{}, fmt.Errorf("%w: the validity asked is shorter than the store's clock margin (%s)", sshca.ErrInvalidRequest, clockMargin)
	}
	ext := map[string]string{}
	for _, e := range r.Extensions {
		ext[e] = ""
	}
	resp, err := i.store.SignSSH(ctx, i.mount, i.role, secrets.SSHSignRequest{
		PublicKey:       strings.TrimSpace(string(ssh.MarshalAuthorizedKey(r.PublicKey))),
		TTL:             ttl,
		ValidPrincipals: r.Principals,
		KeyID:           r.KeyID,
		Extensions:      ext,
		CriticalOptions: r.CriticalOptions,
	})
	if err != nil {
		return sshca.Certificate{}, fmt.Errorf("%w: %w", sshca.ErrIssuerUnusable, err)
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(resp.SignedKey))
	if err != nil {
		return sshca.Certificate{}, fmt.Errorf("%w: the store's answer is not a certificate: %v", sshca.ErrIssued, err)
	}
	cert, ok := key.(*ssh.Certificate)
	if !ok {
		return sshca.Certificate{}, fmt.Errorf("%w: the store answered a plain key, not a certificate", sshca.ErrIssued)
	}
	serial, err := ParseSerial(resp.SerialNumber)
	if err != nil {
		return sshca.Certificate{}, fmt.Errorf("%w: %v", sshca.ErrIssued, err)
	}
	if serial != cert.Serial {
		return sshca.Certificate{}, fmt.Errorf("%w: the store said serial %s, the certificate carries %d", sshca.ErrIssued, resp.SerialNumber, cert.Serial)
	}
	return sshca.Certificate{Cert: cert, StoreSerial: resp.SerialNumber}, nil
}

// serialRE is a serial as a store writes it: plain hexadecimal digits, or
// pairs of them separated by ':' or '-'.
var serialRE = regexp.MustCompile(`^(?:[0-9A-Fa-f]{1,16}|[0-9A-Fa-f]{2}(?:[:-][0-9A-Fa-f]{2}){0,7})$`)

// ParseSerial reads a serial as a store writes it: hexadecimal, any number of
// digits up to 16, with or without ':' or '-' between pairs, read as an
// unsigned 64-bit number (never as text, never signed: SC-6).
func ParseSerial(s string) (uint64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("the store gave no serial")
	}
	if !serialRE.MatchString(s) {
		return 0, fmt.Errorf("the store's serial %q is not a 64-bit hexadecimal number", s)
	}
	clean := strings.NewReplacer(":", "", "-", "").Replace(s)
	n, err := strconv.ParseUint(clean, 16, 64)
	if err != nil {
		return 0, fmt.Errorf("the store's serial %q is not a 64-bit hexadecimal number", s)
	}
	return n, nil
}

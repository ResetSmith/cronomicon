// Package sshca is the one place a kind of SSH certificate issuer is
// described (2.5.8 SC-1), modelled on secretstore. An issuer holds a CA and
// signs a run's public key with it: Cronomicon's own built-in CA (sshca/builtin)
// or an agency's own Vault / OpenBao (SC2). Each agency picks its issuer (O6);
// there is no installation CA.
//
// A Kind is one kind of issuer and is registered; an Issuer is one agency's
// slot (active or next, SC-2) built from its stored row. The run flow, the
// ledger, the connection test and revocation are shared and ask only the
// Issuer interface. Whatever an issuer returns is checked by Check before it
// is used (SC-6): an issuer is trusted to sign, never to decide what it signed.
package sshca

import (
	"context"
	"crypto"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// The kinds of issuer this release has (SC-1). Stored in agency_ssh_issuers.issuer
// and agency_ssh_cas.issuer.
const (
	KindBuiltin   = "builtin"
	KindHashicorp = "hashicorp"
)

// The slots of an agency's issuer rows (SC-2).
const (
	SlotActive = "active"
	SlotNext   = "next"
)

var (
	// ErrInvalidRequest refuses a request no issuer may be asked to sign.
	ErrInvalidRequest = errors.New("invalid certificate request")
	// ErrIssued is matched by every refusal of what an issuer returned
	// (SC-6): the certificate is discarded and the run fails.
	ErrIssued = errors.New("the issuer returned a certificate wider than was asked")
	// The three refusals of a certificate's validity window, each matched
	// beside ErrIssued. A store's clock out of step with Cronomicon's is
	// what makes them (the store sets the window from its own clock), so the
	// caller can say so (found by real runs on the RHEL 8 VM, 2026-12-15,
	// where a run's log read as a role's policy).
	ErrEndsAfterAsked = errors.New("it is valid until after the end asked")
	ErrStartsTooEarly = fmt.Errorf("it is valid from more than %s ago", StartTolerance)
	ErrStartsLater    = errors.New("it is not valid yet")
	// ErrIssuerUnusable is matched by a signature that failed because the
	// issuer cannot sign at all (its CA cannot be opened, its store refused).
	ErrIssuerUnusable = errors.New("the agency's SSH certificate issuer cannot sign")
	// ErrUnsupportedCA refuses a CA key of a type SC-4 and SC-6 do not accept.
	ErrUnsupportedCA = errors.New("unsupported SSH CA key")
	// ErrUnknownKind is returned by Lookup for an id no kind registered.
	ErrUnknownKind = errors.New("unknown SSH certificate issuer")
)

// The extensions and critical options Cronomicon ever asks for (SC-10):
// permit-pty for an Ansible run, nothing for a shell run, never forwarding
// or anything else; source-address from the runner's own list (SC-25).
const (
	ExtPermitPTY       = "permit-pty"
	OptSourceAddress   = "source-address"
	StartTolerance     = 5 * time.Minute // SC-6: how far back a certificate's start may be
	BuiltinBackdate    = time.Minute     // SC-10: the built-in issuer's start is a minute ago
	MinRSABits         = 3072            // SC-4, SC-6
	DefaultMaxValidity = time.Hour       // question 238
)

// StartAheadTolerance is how far after the server's clock a certificate's
// start may be: the store's whole seconds against the server's (found on
// review, 2026-12-14). A store whose clock is ahead by more than its role's
// not_before_duration stamps a start still to come, which a host on the right
// time refuses, so such a certificate is of no use to the run that asked.
const StartAheadTolerance = time.Second

var askableExtensions = []string{ExtPermitPTY}
var askableCriticalOptions = []string{OptSourceAddress}

// Request is what an issuer is asked to sign. It carries the end of the
// validity only: the start is the issuer's (the built-in backdates a minute,
// a store's role sets it, SC-6), and a store's request carries a lifetime.
type Request struct {
	PublicKey       ssh.PublicKey
	KeyID           string
	Principals      []string
	ValidBefore     time.Time
	Extensions      []string          // names; each is asked with an empty value
	CriticalOptions map[string]string // only source-address
}

// Validate refuses a request no issuer may be asked to sign.
func (r Request) Validate(now time.Time) error {
	if r.PublicKey == nil {
		return fmt.Errorf("%w: no public key", ErrInvalidRequest)
	}
	if _, isCert := r.PublicKey.(*ssh.Certificate); isCert {
		return fmt.Errorf("%w: the public key is a certificate", ErrInvalidRequest)
	}
	if strings.TrimSpace(r.KeyID) == "" {
		// The key id is what puts the run in the target's log (question 259):
		// never sign without one.
		return fmt.Errorf("%w: no key id", ErrInvalidRequest)
	}
	if len(r.Principals) == 0 {
		// An empty principal list is the widest certificate there is (SC-6).
		return fmt.Errorf("%w: no principals", ErrInvalidRequest)
	}
	seen := map[string]bool{}
	for _, p := range r.Principals {
		// A login name: no spaces, and no comma, which a store reads as a
		// list separator (it would sign for two names, the review of
		// 2026-12-07, finding 7).
		if p == "" || strings.ContainsAny(p, ", \t\r\n") {
			return fmt.Errorf("%w: principal %q is not one login name", ErrInvalidRequest, p)
		}
		if seen[p] {
			return fmt.Errorf("%w: principal %q asked twice", ErrInvalidRequest, p)
		}
		seen[p] = true
	}
	if !r.ValidBefore.After(now) {
		return fmt.Errorf("%w: the validity ends before now", ErrInvalidRequest)
	}
	for _, e := range r.Extensions {
		if !slices.Contains(askableExtensions, e) {
			return fmt.Errorf("%w: extension %q is never asked for", ErrInvalidRequest, e)
		}
	}
	for o := range r.CriticalOptions {
		if !slices.Contains(askableCriticalOptions, o) {
			return fmt.Errorf("%w: critical option %q is never asked for", ErrInvalidRequest, o)
		}
	}
	return nil
}

// Certificate is what an issuer returned.
type Certificate struct {
	Cert *ssh.Certificate
	// StoreSerial is the serial as a store answered it (hexadecimal, SC-6),
	// "" for the built-in issuer.
	StoreSerial string
}

// AuthorizedLine is the certificate in the one-line form ssh reads
// ("ssh-ed25519-cert-v01@openssh.com AAAA…"), without a newline.
func (c Certificate) AuthorizedLine() string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(c.Cert)))
}

// Issuer is one agency's slot, built from its stored row.
type Issuer interface {
	// Kind is the issuer's kind id (KindBuiltin, KindHashicorp).
	Kind() string
	// PublicKeys are the CA keys this issuer signs with: one per slot.
	PublicKeys(ctx context.Context) ([]ssh.PublicKey, error)
	// Sign asks the issuer to certify r. What it returns is not yet checked:
	// the caller passes it to Check.
	Sign(ctx context.Context, r Request) (Certificate, error)
}

// Config is what a Kind builds an Issuer from: the slot's stored row, and
// for the built-in issuer its opened private key.
type Config struct {
	Agency   string
	Slot     string
	Settings map[string]string
	// CA is the public key of the CA the slot names (agency_ssh_cas).
	CA ssh.PublicKey
	// Private is the built-in CA's opened private key; nil for a store.
	Private crypto.Signer
	// Store is the agency's own store client, for a store issuer (SC2: a
	// secrets.SSHSigner); nil for the built-in CA.
	Store any
	// SerialTaken reports whether a serial was already issued (the issuance
	// ledger, SC-6, from SC3); nil when nothing is recorded yet.
	SerialTaken func(ctx context.Context, serial uint64) (bool, error)
}

// Kind is one kind of issuer.
type Kind interface {
	// ID is the stored value.
	ID() string
	// Label is what the screens call it.
	Label() string
	// Validate refuses settings missing what the kind needs. It never dials.
	Validate(settings map[string]string) error
	// New builds an issuer for one slot.
	New(c Config) (Issuer, error)
}

var registry = map[string]Kind{}

// Register adds a kind. It panics on a duplicate id: kinds register from
// init, and two with one id is a build mistake.
func Register(k Kind) {
	if _, dup := registry[k.ID()]; dup {
		panic(fmt.Sprintf("sshca: issuer kind %q registered twice", k.ID()))
	}
	registry[k.ID()] = k
}

// Lookup returns the kind with id.
func Lookup(id string) (Kind, error) {
	if k, ok := registry[id]; ok {
		return k, nil
	}
	return nil, fmt.Errorf("%w: %q", ErrUnknownKind, id)
}

// All returns every registered kind, ordered by id.
func All() []Kind {
	out := make([]Kind, 0, len(registry))
	for _, k := range registry {
		out = append(out, k)
	}
	slices.SortFunc(out, func(a, b Kind) int { return strings.Compare(a.ID(), b.ID()) })
	return out
}

// failing is the issuer an agency gets when its own cannot be built (SC-7):
// never another agency's, never the built-in CA in its place.
type failing struct {
	kind string
	err  error
}

// Failing returns an issuer whose every call fails with err, wrapped in
// ErrIssuerUnusable.
func Failing(kind string, err error) Issuer { return failing{kind: kind, err: err} }

func (f failing) Kind() string { return f.kind }
func (f failing) PublicKeys(context.Context) ([]ssh.PublicKey, error) {
	return nil, fmt.Errorf("%w: %w", ErrIssuerUnusable, f.err)
}
func (f failing) Sign(context.Context, Request) (Certificate, error) {
	return Certificate{}, fmt.Errorf("%w: %w", ErrIssuerUnusable, f.err)
}

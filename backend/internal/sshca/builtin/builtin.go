// Package builtin is Cronomicon's own SSH CA (2.5.8 SC-3, SC-4): a key pair
// made in the app for one agency, its private key sealed in agency_ssh_cas
// and never revealed or exported. It is the default issuer: an agency starts
// with no setup (O6).
package builtin

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/sshca"
)

// The algorithms a built-in CA is made with (SC-4): ed25519 by default,
// ECDSA P-256 for hosts in FIPS mode and old targets, RSA for a policy that
// requires it (never for old targets: RSA with SHA-2 is accepted only where
// ed25519 already is).
const (
	AlgEd25519   = sshca.AlgEd25519
	AlgECDSAP256 = sshca.AlgECDSAP256
	AlgRSA3072   = "rsa-3072"
	AlgRSA4096   = "rsa-4096"
	Default      = AlgEd25519
)

// Algorithms are the choices a built-in CA is made with, in the order the
// form offers them.
var Algorithms = []string{AlgEd25519, AlgECDSAP256, AlgRSA3072, AlgRSA4096}

// ErrUnknownAlgorithm refuses an algorithm Algorithms does not list.
var ErrUnknownAlgorithm = errors.New("unknown SSH CA algorithm")

// serialAttempts bounds the search for a serial the ledger has not seen:
// with 64 random bits a second attempt is already a curiosity.
const serialAttempts = 8

// Generate makes a CA key pair. The private key is returned in its stored
// form (PKCS #8 DER, which the caller seals and then zeroes) with the
// public key.
func Generate(alg string) (der []byte, pub ssh.PublicKey, err error) {
	var priv crypto.Signer
	switch alg {
	case AlgEd25519:
		_, k, gerr := ed25519.GenerateKey(rand.Reader)
		priv, err = k, gerr
	case AlgECDSAP256:
		priv, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case AlgRSA3072:
		priv, err = rsa.GenerateKey(rand.Reader, 3072)
	case AlgRSA4096:
		priv, err = rsa.GenerateKey(rand.Reader, 4096)
	default:
		return nil, nil, fmt.Errorf("%w: %q", ErrUnknownAlgorithm, alg)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("generate %s CA: %w", alg, err)
	}
	der, err = x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, nil, fmt.Errorf("encode %s CA: %w", alg, err)
	}
	pub, err = ssh.NewPublicKey(priv.Public())
	if err != nil {
		return nil, nil, fmt.Errorf("encode %s CA: %w", alg, err)
	}
	return der, pub, nil
}

// ParsePrivate reads a private key in its stored form.
func ParsePrivate(der []byte) (crypto.Signer, error) {
	k, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("read the CA's private key: %w", err)
	}
	s, ok := k.(crypto.Signer)
	if !ok {
		return nil, fmt.Errorf("read the CA's private key: %T cannot sign", k)
	}
	return s, nil
}

type kind struct{}

func init() { sshca.Register(kind{}) }

func (kind) ID() string    { return sshca.KindBuiltin }
func (kind) Label() string { return "Cronomicon-managed CA" }

// Validate: the built-in issuer has no settings of its own.
func (kind) Validate(settings map[string]string) error {
	if len(settings) > 0 {
		return fmt.Errorf("the built-in CA takes no settings")
	}
	return nil
}

func (kind) New(c sshca.Config) (sshca.Issuer, error) {
	if c.Private == nil {
		return nil, errors.New("the built-in CA's private key is not available")
	}
	pub, err := ssh.NewPublicKey(c.Private.Public())
	if err != nil {
		return nil, err
	}
	if c.CA == nil || string(pub.Marshal()) != string(c.CA.Marshal()) {
		// The sealed key and the recorded public key are one row's: a
		// mismatch is damage, never something to sign through.
		return nil, errors.New("the built-in CA's private key does not match its recorded public key")
	}
	if _, err := sshca.AlgorithmOf(pub); err != nil {
		return nil, err
	}
	signer, err := ssh.NewSignerFromSigner(c.Private)
	if err != nil {
		return nil, err
	}
	if pub.Type() == ssh.KeyAlgoRSA {
		// Pinned, never the library's default: an RSA CA signs with SHA-2
		// (SC-4), and SHA-512 is what OpenSSH's own ssh-keygen uses.
		as, ok := signer.(ssh.AlgorithmSigner)
		if !ok {
			return nil, errors.New("the RSA CA cannot choose its signature algorithm")
		}
		signer, err = ssh.NewSignerWithAlgorithms(as, []string{ssh.KeyAlgoRSASHA512})
		if err != nil {
			return nil, err
		}
	}
	return &issuer{signer: signer, pub: pub, taken: c.SerialTaken, now: time.Now}, nil
}

type issuer struct {
	signer ssh.Signer
	pub    ssh.PublicKey
	taken  func(context.Context, uint64) (bool, error)
	now    func() time.Time
}

func (*issuer) Kind() string { return sshca.KindBuiltin }

func (i *issuer) PublicKeys(context.Context) ([]ssh.PublicKey, error) {
	return []ssh.PublicKey{i.pub}, nil
}

// Sign certifies r from a minute ago (SC-10) to the end asked, with a random
// serial the ledger has not issued (SC-6: a database restored from before
// cannot make the next serial one already in a target's log).
func (i *issuer) Sign(ctx context.Context, r sshca.Request) (sshca.Certificate, error) {
	now := i.now()
	if err := r.Validate(now); err != nil {
		return sshca.Certificate{}, err
	}
	serial, err := i.serial(ctx)
	if err != nil {
		return sshca.Certificate{}, err
	}
	ext := map[string]string{}
	for _, e := range r.Extensions {
		ext[e] = ""
	}
	crit := map[string]string{}
	for k, v := range r.CriticalOptions {
		crit[k] = v
	}
	c := &ssh.Certificate{
		Key:             r.PublicKey,
		Serial:          serial,
		CertType:        ssh.UserCert,
		KeyId:           r.KeyID,
		ValidPrincipals: append([]string(nil), r.Principals...),
		ValidAfter:      uint64(now.Add(-sshca.BuiltinBackdate).Unix()),
		ValidBefore:     uint64(r.ValidBefore.Unix()),
		Permissions:     ssh.Permissions{CriticalOptions: crit, Extensions: ext},
	}
	if err := c.SignCert(rand.Reader, i.signer); err != nil {
		return sshca.Certificate{}, fmt.Errorf("%w: %w", sshca.ErrIssuerUnusable, err)
	}
	return sshca.Certificate{Cert: c}, nil
}

func (i *issuer) serial(ctx context.Context) (uint64, error) {
	var b [8]byte
	for range serialAttempts {
		if _, err := io.ReadFull(rand.Reader, b[:]); err != nil {
			return 0, fmt.Errorf("%w: draw a serial: %w", sshca.ErrIssuerUnusable, err)
		}
		s := binary.BigEndian.Uint64(b[:])
		if s == 0 {
			continue
		}
		if i.taken == nil {
			return s, nil
		}
		taken, err := i.taken(ctx, s)
		if err != nil {
			return 0, fmt.Errorf("read the issued serials: %w", err)
		}
		if !taken {
			return s, nil
		}
	}
	return 0, fmt.Errorf("%w: no unissued serial found in %d draws", sshca.ErrIssuerUnusable, serialAttempts)
}

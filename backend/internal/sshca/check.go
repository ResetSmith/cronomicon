package sshca

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"fmt"
	"maps"
	"slices"
	"time"

	"golang.org/x/crypto/ssh"
)

// The algorithms a CA is described by (agency_ssh_cas.algorithm). The
// built-in issuer makes the first two and RSA (SC-4); a store's CA may also
// be ECDSA P-384 or P-521 (SC-6).
const (
	AlgEd25519   = "ed25519"
	AlgECDSAP256 = "ecdsa-p256"
	AlgECDSAP384 = "ecdsa-p384"
	AlgECDSAP521 = "ecdsa-p521"
	algRSAPrefix = "rsa-"
)

// AlgorithmOf names a CA public key's algorithm, refusing a type SC-4 and
// SC-6 do not accept: RSA below 3072 bits, and anything that is not
// ed25519, ECDSA or RSA (ErrUnsupportedCA).
func AlgorithmOf(pub ssh.PublicKey) (string, error) {
	if pub == nil {
		return "", fmt.Errorf("%w: no key", ErrUnsupportedCA)
	}
	if _, isCert := pub.(*ssh.Certificate); isCert {
		return "", fmt.Errorf("%w: a certificate cannot be a CA", ErrUnsupportedCA)
	}
	// The SSH type first: a FIDO key (sk-ssh-ed25519@openssh.com,
	// sk-ecdsa-sha2-nistp256@openssh.com) carries an ed25519 or P-256 key
	// inside and is none of these (the review of 2026-12-07, finding 6).
	switch pub.Type() {
	case ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSA:
	default:
		return "", fmt.Errorf("%w: %s", ErrUnsupportedCA, pub.Type())
	}
	cpk, ok := pub.(ssh.CryptoPublicKey)
	if !ok {
		return "", fmt.Errorf("%w: %s", ErrUnsupportedCA, pub.Type())
	}
	switch k := cpk.CryptoPublicKey().(type) {
	case ed25519.PublicKey:
		return AlgEd25519, nil
	case *ecdsa.PublicKey:
		switch k.Curve {
		case elliptic.P256():
			return AlgECDSAP256, nil
		case elliptic.P384():
			return AlgECDSAP384, nil
		case elliptic.P521():
			return AlgECDSAP521, nil
		}
		return "", fmt.Errorf("%w: ECDSA on an unknown curve", ErrUnsupportedCA)
	case *rsa.PublicKey:
		bits := k.N.BitLen()
		if bits < MinRSABits {
			return "", fmt.Errorf("%w: RSA %d bits; a CA needs %d or more", ErrUnsupportedCA, bits, MinRSABits)
		}
		return fmt.Sprintf("%s%d", algRSAPrefix, bits), nil
	}
	return "", fmt.Errorf("%w: %s", ErrUnsupportedCA, pub.Type())
}

// IsRSA reports whether an algorithm name (AlgorithmOf) is RSA.
func IsRSA(alg string) bool {
	return len(alg) > len(algRSAPrefix) && alg[:len(algRSAPrefix)] == algRSAPrefix
}

// rsaSHA2 are the signature formats an RSA CA may sign with. ssh-rsa is
// SHA-1, which OpenSSH 8.2 and later and every FIPS host refuse (SC-4, SC-6).
var rsaSHA2 = []string{ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSASHA512}

// Check judges what an issuer returned against what was asked (SC-6), and
// refuses (ErrIssued) anything wider. ca is the CA the slot records; the
// certificate must be signed by exactly it. now is the server's clock.
//
//   - the certificate is a user certificate for the public key asked, with
//     the key id asked;
//   - its principals are not empty, and each was asked (an empty list is the
//     widest there is: OpenBao signs one when asked for none);
//   - it ends no later than asked, and starts no further back than
//     StartTolerance and no later than StartAheadTolerance from now (a
//     store whose clock is ahead by more than its role's not_before_duration
//     stamps a start still to come, which a host on the right time refuses);
//   - its extensions are exactly among those asked, its critical options
//     exactly those asked (a missing source-address is wider, an added one
//     is a role's default Cronomicon did not ask for);
//   - ca is of a type AlgorithmOf accepts, the signature key is ca, the
//     signature verifies, and an RSA signature is SHA-2.
func Check(r Request, ca ssh.PublicKey, c *ssh.Certificate, now time.Time) error {
	if c == nil {
		return fmt.Errorf("%w: no certificate", ErrIssued)
	}
	if c.CertType != ssh.UserCert {
		return fmt.Errorf("%w: not a user certificate", ErrIssued)
	}
	if c.Key == nil || !bytes.Equal(c.Key.Marshal(), r.PublicKey.Marshal()) {
		return fmt.Errorf("%w: it certifies another public key", ErrIssued)
	}
	if c.KeyId != r.KeyID {
		return fmt.Errorf("%w: its key id is %q, not the %q asked", ErrIssued, c.KeyId, r.KeyID)
	}
	if len(c.ValidPrincipals) == 0 {
		return fmt.Errorf("%w: it names no principal, which lets it in as any user", ErrIssued)
	}
	for _, p := range c.ValidPrincipals {
		if !slices.Contains(r.Principals, p) {
			return fmt.Errorf("%w: principal %q was not asked", ErrIssued, p)
		}
	}
	if c.ValidBefore == ssh.CertTimeInfinity || c.ValidBefore > uint64(r.ValidBefore.Unix()) {
		return fmt.Errorf("%w: %w", ErrIssued, ErrEndsAfterAsked)
	}
	earliest := now.Add(-StartTolerance).Unix()
	if earliest < 0 || c.ValidAfter < uint64(earliest) {
		return fmt.Errorf("%w: %w", ErrIssued, ErrStartsTooEarly)
	}
	if c.ValidAfter > uint64(now.Add(StartAheadTolerance).Unix()) {
		return fmt.Errorf("%w: %w", ErrIssued, startsLater(int64(c.ValidAfter)-now.Unix()))
	}
	if c.ValidAfter >= c.ValidBefore {
		return fmt.Errorf("%w: its validity is empty", ErrIssued)
	}
	for name, v := range c.Extensions {
		if !slices.Contains(r.Extensions, name) || v != "" {
			return fmt.Errorf("%w: extension %q was not asked", ErrIssued, name)
		}
	}
	want := r.CriticalOptions
	if want == nil {
		want = map[string]string{}
	}
	got := c.CriticalOptions
	if got == nil {
		got = map[string]string{}
	}
	if !maps.Equal(got, want) {
		return fmt.Errorf("%w: its critical options are not those asked", ErrIssued)
	}
	if _, err := AlgorithmOf(ca); err != nil {
		// A slot's CA of a type SC-4 and SC-6 do not accept signs nothing,
		// at run time as at Test signing.
		return fmt.Errorf("%w: %w", ErrIssued, err)
	}
	if c.SignatureKey == nil || !bytes.Equal(c.SignatureKey.Marshal(), ca.Marshal()) {
		return fmt.Errorf("%w: it is signed by another CA than the one recorded for the slot", ErrIssued)
	}
	if c.Signature == nil {
		return fmt.Errorf("%w: it is not signed", ErrIssued)
	}
	if ca.Type() == ssh.KeyAlgoRSA && !slices.Contains(rsaSHA2, c.Signature.Format) {
		return fmt.Errorf("%w: it is signed with %s; an RSA CA must sign with rsa-sha2-256 or rsa-sha2-512", ErrIssued, c.Signature.Format)
	}
	if err := verifySignature(c); err != nil {
		return fmt.Errorf("%w: its signature does not verify: %v", ErrIssued, err)
	}
	return nil
}

// verifySignature checks the CA's signature with x/crypto's own checker
// (which verifies with the certificate's signature key: Check has already
// held that to the recorded CA), its clock set inside the certificate's
// window (the window is judged in Check, against the server's clock and the
// tolerance).
func verifySignature(c *ssh.Certificate) error {
	checker := ssh.CertChecker{
		SupportedCriticalOptions: []string{OptSourceAddress},
		Clock:                    func() time.Time { return time.Unix(int64(c.ValidAfter), 0) },
	}
	return checker.CheckCert(c.ValidPrincipals[0], c)
}

// startsLater is ErrStartsLater with how long until the certificate starts,
// in the words Check has always used.
type startsLater int64

func (s startsLater) Error() string {
	return fmt.Sprintf("it is not valid until %ds from now", int64(s))
}
func (startsLater) Is(target error) bool { return target == ErrStartsLater }

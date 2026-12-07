package sshca

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"fmt"

	"golang.org/x/crypto/ssh"
)

// The per-run key's type follows the CA that signs its certificate (SC-13,
// SC0 item 3): a host in FIPS mode, or older than OpenSSH 6.5, refuses an
// ed25519 user key whatever signed it, so the choice an agency makes for its
// hosts once covers both.
const (
	KeyEd25519   = "ed25519"
	KeyECDSAP256 = "ecdsa-p256"
	KeyRSA3072   = "rsa-3072"
)

// PerRunKeyType is the per-run key's type under a CA of algorithm caAlg
// (AlgorithmOf): ed25519 under ed25519, ECDSA P-256 under any ECDSA CA (a
// store's P-384 and P-521 too, SC-6), RSA 3072 under RSA.
func PerRunKeyType(caAlg string) (string, error) {
	switch {
	case caAlg == AlgEd25519:
		return KeyEd25519, nil
	case caAlg == AlgECDSAP256 || caAlg == AlgECDSAP384 || caAlg == AlgECDSAP521:
		return KeyECDSAP256, nil
	case IsRSA(caAlg):
		return KeyRSA3072, nil
	}
	return "", fmt.Errorf("%w: no per-run key for a CA of algorithm %q", ErrUnsupportedCA, caAlg)
}

// KeyTypeOf names a per-run public key's type, "" for any other.
func KeyTypeOf(pub ssh.PublicKey) string {
	switch pub.Type() {
	case ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoRSA:
	default:
		return "" // a FIDO sk- key among them
	}
	cpk, ok := pub.(ssh.CryptoPublicKey)
	if !ok {
		return ""
	}
	switch k := cpk.CryptoPublicKey().(type) {
	case ed25519.PublicKey:
		return KeyEd25519
	case *ecdsa.PublicKey:
		if k.Curve == elliptic.P256() {
			return KeyECDSAP256
		}
	case *rsa.PublicKey:
		if k.N.BitLen() == 3072 {
			return KeyRSA3072
		}
	}
	return ""
}

// GeneratePerRunKey makes a key pair of a PerRunKeyType, in memory.
func GeneratePerRunKey(keyType string) (crypto.Signer, ssh.PublicKey, error) {
	var (
		priv crypto.Signer
		err  error
	)
	switch keyType {
	case KeyEd25519:
		_, k, gerr := ed25519.GenerateKey(rand.Reader)
		priv, err = k, gerr
	case KeyECDSAP256:
		priv, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case KeyRSA3072:
		priv, err = rsa.GenerateKey(rand.Reader, 3072)
	default:
		return nil, nil, fmt.Errorf("unknown per-run key type %q", keyType)
	}
	if err != nil {
		return nil, nil, err
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		return nil, nil, err
	}
	return priv, pub, nil
}

package sshca_test

import (
	"testing"

	"github.com/ResetSmith/cronomicon/internal/sshca"
)

// SC-13: the per-run key follows the CA that signs it.
func TestPerRunKeyFollowsTheCA(t *testing.T) {
	for ca, want := range map[string]string{
		sshca.AlgEd25519: sshca.KeyEd25519, sshca.AlgECDSAP256: sshca.KeyECDSAP256,
		sshca.AlgECDSAP384: sshca.KeyECDSAP256, sshca.AlgECDSAP521: sshca.KeyECDSAP256,
		"rsa-3072": sshca.KeyRSA3072, "rsa-4096": sshca.KeyRSA3072,
	} {
		got, err := sshca.PerRunKeyType(ca)
		if err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", ca, got, err, want)
		}
	}
	if _, err := sshca.PerRunKeyType("dsa"); err == nil {
		t.Error("a per-run key for an unknown CA")
	}
	for _, kt := range []string{sshca.KeyEd25519, sshca.KeyECDSAP256} {
		_, pub, err := sshca.GeneratePerRunKey(kt)
		if err != nil || sshca.KeyTypeOf(pub) != kt {
			t.Errorf("%s: %v %q", kt, err, sshca.KeyTypeOf(pub))
		}
	}
	k, _ := rsaCA()
	if got := sshca.KeyTypeOf(signerOf(t, k).PublicKey()); got != sshca.KeyRSA3072 {
		t.Errorf("RSA 3072: %q", got)
	}
}

package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/config"
	"github.com/ResetSmith/cronomicon/internal/secrets"
	"github.com/ResetSmith/cronomicon/internal/settings"
	"github.com/ResetSmith/cronomicon/internal/sshca"
)

// 2.5.8 SC1: a built-in CA's private key is the third envelope store. A KEK
// rotation carries it, it stays bound to its row, and the CA still signs
// under the new KEK alone. A store's CA, a public key only, has nothing to
// rewrap and is not counted.
func TestRewrapCarriesBuiltinSSHCAs(t *testing.T) {
	_, k1b64 := newKEK(t)
	cfgV1 := &config.Config{SecretKEKEnv: k1b64, SecretKEKVersion: 1}
	pool, _ := seedV1(t, cfgV1)
	defer pool.Close()
	ctx := context.Background()
	if _, err := pool.Exec(`INSERT INTO agencies(id, name, created_at) VALUES('ag-ca', 'CA', 't')`); err != nil {
		t.Fatal(err)
	}
	if err := settings.EnableSSHCertificatesOnNewInstallation(ctx, pool); err != nil {
		t.Fatal(err)
	}
	ca, err := settings.CreateBuiltinSSHCA(ctx, pool, cfgV1, "ag-ca",
		settings.BuiltinSSHCAInput{Slot: sshca.SlotActive, AcknowledgeCustody: true}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`INSERT INTO agency_ssh_cas (id, agency_id, issuer, state, algorithm, public_key, fingerprint, created_by, created_at)
		VALUES ('store-ca', 'ag-ca', 'hashicorp', 'retired', 'ecdsa-p384', 'k', 'SHA256:store', 't', 't')`); err != nil {
		t.Fatal(err)
	}

	_, k2b64 := newKEK(t)
	cfgV2 := &config.Config{SecretKEKEnv: k2b64, SecretKEKVersion: 2}
	t.Setenv("CRONOMICON_KEK_1", k1b64)

	before, err := survey(ctx, pool, 2)
	if err != nil {
		t.Fatal(err)
	}
	var caCount int
	for _, c := range before.counts {
		if c.store == "agency_ssh_cas" {
			caCount = c.byVer[1]
		}
	}
	if caCount != 1 {
		t.Fatalf("survey counts %d built-in CAs under v1, want 1 (the store's CA holds no key)", caCount)
	}
	// The secret, the SSH key, Global's repository token, and the CA.
	if before.outstanding() != 4 {
		t.Fatalf("outstanding before = %d, want 4", before.outstanding())
	}
	moved, failed := rewrapAll(ctx, pool, cfgV2, secrets.NewSealer(cfgV2), 2)
	if moved != 4 || failed != 0 {
		t.Fatalf("moved=%d failed=%d, want 4 and 0", moved, failed)
	}
	var ver, format int
	if err := pool.QueryRow(`SELECT kek_version, seal_format FROM agency_ssh_cas WHERE id = ?`, ca.ID).Scan(&ver, &format); err != nil {
		t.Fatal(err)
	}
	if ver != 2 || format != secrets.SealBound {
		t.Errorf("after the pass: kek_version %d seal_format %d, want 2 and bound", ver, format)
	}

	// The old KEK gone, the CA still signs, as itself.
	t.Setenv("CRONOMICON_KEK_1", "")
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	pub, _ := ssh.NewPublicKey(priv.Public())
	cert, _, err := settings.IssueSSHCertificate(ctx, pool, cfgV2, "ag-ca", sshca.SlotActive, sshca.Request{
		PublicKey: pub, KeyID: "crn:t:r:j", Principals: []string{"deploy"}, ValidBefore: time.Now().Add(time.Minute)},
		settings.SSHIssuanceFor{Purpose: settings.SSHIssuanceRun})
	if err != nil {
		t.Fatalf("sign under v2: %v", err)
	}
	if ssh.FingerprintSHA256(cert.Cert.SignatureKey) != ca.Fingerprint {
		t.Errorf("signed by %s, want %s", ssh.FingerprintSHA256(cert.Cert.SignatureKey), ca.Fingerprint)
	}
}

// The review of 2026-12-07, finding 11: run before the first start of 2.5.8
// (no agency_ssh_cas yet), the command surveys and rewraps what there is.
func TestRewrapOnASchemaBeforeTheCATable(t *testing.T) {
	_, k1b64 := newKEK(t)
	cfgV1 := &config.Config{SecretKEKEnv: k1b64, SecretKEKVersion: 1}
	pool, _ := seedV1(t, cfgV1)
	defer pool.Close()
	if _, err := pool.Exec(`DROP TABLE agency_ssh_issuers; DROP TABLE agency_ssh_cas`); err != nil {
		t.Fatal(err)
	}
	_, k2b64 := newKEK(t)
	cfgV2 := &config.Config{SecretKEKEnv: k2b64, SecretKEKVersion: 2}
	t.Setenv("CRONOMICON_KEK_1", k1b64)
	ctx := context.Background()
	rep, err := survey(ctx, pool, 2)
	if err != nil {
		t.Fatalf("survey: %v", err)
	}
	// The secret, the SSH key and Global's repository token.
	if rep.outstanding() != 3 {
		t.Errorf("outstanding = %d, want 3", rep.outstanding())
	}
	if moved, failed := rewrapAll(ctx, pool, cfgV2, secrets.NewSealer(cfgV2), 2); moved != 3 || failed != 0 {
		t.Errorf("moved %d failed %d, want 3 and 0", moved, failed)
	}
}

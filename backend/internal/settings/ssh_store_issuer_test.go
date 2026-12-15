package settings

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/sshca"
	"github.com/ResetSmith/cronomicon/internal/sshca/hashicorp/fakessh"
)

var storeRSACA = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 3072) })

func sshSignerOf(t *testing.T, k any) ssh.Signer {
	t.Helper()
	s, err := ssh.NewSignerFromKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func edCA(t *testing.T) ssh.Signer {
	t.Helper()
	_, k, _ := ed25519.GenerateKey(rand.Reader)
	return sshSignerOf(t, k)
}

type storeFix struct {
	*sshCAFix
	store *fakessh.Server
}

// newStoreFix: ag-a connected to its own fake Vault (AppRole role/secret),
// with the mounts ssh-a (an ed25519 CA, role cronomicon as the manual gives
// it, for deploy) and ssh-a-next (another ed25519 CA, the same role).
func newStoreFix(t *testing.T) *storeFix {
	t.Helper()
	f := &storeFix{sshCAFix: newSSHCAFix(t), store: fakessh.New("role", "secret")}
	t.Cleanup(f.store.Close)
	f.store.SetMount("ssh-a", &fakessh.Mount{CA: edCA(t), Roles: map[string]fakessh.Role{"cronomicon": fakessh.GoodRole("deploy")}})
	f.store.SetMount("ssh-a-next", &fakessh.Mount{CA: edCA(t), Roles: map[string]fakessh.Role{"cronomicon": fakessh.GoodRole("deploy")}})
	f.cfg.OutboundAllowPrivate, f.cfg.OutboundAllowLoopback = true, true
	u, _ := url.Parse(f.store.URL)
	if err := writeVaultAllowedHosts(f.ctx, f.pool, []string{u.Host}, "t", "t"); err != nil {
		t.Fatal(err)
	}
	ca := f.store.CAPEM()
	rt, err := PrepareAgencyVault(f.ctx, f.pool, f.cfg, "ag-a", AgencyVaultInput{Addr: f.store.URL, RoleID: "role", SecretID: "secret", CAPEM: &ca})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PutAgencyVault(f.ctx, f.pool, f.cfg, "ag-a", rt, "t"); err != nil {
		t.Fatal(err)
	}
	return f
}

func storeIn(slot, mount string) StoreSSHIssuerInput {
	return StoreSSHIssuerInput{Slot: slot, Mount: mount, Role: "cronomicon", Principal: "deploy"}
}

func (f *storeFix) test(t *testing.T, in StoreSSHIssuerInput) *SSHIssuerTest {
	t.Helper()
	res, err := TestStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", in)
	if err != nil {
		t.Fatalf("test signing %+v: %v", in, err)
	}
	return res
}

func (f *storeFix) role(mount string, mut func(*fakessh.Role)) {
	f.store.Mutate(mount, func(m *fakessh.Mount) {
		r := m.Roles["cronomicon"]
		mut(&r)
		m.Roles["cronomicon"] = r
	})
}

// A role as the manual gives it passes both signatures, and the CA read from
// the mount is reported with the per-run key it implies (SC-13).
func TestSC2_TestSigningPassesAGoodRole(t *testing.T) {
	f := newStoreFix(t)
	res := f.test(t, storeIn(sshca.SlotActive, "ssh-a"))
	if !res.OK || len(res.Findings) != 0 {
		t.Fatalf("findings: %v", res.Findings)
	}
	if res.Algorithm != sshca.AlgEd25519 || res.PerRunKey != sshca.KeyEd25519 || !strings.HasPrefix(res.Fingerprint, "SHA256:") {
		t.Errorf("result %+v", res)
	}
	// Three signatures: a shell run's and an Ansible run's (SC-10), and one
	// held to a source address (SC7f).
	signs := 0
	for _, c := range f.store.Calls() {
		if c == "POST /v1/ssh-a/sign/cronomicon" {
			signs++
		}
	}
	if signs != 3 {
		t.Errorf("%d signatures asked, want 3: %v", signs, f.store.Calls())
	}
}

// Each role limit SC0 item 7 names is a finding in words, with its fix.
func TestSC2_TestSigningSaysWhichLimitRefused(t *testing.T) {
	for name, c := range map[string]struct {
		mut  func(*fakessh.Role)
		want string
	}{
		"max_ttl below the maximum validity": {func(r *fakessh.Role) { r.MaxTTL = 30 * time.Minute }, "max_ttl is below the agency's maximum validity"},
		"key ids not allowed (question 259)": {func(r *fakessh.Role) { r.AllowUserKeyIDs = false }, "allow_user_key_ids=true"},
		"no user certificates":               {func(r *fakessh.Role) { r.AllowUserCertificates = false }, "allow_user_certificates=true"},
		"the principal not allowed":          {func(r *fakessh.Role) { r.AllowedUsers = []string{"root"} }, `allowed_users does not include "deploy"`},
		"permit-pty not allowed":             {func(r *fakessh.Role) { r.AllowedExtensions = nil }, "Add permit-pty to the role's allowed_extensions"},
		"default extensions added":           {func(r *fakessh.Role) { r.DefaultExtensions = map[string]string{"permit-pty": ""} }, "Clear the role's default_extensions"},
		"default critical options added":     {func(r *fakessh.Role) { r.DefaultCriticalOpts = map[string]string{"force-command": "/bin/true"} }, "default_critical_options"},
		"a start too far back":               {func(r *fakessh.Role) { r.NotBeforeDuration = 10 * time.Minute }, "not_before_duration"},
		"the store's clock ahead":            {func(r *fakessh.Role) { r.ClockAhead = 5 * time.Minute }, "clock is ahead"},
		// 6 minutes behind was told only to shorten not_before_duration (the RHEL 8 VM, 2026-12-14).
		"the store's clock behind": {func(r *fakessh.Role) { r.ClockAhead = -6 * time.Minute }, "the store's clock is behind Cronomicon's"},
		// Within the 30-second margin, so the end is as asked, but past the
		// role's not_before_duration: the start is still to come (2026-12-14).
		"ahead of a short not_before_duration": {func(r *fakessh.Role) { r.ClockAhead = 20 * time.Second; r.NotBeforeDuration = 0 }, "the certificate starts in the future"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newStoreFix(t)
			f.role("ssh-a", c.mut)
			res := f.test(t, storeIn(sshca.SlotActive, "ssh-a"))
			if res.OK || !strings.Contains(strings.Join(res.Findings, "\n"), c.want) {
				t.Errorf("findings %q, want one saying %q", res.Findings, c.want)
			}
		})
	}
}

// The store's CA types (SC-4, SC-6): an RSA CA's role signing with ssh-rsa
// is refused and named; RSA below 3072 is refused; P-384 is accepted with a
// P-256 per-run key. A mount that is not there says so.
func TestSC2_TestSigningJudgesTheCA(t *testing.T) {
	f := newStoreFix(t)
	rk, err := storeRSACA()
	if err != nil {
		t.Fatal(err)
	}
	role := fakessh.GoodRole("deploy")
	role.AlgorithmSigner = "ssh-rsa"
	f.store.SetMount("ssh-rsa", &fakessh.Mount{CA: sshSignerOf(t, rk), Roles: map[string]fakessh.Role{"cronomicon": role}})
	res := f.test(t, storeIn(sshca.SlotActive, "ssh-rsa"))
	if res.OK || res.PerRunKey != sshca.KeyRSA3072 || !strings.Contains(strings.Join(res.Findings, "\n"), "algorithm_signer to rsa-sha2-256 or rsa-sha2-512") {
		t.Errorf("ssh-rsa: %+v", res)
	}

	small, _ := rsa.GenerateKey(rand.Reader, 2048)
	f.store.SetMount("ssh-small", &fakessh.Mount{CA: sshSignerOf(t, small), Roles: map[string]fakessh.Role{"cronomicon": fakessh.GoodRole("deploy")}})
	res = f.test(t, storeIn(sshca.SlotActive, "ssh-small"))
	// The advice names every CA Cronomicon signs with, P-384 and P-521 too
	// (found on the dev stack's Vault, 2026-12-13, where it named P-256 only).
	if res.OK || !strings.Contains(strings.Join(res.Findings, "\n"), "ec with key_bits 256, 384 or 521, or rsa with key_bits 3072 or more") {
		t.Errorf("RSA 2048: %+v", res)
	}

	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	f.store.SetMount("ssh-p384", &fakessh.Mount{CA: sshSignerOf(t, p384), Roles: map[string]fakessh.Role{"cronomicon": fakessh.GoodRole("deploy")}})
	res = f.test(t, storeIn(sshca.SlotActive, "ssh-p384"))
	if !res.OK || res.Algorithm != sshca.AlgECDSAP384 || res.PerRunKey != sshca.KeyECDSAP256 {
		t.Errorf("P-384: %+v", res)
	}

	res = f.test(t, storeIn(sshca.SlotActive, "ssh-none"))
	if res.OK || !strings.Contains(strings.Join(res.Findings, "\n"), "could not be read from ssh-none/public_key") {
		t.Errorf("no mount: %+v", res)
	}
}

// O7, O8: the issuer needs the agency's own HashiCorp connection.
func TestSC2_TheIssuerNeedsTheAgencysOwnVault(t *testing.T) {
	f := newStoreFix(t)
	if _, err := TestStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-b", storeIn(sshca.SlotActive, "ssh-a")); !errors.Is(err, ErrIssuerNeedsOwnVault) {
		t.Errorf("an agency on the installation's Vault: %v", err)
	}
	if _, err := f.pool.ExecContext(f.ctx, `INSERT INTO agency_vaults (agency_id, provider, credential_enc, settings_json, created_by, created_at, last_modified_by, last_modified_at)
		VALUES ('ag-b', 'aws', 'x', '{"region":"eu-west-1"}', 't', 't', 't', 't')`); err != nil {
		t.Fatal(err)
	}
	if _, err := TestStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-b", storeIn(sshca.SlotActive, "ssh-a")); !errors.Is(err, ErrIssuerNeedsOwnVault) {
		t.Errorf("an agency on AWS: %v", err)
	}
	for name, in := range map[string]StoreSSHIssuerInput{
		"a mount with ..":    {Slot: "active", Mount: "ssh/../sys", Role: "r", Principal: "p"},
		"sys":                {Slot: "active", Mount: "sys/x", Role: "r", Principal: "p"},
		"a role with /":      {Slot: "active", Mount: "ssh-a", Role: "a/b", Principal: "p"},
		"two principals":     {Slot: "active", Mount: "ssh-a", Role: "r", Principal: "a,b"},
		"no principal":       {Slot: "active", Mount: "ssh-a", Role: "r"},
		"a next with no act": {Slot: "next", Mount: "ssh-a", Role: "r", Principal: "p"},
	} {
		if _, err := TestStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", in); !errors.Is(err, ErrValidation) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Save records the CA Test signing read, the slot names it, a run's
// certificate is signed through the store and judged against the recorded CA.
// A CA replaced in the store under Cronomicon fails every signature until a
// person runs Test signing again (SC-6), which retires the old CA's row.
func TestSC2_SaveSignAndACAReplacedUnderneath(t *testing.T) {
	f := newStoreFix(t)
	res, sl, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-a"), "alice")
	if err != nil {
		t.Fatalf("save: %v (%v)", err, res)
	}
	if sl.Issuer != sshca.KindHashicorp || sl.Settings["mount"] != "ssh-a" || sl.MaxValidity != time.Hour {
		t.Errorf("slot %+v", sl)
	}
	cas, _ := ListAgencySSHCAs(f.ctx, f.pool, "ag-a")
	if len(cas) != 1 || cas[0].Fingerprint != res.Fingerprint || cas[0].HasPrivateKey || cas[0].State != sshca.SlotActive {
		t.Fatalf("CAs %+v", cas)
	}

	r := sshRequest(t)
	r.Extensions = []string{sshca.ExtPermitPTY}
	cert, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, r, runFor)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if ssh.FingerprintSHA256(cert.Cert.SignatureKey) != res.Fingerprint || cert.StoreSerial == "" || cert.Cert.KeyId != r.KeyID {
		t.Errorf("certificate %+v", cert)
	}

	// The store's serial disagrees with the certificate's: discarded.
	f.store.Mutate("ssh-a", func(m *fakessh.Mount) { m.SerialOverride = "1" })
	if _, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t), runFor); !errors.Is(err, sshca.ErrIssued) {
		t.Errorf("a serial that disagrees: %v", err)
	}
	f.store.Mutate("ssh-a", func(m *fakessh.Mount) { m.SerialOverride = "" })

	// OpenBao's second config/ca replaces the CA: every signature now fails
	// and the notice stands.
	f.store.Mutate("ssh-a", func(m *fakessh.Mount) { m.CA = edCA(t) })
	if _, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t), runFor); !errors.Is(err, sshca.ErrIssued) ||
		!strings.Contains(err.Error(), "another CA than the one recorded") {
		t.Fatalf("a replaced CA: %v", err)
	}
	if err := CheckSSHIssuers(f.ctx, f.pool); err != nil {
		t.Fatal(err)
	}
	if got := f.openNotices(t, "ag-a"); len(got) != 1 {
		t.Errorf("notices %v", got)
	}

	// Test signing again, confirmed, records the new CA; the old one is
	// retired.
	again := storeIn(sshca.SlotActive, "ssh-a")
	again.ReplaceCA = true
	res2, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", again, "alice")
	if err != nil || res2.Fingerprint == res.Fingerprint {
		t.Fatalf("save again: %v %+v", err, res2)
	}
	cas, _ = ListAgencySSHCAs(f.ctx, f.pool, "ag-a")
	if len(cas) != 2 || cas[0].Fingerprint != res2.Fingerprint || cas[1].State != "retired" || cas[1].RetiredBy != "alice" {
		t.Errorf("CAs after the second save %+v", cas)
	}
	if _, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t), runFor); err != nil {
		t.Errorf("issue after the second save: %v", err)
	}
	if err := CheckSSHIssuers(f.ctx, f.pool); err != nil {
		t.Fatal(err)
	}
	if got := f.openNotices(t, "ag-a"); len(got) != 0 {
		t.Errorf("notices after a signature: %v", got)
	}

	// A failing save writes nothing and returns its findings.
	f.role("ssh-a", func(r *fakessh.Role) { r.AllowUserKeyIDs = false })
	res3, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", again, "alice")
	if !errors.Is(err, ErrSSHIssuerTestFailed) || res3 == nil || len(res3.Findings) == 0 {
		t.Errorf("a failing save: %v %+v", err, res3)
	}
}

// The next CA is always a second mount (SC-2, SC-5), of either kind beside
// either; a built-in slot is not replaced by a store's; and the store cannot
// be disconnected or change kind while an issuer signs through it.
func TestSC2_SlotsAndTheConnection(t *testing.T) {
	f := newStoreFix(t)
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-a"), "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := TestStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotNext, "ssh-a")); !errors.Is(err, ErrValidation) {
		t.Errorf("a next on the active mount: %v", err)
	}
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotNext, "ssh-a-next"), "alice"); err != nil {
		t.Fatalf("a next on a second mount: %v", err)
	}
	if _, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotNext, sshRequest(t), runFor); err != nil {
		t.Errorf("signing with next: %v", err)
	}

	if _, err := DeleteAgencyVault(f.ctx, f.pool, "ag-a", "t"); !errors.Is(err, ErrStoreSignsSSHCertificates) {
		t.Errorf("disconnect while it signs: %v", err)
	}
	if _, err := PrepareAgencyVault(f.ctx, f.pool, f.cfg, "ag-a", AgencyVaultInput{Provider: "aws",
		Settings: map[string]string{"region": "eu-west-1"}, Credential: map[string]string{"accessKeyId": "a", "secretAccessKey": "b"}}); !errors.Is(err, ErrStoreSignsSSHCertificates) {
		t.Errorf("another kind of store while it signs: %v", err)
	}

	// ag-b: the built-in CA active; a store's issuer cannot take that slot.
	f.create(t, "ag-b", sshca.SlotActive, "")
	if err := storeSlotRules(f.ctx, f.pool, "ag-b", storeIn(sshca.SlotActive, "ssh-a")); !errors.Is(err, ErrSSHIssuerSlotTaken) {
		t.Errorf("a store over the built-in active: %v", err)
	}
	if err := storeSlotRules(f.ctx, f.pool, "ag-b", storeIn(sshca.SlotNext, "ssh-a")); err != nil {
		t.Errorf("a store's next beside the built-in active: %v", err)
	}
}

// An agency whose connection has gone gets a failing issuer, never another CA.
func TestSC2_AStoreSlotWithoutItsConnectionFails(t *testing.T) {
	f := newStoreFix(t)
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-a"), "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.ExecContext(f.ctx, `DELETE FROM agency_vaults WHERE agency_id = 'ag-a'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t), runFor); !errors.Is(err, sshca.ErrIssuerUnusable) ||
		!errors.Is(err, ErrIssuerNeedsOwnVault) {
		t.Errorf("no connection: %v", err)
	}
}

// The review of 2026-12-07, finding 2: each refusal SC0 item 7 recorded, in
// the stores' own words (Vault 1.21.4 and 2.2.2, OpenBao 2.7.3;
// cronomicon-dev/scratch/item7-*-2026-12-05.txt), becomes its own finding,
// not the generic one. Fed verbatim, as the client wraps them.
func TestSC2_TheStoresRecordedWordsAreFindings(t *testing.T) {
	in := storeIn(sshca.SlotActive, "ssh-a")
	for store, want := range map[string]string{
		"ttl is larger than maximum allowed 3600":                                            "max_ttl is below",
		"setting key_id is not allowed by role":                                              "allow_user_key_ids=true",
		"cert_type 'user' is not allowed by role":                                            "allow_user_certificates=true",
		"crn-target is not a valid value for valid_principals":                               "allowed_users does not include",
		"empty valid principals not allowed by role":                                         "Check the role's allowed_users",
		"public_key failed to meet the key requirements: key of type ed25519 is not allowed": "allowed_user_key_lengths refuses the ed25519 key",
		"extensions [permit-pty] are not on allowed list":                                    "Add permit-pty to the role's allowed_extensions",
		"critical options not on allowed list: [source-address]":                             "allowed_critical_options",
		"1 error occurred:\n\t* permission denied":                                           "create and update on ssh-a/sign/cronomicon",
		"Unknown role: cronomicon":                                                           `has no role "cronomicon"`,
	} {
		err := errors.New(`the store refused: vault POST /v1/ssh-a/sign/cronomicon: status 400: {"errors":["` + store + `"]}`)
		got := describeSigningFailure(err, in, time.Hour, sshca.KeyEd25519)
		if !strings.Contains(got, want) {
			t.Errorf("%q → %q, want it to say %q", store, got, want)
		}
	}
}

// Finding 3: a save that would put another CA in a slot needs the
// confirmation; Test signing says so first. Finding 8: a CA that is the other
// slot's is a finding, in Test signing, before any save.
func TestSC2_AnotherCAInASlotNeedsConfirmation(t *testing.T) {
	f := newStoreFix(t)
	first, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-a"), "alice")
	if err != nil {
		t.Fatal(err)
	}
	f.store.Mutate("ssh-a", func(m *fakessh.Mount) { m.CA = edCA(t) })
	if res := f.test(t, storeIn(sshca.SlotActive, "ssh-a")); !res.OK || !res.ReplacesCA {
		t.Errorf("test signing over a replaced CA: %+v", res)
	}
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-a"), "alice"); !errors.Is(err, ErrSSHIssuerCAChange) {
		t.Fatalf("unconfirmed: %v", err)
	}
	cas, _ := ListAgencySSHCAs(f.ctx, f.pool, "ag-a")
	if len(cas) != 1 || cas[0].Fingerprint != first.Fingerprint {
		t.Errorf("an unconfirmed save changed the CAs: %+v", cas)
	}
	in := storeIn(sshca.SlotActive, "ssh-a")
	in.ReplaceCA = true
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", in, "alice"); err != nil {
		t.Errorf("confirmed: %v", err)
	}
	// The same CA again needs no confirmation.
	if res := f.test(t, storeIn(sshca.SlotActive, "ssh-a")); res.ReplacesCA {
		t.Error("the recorded CA reported as a replacement")
	}

	// The next slot on ssh-a-next; then a mount publishing the active CA is
	// a finding for the next slot, and the next's CA one for the active.
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotNext, "ssh-a-next"), "alice"); err != nil {
		t.Fatal(err)
	}
	var activeCA, nextCA ssh.Signer
	f.store.Mutate("ssh-a", func(m *fakessh.Mount) { activeCA = m.CA })
	f.store.Mutate("ssh-a-next", func(m *fakessh.Mount) { nextCA = m.CA })
	f.store.SetMount("ssh-copy-of-active", &fakessh.Mount{CA: activeCA, Roles: map[string]fakessh.Role{"cronomicon": fakessh.GoodRole("deploy")}})
	f.store.SetMount("ssh-copy-of-next", &fakessh.Mount{CA: nextCA, Roles: map[string]fakessh.Role{"cronomicon": fakessh.GoodRole("deploy")}})
	if _, err := f.pool.ExecContext(f.ctx, `DELETE FROM agency_ssh_issuers WHERE agency_id = 'ag-a' AND slot = 'next'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.ExecContext(f.ctx, `UPDATE agency_ssh_cas SET state = 'retired' WHERE fingerprint = ?`, ssh.FingerprintSHA256(nextCA.PublicKey())); err != nil {
		t.Fatal(err)
	}
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotNext, "ssh-a-next"), "alice"); err != nil {
		t.Fatal(err)
	}
	for slot, mount := range map[string]string{sshca.SlotNext: "ssh-copy-of-active", sshca.SlotActive: "ssh-copy-of-next"} {
		in := storeIn(slot, mount)
		in.ReplaceCA = true
		res := f.test(t, in)
		if res.OK || !strings.Contains(strings.Join(res.Findings, "\n"), "already the agency's other issuer's") {
			t.Errorf("%s on %s: %+v", slot, mount, res)
		}
	}
	// And the active slot may not move onto the next's mount.
	if _, err := TestStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-a-next")); !errors.Is(err, ErrValidation) {
		t.Errorf("the active onto the next's mount: %v", err)
	}
}

// Finding 10: a failing save writes nothing.
func TestSC2_AFailingSaveWritesNothing(t *testing.T) {
	f := newStoreFix(t)
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-a"), "alice"); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		var s string
		if err := f.pool.QueryRowContext(f.ctx, `SELECT
			(SELECT group_concat(agency_id||slot||issuer||ca_id||settings_json||last_modified_at, ';') FROM agency_ssh_issuers) || '|' ||
			(SELECT group_concat(id||state||fingerprint, ';') FROM agency_ssh_cas)`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := snapshot()
	f.store.SetMount("ssh-b", &fakessh.Mount{CA: edCA(t), Roles: map[string]fakessh.Role{"cronomicon": fakessh.GoodRole("root")}})
	in := storeIn(sshca.SlotActive, "ssh-b")
	in.ReplaceCA = true
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", in, "alice"); !errors.Is(err, ErrSSHIssuerTestFailed) {
		t.Fatalf("a role that refuses the login: %v", err)
	}
	if after := snapshot(); after != before {
		t.Errorf("a failing save wrote:\nbefore %s\nafter  %s", before, after)
	}
}

// "Answers" row 25 and the review's note: the maximum validity is 5 minutes
// to 24 hours; raising it tests each store slot again at the new maximum,
// and a role whose max_ttl is below it refuses the change.
func TestSC3_TheMaximumValidity(t *testing.T) {
	f := newStoreFix(t)
	// With no issuer it sets what the first one starts from (the review of
	// SC5g, finding 1), here the default again.
	if _, err := SetSSHMaxValidity(f.ctx, f.pool, f.cfg, "ag-a", time.Hour, "", "alice"); err != nil {
		t.Errorf("no issuer: %v", err)
	}
	if got, _ := FirstActiveSSHMaxValidity(f.ctx, f.pool, "ag-a"); got != time.Hour {
		t.Errorf("the first issuer would start from %v", got)
	}
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-a"), "alice"); err != nil {
		t.Fatal(err)
	}
	for _, d := range []time.Duration{4 * time.Minute, 25 * time.Hour, 90*time.Minute + time.Millisecond} {
		if _, err := SetSSHMaxValidity(f.ctx, f.pool, f.cfg, "ag-a", d, "deploy", "alice"); !errors.Is(err, ErrValidation) {
			t.Errorf("%s: %v", d, err)
		}
	}
	if _, err := SetSSHMaxValidity(f.ctx, f.pool, f.cfg, "ag-a", 2*time.Hour, "", "alice"); !errors.Is(err, ErrValidation) {
		t.Errorf("a raise with no login to test: %v", err)
	}
	f.role("ssh-a", func(r *fakessh.Role) { r.MaxTTL = 3 * time.Hour })
	if _, err := SetSSHMaxValidity(f.ctx, f.pool, f.cfg, "ag-a", 2*time.Hour, "deploy", "alice"); err != nil {
		t.Errorf("a raise within the role's max_ttl: %v", err)
	}
	res, err := SetSSHMaxValidity(f.ctx, f.pool, f.cfg, "ag-a", 4*time.Hour, "deploy", "alice")
	if !errors.Is(err, ErrSSHIssuerTestFailed) || res == nil || !strings.Contains(strings.Join(res.Findings, "\n"), "max_ttl") {
		t.Errorf("a raise past the role's max_ttl: %v %+v", err, res)
	}
	if got, _ := agencySSHMaxValidity(f.ctx, f.pool, "ag-a"); got != 2*time.Hour {
		t.Errorf("the maximum is %s after a refused raise, want 2h", got)
	}
	// Lowering tests nothing, and needs no login.
	if _, err := SetSSHMaxValidity(f.ctx, f.pool, f.cfg, "ag-a", 10*time.Minute, "", "alice"); err != nil {
		t.Errorf("lowering: %v", err)
	}
}

// The review of SC3a: the ledger on a store issuer. Its hexadecimal serial is
// recorded beside the decimal; a certificate SC-6 discards is not recorded; a
// certificate the ledger cannot record is not returned; a serial above 2^63 is
// found as taken.
func TestSC3_TheLedgerWithAStoreIssuer(t *testing.T) {
	f := newStoreFix(t)
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-a"), "alice"); err != nil {
		t.Fatal(err)
	}
	cert, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t), runFor)
	if err != nil {
		t.Fatal(err)
	}
	var serial, store string
	if err := f.pool.QueryRowContext(f.ctx, `SELECT serial, store_serial FROM ssh_cert_issuances`).Scan(&serial, &store); err != nil {
		t.Fatal(err)
	}
	if serial != strconv.FormatUint(cert.Cert.Serial, 10) || store != cert.StoreSerial || store == "" {
		t.Errorf("serial %s store %s, certificate %d %s", serial, store, cert.Cert.Serial, cert.StoreSerial)
	}

	count := func() int {
		var n int
		_ = f.pool.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM ssh_cert_issuances`).Scan(&n)
		return n
	}
	f.store.Mutate("ssh-a", func(m *fakessh.Mount) { m.SerialOverride = "1" })
	if _, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t), runFor); !errors.Is(err, sshca.ErrIssued) {
		t.Fatalf("a serial that disagrees: %v", err)
	}
	if n := count(); n != 1 {
		t.Errorf("a discarded certificate was recorded: %d rows", n)
	}
	f.store.Mutate("ssh-a", func(m *fakessh.Mount) { m.SerialOverride = "" })

	if _, err := f.pool.ExecContext(f.ctx, `CREATE TRIGGER refuse_ledger BEFORE INSERT ON ssh_cert_issuances BEGIN SELECT RAISE(ABORT, 'no'); END`); err != nil {
		t.Fatal(err)
	}
	got, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t), runFor)
	if err == nil || got.Cert != nil {
		t.Errorf("a certificate the ledger could not record was returned: %v %v", got.Cert, err)
	}
	if _, err := f.pool.ExecContext(f.ctx, `DROP TRIGGER refuse_ledger`); err != nil {
		t.Fatal(err)
	}

	if _, err := f.pool.ExecContext(f.ctx, `UPDATE ssh_cert_issuances SET serial = '18446744073709551615'`); err != nil {
		t.Fatal(err)
	}
	if ok, err := sshSerialTaken(f.pool)(f.ctx, ^uint64(0)); err != nil || !ok {
		t.Errorf("2^64-1 is not taken: %v %v", ok, err)
	}
	if _, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t), SSHIssuanceFor{Purpose: "other"}); !errors.Is(err, sshca.ErrInvalidRequest) {
		t.Errorf("an unknown purpose: %v", err)
	}
}

// SC-18 on the store path: a first store issuer is refused while off (before
// Test signing signs anything); saving the slot again goes on; and a raise of
// the maximum is refused on a slot whose store CA was replaced.
func TestSC3_OffAndTheStorePath(t *testing.T) {
	f := newStoreFix(t)
	if err := writeSSHCertificatesEnabled(f.ctx, f.pool, false, "root", "t"); err != nil {
		t.Fatal(err)
	}
	before := len(f.store.Calls())
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-a"), "alice"); !errors.Is(err, ErrSSHCertificatesOff) {
		t.Fatalf("a first store issuer while off: %v", err)
	}
	if after := len(f.store.Calls()); after != before {
		t.Errorf("the store was asked %d times before the refusal", after-before)
	}
	if err := writeSSHCertificatesEnabled(f.ctx, f.pool, true, "root", "t"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-a"), "alice"); err != nil {
		t.Fatal(err)
	}
	if err := writeSSHCertificatesEnabled(f.ctx, f.pool, false, "root", "t"); err != nil {
		t.Fatal(err)
	}
	f.role("ssh-a", func(r *fakessh.Role) { r.MaxTTL = 3 * time.Hour })
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-a"), "alice"); err != nil {
		t.Errorf("saving the slot again while off: %v", err)
	}
	f.store.Mutate("ssh-a", func(m *fakessh.Mount) { m.CA = edCA(t) })
	res, err := SetSSHMaxValidity(f.ctx, f.pool, f.cfg, "ag-a", 2*time.Hour, "deploy", "alice")
	if !errors.Is(err, ErrSSHIssuerTestFailed) || res == nil || !strings.Contains(strings.Join(res.Findings, "\n"), "another CA") {
		t.Errorf("a raise over a replaced CA: %v %+v", err, res)
	}
}

// 2.5.8 SC5g (the review of SC5, kept): a store CA the agency retired in an
// emergency is not trusted again by saving its mount once more without its
// own confirmation; Test signing says so ahead; a CA never wiped asks nothing.
func TestSC5g_AWipedStoreCANeedsItsOwnConfirmation(t *testing.T) {
	f := newStoreFix(t)
	first, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-a"), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if res := f.test(t, storeIn(sshca.SlotActive, "ssh-a")); res.ReinstatesWipedCA {
		t.Error("a CA never wiped reported as one")
	}
	var caID string
	if err := f.pool.QueryRowContext(f.ctx, `SELECT id FROM agency_ssh_cas WHERE agency_id = 'ag-a' AND fingerprint = ?`, first.Fingerprint).Scan(&caID); err != nil {
		t.Fatal(err)
	}
	if err := EmergencyRetireSSHCA(f.ctx, f.pool, "ag-a", caID, "alice"); err != nil {
		t.Fatal(err)
	}
	wiped := func() bool {
		var n int
		_ = f.pool.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM agency_ssh_cas WHERE id = ? AND key_wiped_at IS NOT NULL`, caID).Scan(&n)
		return n == 1
	}
	if res := f.test(t, storeIn(sshca.SlotActive, "ssh-a")); !res.OK || !res.ReinstatesWipedCA {
		t.Errorf("test signing over a wiped CA: %+v", res)
	}
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-a"), "alice"); !errors.Is(err, ErrSSHIssuerWipedCA) {
		t.Fatalf("unconfirmed: %v", err)
	}
	if !wiped() {
		t.Error("an unconfirmed save brought the wiped CA back")
	}
	in := storeIn(sshca.SlotActive, "ssh-a")
	in.ReinstateWipedCA = true
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", in, "alice"); err != nil {
		t.Fatalf("confirmed: %v", err)
	}
	if wiped() {
		t.Error("a confirmed save left the CA wiped")
	}
}

// 2.5.8 SC5g (the review of SC5g, findings 1 and 5): the store path keeps
// the maximum validity across an emergency retirement too; a kept maximum a
// new store's role refuses no longer blocks the agency's first store issuer,
// because with no active issuer the maximum may be set (for the next one).
func TestSC5g_TheKeptMaximumOnTheStorePath(t *testing.T) {
	f := newStoreFix(t)
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-a"), "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := SetSSHMaxValidity(f.ctx, f.pool, f.cfg, "ag-a", 12*time.Hour, "deploy", "alice"); err != nil {
		t.Fatal(err)
	}
	var caID string
	if err := f.pool.QueryRowContext(f.ctx, `SELECT ca_id FROM agency_ssh_issuers WHERE agency_id = 'ag-a' AND slot = 'active'`).Scan(&caID); err != nil {
		t.Fatal(err)
	}
	if err := EmergencyRetireSSHCA(f.ctx, f.pool, "ag-a", caID, "alice"); err != nil {
		t.Fatal(err)
	}
	if got, err := FirstActiveSSHMaxValidity(f.ctx, f.pool, "ag-a"); err != nil || got != 12*time.Hour {
		t.Fatalf("kept %v (%v), want 12h", got, err)
	}
	// A new store whose role allows two hours: Test signing judges it at the
	// kept twelve and refuses, as it should (a run would fail at max_ttl).
	f.store.SetMount("ssh-b", &fakessh.Mount{CA: edCA(t), Roles: map[string]fakessh.Role{"cronomicon": func() fakessh.Role {
		r := fakessh.GoodRole("deploy")
		r.MaxTTL = 2 * time.Hour
		return r
	}()}})
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-b"), "alice"); !errors.Is(err, ErrSSHIssuerTestFailed) {
		t.Fatalf("a role below the kept maximum: %v", err)
	}
	// The advice is to lower the maximum: with no active issuer that is
	// allowed now, and the save then passes and takes it.
	if _, err := SetSSHMaxValidity(f.ctx, f.pool, f.cfg, "ag-a", time.Hour, "", "alice"); err != nil {
		t.Fatalf("lowering the maximum with no issuer: %v", err)
	}
	if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-b"), "alice"); err != nil {
		t.Fatalf("after lowering: %v", err)
	}
	if got, _ := AgencySSHMaxValidity(f.ctx, f.pool, "ag-a"); got != time.Hour {
		t.Errorf("the new store issuer's maximum %v, want 1h", got)
	}
	var kept sql.NullInt64
	_ = f.pool.QueryRowContext(f.ctx, `SELECT ssh_max_validity_kept FROM agencies WHERE id = 'ag-a'`).Scan(&kept)
	if kept.Valid {
		t.Errorf("the kept value was not cleared: %v", kept)
	}
}

// 2.5.8 SC7f (found writing the manual): a role whose allowed_critical_options
// leaves out source-address would fail every signature for a runner with
// source addresses; Test signing asks with one, and says so.
func TestSC7_TestSigningAsksWithASourceAddress(t *testing.T) {
	f := newStoreFix(t)
	f.store.SetMount("ssh-noaddr", &fakessh.Mount{CA: edCA(t), Roles: map[string]fakessh.Role{"cronomicon": func() fakessh.Role {
		r := fakessh.GoodRole("deploy")
		r.AllowedCriticalOpts = []string{"force-command"}
		return r
	}()}})
	res := f.test(t, storeIn(sshca.SlotActive, "ssh-noaddr"))
	if res.OK || !strings.Contains(strings.Join(res.Findings, "\n"), "Add source-address to the role's allowed_critical_options") {
		t.Errorf("a role refusing source-address: %+v", res)
	}
	// The recipe's role passes.
	if res := f.test(t, storeIn(sshca.SlotActive, "ssh-a")); !res.OK {
		t.Errorf("a good role: %+v", res.Findings)
	}
}

// A store whose clock is out of step makes a run fail with the clock named,
// in the run's error and in the notice agency_ssh_issuer_failing, as Test
// signing names it. Real runs through OpenBao and Vault on the RHEL 8 VM
// (2026-12-15) said only "a certificate wider than was asked".
func TestARunThroughAStoreOutOfTimeNamesTheClock(t *testing.T) {
	for name, c := range map[string]struct {
		mut    func(*fakessh.Role)
		window error
		want   string
	}{
		"ahead, the end later than asked": {func(r *fakessh.Role) { r.ClockAhead = 5 * time.Minute }, sshca.ErrEndsAfterAsked,
			"the store's clock is ahead of Cronomicon's. Correct the clocks"},
		"ahead of a short not_before_duration": {func(r *fakessh.Role) { r.ClockAhead = 20 * time.Second; r.NotBeforeDuration = 0 }, sshca.ErrStartsLater,
			"the certificate starts in the future: the store's clock is ahead of Cronomicon's"},
		"behind": {func(r *fakessh.Role) { r.ClockAhead = -6 * time.Minute }, sshca.ErrStartsTooEarly,
			"or the store's clock is behind Cronomicon's"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newStoreFix(t)
			if _, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-a"), "alice"); err != nil {
				t.Fatal(err)
			}
			f.role("ssh-a", c.mut)
			_, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t), runFor)
			if !errors.Is(err, sshca.ErrIssued) || !errors.Is(err, c.window) {
				t.Fatalf("issue: %v, want ErrIssued and %v", err, c.window)
			}
			if !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "(the certificate as signed: it is") ||
				strings.Contains(err.Error(), "wider than was asked") {
				t.Errorf("the run's words: %q, want the clock (%q) and the certificate's own words, not \"wider than was asked\"", err, c.want)
			}
			if err := CheckSSHIssuers(f.ctx, f.pool); err != nil {
				t.Fatal(err)
			}
			var detail string
			if err := f.pool.QueryRowContext(f.ctx, `SELECT detail FROM notices WHERE kind = ? AND agency_id = ? AND resolved_at IS NULL`,
				KindAgencySSHIssuerFailing, "ag-a").Scan(&detail); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(detail, c.want) || strings.Contains(detail, "..") {
				t.Errorf("the notice: %q, want the clock (%q)", detail, c.want)
			}
		})
	}
}

// Only a store's certificate is put down to its clock: the built-in issuer
// signs on Cronomicon's own clock, and any other error is left as it was.
func TestOnlyAStoresWindowIsPutDownToItsClock(t *testing.T) {
	window := fmt.Errorf("%w: %w", sshca.ErrIssued, sshca.ErrEndsAfterAsked)
	if got := withStoreClockAdvice(sshca.KindBuiltin, window); got != window {
		t.Errorf("the built-in issuer: %v", got)
	}
	other := fmt.Errorf("%w: it certifies another public key", sshca.ErrIssued)
	if got := withStoreClockAdvice(sshca.KindHashicorp, other); got != other {
		t.Errorf("another refusal: %v", got)
	}
	if got := withStoreClockAdvice(sshca.KindHashicorp, window); !errors.Is(got, sshca.ErrEndsAfterAsked) || !strings.Contains(got.Error(), "clock") {
		t.Errorf("a store's window: %v", got)
	}
}

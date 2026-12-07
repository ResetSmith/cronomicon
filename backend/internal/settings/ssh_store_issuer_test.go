package settings

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"net/url"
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
	// Two signatures: a shell run's and an Ansible run's (SC-10).
	signs := 0
	for _, c := range f.store.Calls() {
		if c == "POST /v1/ssh-a/sign/cronomicon" {
			signs++
		}
	}
	if signs != 2 {
		t.Errorf("%d signatures asked, want 2: %v", signs, f.store.Calls())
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
	if res.OK || !strings.Contains(strings.Join(res.Findings, "\n"), "3072 or more") {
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
	cert, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, r)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if ssh.FingerprintSHA256(cert.Cert.SignatureKey) != res.Fingerprint || cert.StoreSerial == "" || cert.Cert.KeyId != r.KeyID {
		t.Errorf("certificate %+v", cert)
	}

	// The store's serial disagrees with the certificate's: discarded.
	f.store.Mutate("ssh-a", func(m *fakessh.Mount) { m.SerialOverride = "1" })
	if _, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t)); !errors.Is(err, sshca.ErrIssued) {
		t.Errorf("a serial that disagrees: %v", err)
	}
	f.store.Mutate("ssh-a", func(m *fakessh.Mount) { m.SerialOverride = "" })

	// OpenBao's second config/ca replaces the CA: every signature now fails
	// and the notice stands.
	f.store.Mutate("ssh-a", func(m *fakessh.Mount) { m.CA = edCA(t) })
	if _, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t)); !errors.Is(err, sshca.ErrIssued) ||
		!strings.Contains(err.Error(), "another CA than the one recorded") {
		t.Fatalf("a replaced CA: %v", err)
	}
	if err := CheckSSHIssuers(f.ctx, f.pool); err != nil {
		t.Fatal(err)
	}
	if got := f.openNotices(t, "ag-a"); len(got) != 1 {
		t.Errorf("notices %v", got)
	}

	// Test signing again records the new CA; the old one is retired.
	res2, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-a"), "alice")
	if err != nil || res2.Fingerprint == res.Fingerprint {
		t.Fatalf("save again: %v %+v", err, res2)
	}
	cas, _ = ListAgencySSHCAs(f.ctx, f.pool, "ag-a")
	if len(cas) != 2 || cas[0].Fingerprint != res2.Fingerprint || cas[1].State != "retired" || cas[1].RetiredBy != "alice" {
		t.Errorf("CAs after the second save %+v", cas)
	}
	if _, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t)); err != nil {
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
	res3, _, err := SaveStoreSSHIssuer(f.ctx, f.pool, f.cfg, "ag-a", storeIn(sshca.SlotActive, "ssh-a"), "alice")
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
	if _, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotNext, sshRequest(t)); err != nil {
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
	if _, _, err := IssueSSHCertificate(f.ctx, f.pool, f.cfg, "ag-a", sshca.SlotActive, sshRequest(t)); !errors.Is(err, sshca.ErrIssuerUnusable) ||
		!errors.Is(err, ErrIssuerNeedsOwnVault) {
		t.Errorf("no connection: %v", err)
	}
}

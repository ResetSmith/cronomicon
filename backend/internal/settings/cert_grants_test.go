package settings

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// newGrantFix: ag-a and ag-b with a scope each (web-a, web-b), two agents of
// ag-a (rn-1, rn-2), one of ag-b (rn-b), and the local runner.
func newGrantFix(t *testing.T) *sshCAFix {
	t.Helper()
	f := newSSHCAFix(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := f.pool.ExecContext(f.ctx, q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	for _, sc := range [][2]string{{"sc-a", "web-a"}, {"sc-b", "web-b"}} {
		exec(`INSERT INTO scopes(id, name, source, created_at) VALUES(?, ?, 'cronomicon', 't')`, sc[0], sc[1])
	}
	exec(`INSERT INTO scope_agencies(scope_id, agency_id) VALUES('sc-a', 'ag-a'), ('sc-b', 'ag-b')`)
	for _, r := range [][3]string{{"rn-1", "agent-1", "ag-a"}, {"rn-2", "agent-2", "ag-a"}, {"rn-b", "agent-b", "ag-b"}} {
		exec(`INSERT INTO runners(id, name, status, registered_at, created_at, owner_agency) VALUES(?, ?, 'online', 't', 't', ?)`, r[0], r[1], r[2])
	}
	return f
}

// seedIssued writes a ledger row as the issuance route will: a certificate to
// runner on scope for principals, ending at validBefore.
func (f *sshCAFix) seedIssued(t *testing.T, id, runner, scope, principals string, validBefore time.Time) {
	t.Helper()
	if _, err := f.pool.ExecContext(f.ctx, `
		INSERT INTO ssh_cert_issuances (id, at, agency_id, issuer, slot, ca_fingerprint, serial, key_id, public_key,
		       principals, valid_after, valid_before, purpose, runner_id, scope_id)
		VALUES (?, 't', 'ag-a', 'builtin', 'active', 'SHA256:x', ?, 'k', 'ssh-ed25519 AAAA', ?, 't', ?, 'run', ?, ?)`,
		id, id, principals, validBefore.UTC().Format(time.RFC3339), runner, scope); err != nil {
		t.Fatal(err)
	}
}

func (f *sshCAFix) revoked(t *testing.T) string {
	t.Helper()
	rows, err := f.pool.QueryContext(f.ctx, `SELECT id FROM ssh_cert_issuances WHERE revoked_at IS NOT NULL ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		out = append(out, s)
	}
	return strings.Join(out, ",")
}

// SC-9: a grant names a login on a scope of the runner's agency, or on every
// scope of it; the list is replaced whole; the local runner, another agency's
// scope and a name that is not a login are refused.
func TestSC3_GrantsAreTheRunnersAgencys(t *testing.T) {
	f := newGrantFix(t)
	ch, err := SetRunnerCertGrants(f.ctx, f.pool, "rn-1", []CertGrantInput{{ScopeID: "sc-a", Principal: "deploy"}, {ScopeID: "", Principal: "ansible"}}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Added) != 2 || len(ch.Removed) != 0 {
		t.Errorf("change %+v", ch)
	}
	got, _ := ListRunnerCertGrants(f.ctx, f.pool, "rn-1")
	if len(got) != 2 || got[0].Principal != "ansible" || got[0].ScopeName != "" || got[1].ScopeName != "web-a" || got[1].AgencyID != "ag-a" || got[1].RunnerName != "agent-1" {
		t.Errorf("grants %+v", got)
	}
	var n int
	_ = f.pool.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM change_log WHERE action = 'certificate grants' AND agency_id = 'ag-a'`).Scan(&n)
	if n != 1 {
		t.Errorf("%d change-log rows", n)
	}
	for name, c := range map[string]struct {
		runner string
		want   []CertGrantInput
	}{
		"another agency's scope": {"rn-1", []CertGrantInput{{ScopeID: "sc-b", Principal: "deploy"}}},
		"a scope that is not":    {"rn-1", []CertGrantInput{{ScopeID: "sc-zz", Principal: "deploy"}}},
		"a list for a login":     {"rn-1", []CertGrantInput{{ScopeID: "sc-a", Principal: "a,b"}}},
		"a space":                {"rn-1", []CertGrantInput{{ScopeID: "sc-a", Principal: "a b"}}},
		"twice":                  {"rn-1", []CertGrantInput{{ScopeID: "sc-a", Principal: "x"}, {ScopeID: "sc-a", Principal: "x"}}},
		"the local runner":       {localRunnerIDForTest(t, f), []CertGrantInput{{ScopeID: "", Principal: "deploy"}}},
	} {
		if _, err := SetRunnerCertGrants(f.ctx, f.pool, c.runner, c.want, "alice"); !errors.Is(err, ErrValidation) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := SetRunnerCertGrants(f.ctx, f.pool, "rn-gone", nil, "alice"); !errors.Is(err, ErrRunnerNotFound) {
		t.Errorf("no runner: %v", err)
	}
}

// localRunnerIDForTest makes the local runner's row (kind server), as the
// server's start does.
func localRunnerIDForTest(t *testing.T, f *sshCAFix) string {
	t.Helper()
	if _, err := f.pool.ExecContext(f.ctx, `INSERT INTO runners(id, name, kind, status, registered_at, created_at, owner_agency)
		VALUES('rn-local', 'local', 'server', 'online', 't', 't', 'ag-a')`); err != nil {
		t.Fatal(err)
	}
	return "rn-local"
}

// SC-15: removing a grant stamps the runner's unexpired certificates under it
// revoked, and not one another kept grant still covers, nor an expired one,
// nor another runner's.
func TestSC3_RemovingAGrantRevokes(t *testing.T) {
	f := newGrantFix(t)
	if _, err := SetRunnerCertGrants(f.ctx, f.pool, "rn-1", []CertGrantInput{
		{ScopeID: "sc-a", Principal: "deploy"}, {ScopeID: "sc-a", Principal: "ops"}, {ScopeID: "", Principal: "ansible"}}, "alice"); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour)
	f.seedIssued(t, "c1-deploy", "rn-1", "sc-a", `["deploy"]`, later)
	f.seedIssued(t, "c2-ops", "rn-1", "sc-a", `["ops"]`, later)
	f.seedIssued(t, "c3-ansible", "rn-1", "sc-a", `["ansible"]`, later)
	f.seedIssued(t, "c4-deploy-expired", "rn-1", "sc-a", `["deploy"]`, time.Now().Add(-time.Minute))
	f.seedIssued(t, "c5-other-runner", "rn-2", "sc-a", `["deploy"]`, later)

	// deploy@web-a goes: its certificate is revoked; ops@web-a stays.
	ch, err := SetRunnerCertGrants(f.ctx, f.pool, "rn-1", []CertGrantInput{
		{ScopeID: "sc-a", Principal: "ops"}, {ScopeID: "", Principal: "ansible"}}, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if ch.Revoked != 1 || f.revoked(t) != "c1-deploy" {
		t.Errorf("revoked %d: %s", ch.Revoked, f.revoked(t))
	}
	var by string
	_ = f.pool.QueryRowContext(f.ctx, `SELECT revoked_by FROM ssh_cert_issuances WHERE id = 'c1-deploy'`).Scan(&by)
	if by != "bob" {
		t.Errorf("revoked by %q", by)
	}

	// ops@web-a goes, but ops on every scope is granted in the same change:
	// still covered, nothing stamped.
	if _, err := SetRunnerCertGrants(f.ctx, f.pool, "rn-1", []CertGrantInput{
		{ScopeID: "", Principal: "ops"}, {ScopeID: "", Principal: "ansible"}}, "bob"); err != nil {
		t.Fatal(err)
	}
	if f.revoked(t) != "c1-deploy" {
		t.Errorf("a covered certificate was stamped: %s", f.revoked(t))
	}
	// Every grant goes.
	if _, err := SetRunnerCertGrants(f.ctx, f.pool, "rn-1", []CertGrantInput{}, "bob"); err != nil {
		t.Fatal(err)
	}
	if f.revoked(t) != "c1-deploy,c2-ops,c3-ansible" {
		t.Errorf("after every grant went: %s", f.revoked(t))
	}
}

// SC-9: a change of the runner's owner drops its grants and stamps every
// unexpired certificate of it, on every scope (migration 1810's trigger).
func TestSC3_AnOwnerChangeDropsGrantsAndRevokes(t *testing.T) {
	f := newGrantFix(t)
	if _, err := SetRunnerCertGrants(f.ctx, f.pool, "rn-1", []CertGrantInput{{ScopeID: "", Principal: "deploy"}}, "alice"); err != nil {
		t.Fatal(err)
	}
	f.seedIssued(t, "c1", "rn-1", "sc-a", `["deploy"]`, time.Now().Add(time.Hour))
	f.seedIssued(t, "c2-expired", "rn-1", "sc-a", `["deploy"]`, time.Now().Add(-time.Minute))
	if _, err := f.pool.ExecContext(f.ctx, `UPDATE runners SET owner_agency = 'ag-b' WHERE id = 'rn-1'`); err != nil {
		t.Fatal(err)
	}
	if got, _ := ListRunnerCertGrants(f.ctx, f.pool, "rn-1"); len(got) != 0 {
		t.Errorf("grants after the owner changed: %+v", got)
	}
	if f.revoked(t) != "c1" {
		t.Errorf("revoked: %s", f.revoked(t))
	}
}

// SC-25: source addresses as sshd reads source-address.
func TestSC3_SourceAddresses(t *testing.T) {
	got, err := NormalizeCertSourceAddresses([]string{" 10.0.0.0/8", "192.0.2.10", "2001:db8::/32", "192.0.2.10", "::1"})
	if err != nil || strings.Join(got, ",") != "10.0.0.0/8,192.0.2.10,2001:db8::/32,::1" {
		t.Errorf("%v %v", got, err)
	}
	for _, bad := range []string{"host.example", "10.0.0.1/8", "10.0.0.0/33", "", "*"} {
		if _, err := NormalizeCertSourceAddresses([]string{bad}); !errors.Is(err, ErrValidation) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	f := newGrantFix(t)
	if _, err := SetRunnerCertSourceAddresses(f.ctx, f.pool, "rn-1", []string{"198.51.100.0/24"}, "alice"); err != nil {
		t.Fatal(err)
	}
	if got, _ := RunnerCertSourceAddresses(f.ctx, f.pool, "rn-1"); strings.Join(got, ",") != "198.51.100.0/24" {
		t.Errorf("stored %v", got)
	}
}

// SC-25's notice: one per agency, naming its granted runners with no
// addresses; resolved as addresses are entered.
func TestSC3_TheSourceAddressNotice(t *testing.T) {
	f := newGrantFix(t)
	for _, r := range []string{"rn-1", "rn-2"} {
		if _, err := SetRunnerCertGrants(f.ctx, f.pool, r, []CertGrantInput{{Principal: "deploy"}}, "alice"); err != nil {
			t.Fatal(err)
		}
	}
	check := func() string {
		t.Helper()
		if err := CheckCertSourceAddresses(f.ctx, f.pool); err != nil {
			t.Fatal(err)
		}
		var d string
		_ = f.pool.QueryRowContext(f.ctx, `SELECT detail FROM notices WHERE kind = ? AND agency_id = 'ag-a' AND resolved_at IS NULL`,
			KindCertSourceAddressUnset).Scan(&d)
		return d
	}
	if d := check(); !strings.Contains(d, "agent-1, agent-2") {
		t.Errorf("detail %q", d)
	}
	for _, r := range []string{"rn-1", "rn-2"} {
		if _, err := SetRunnerCertSourceAddresses(f.ctx, f.pool, r, []string{"10.0.0.0/8"}, "alice"); err != nil {
			t.Fatal(err)
		}
	}
	if d := check(); d != "" {
		t.Errorf("still noticed: %q", d)
	}
}


// The review of SC3b: Replace from a live runner revokes its certificates of
// the agency and is logged (finding 2); a grant whose scope has gone is
// listed as such and does not block an edit that keeps it (finding 5); the
// local runner takes no source addresses (finding 8).
func TestSC3_TheReviewOfSC3b(t *testing.T) {
	f := newGrantFix(t)
	if _, err := SetRunnerCertGrants(f.ctx, f.pool, "rn-1", []CertGrantInput{{ScopeID: "sc-a", Principal: "deploy"}}, "alice"); err != nil {
		t.Fatal(err)
	}
	f.seedIssued(t, "c1", "rn-1", "sc-a", `["deploy"]`, time.Now().Add(time.Hour))
	if _, err := ReplaceScopeRunner(f.ctx, f.pool, "rn-1", "rn-2", "bob"); err != nil {
		t.Fatal(err)
	}
	if f.revoked(t) != "c1" {
		t.Errorf("revoked after Replace: %q", f.revoked(t))
	}
	var n int
	_ = f.pool.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM change_log WHERE action = 'certificate grants' AND details LIKE '%handed over%'`).Scan(&n)
	if n != 1 {
		t.Errorf("%d change-log rows for the hand-over", n)
	}

	// rn-2 now holds deploy@web-a. The scope goes: the grant is shown gone,
	// and an edit that keeps it and adds another passes.
	if _, err := f.pool.ExecContext(f.ctx, `DELETE FROM scopes WHERE id = 'sc-a'`); err != nil {
		t.Fatal(err)
	}
	got, _ := ListRunnerCertGrants(f.ctx, f.pool, "rn-2")
	if len(got) != 1 || !got[0].ScopeGone {
		t.Fatalf("grants %+v", got)
	}
	if _, err := SetRunnerCertGrants(f.ctx, f.pool, "rn-2", []CertGrantInput{{ScopeID: "sc-a", Principal: "deploy"}, {ScopeID: "", Principal: "ops"}}, "alice"); err != nil {
		t.Errorf("an edit keeping a gone scope's grant: %v", err)
	}
	if _, err := SetRunnerCertSourceAddresses(f.ctx, f.pool, localRunnerIDForTest(t, f), []string{"10.0.0.0/8"}, "alice"); !errors.Is(err, ErrLocalRunnerNoCertificates) {
		t.Errorf("the local runner's addresses: %v", err)
	}
}

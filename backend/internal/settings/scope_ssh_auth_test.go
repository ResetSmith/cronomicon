package settings

import (
	"errors"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/sshca"
)

// SC-8: the switch to certificates is refused, in the order a person fixes
// them, while certificates are off, while the agency has no issuer, when the
// scope lists no hosts, when a host is behind a bastion and when a bound
// runner holds no grant; it then passes, and switching back always does.
func TestSC3_TheScopesSwitch(t *testing.T) {
	f := newGrantFix(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := f.pool.ExecContext(f.ctx, q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	try := func(want error) {
		t.Helper()
		_, err := SetScopeSSHAuth(f.ctx, f.pool, "sc-a", SSHAuthCertificate, "alice")
		if want == nil && err != nil || want != nil && !errors.Is(err, want) {
			t.Fatalf("switch: %v, want %v", err, want)
		}
	}
	if err := writeSSHCertificatesEnabled(f.ctx, f.pool, false, "root", "t"); err != nil {
		t.Fatal(err)
	}
	try(ErrSSHCertificatesOff)
	if err := writeSSHCertificatesEnabled(f.ctx, f.pool, true, "root", "t"); err != nil {
		t.Fatal(err)
	}
	try(ErrNoSSHIssuer)
	f.create(t, "ag-a", sshca.SlotActive, "")
	try(ErrScopeListsNoHosts)
	exec(`INSERT INTO scope_hosts (scope_id, host) VALUES ('sc-a', 'web1'), ('sc-a', 'web2')`)
	exec(`INSERT INTO ssh_hosts (id, hostname, address, port, username, via, scope_id, owner_agency, created_at)
		VALUES ('h-web2', 'web2', '10.0.0.2', 22, 'deploy', 'jump-1', 'sc-a', 'ag-a', 't')`)
	_, err := SetScopeSSHAuth(f.ctx, f.pool, "sc-a", SSHAuthCertificate, "alice")
	var bastion *ErrBastionHostNeedsKey
	if !errors.As(err, &bastion) || strings.Join(bastion.Hosts, ",") != "web2" {
		t.Fatalf("a host behind a bastion: %v", err)
	}
	exec(`UPDATE ssh_hosts SET via = NULL WHERE id = 'h-web2'`)
	exec(`INSERT INTO scope_runners (scope_id, runner_id, runner_name, bound_at) VALUES ('sc-a', 'rn-1', 'agent-1', 't')`)
	_, err = SetScopeSSHAuth(f.ctx, f.pool, "sc-a", SSHAuthCertificate, "alice")
	var ungranted *ErrBoundRunnerWithoutGrant
	if !errors.As(err, &ungranted) || strings.Join(ungranted.Runners, ",") != "agent-1" {
		t.Fatalf("a bound runner with no grant: %v", err)
	}
	if _, err := SetRunnerCertGrants(f.ctx, f.pool, "rn-1", []CertGrantInput{{ScopeID: "sc-a", Principal: "deploy"}}, "alice"); err != nil {
		t.Fatal(err)
	}
	sc, err := SetScopeSSHAuth(f.ctx, f.pool, "sc-a", SSHAuthCertificate, "alice")
	if err != nil || sc.SSHAuth != SSHAuthCertificate {
		t.Fatalf("the switch: %v %+v", err, sc)
	}
	var n int
	_ = f.pool.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM change_log WHERE action = 'ssh-auth' AND agency_id = 'ag-a'`).Scan(&n)
	if n != 1 {
		t.Errorf("%d change-log rows", n)
	}
	// Off afterwards stops nothing a switched scope has (SC-18), and
	// switching back to keys is always allowed.
	if err := writeSSHCertificatesEnabled(f.ctx, f.pool, false, "root", "t"); err != nil {
		t.Fatal(err)
	}
	if sc, err := SetScopeSSHAuth(f.ctx, f.pool, "sc-a", SSHAuthKey, "alice"); err != nil || sc.SSHAuth != SSHAuthKey {
		t.Errorf("back to keys: %v", err)
	}
	if _, err := SetScopeSSHAuth(f.ctx, f.pool, "sc-a", "password", "alice"); !errors.Is(err, ErrValidation) {
		t.Errorf("another value: %v", err)
	}
}

// SC-8: a certificate scope stays in its agency (both writers refuse, and
// the trigger holds for any other), and is not renamed or deleted while runs
// wait under its name.
func TestSC3_ACertificateScopeStays(t *testing.T) {
	f := newGrantFix(t)
	if _, err := f.pool.ExecContext(f.ctx, `UPDATE scopes SET ssh_auth = 'certificate' WHERE id = 'sc-a'`); err != nil {
		t.Fatal(err)
	}
	b := "ag-b"
	if _, err := SetScopeAgency(f.ctx, f.pool, "sc-a", &b, "root"); !errors.Is(err, ErrCertificateScopeFixed) {
		t.Errorf("SetScopeAgency: %v", err)
	}
	if err := SetAgencyMembership(f.ctx, f.pool, MemberScope, []AgencyMembership{{ID: "sc-a", AgencyIDs: []string{"ag-b"}}}, "root"); !errors.Is(err, ErrCertificateScopeFixed) {
		t.Errorf("SetAgencyMembership: %v", err)
	}
	if _, err := f.pool.ExecContext(f.ctx, `UPDATE scopes SET owner_agency = 'ag-b' WHERE id = 'sc-a'`); err == nil ||
		!strings.Contains(err.Error(), "certificate_scope_fixed") {
		t.Errorf("a raw move: %v", err)
	}
	// Runs waiting under its name hold its name.
	if _, err := f.pool.ExecContext(f.ctx, `INSERT INTO runs (id, job_name, run_type, scope, status, triggered_by, trigger_kind, executor, agencies_json, created_at)
		VALUES ('run-1', 'deploy', 'bash', 'web-a', 'queued', 't', 'manual', 'runner', '["AG-A"]', 't')`); err != nil {
		t.Fatal(err)
	}
	busy, err := boundScopeBusy(f.ctx, f.pool, "sc-a", "web-a")
	if err != nil || busy == nil || busy.Queued != 1 {
		t.Errorf("busy: %+v %v", busy, err)
	}
}

// The review of SC3c: a write that leaves a certificate scope where it is
// succeeds through both writers (finding 1); the trigger refuses a move in
// the statement that also switches it back (finding 6); a runner that could
// never take the scope's runs is not bound to it (finding 2).
func TestSC3_TheReviewOfSC3c(t *testing.T) {
	f := newGrantFix(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := f.pool.ExecContext(f.ctx, q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	exec(`UPDATE scopes SET ssh_auth = 'certificate' WHERE id = 'sc-a'`)
	a := "ag-a"
	if sc, err := SetScopeAgency(f.ctx, f.pool, "sc-a", &a, "root"); err != nil || sc == nil || sc.SSHAuth != SSHAuthCertificate {
		t.Errorf("SetScopeAgency to its own agency: %v %+v", err, sc)
	}
	if err := SetAgencyMembership(f.ctx, f.pool, MemberScope, []AgencyMembership{{ID: "sc-a", AgencyIDs: []string{"ag-a"}}, {ID: "sc-b", AgencyIDs: []string{"ag-b"}}}, "root"); err != nil {
		t.Errorf("SetAgencyMembership leaving it where it is: %v", err)
	}
	if _, err := f.pool.ExecContext(f.ctx, `UPDATE scopes SET owner_agency = 'ag-b', ssh_auth = 'key' WHERE id = 'sc-a'`); err == nil {
		t.Error("a move in the statement that switches back passed the trigger")
	}

	// Binding: an ungranted agent and the local runner are refused; a granted one is bound.
	_, err := SetScopeRunners(f.ctx, f.pool, "sc-a", []string{"rn-1"}, "root", nil)
	var ungranted *ErrBoundRunnerWithoutGrant
	if !errors.As(err, &ungranted) || ungranted.Runners[0] != "agent-1" {
		t.Errorf("an ungranted runner: %v", err)
	}
	if _, err := SetScopeRunners(f.ctx, f.pool, "sc-a", []string{localRunnerIDForTest(t, f)}, "root", nil); !errors.As(err, &ungranted) {
		t.Errorf("the local runner: %v", err)
	}
	if _, err := SetRunnerCertGrants(f.ctx, f.pool, "rn-1", []CertGrantInput{{ScopeID: "sc-a", Principal: "deploy"}}, "root"); err != nil {
		t.Fatal(err)
	}
	if _, err := SetScopeRunners(f.ctx, f.pool, "sc-a", []string{"rn-1"}, "root", nil); err != nil {
		t.Errorf("a granted runner: %v", err)
	}
	// Replace onto the local runner is refused for a certificate scope.
	if _, err := ReplaceScopeRunner(f.ctx, f.pool, "rn-1", "rn-local", "root"); !errors.As(err, &ungranted) {
		t.Errorf("Replace onto the local runner: %v", err)
	}
}

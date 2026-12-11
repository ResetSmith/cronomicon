package settings

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/hostkeys"
	"github.com/ResetSmith/cronomicon/internal/notices"
)

// The local runner's plan for a scope names each host record's address — for
// the scan and for the coverage (every host is dialled directly since 2.6.0
// removed bastions). And the standing notice: while the local runner is on, a scope whose runs it
// takes and whose hosts it has no approved key for is reported, with the hosts,
// until the keys are approved (or the scope goes to an agent).
func TestTheLocalRunnersPlanAndItsMissingKeysNotice(t *testing.T) {
	database := newTestDB(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := database.Exec(q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	localID, _, err := EnsureLocalRunner(ctx, database, true, 4)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'Finance', 't')`)
	exec(`INSERT INTO scopes (id, name, source, created_at) VALUES ('sc-fin', 'fin-prod', 'git', 't')`)
	exec(`DELETE FROM scope_agencies WHERE scope_id = 'sc-fin'`)
	exec(`INSERT INTO scope_agencies (scope_id, agency_id) VALUES ('sc-fin', 'ag-fin')`)
	exec(`INSERT INTO runner_agencies (runner_id, agency_id) VALUES (?, 'ag-fin')`, localID)
	for _, h := range []string{"direct", "second", "third", "norecord"} {
		exec(`INSERT INTO scope_hosts (scope_id, host) VALUES ('sc-fin', ?)`, h)
	}
	host := func(id, name, addr string, port int) {
		exec(`INSERT INTO ssh_hosts (id, hostname, address, port, scope_id, source, created_by, created_at, last_modified_by, last_modified_at)
		      VALUES (?, ?, ?, ?, 'sc-fin', 'git', 't', 't', 't', 't')`, id, name, addr, port)
	}
	host("h1", "direct", "10.1.0.5", 22)
	host("h2", "second", "10.2.0.5", 22)
	host("h3", "third", "10.3.0.5", 2222)

	byHost := func(plan []hostkeys.ScopeHost) map[string]hostkeys.ScopeHost {
		out := map[string]hostkeys.ScopeHost{}
		for _, h := range plan {
			out[h.Host] = h
		}
		return out
	}
	plan, err := hostkeys.PlanScope(ctx, database, scopeOwnerForTest(t, database, "fin-prod"), "fin-prod")
	if err != nil {
		t.Fatal(err)
	}
	s := byHost(plan)
	if s["third"].Target != "10.3.0.5:2222" || s["third"].Pattern != "[10.3.0.5]:2222" {
		t.Errorf("a host on another port = %+v", s["third"])
	}
	if s["norecord"].Target != "" || s["norecord"].NotScannable == "" {
		t.Errorf("a host with no record = %+v, want it not scannable, with the reason", s["norecord"])
	}
	if s["direct"].Target != "10.1.0.5" || s["direct"].Pattern != "10.1.0.5" {
		t.Errorf("a directly reached host = %+v", s["direct"])
	}

	newKey := func() ssh.PublicKey {
		pub, _, _ := ed25519.GenerateKey(rand.Reader)
		k, _ := ssh.NewPublicKey(pub)
		return k
	}
	trust := func(pattern string) {
		k := newKey()
		exec(`INSERT INTO host_key_ledger (batch_id, runner_id, runner_name, host, key_type, fingerprint, known_hosts_line,
		                                   decision, source, actor, decided_at, delivered_at, confirmed_at)
		      VALUES ('t', ?, 'Local runner', ?, ?, ?, ?, 'approved', 'pasted', 't', 't', 't', 't')`,
			localID, pattern, k.Type(), ssh.FingerprintSHA256(k), pattern+" "+strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k))))
	}
	notices.SetLocalRunnerHostKeysCheck(hostkeys.LocalRunnerMissingKeys)
	t.Cleanup(func() { notices.SetLocalRunnerHostKeysCheck(nil) })
	open := func() (notices.Notice, bool) {
		t.Helper()
		if err := notices.RunChecks(ctx, database); err != nil {
			t.Fatalf("checks: %v", err)
		}
		all, err := notices.ListOpen(ctx, database)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range all {
			if n.Kind == notices.KindLocalRunnerHostKeys && n.Subject == "sc-fin" {
				return n, true
			}
		}
		return notices.Notice{}, false
	}

	// Off: it takes no run, so nothing fails for want of a key.
	if _, ok := open(); ok {
		t.Fatal("a missing-keys notice while the local runner is off")
	}
	exec(`UPDATE runners SET status = 'online' WHERE id = ?`, localID)
	n, ok := open()
	if !ok {
		t.Fatal("no notice although the local runner is on and trusts none of the scope's hosts")
	}
	// Three hosts it would dial (the one with no record is an agent's to reach by name).
	if n.AgencyID != "ag-fin" || !strings.Contains(n.Detail, "3 of the 3") || strings.Contains(n.Detail, "norecord") ||
		!strings.Contains(n.Detail, "direct") || !strings.Contains(n.Detail, "host_key_unverified") {
		t.Errorf("notice = %+v; want Finance's, naming the 3 hosts the server dials and the failure", n)
	}

	trust("10.1.0.5")
	trust("10.2.0.5")
	if n, ok := open(); !ok || !strings.Contains(n.Detail, "1 of the 3") || !strings.Contains(n.Detail, "third") ||
		strings.Contains(n.Detail, "direct,") {
		t.Errorf("with two keys approved: %+v (open=%v), want 1 of 3 still missing", n, ok)
	}
	// A key under the bare address does not cover a host on another port.
	trust("10.3.0.5")
	if n, ok := open(); !ok || !strings.Contains(n.Detail, "1 of the 3") {
		t.Errorf("a key for port 22 was counted for port 2222: %+v (open=%v)", n, ok)
	}
	// The scope goes to an agent: the local runner no longer takes its runs.
	exec(`INSERT INTO runners (id, name, status, registered_at, created_at, owner_agency) VALUES ('r-fin', 'r-fin', 'online', 't', 't', 'ag-fin')`)
	exec(`INSERT INTO scope_runners (scope_id, runner_id, runner_name, bound_at) VALUES ('sc-fin', 'r-fin', 'r-fin', 't')`)
	if _, ok := open(); ok {
		t.Error("still reported although the scope is bound to an agent")
	}
	// Back to the local runner; the last key approved closes it.
	exec(`DELETE FROM scope_runners WHERE scope_id = 'sc-fin'`)
	if _, ok := open(); !ok {
		t.Error("not reported again once the scope is unbound")
	}
	trust("[10.3.0.5]:2222")
	if _, ok := open(); ok {
		t.Error("still reported with every key approved")
	}
}

package notices_test

import (
	"context"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/notices"
)

// 2.7.0 (the deferred items' item 8): an agency with an agent on its own
// inventory and scopes that name no runner is told to bind them. Another
// agency, an agency whose own-inventory agent is gone, and a scope that names
// its runners are not listed; it clears when every scope is bound.
func TestAnOwnInventoryAgentsUnboundScopesAreToldToItsAgency(t *testing.T) {
	pool := open(t)
	ctx := context.Background()
	mustExec(t, pool, `INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'Finance', 't'), ('ag-tax', 'Tax', 't')`)
	runner := func(id, name, inventory, owner string) {
		t.Helper()
		mustExec(t, pool, `INSERT INTO runners (id, name, kind, status, os, capabilities, load, max_concurrent, version, registered_at, created_at, owner_agency, inventory)
		                   VALUES (?, ?, 'agent', 'online', 'Linux', '["bash"]', 0, 1, '1', 't', 't', ?, ?)`, id, name, owner, inventory)
	}
	runner("r-seg", "segment-agent", "local", "ag-fin")
	runner("r-dc", "dc-agent", "cronomicon", "ag-fin")
	runner("r-tax", "tax-agent", "cronomicon", "ag-tax")
	scope := func(id, name, agency string) {
		t.Helper()
		mustExec(t, pool, `INSERT INTO scopes (id, name, source, created_at) VALUES (?, ?, 'cronomicon', 't')`, id, name)
		mustExec(t, pool, `INSERT INTO scope_agencies (scope_id, agency_id) VALUES (?, ?)`, id, agency)
	}
	scope("sc-seg", "segment-hosts", "ag-fin")
	scope("sc-dc", "dc-hosts", "ag-fin")
	scope("sc-bound", "bound-hosts", "ag-fin")
	scope("sc-tax", "tax-hosts", "ag-tax")
	mustExec(t, pool, `INSERT INTO scope_runners (scope_id, runner_id, runner_name, bound_at) VALUES ('sc-bound', 'r-seg', 'segment-agent', 't')`)

	check := func() map[string]notices.Notice {
		t.Helper()
		if err := notices.RunChecks(ctx, pool); err != nil {
			t.Fatalf("checks: %v", err)
		}
		return openOf(t, pool, notices.KindLocalInventoryUnbound)
	}
	got := check()
	if len(got) != 1 {
		t.Fatalf("notices: %v; want one, Finance's", got)
	}
	n, ok := got["ag-fin"]
	if !ok || n.AgencyID != "ag-fin" {
		t.Fatalf("the notice is %+v; want it Finance's, subject ag-fin", got)
	}
	for _, want := range []string{"2 of Finance's scopes", "dc-hosts, segment-hosts", "segment-agent", "scope not found in local inventory", "working in Finance"} {
		if !strings.Contains(n.Detail, want) {
			t.Errorf("the detail does not say %q: %s", want, n.Detail)
		}
	}
	for _, not := range []string{"bound-hosts", "tax-hosts", "dc-agent"} {
		if strings.Contains(n.Detail, not) {
			t.Errorf("the detail names %s: %s", not, n.Detail)
		}
	}

	// Every scope bound: the notice clears.
	mustExec(t, pool, `INSERT INTO scope_runners (scope_id, runner_id, runner_name, bound_at) VALUES ('sc-seg', 'r-seg', 'segment-agent', 't'), ('sc-dc', 'r-dc', 'dc-agent', 't')`)
	if got := check(); len(got) != 0 {
		t.Errorf("after every scope was bound: %v; want none", got)
	}

	// A new unbound scope opens it again; the agent gone closes it.
	scope("sc-new", "new-hosts", "ag-fin")
	if got := check(); len(got) != 1 {
		t.Errorf("with a new unbound scope: %v; want one", got)
	}
	mustExec(t, pool, `DELETE FROM runners WHERE id = 'r-seg'`)
	if got := check(); len(got) != 0 {
		t.Errorf("with the own-inventory agent gone: %v; want none", got)
	}
}

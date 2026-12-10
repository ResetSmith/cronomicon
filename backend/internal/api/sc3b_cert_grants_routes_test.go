package api_test

import (
	"net/http"
	"strings"
	"testing"
)

// 2.5.8 SC3b: a runner's certificate grants and source addresses are its
// owner's administrators' (requireRunnerAgency); the lists are replaced whole
// and an absent field is refused rather than read as "clear".
func TestSC3_TheGrantRoutes(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO runners (id, name, status, registered_at, created_at, owner_agency) VALUES ('rn-fin', 'fin-agent', 'online', 't', 't', 'ag:FIN')`)
	const base = "/api/v1/runners/rn-fin"

	for who, g := range map[string]string{"TAX's administrator": gTaxAdmin, "FIN's viewer": gFinViewer, "FIN's operator": gFinOperator} {
		for _, w := range []struct{ method, path, body string }{
			{http.MethodGet, base + "/cert-grants", ""},
			{http.MethodPut, base + "/cert-grants", `{"grants":[]}`},
			{http.MethodPut, base + "/cert-source-addresses", `{"addresses":[]}`},
		} {
			if rec := gateReq(t, h, w.method, w.path, g, w.body); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
				t.Errorf("%s: %s %s = %d", who, w.method, w.path, rec.Code)
			}
		}
	}
	if rec := gateReq(t, h, http.MethodPut, base+"/cert-grants", gFinAdmin, `{}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("no grants field = %d", rec.Code)
	}
	if rec := gateReq(t, h, http.MethodPut, base+"/cert-grants", gFinAdmin, `{"grants":[{"scopeId":"","principal":"deploy"}]}`); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"principal":"deploy"`) {
		t.Errorf("FIN's administrator granting = %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodPut, base+"/cert-source-addresses", gFinAdmin, `{"addresses":["host.example"]}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a host name = %d", rec.Code)
	}
	if rec := gateReq(t, h, http.MethodPut, base+"/cert-source-addresses", gFinAdmin, `{"addresses":["10.0.0.0/8"]}`); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"certSourceAddresses":["10.0.0.0/8"]`) {
		t.Errorf("addresses = %d %s", rec.Code, rec.Body)
	}
}

// The review of SC3b, finding 1: "Replace this runner" hands certificate
// grants over, so it needs authority over the replacement's agency even when
// the runner held nothing else. TAX's administrator may not move FIN's grants.
func TestSC3_ReplaceNeedsTheGrantsAgency(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO runners (id, name, status, registered_at, created_at, owner_agency) VALUES
		('rn-fin', 'fin-1', 'online', 't', 't', 'ag:FIN'), ('rn-fin2', 'fin-2', 'online', 't', 't', 'ag:FIN')`)
	exec(`INSERT INTO runner_cert_grants (runner_id, scope_id, principal, agency_id, granted_by, granted_at) VALUES ('rn-fin', '', 'deploy', 'ag:FIN', 't', 't')`)
	body := `{"fromRunnerId":"rn-fin","toRunnerId":"rn-fin2"}`
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/scope-runners/replace", gTaxAdmin, body); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Errorf("TAX's administrator replacing FIN's runner = %d %s", rec.Code, rec.Body)
	}
	var on string
	_ = pool.QueryRow(`SELECT runner_id FROM runner_cert_grants`).Scan(&on)
	if on != "rn-fin" {
		t.Fatalf("the grant moved to %s", on)
	}
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/scope-runners/replace", gFinAdmin, body); rec.Code != http.StatusOK {
		t.Errorf("FIN's administrator = %d %s", rec.Code, rec.Body)
	}
}

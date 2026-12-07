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

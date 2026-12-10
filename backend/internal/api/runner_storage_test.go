package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

// TestRefusingRunnersWithoutMemoryStorage: 2.5.7 RK-10 at the routes
// (question 233). An agency's administrator sets its switch; another agency's
// and a viewer may not; the built-in agency has none; the field is required.
// Only a global administrator sets the installation's override, and an
// agency's read says what holds for its runs.
func TestRefusingRunnersWithoutMemoryStorage(t *testing.T) {
	h, pool := gateServer(t)
	path := "/api/v1/agencies/ag:FIN/runner-storage"
	read := func(who string) (code int, st struct{ RefuseDiskStorage, InstallationRefuses, Effective bool }) {
		rec := gateReq(t, h, http.MethodGet, path, who, "")
		_ = json.Unmarshal(rec.Body.Bytes(), &st)
		return rec.Code, st
	}

	rec := gateReq(t, h, http.MethodPut, path, gFinAdmin, `{"refuseDiskStorage":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("FIN admin turns FIN's on: %d %s", rec.Code, rec.Body.String())
	}
	if code, st := read(gFinViewer); code != http.StatusOK || !st.RefuseDiskStorage || st.InstallationRefuses || !st.Effective {
		t.Errorf("FIN viewer reads: %d %+v", code, st)
	}
	var n int
	_ = pool.QueryRow(`SELECT COUNT(*) FROM change_log WHERE action = 'storage-refusal-set' AND agency_id = 'ag:FIN'`).Scan(&n)
	if n != 1 {
		t.Errorf("FIN change-log rows = %d, want 1", n)
	}

	wantCode(t, "no field", gateReq(t, h, http.MethodPut, path, gFinAdmin, `{}`), http.StatusUnprocessableEntity, "validation_failed")
	wantCode(t, "TAX admin on FIN", gateReq(t, h, http.MethodPut, path, gTaxAdmin, `{"refuseDiskStorage":false}`), http.StatusForbidden, "")
	wantCode(t, "FIN viewer", gateReq(t, h, http.MethodPut, path, gFinViewer, `{"refuseDiskStorage":false}`), http.StatusForbidden, "")
	wantCode(t, "the built-in agency", gateReq(t, h, http.MethodPut, "/api/v1/agencies/global/runner-storage", gRoot, `{"refuseDiskStorage":true}`),
		http.StatusUnprocessableEntity, "central_runs_nothing")
	if code, _ := read(gTaxAdmin); code != http.StatusNotFound {
		t.Errorf("TAX admin reads FIN's: %d, want 404", code)
	}

	// The installation's override.
	wantCode(t, "FIN admin sets the override", gateReq(t, h, http.MethodPut, "/api/v1/settings/runner-storage", gFinAdmin, `{"refuseDiskStorage":true}`), http.StatusForbidden, "")
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/settings/runner-storage", gRoot, `{"refuseDiskStorage":true}`); rec.Code != http.StatusOK {
		t.Fatalf("global admin sets the override: %d %s", rec.Code, rec.Body.String())
	}
	gateReq(t, h, http.MethodPut, path, gFinAdmin, `{"refuseDiskStorage":false}`)
	if _, st := read(gFinAdmin); st.RefuseDiskStorage || !st.InstallationRefuses || !st.Effective {
		t.Errorf("FIN off under the override: %+v, want effective", st)
	}
	if rec := gateReq(t, h, http.MethodGet, "/api/v1/settings/runner-storage", gRoot, ""); rec.Code != http.StatusOK || rec.Body.String() == "" {
		t.Errorf("global admin reads the override: %d %s", rec.Code, rec.Body.String())
	}
	wantCode(t, "FIN admin reads the override", gateReq(t, h, http.MethodGet, "/api/v1/settings/runner-storage", gFinAdmin, ""), http.StatusForbidden, "")
}

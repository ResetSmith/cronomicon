package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

// 2.5.6 ON-5, ON-6: the allowed Git hosts list can be switched off, by a
// global administrator only (the general settings' route), and the card can
// ask which connected repositories a list would stop.
func TestON3_TheAllowedHostsSwitchIsAGlobalAdministrators(t *testing.T) {
	h, _ := repoGateServer(t)

	// An administrator of one agency changes nothing installation-wide.
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/settings/general", gFinAdmin, `{"gitAllowedHostsEnforced":false}`); rec.Code != http.StatusForbidden {
		t.Fatalf("an agency's administrator switching the list off = %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodGet, "/api/v1/settings/git-allowed-hosts/outside", gFinAdmin, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("an agency's administrator reading what a list would stop = %d %s", rec.Code, rec.Body)
	}

	// With the list on, an unlisted host is refused at connect.
	connect := func() *http.Response {
		rec := gateReq(t, h, http.MethodPut, "/api/v1/agencies/ag:FIN/git-repo", gRoot,
			`{"repoUrl":"https://other.example.net/fin/defs.git","pat":"glpat-fin-1234"}`)
		return rec.Result()
	}
	if res := connect(); res.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("connect to an unlisted host with the list on = %d, want 422", res.StatusCode)
	}

	// A global administrator switches it off; every session reads that it is.
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/settings/general", gRoot, `{"gitAllowedHostsEnforced":false}`); rec.Code != http.StatusOK {
		t.Fatalf("a global administrator switching the list off = %d %s", rec.Code, rec.Body)
	}
	rec := gateReq(t, h, http.MethodGet, "/api/v1/settings/general", gFinViewer, "")
	var gs struct {
		GitAllowedHostsEnforced *bool    `json:"gitAllowedHostsEnforced"`
		GitAllowedHosts         []string `json:"gitAllowedHosts"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &gs) != nil || gs.GitAllowedHostsEnforced == nil || *gs.GitAllowedHostsEnforced {
		t.Fatalf("the general settings after switching off = %d %s", rec.Code, rec.Body)
	}
	if len(gs.GitAllowedHosts) == 0 {
		t.Errorf("the list was not kept while off: %v", gs.GitAllowedHosts)
	}

	// Off, the same host is not refused by the list.
	if res := connect(); res.StatusCode != http.StatusCreated && res.StatusCode != http.StatusOK {
		t.Fatalf("connect to an unlisted host with the list off = %d, want it connected", res.StatusCode)
	}

	// The card's question: which connected repositories a list would stop.
	rec = gateReq(t, h, http.MethodGet, "/api/v1/settings/git-allowed-hosts/outside?host=git.example.com", gRoot, "")
	var out struct {
		Items []struct{ AgencyID, Host string }
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || len(out.Items) != 1 ||
		out.Items[0].AgencyID != "ag:FIN" || out.Items[0].Host != "other.example.net" {
		t.Fatalf("outside [git.example.com] = %d %s, want Finance's repository", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodGet, "/api/v1/settings/git-allowed-hosts/outside?host=other.example.net", gRoot, ""); rec.Code != http.StatusOK ||
		json.Unmarshal(rec.Body.Bytes(), &out) != nil || len(out.Items) != 0 {
		t.Fatalf("outside [other.example.net] = %d %s, want none", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodGet, "/api/v1/settings/git-allowed-hosts/outside?host=https://x", gRoot, ""); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("outside a bad entry = %d %s, want 422", rec.Code, rec.Body)
	}
}

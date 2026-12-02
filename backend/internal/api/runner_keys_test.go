package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// keysByRunnerServer is the two-agency cast with keys and runners for 2.5.7's
// keys by runner (RK1): a key of FIN's, TAX's and the administration's, a key
// from before 2.3.0 still shared by FIN (its owner) with TAX, two runners of
// FIN's and one of TAX's.
func keysByRunnerServer(t *testing.T) (http.Handler, func(string, ...any) int) {
	t.Helper()
	h, pool := gateServerSeeded(t, nil, func(exec func(string, ...any)) {
		ts := "2026-11-30T00:00:00Z"
		for _, k := range [][3]string{{"k-fin", "finkey", "ag:FIN"}, {"k-tax", "taxkey", "ag:TAX"}, {"k-admin", "adminkey", "global"}, {"k-legacy", "legacykey", "ag:FIN"}} {
			exec(`INSERT INTO ssh_credentials (id, label, source, created_by, created_at, last_modified_by, last_modified_at, owner_agency) VALUES (?, ?, 'stored', 'seed', ?, 'seed', ?, ?)`, k[0], k[1], ts, ts, k[2])
			if k[2] != "global" {
				exec(`INSERT INTO ssh_credential_agencies (credential_id, agency_id) VALUES (?, ?)`, k[0], k[2])
			}
		}
		exec(`INSERT INTO ssh_credential_agencies (credential_id, agency_id) VALUES ('k-legacy', 'ag:TAX')`)
		exec(`INSERT INTO runners (id, name, status, registered_at, created_at, owner_agency) VALUES
		        ('rn-fin1', 'fin-1', 'online', ?, ?, 'ag:FIN'),
		        ('rn-fin2', 'fin-2', 'online', ?, ?, 'ag:FIN'),
		        ('rn-tax', 'tax-1', 'online', ?, ?, 'ag:TAX')`, ts, ts, ts, ts, ts, ts)
	})
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	return h, count
}

func wantCode(t *testing.T, what string, rec interface {
	Result() *http.Response
}, code int, errCode string) {
	t.Helper()
	res := rec.Result()
	var body struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(res.Body).Decode(&body)
	if res.StatusCode != code || (errCode != "" && body.Code != errCode) {
		t.Errorf("%s: %d %q, want %d %q", what, res.StatusCode, body.Code, code, errCode)
	}
}

// TestAssigningAKeysRunners: RK-1 to RK-4 at the route. Its own agency's
// administrator assigns a key to its runners; the list is required; another
// agency's runner and a runner that does not exist get one refusal; another
// agency's administrator does not see the key; a viewer changes nothing.
func TestAssigningAKeysRunners(t *testing.T) {
	h, count := keysByRunnerServer(t)
	path := "/api/v1/ssh/credentials/k-fin/runners"

	rec := gateReq(t, h, http.MethodPut, path, gFinAdmin, `{"runnerIds":["rn-fin1"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("FIN admin assigns FIN's runner: %d %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Restricted bool `json:"restricted"`
		CanAssign  bool `json:"canAssign"`
		Runners    []struct {
			RunnerID   string `json:"runnerId"`
			RunnerName string `json:"runnerName"`
		} `json:"runners"`
		Added []string `json:"added"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Restricted || !got.CanAssign || len(got.Runners) != 1 || got.Runners[0].RunnerName != "fin-1" || len(got.Added) != 1 {
		t.Fatalf("answer: %+v", got)
	}
	if n := count(`SELECT COUNT(*) FROM change_log WHERE category = 'SSH Keys' AND action = 'runners assigned' AND agency_id = 'ag:FIN'`); n != 1 {
		t.Errorf("change log rows under FIN = %d, want 1", n)
	}

	wantCode(t, "no runnerIds", gateReq(t, h, http.MethodPut, path, gFinAdmin, `{}`), http.StatusUnprocessableEntity, "validation_failed")
	wantCode(t, "TAX's runner", gateReq(t, h, http.MethodPut, path, gFinAdmin, `{"runnerIds":["rn-tax"]}`), http.StatusUnprocessableEntity, "runner_other_agency")
	wantCode(t, "no such runner", gateReq(t, h, http.MethodPut, path, gFinAdmin, `{"runnerIds":["rn-nope"]}`), http.StatusUnprocessableEntity, "runner_other_agency")
	wantCode(t, "TAX admin on FIN's key", gateReq(t, h, http.MethodPut, path, gTaxAdmin, `{"runnerIds":["rn-tax"]}`), http.StatusNotFound, "")
	wantCode(t, "FIN viewer", gateReq(t, h, http.MethodPut, path, gFinViewer, `{"runnerIds":[]}`), http.StatusForbidden, "")
	wantCode(t, "all-viewer", gateReq(t, h, http.MethodPut, path, gAllViewer, `{"runnerIds":[]}`), http.StatusForbidden, "")
	if n := count(`SELECT COUNT(*) FROM runner_keys WHERE credential_id = 'k-fin'`); n != 1 {
		t.Errorf("refused writes changed the assignments: %d rows, want 1", n)
	}

	// Reads: the key's agency's people, 404 to anyone else.
	rec = gateReq(t, h, http.MethodGet, path, gFinViewer, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"canAssign":false`) {
		t.Errorf("FIN viewer reads: %d %s, want 200 with canAssign false", rec.Code, rec.Body.String())
	}
	wantCode(t, "TAX admin reads FIN's key", gateReq(t, h, http.MethodGet, path, gTaxAdmin, ""), http.StatusNotFound, "")

	// A runner's assigned keys: its owner's administrators'.
	rec = gateReq(t, h, http.MethodGet, "/api/v1/runners/rn-fin1/keys", gFinAdmin, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"label":"finkey"`) {
		t.Errorf("FIN admin reads rn-fin1's keys: %d %s", rec.Code, rec.Body.String())
	}
	if rec := gateReq(t, h, http.MethodGet, "/api/v1/runners/rn-fin1/keys", gTaxAdmin, ""); rec.Code == http.StatusOK {
		t.Errorf("TAX admin read FIN's runner's keys: %s", rec.Body.String())
	}
}

// TestAKeySharedSinceBefore230NeedsEveryAgency: RK-4. Restricting a key FIN
// owns but still shares with TAX takes it from TAX too, so FIN's administrator
// alone may not; a global administrator may. The keys list says so per row.
// A key the administration holds is assigned by nobody (RK-3).
func TestAKeySharedSinceBefore230NeedsEveryAgency(t *testing.T) {
	h, _ := keysByRunnerServer(t)
	wantCode(t, "FIN admin restricts the shared key",
		gateReq(t, h, http.MethodPut, "/api/v1/ssh/credentials/k-legacy/runners", gFinAdmin, `{"runnerIds":["rn-fin1"]}`), http.StatusForbidden, "")
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/ssh/credentials/k-legacy/runners", gRoot, `{"runnerIds":["rn-fin1"]}`); rec.Code != http.StatusOK {
		t.Errorf("global admin restricts the shared key: %d %s", rec.Code, rec.Body.String())
	}
	wantCode(t, "the administration's key",
		gateReq(t, h, http.MethodPut, "/api/v1/ssh/credentials/k-admin/runners", gRoot, `{"runnerIds":[]}`), http.StatusUnprocessableEntity, "key_held_by_administration")

	rec := gateReq(t, h, http.MethodGet, "/api/v1/ssh/credentials", gFinAdmin, "")
	var rows []struct {
		ID               string `json:"id"`
		CanAssign        bool   `json:"canAssign"`
		RunnerRestricted bool   `json:"runnerRestricted"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
		t.Fatalf("list: %v %s", err, rec.Body.String())
	}
	flags := map[string]bool{}
	for _, r := range rows {
		flags[r.ID] = r.CanAssign
	}
	if !flags["k-fin"] || flags["k-legacy"] {
		t.Errorf("FIN admin's canAssign: k-fin %v (want true), k-legacy %v (want false)", flags["k-fin"], flags["k-legacy"])
	}
}

// TestAKeyIsBornRestricted: question 234. A key created from 2.5.7 on reaches
// only the runners it is created with, and none when none are named; the
// runners are judged before anything is written.
func TestAKeyIsBornRestricted(t *testing.T) {
	h, count := keysByRunnerServer(t)
	create := func(label, runners string) *http.Response {
		body := `{"label":"` + label + `","source":"stored","material":` + jsonString(credKeyPEM(t)) + `,"agencyIds":["ag:FIN"]` + runners + `}`
		return gateReq(t, h, http.MethodPost, "/api/v1/ssh/credentials", gFinAdmin, body).Result()
	}
	res := create("withrunner", `,"runnerIds":["rn-fin2"]`)
	var c struct {
		ID               string `json:"id"`
		RunnerRestricted bool   `json:"runnerRestricted"`
	}
	_ = json.NewDecoder(res.Body).Decode(&c)
	if res.StatusCode != http.StatusCreated || !c.RunnerRestricted {
		t.Fatalf("create with a runner: %d %+v", res.StatusCode, c)
	}
	if n := count(`SELECT COUNT(*) FROM runner_keys WHERE credential_id = ? AND runner_id = 'rn-fin2'`, c.ID); n != 1 {
		t.Errorf("created key's assignment rows = %d, want 1", n)
	}

	res = create("norunner", "")
	_ = json.NewDecoder(res.Body).Decode(&c)
	if res.StatusCode != http.StatusCreated || !c.RunnerRestricted {
		t.Fatalf("create with no runner: %d %+v", res.StatusCode, c)
	}
	if n := count(`SELECT COUNT(*) FROM runner_keys WHERE credential_id = ?`, c.ID); n != 0 {
		t.Errorf("a key created with no runners has %d assignments, want 0", n)
	}

	res = create("taxrunner", `,"runnerIds":["rn-tax"]`)
	if res.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("create with TAX's runner: %d, want 422", res.StatusCode)
	}
	if n := count(`SELECT COUNT(*) FROM ssh_credentials WHERE label = 'taxrunner'`); n != 0 {
		t.Errorf("a refused create left %d keys behind", n)
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// TestAConnectionTestIsTheRunnersManagers: 2.5.7 RK-8 at the routes. Another
// agency's administrator and a viewer may not ask a runner for one; the local
// runner has none (it tests a host record from the server); a test is read by
// the runner's managers only.
func TestAConnectionTestIsTheRunnersManagers(t *testing.T) {
	h, count := keysByRunnerServer(t)
	body := `{"credentialId":"k-fin","host":"web01"}`
	path := "/api/v1/runners/rn-fin1/connection-tests"
	if rec := gateReq(t, h, http.MethodPost, path, gTaxAdmin, body); rec.Code == http.StatusAccepted || rec.Code < 400 {
		t.Errorf("TAX admin asked FIN's runner: %d %s", rec.Code, rec.Body.String())
	}
	wantCode(t, "FIN viewer", gateReq(t, h, http.MethodPost, path, gFinViewer, body), http.StatusForbidden, "")
	if n := count(`SELECT COUNT(*) FROM runner_tests`); n != 0 {
		t.Errorf("refused requests queued %d tests", n)
	}
	var local string
	h2, pool := gateServer(t)
	_ = pool.QueryRow(`SELECT id FROM runners WHERE kind = 'server'`).Scan(&local)
	if local == "" {
		t.Skip("no local runner in this database")
	}
	wantCode(t, "the local runner", gateReq(t, h2, http.MethodPost, "/api/v1/runners/"+local+"/connection-tests", gRoot, body),
		http.StatusUnprocessableEntity, "local_runner")
	wantCode(t, "TAX admin reads a FIN runner's test", gateReq(t, h, http.MethodGet, path+"/nope", gTaxAdmin, ""), http.StatusForbidden, "")
}

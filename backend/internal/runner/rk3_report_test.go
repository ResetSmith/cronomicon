package runner

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// TestTheReportFillsStorageAndFeatures: 2.5.7 RK-9. At registration and at a
// redeclare, the toolchains report's secretStorage and features are copied to
// the columns the server decides with. A value that is neither memory nor disk
// is NULL (the claim's disk) and never fails the request; a feature that is
// not a plain name is dropped.
func TestTheReportFillsStorageAndFeatures(t *testing.T) {
	svc := newTestService(t)
	tok := opsToken(t, svc)
	body := func(name, toolchains string) string {
		return `{"name":"` + name + `","os":"Linux","capabilities":["bash"],"version":"1.0","protocolVersion":` +
			strconv.Itoa(runnerproto.ProtocolVersion) + `,"toolchains":` + toolchains + `}`
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/runners/register",
		strings.NewReader(body("rep", `{"secretStorage":"memory","features":["storage-report","Not A Name","local-keys-switch","storage-report"]}`)))
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	svc.HandleRegisterRunner(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
	}
	var reg struct {
		Runner struct{ ID string } `json:"runner"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &reg)
	id := reg.Runner.ID
	columns := func() (any, string) {
		t.Helper()
		var storage *string
		var features string
		if err := svc.db.QueryRow(`SELECT secret_storage, features FROM runners WHERE id = ?`, id).Scan(&storage, &features); err != nil {
			t.Fatal(err)
		}
		if storage == nil {
			return nil, features
		}
		return *storage, features
	}
	if s, f := columns(); s != "memory" || f != `["local-keys-switch","storage-report"]` {
		t.Errorf("after register: storage %v, features %s", s, f)
	}

	bindRunnerToken(t, svc, "crn_run_rep", id)
	redeclare := func(toolchains string) {
		t.Helper()
		h := authSvc(t, svc).RequireRunner(http.HandlerFunc(svc.HandleRedeclare))
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runners/"+id+"/redeclare", strings.NewReader(body("rep", toolchains)))
		req.SetPathValue("id", id)
		req.Header.Set("Authorization", "Bearer crn_run_rep")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("redeclare: %d %s", rec.Code, rec.Body.String())
		}
	}
	redeclare(`{"secretStorage":"disk","features":[]}`)
	if s, f := columns(); s != "disk" || f != "[]" {
		t.Errorf("after a disk report: storage %v, features %s", s, f)
	}
	redeclare(`{"secretStorage":"ssd"}`)
	if s, _ := columns(); s != nil {
		t.Errorf("an unknown storage is stored as %v, want NULL", s)
	}
	redeclare(`"not an object"`)
	if s, f := columns(); s != nil || f != "[]" {
		t.Errorf("a report that is not an object: storage %v, features %s", s, f)
	}
}

// TestAnUpgradedAgentOnAnOldRowIsToldToRedeclare: protocol 15's poll param.
// After a server upgrade a row is still at the protocol its agent last
// declared; the agent, upgraded too, resumes its identity without registering.
// Its poll names a current protocol, so it is asked to re-declare (which moves
// the row) instead of being refused for ever. An old agent, which names none
// or an old one, is still refused.
func TestAnUpgradedAgentOnAnOldRowIsToldToRedeclare(t *testing.T) {
	svc := newTestService(t)
	id, tok := registerV4(t, svc, "upg")
	setProtocol(t, svc, id, runnerproto.MinProtocolVersion-1)
	poll := func(protocol string) *httptest.ResponseRecorder {
		h := authSvc(t, svc).RequireRunner(http.HandlerFunc(svc.HandlePoll))
		target := "/api/v1/runners/" + id + "/poll?" + runnerproto.PollParamStarted + "=1"
		if protocol != "" {
			target += "&" + runnerproto.PollParamProtocol + "=" + protocol
		}
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.SetPathValue("id", id)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	// A run the previous process held: the first answered poll of the new one
	// (started=1) closes it, the stale row's answer included, or it would stay
	// running for good, since the agent stops sending started=1 once answered.
	held := db.NewTraceID()
	mustExec(t, svc, `INSERT INTO runs(id, job_name, job_source, run_type, status, runner_id, executor, triggered_by, trigger_kind, started_at, created_at)
		VALUES(?, 'jk', 'cronomicon', 'bash', 'running', ?, 'runner', 'ops@x', 'manual', ?, ?)`, held, id, now(), now())
	for _, p := range []string{"", strconv.Itoa(runnerproto.MinProtocolVersion - 1), "x"} {
		if rec := poll(p); rec.Code != http.StatusUpgradeRequired {
			t.Errorf("an agent declaring %q on an old row: %d, want 426", p, rec.Code)
		}
	}
	rec := poll(strconv.Itoa(runnerproto.ProtocolVersion))
	if !pollHasReRegister(t, rec) {
		t.Fatalf("a current agent on an old row: %d %s, want 200 with re-register", rec.Code, rec.Body.String())
	}
	var pr runnerproto.PollResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &pr)
	if pr.Assignment != nil {
		t.Error("an agent on an old row was handed a run before it re-declared")
	}
	var status string
	_ = svc.db.QueryRow(`SELECT status FROM runs WHERE id = ?`, held).Scan(&status)
	if status == "running" {
		t.Error("the previous process's run is still running after the new process's first answered poll")
	}
}

// TestLocalKeysOffIsAnOpinionOfItsOwn: RK-11's managed setting. {"localKeys":
// false} alone is stored (not read as "no opinion") and delivered to the agent.
func TestLocalKeysOffIsAnOpinionOfItsOwn(t *testing.T) {
	off := false
	stored, err := validateAndNormalize(runnerproto.PollSettingsValues{LocalKeys: &off})
	if err != nil || stored != `{"localKeys":false}` {
		t.Fatalf("stored %q, %v; want the setting kept", stored, err)
	}
	v, err := parseManagedSettings(stored)
	if err != nil || v.LocalKeys == nil || *v.LocalKeys {
		t.Errorf("read back %+v, %v", v, err)
	}
}

// TestTheManifestCarriesTheRunsStorageRule: RK-10 on the manifest. A run that
// is handed a key carries requireMemoryStorage when its agency or the
// installation refuses runners without memory-backed storage, so the agent
// writes it to memory or not at all.
func TestTheManifestCarriesTheRunsStorageRule(t *testing.T) {
	svc := newTestService(t)
	enableInjection(svc)
	as := authSvc(t, svc)
	runnerID, tok := "runner-st", "crn_run_st"
	insertRunner(t, svc, runnerID, "st", "online", []string{"bash"})
	bindRunnerToken(t, svc, tok, runnerID)
	mustExec(t, svc, `UPDATE runners SET protocol_version = ?, allow_secret_injection = 1 WHERE id = ?`, runnerproto.ProtocolVersion, runnerID)
	seedKeyCredential(t, svc, "deploy_key", "PEM")
	mustExec(t, svc, `INSERT INTO jobs(name, source, run_type, command, concurrency_policy, synced_at) VALUES('jk','cronomicon','bash','echo hi','Allow',?)`, now())
	mustExec(t, svc, `INSERT INTO agencies(id, name, created_at) VALUES ('ag-st', 'ST', ?)`, now())
	traceID := db.NewTraceID()
	mustExec(t, svc, `INSERT INTO runs(id, job_name, job_source, run_type, scope, status, runner_id, executor, triggered_by, trigger_kind, started_at, created_at, ssh_credential)
		VALUES(?, 'jk', 'cronomicon', 'bash', 'prod', 'running', ?, 'runner', 'ops@x', 'manual', ?, ?, 'deploy_key')`, traceID, runnerID, now(), now())
	mustExec(t, svc, `UPDATE runs SET owner_agency = 'ag-st' WHERE id = ?`, traceID)

	flag := func() bool {
		t.Helper()
		code, body := manifestRaw(t, svc, as, traceID, tok)
		if code != http.StatusOK {
			t.Fatalf("manifest: %d %s", code, body)
		}
		var m runnerproto.ManifestResponse
		_ = json.Unmarshal([]byte(body), &m)
		if len(m.Keys) != 1 {
			t.Fatalf("the key was not delivered: %s", body)
		}
		return m.RequireMemoryStorage
	}
	if flag() {
		t.Error("neither refuses: the manifest says memory is required")
	}
	mustExec(t, svc, `UPDATE agencies SET refuse_disk_storage = 1 WHERE id = 'ag-st'`)
	if !flag() {
		t.Error("the run's agency refuses: the manifest does not say so")
	}
	mustExec(t, svc, `UPDATE agencies SET refuse_disk_storage = 0 WHERE id = 'ag-st'`)
	mustExec(t, svc, `INSERT INTO settings (key, value) VALUES ('runners.refuseDiskStorage', 'true')`)
	if !flag() {
		t.Error("the installation refuses: the manifest does not say so")
	}
}

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/cronutil"
)

// 2.5.9 FO-1 to FO-6, FO-9 on the job route: a person's start through a
// freeze, by someone who could lift it, with a reason, recorded.
func TestFO_APersonsRunThroughAFreeze(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO jobs (uid, name, source, run_type, scope, owner_agency, command, enabled, created_at) VALUES
	        ('j-fo', 'deploy', 'cronomicon', 'bash', 'fin-hosts', 'ag:FIN', 'true', 1, '2026-01-01T00:00:00Z')`)
	job := rowID(t, pool, `SELECT rowid FROM jobs WHERE uid = ?`, "j-fo")
	path := "/api/v1/jobs/" + job + "/run"
	run := func(who, body string) (int, string) {
		t.Helper()
		rec := gateReq(t, h, http.MethodPost, path, who, body)
		return rec.Code, rec.Body.String()
	}
	clear := func() { exec(`DELETE FROM runs`) }
	override := `{"freezeOverride":{"reason":"incident 42"}}`

	// No freeze in force: the field is ignored, nothing recorded.
	if code, body := run(gFinAdmin, override); code != http.StatusAccepted {
		t.Fatalf("an override with no freeze = %d %s", code, body)
	}
	var rec string
	_ = pool.QueryRow(`SELECT COALESCE(freeze_override, '') FROM runs`).Scan(&rec)
	if rec != "" {
		t.Errorf("an override with no freeze recorded %s", rec)
	}
	clear()

	// The installation freeze: the installation's control.
	if r := gateReq(t, h, http.MethodPut, "/api/v1/settings/freeze", gRoot, `{"on":true,"reason":"year-end"}`); r.Code != http.StatusOK {
		t.Fatalf("freeze = %d %s", r.Code, r.Body)
	}
	type refusal struct {
		Code        string `json:"code"`
		Overridable bool   `json:"overridable"`
		Freezes     []struct {
			Kind        string `json:"kind"`
			SetAt       string `json:"setAt"`
			UID         string `json:"uid"`
			Overridable bool   `json:"overridable"`
		} `json:"freezes"`
	}
	read := func(body string) refusal {
		var f refusal
		_ = json.Unmarshal([]byte(body), &f)
		return f
	}
	code, body := run(gFinAdmin, "")
	if f := read(body); code != http.StatusConflict || f.Code != "suppressed_by_calendar" || f.Overridable ||
		len(f.Freezes) != 1 || f.Freezes[0].Kind != "installation" || f.Freezes[0].SetAt == "" {
		t.Errorf("FIN's administrator during the installation freeze = %d %s", code, body)
	}
	code, body = run(gRoot, "")
	if f := read(body); code != http.StatusConflict || !f.Overridable {
		t.Errorf("a global administrator during it, no override = %d %s", code, body)
	}
	if code, body := run(gFinAdmin, override); code != http.StatusForbidden || !strings.Contains(body, "freeze_override_not_allowed") ||
		!strings.Contains(body, "installation freeze") {
		t.Errorf("FIN's administrator overriding the installation freeze = %d %s", code, body)
	}
	if code, body := run(gRoot, `{"freezeOverride":{"reason":"  "}}`); code != http.StatusUnprocessableEntity {
		t.Errorf("an empty reason = %d %s", code, body)
	}
	if code, body := run(gRoot, `{"freezeOverride":{"reason":"`+strings.Repeat("x", 501)+`"}}`); code != http.StatusUnprocessableEntity {
		t.Errorf("a reason of 501 characters = %d %s", code, body)
	}
	later := time.Now().UTC().Add(48 * time.Hour).Format(time.RFC3339)
	if code, body := run(gRoot, `{"runAt":"`+later+`","freezeOverride":{"reason":"x"}}`); code != http.StatusUnprocessableEntity || !strings.Contains(body, "freeze_override_now_only") {
		t.Errorf("a deferred override = %d %s", code, body)
	}
	if code, body := run(gRoot, override); code != http.StatusAccepted {
		t.Fatalf("a global administrator overriding = %d %s", code, body)
	}
	var traceID string
	_ = pool.QueryRow(`SELECT id, COALESCE(freeze_override, '') FROM runs`).Scan(&traceID, &rec)
	var o struct {
		By, Reason, Relation string
		Freezes              []struct{ Kind, SetAt string }
	}
	_ = json.Unmarshal([]byte(rec), &o)
	if o.By == "" || o.Reason != "incident 42" || len(o.Freezes) != 1 || o.Freezes[0].Kind != "installation" || o.Freezes[0].SetAt == "" {
		t.Errorf("the record %s", rec)
	}
	var logged, acted int
	_ = pool.QueryRow(`SELECT COUNT(*) FROM change_log WHERE category = 'Runs' AND action = 'Started during a freeze' AND agency_id = 'ag:FIN' AND details LIKE '%' || ? || '%'`, traceID).Scan(&logged)
	_ = pool.QueryRow(`SELECT COUNT(*) FROM activity WHERE category = 'Runs' AND action = 'Started during a freeze' AND trace_id = ?`, traceID).Scan(&acted)
	if logged != 1 || acted != 1 {
		t.Errorf("change log %d, activity %d", logged, acted)
	}
	// History says so.
	if r := gateReq(t, h, http.MethodGet, "/api/v1/runs/"+traceID, gRoot, ""); !strings.Contains(r.Body.String(), `"freezeOverride":{`) ||
		!strings.Contains(r.Body.String(), "incident 42") {
		t.Errorf("the run's detail %s", r.Body)
	}
	clear()
	exec(`DELETE FROM settings WHERE key = 'freeze.installation'`)

	// FIN's own freeze calendar: FIN's administrator (triggerJobs and Manage
	// freezes on FIN) may; FIN's operator (no Manage freezes) may not.
	exec(`INSERT INTO calendars (source, name, global, record_suppressed, created_at, owner_agency, uid) VALUES ('cronomicon', 'fin-freeze', 1, 0, 't', 'ag:FIN', 'uid-fz')`)
	exec(`INSERT INTO calendar_days (calendar_owner, calendar_source, calendar_name, day, label) VALUES ('ag:FIN', 'cronomicon', 'fin-freeze', ?, 'audit')`,
		time.Now().UTC().Format("2006-01-02"))
	code, body = run(gFinOperator, "")
	if f := read(body); code != http.StatusConflict || f.Overridable || len(f.Freezes) != 1 || f.Freezes[0].UID != "uid-fz" {
		t.Errorf("FIN's operator during FIN's freeze = %d %s", code, body)
	}
	if code, body := run(gFinOperator, override); code != http.StatusForbidden {
		t.Errorf("FIN's operator overriding = %d %s", code, body)
	}
	if code, body := run(gTaxAdmin, override); code == http.StatusAccepted {
		t.Errorf("TAX's administrator overriding FIN's freeze = %d %s", code, body)
	}
	// The job's answer says so when the dialog opens (FO-9, question 271).
	detail := func(who string) string {
		return gateReq(t, h, http.MethodGet, "/api/v1/jobs/"+job, who, "").Body.String()
	}
	if d := detail(gFinAdmin); !strings.Contains(d, `"freezes":[`) || !strings.Contains(d, `"overridable":true`) {
		t.Errorf("FIN's administrator's job detail %s", d)
	}
	if d := detail(gFinOperator); !strings.Contains(d, `"freezes":[`) || strings.Contains(d, `"overridable":true`) {
		t.Errorf("FIN's operator's job detail says overridable: %s", d)
	}
	if code, body := run(gFinAdmin, override); code != http.StatusAccepted {
		t.Fatalf("FIN's administrator overriding FIN's freeze = %d %s", code, body)
	}
	_ = pool.QueryRow(`SELECT COALESCE(freeze_override, '') FROM runs`).Scan(&rec)
	if !strings.Contains(rec, `"uid":"uid-fz"`) || !strings.Contains(rec, `"day":"`) {
		t.Errorf("the calendar's identity in the record: %s", rec)
	}
}

// FO-3, FO-4: a workflow is not started through a freeze (question 261): the
// field is refused, and a freeze's refusal lists the freezes, overridable
// false, with the "one by one" sentence.
func TestFO_AWorkflowIsNotStartedThroughAFreeze(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO jobs (uid, name, source, run_type, scope, owner_agency, command, enabled, created_at) VALUES
	        ('j-w', 'step', 'cronomicon', 'bash', 'fin-hosts', 'ag:FIN', 'true', 1, '2026-01-01T00:00:00Z')`)
	exec(`INSERT INTO workflows (uid, name, source, owner_agency, steps, created_at) VALUES
	        ('w-fo', 'flow', 'cronomicon', 'ag:FIN', '[{"type":"job","name":"step"}]', '2026-01-01T00:00:00Z')`)
	wf := rowID(t, pool, `SELECT rowid FROM workflows WHERE uid = ?`, "w-fo")
	path := "/api/v1/workflows/" + wf + "/trigger"
	if rec := gateReq(t, h, http.MethodPost, path, gRoot, `{"freezeOverride":{"reason":"x"}}`); rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), "freeze_override_person_only") {
		t.Errorf("a workflow with an override = %d %s", rec.Code, rec.Body)
	}
	if r := gateReq(t, h, http.MethodPut, "/api/v1/settings/freeze", gRoot, `{"on":true,"reason":"year-end"}`); r.Code != http.StatusOK {
		t.Fatalf("freeze = %d %s", r.Code, r.Body)
	}
	rec := gateReq(t, h, http.MethodPost, path, gRoot, `{}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"overridable":false`) ||
		!strings.Contains(rec.Body.String(), `"kind":"installation"`) || !strings.Contains(rec.Body.String(), "one by one") {
		t.Errorf("a workflow during the freeze = %d %s", rec.Code, rec.Body)
	}
}

// FO-3, FO-4: a service account's start carrying an override is refused
// before any gate (422 freeze_override_person_only).
func TestFO_AServiceAccountsStartCarriesNoOverride(t *testing.T) {
	ts, pool := newTestServer(t)
	client, csrf := devLoginWithCSRF(t, ts)
	seedTriggerJob(t, pool, "export", 1)
	_, token := mintAccount(t, ts, client, csrf, map[string]any{"name": "nagios", "role": "admin", "allScopes": true})
	resp := triggerWithBody(t, ts, token, "/api/v1/trigger/jobs/export", `{"freezeOverride":{"reason":"x"}}`)
	var body strings.Builder
	b := make([]byte, 4096)
	n, _ := resp.Body.Read(b)
	body.Write(b[:n])
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body.String(), "freeze_override_person_only") {
		t.Errorf("a token start with an override = %d %s", resp.StatusCode, body.String())
	}
}

// The review of FO1: both freezes in force need authority over both; the two
// permissions on two grants do not add up to one; a start parked by Queue
// policy carries its override and is announced at promotion, not at the
// request.
func TestFO_BothFreezesSplitGrantsAndAParkedStart(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	exec(`INSERT INTO jobs (uid, name, source, run_type, scope, owner_agency, command, enabled, created_at, concurrency_policy) VALUES
	        ('j-q', 'queued', 'cronomicon', 'bash', 'fin-hosts', 'ag:FIN', 'true', 1, '2026-01-01T00:00:00Z', 'Queue')`)
	job := rowID(t, pool, `SELECT rowid FROM jobs WHERE uid = ?`, "j-q")
	path := "/api/v1/jobs/" + job + "/run"
	override := `{"freezeOverride":{"reason":"incident 7"}}`
	exec(`INSERT INTO calendars (source, name, global, record_suppressed, created_at, owner_agency, uid) VALUES ('cronomicon', 'fin-freeze', 1, 0, 't', 'ag:FIN', 'uid-fz')`)
	exec(`INSERT INTO calendar_days (calendar_owner, calendar_source, calendar_name, day, label) VALUES ('ag:FIN', 'cronomicon', 'fin-freeze', ?, 'audit')`,
		time.Now().UTC().Format("2006-01-02"))

	// Manage freezes on one grant, triggerJobs on another, both on FIN.
	if rec := gateReq(t, h, http.MethodPost, path, gFinFreezer+","+gFinOperator, override); rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), "freeze_override_not_allowed") {
		t.Errorf("the two permissions on two grants = %d %s", rec.Code, rec.Body)
	}

	// Both freezes: FIN's administrator holds FIN's, not the installation's.
	if r := gateReq(t, h, http.MethodPut, "/api/v1/settings/freeze", gRoot, `{"on":true,"reason":"year-end"}`); r.Code != http.StatusOK {
		t.Fatalf("freeze = %d %s", r.Code, r.Body)
	}
	if rec := gateReq(t, h, http.MethodPost, path, gFinAdmin, override); rec.Code != http.StatusForbidden {
		t.Errorf("FIN's administrator through both = %d %s", rec.Code, rec.Body)
	}

	// Parked behind an active run (Queue): the override rides the parked row,
	// and nothing is announced yet.
	exec(`INSERT INTO runs (id, job_name, job_uid, job_source, run_type, status, triggered_by, trigger_kind, executor, created_at, agencies_json, concurrency_key)
	      VALUES ('active', 'queued', 'j-q', 'cronomicon', 'bash', 'running', 't', 'manual', 'runner', 't', '["FIN"]', ?)`,
		cronutil.ConcurrencyKey("", "ag:FIN", "j-q", "cronomicon", "queued"))
	rec := gateReq(t, h, http.MethodPost, path, gRoot, override)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"queued":true`) {
		t.Fatalf("a start behind an active run = %d %s", rec.Code, rec.Body)
	}
	var params string
	_ = pool.QueryRow(`SELECT params_json FROM pending_runs`).Scan(&params)
	var parked struct{ FreezeOverride string }
	_ = json.Unmarshal([]byte(params), &parked)
	if !strings.Contains(parked.FreezeOverride, "incident 7") || !strings.Contains(parked.FreezeOverride, `"kind":"installation"`) ||
		!strings.Contains(parked.FreezeOverride, `"uid":"uid-fz"`) {
		t.Errorf("the parked override %q", parked.FreezeOverride)
	}
	var announced int
	_ = pool.QueryRow(`SELECT COUNT(*) FROM change_log WHERE action = 'Started during a freeze'`).Scan(&announced)
	if announced != 0 {
		t.Errorf("a parked start was announced %d times before it started", announced)
	}
}

// FO1 (FO-10, AF-3): a delegate who does not hold Manage freezes cannot grant
// a role carrying it, even one that is otherwise within what it holds; a
// global administrator can.
func TestFO_ADelegateCannotGrantManageFreezes(t *testing.T) {
	h, pool := delegatedGrantServer(t)
	for _, q := range []string{
		// Everything fin-admin holds, plus Manage freezes.
		`INSERT INTO roles (name, description, builtin, rank, trigger_jobs, kill_jobs, manage_env_vars, publish_schedule, configure_app, manage_roles, compose, manage_freezes)
		 VALUES ('freeze-op', 'Runs jobs and manages freezes.', 0, 2, 1,0,0, 0,0,0, 0, 1)`,
		`INSERT INTO agency_groups (agency_id, ad_group, created_at) VALUES ('ag:FIN', 'fin-freezers', 't')`,
	} {
		if _, err := pool.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := auth.RefreshRoles(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	body := `{"adGroup":"fin-freezers","role":"freeze-op","agencyId":"ag:FIN","allScopes":false}`
	if rec := composeReq(t, h, http.MethodPost, "/api/v1/access-grants", "fin-govs", body); rec.Code != http.StatusForbidden {
		t.Errorf("a delegate without Manage freezes granting it = %d %s", rec.Code, rec.Body)
	}
	if rec := composeReq(t, h, http.MethodPost, "/api/v1/access-grants", "root-govs", body); rec.Code != http.StatusCreated {
		t.Errorf("a global administrator granting it = %d %s", rec.Code, rec.Body)
	}
}

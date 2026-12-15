package api_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"testing"
)

// The job editor fills its form from a job's detail and its save is a full
// replace (JC1), so whatever the detail does not return, an edit clears. Two
// things it did not return (found by the survey for 2.6.1, HO0): the name of
// the secret holding the job's become password, which the spec has promised on
// a detail response since RA-12, and an inline schedule entry's calendars. An
// unrelated edit in the app (a description) therefore dropped a job's become
// password and the calendars of every inline entry, with no error.
//
// These tests do what the editor does: read the detail, send back what it
// carried with one unrelated change, and ask the database what is left.

// editorResend builds the body the editor sends from a detail response: the
// fields it prefills (views/JobComposer.tsx), with the description changed.
func editorResend(t *testing.T, detail map[string]any, description string) string {
	t.Helper()
	body := map[string]any{"description": description}
	for _, k := range []string{"name", "scriptRef", "scope", "becomePasswordSecret"} {
		if v, ok := detail[k]; ok && v != nil {
			body[k] = v
		}
	}
	var entries []map[string]any
	if raw, ok := detail["schedules"].([]any); ok {
		for _, e := range raw {
			in, _ := e.(map[string]any)
			if in["sourceRef"] != nil { // a scheduleRef's expansion, resent as a ref
				continue
			}
			out := map[string]any{}
			for _, k := range []string{"name", "cron", "env", "startAt", "endAt", "interval", "skipCalendars", "onlyCalendars"} {
				if v, ok := in[k]; ok && v != nil {
					out[k] = v
				}
			}
			entries = append(entries, out)
		}
	}
	if entries != nil {
		body["schedules"] = entries
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func jobDetail(t *testing.T, h http.Handler, path, group string) map[string]any {
	t.Helper()
	rec := reqAs(t, h, http.MethodGet, path, group, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d (%s)", path, rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAnEditInTheJobEditorKeepsTheBecomePassword(t *testing.T) {
	h, pool := becomeGateServer(t)

	create := `{"name":"j-edit","scriptRef":"play","scope":"prod","becomePasswordSecret":"BECOME_PASSWORD"}`
	if rec := reqAs(t, h, http.MethodPost, "/api/v1/jobs", "sec-admins", create); rec.Code != http.StatusCreated {
		t.Fatalf("create = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	path := vpJobPath(t, pool, "j-edit")

	detail := jobDetail(t, h, path, "sec-admins")
	if got := detail["becomePasswordSecret"]; got != "BECOME_PASSWORD" {
		t.Errorf("the job's detail carries becomePasswordSecret = %v, want BECOME_PASSWORD: the editor resends what it read", got)
	}

	if rec := reqAs(t, h, http.MethodPut, path, "sec-admins", editorResend(t, detail, "edited")); rec.Code != http.StatusOK {
		t.Fatalf("the editor's save = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var stored sql.NullString
	if err := pool.QueryRow(`SELECT become_password_secret FROM jobs WHERE source='cronomicon' AND name='j-edit'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored.String != "BECOME_PASSWORD" {
		t.Errorf("after an edit of the description, become_password_secret = %q, want BECOME_PASSWORD", stored.String)
	}
}

func TestAnEditInTheJobEditorKeepsAnEntrysCalendars(t *testing.T) {
	h, pool := becomeGateServer(t)
	for _, name := range []string{"holidays", "month-end"} {
		if _, err := pool.Exec(`INSERT INTO calendars (source, name, global, record_suppressed, created_at, owner_agency)
		                        VALUES ('cronomicon', ?, 0, 0, 't', 'ag:prod')`, name); err != nil {
			t.Fatal(err)
		}
	}

	create := `{"name":"j-cal","scriptRef":"play","scope":"prod","schedules":[
		{"name":"nightly","cron":"0 2 * * *","skipCalendars":["holidays"]},
		{"name":"closing","cron":"0 6 * * *","onlyCalendars":["month-end"]}]}`
	if rec := reqAs(t, h, http.MethodPost, "/api/v1/jobs", "sec-admins", create); rec.Code != http.StatusCreated {
		t.Fatalf("create = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	path := vpJobPath(t, pool, "j-cal")

	stored := func() map[string][2]string {
		t.Helper()
		rows, err := pool.Query(`SELECT ds.name, COALESCE(ds.skip_calendars, ''), COALESCE(ds.only_calendars, '')
		                           FROM definition_schedules ds JOIN jobs j ON j.uid = ds.owner_uid
		                          WHERE j.source = 'cronomicon' AND j.name = 'j-cal'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string][2]string{}
		for rows.Next() {
			var name, skip, only string
			if err := rows.Scan(&name, &skip, &only); err != nil {
				t.Fatal(err)
			}
			out[name] = [2]string{skip, only}
		}
		return out
	}
	before := stored()
	if before["nightly"][0] == "" || before["closing"][1] == "" {
		t.Fatalf("the fixture's entries hold no calendars: %v", before)
	}

	detail := jobDetail(t, h, path, "sec-admins")
	entries, _ := detail["schedules"].([]any)
	if len(entries) != 2 {
		t.Fatalf("the detail carries %d entries, want 2", len(entries))
	}
	for _, e := range entries {
		in, _ := e.(map[string]any)
		switch in["name"] {
		case "nightly":
			if got, _ := in["skipCalendars"].([]any); len(got) != 1 || got[0] != "holidays" {
				t.Errorf("entry nightly's detail carries skipCalendars = %v, want [holidays]", in["skipCalendars"])
			}
		case "closing":
			if got, _ := in["onlyCalendars"].([]any); len(got) != 1 || got[0] != "month-end" {
				t.Errorf("entry closing's detail carries onlyCalendars = %v, want [month-end]", in["onlyCalendars"])
			}
		}
	}

	if rec := reqAs(t, h, http.MethodPut, path, "sec-admins", editorResend(t, detail, "edited")); rec.Code != http.StatusOK {
		t.Fatalf("the editor's save = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if after := stored(); after["nightly"] != before["nightly"] || after["closing"] != before["closing"] {
		t.Errorf("after an edit of the description the entries' calendars are %v, want %v", after, before)
	}
}

// A workflow's entries come from the same reader, and the workflow editor
// resends them the same way (views/WorkflowEditor.tsx).
func TestAnEditInTheWorkflowEditorKeepsAnEntrysCalendars(t *testing.T) {
	h, pool := becomeGateServer(t)
	if _, err := pool.Exec(`INSERT INTO calendars (source, name, global, record_suppressed, created_at, owner_agency)
	                        VALUES ('cronomicon', 'holidays', 0, 0, 't', 'ag:prod')`); err != nil {
		t.Fatal(err)
	}
	job := `{"name":"j-step","scriptRef":"play","scope":"prod"}`
	if rec := reqAs(t, h, http.MethodPost, "/api/v1/jobs", "sec-admins", job); rec.Code != http.StatusCreated {
		t.Fatalf("create the job = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	wf := `{"name":"wf-cal","steps":[{"type":"job","name":"j-step"}],
	        "schedules":[{"name":"nightly","cron":"0 2 * * *","skipCalendars":["holidays"]}]}`
	if rec := reqAs(t, h, http.MethodPost, "/api/v1/workflows", "sec-admins", wf); rec.Code != http.StatusCreated {
		t.Fatalf("create the workflow = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	var id string
	if err := pool.QueryRow(`SELECT CAST(rowid AS TEXT) FROM workflows WHERE source='cronomicon' AND name='wf-cal'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	stored := func() string {
		t.Helper()
		var skip sql.NullString
		if err := pool.QueryRow(`SELECT ds.skip_calendars FROM definition_schedules ds JOIN workflows w ON w.uid = ds.owner_uid
		                          WHERE ds.owner_kind = 'workflow' AND w.name = 'wf-cal' AND ds.name = 'nightly'`).Scan(&skip); err != nil {
			t.Fatal(err)
		}
		return skip.String
	}
	before := stored()
	if before == "" {
		t.Fatal("the fixture's entry holds no calendar")
	}

	detail := jobDetail(t, h, "/api/v1/workflows/"+id, "sec-admins")
	entries, _ := detail["schedules"].([]any)
	if len(entries) != 1 {
		t.Fatalf("the workflow's detail carries %d entries, want 1 (%v)", len(entries), detail["schedules"])
	}
	in, _ := entries[0].(map[string]any)
	if got, _ := in["skipCalendars"].([]any); len(got) != 1 || got[0] != "holidays" {
		t.Errorf("the workflow entry's detail carries skipCalendars = %v, want [holidays]", in["skipCalendars"])
	}

	// What the editor sends back: the graph and the entries as it read them.
	entry := map[string]any{}
	for _, k := range []string{"name", "cron", "env", "startAt", "endAt", "interval", "skipCalendars", "onlyCalendars"} {
		if v, ok := in[k]; ok && v != nil {
			entry[k] = v
		}
	}
	body, err := json.Marshal(map[string]any{"name": "wf-cal", "description": "edited",
		"steps": detail["steps"], "schedules": []any{entry}})
	if err != nil {
		t.Fatal(err)
	}
	if rec := reqAs(t, h, http.MethodPut, "/api/v1/workflows/"+id, "sec-admins", string(body)); rec.Code != http.StatusOK {
		t.Fatalf("the editor's save = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if after := stored(); after != before {
		t.Errorf("after an edit of the description the entry's skip_calendars = %q, want %q", after, before)
	}
}

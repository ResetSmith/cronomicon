package api_test

import (
	"testing"
)

// 2.7.2 (B3) — a scope's name is unique within its agency only (I2), so a
// badge that names a row's scope's agencies finds the scope IN THE ROW'S
// AGENCY (else the built-in agency's, which owns a scope several agencies
// shared before 2.3.0), never another agency's scope of the same name. Before,
// the script detail's usedByRefs[].agencies and the Activity feed's
// items[].agencies joined by name alone and listed both agencies.
func TestScopeBadgesFindTheScopeInTheRowsAgency(t *testing.T) {
	ts, pool := newTestServer(t)
	client, _ := devLoginWithCSRF(t, ts)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-a', 'Alpha', 't'), ('ag-b', 'Bravo', 't')`)
	// One at a time: a scope is born the built-in agency's, and two of one
	// name cannot both be there before their agency rows move them.
	for _, sc := range [][2]string{{"sc-a", "ag-a"}, {"sc-b", "ag-b"}} {
		exec(`INSERT INTO scopes (id, name, source, created_at) VALUES (?, 'shared', 'cronomicon', 't')`, sc[0])
		exec(`INSERT INTO scope_agencies (scope_id, agency_id) VALUES (?, ?)`, sc[0], sc[1])
	}
	exec(`INSERT INTO scopes (id, name, source, created_at) VALUES ('sc-old', 'legacy', 'cronomicon', 't')`)
	// sc-old keeps its birth row: the built-in agency's, as a scope several
	// agencies shared before 2.3.0 is.
	exec(`INSERT INTO scripts (name, uid, run_type, script, content_hash, synced_at) VALUES ('deploy', 'u-script', 'bash', 'echo', 'sha256:x', 't')`)
	exec(`INSERT INTO jobs (name, uid, source, run_type, script_uid, scope, owner_agency, synced_at) VALUES
	       ('ship', 'u-ship', 'cronomicon', 'bash', 'u-script', 'shared', 'ag-a', 't'),
	       ('old', 'u-old', 'cronomicon', 'bash', 'u-script', 'legacy', 'ag-a', 't')`)

	var script struct {
		UsedByRefs []struct {
			Name     string   `json:"name"`
			Agencies []string `json:"agencies"`
		} `json:"usedByRefs"`
	}
	getJSON(t, client, ts.URL+"/api/v1/scripts/deploy", &script)
	got := map[string][]string{}
	for _, ref := range script.UsedByRefs {
		got[ref.Name] = ref.Agencies
	}
	if a := got["ship"]; len(a) != 1 || a[0] != "Alpha" {
		t.Errorf("job ship (Alpha's, on scope shared): agencies %v, want [Alpha], not Bravo's scope of the same name", a)
	}
	if a := got["old"]; len(a) != 1 {
		t.Errorf("job old (on the built-in agency's shared scope): agencies %v, want that scope's one agency", a)
	}

	exec(`INSERT INTO activity (kind, actor, job_name, job_uid, scope, agency_id, at, created_at) VALUES
	       ('run-end', 'ops@x', 'ship', 'u-ship', 'shared', 'ag-a', '2026-08-14T00:00:00Z', 't'),
	       ('run-end', 'ops@x', 'old', 'u-old', 'legacy', 'ag-a', '2026-08-14T00:00:01Z', 't'),
	       ('run-end', 'ops@x', 'unknown', NULL, 'shared', NULL, '2026-08-14T00:00:03Z', 't')`)
	var page struct {
		Items []struct {
			JobName  string   `json:"jobName"`
			Agencies []string `json:"agencies"`
		} `json:"items"`
	}
	getJSON(t, client, ts.URL+"/api/v1/activity?pageSize=200", &page)
	feed := map[string][]string{}
	for _, it := range page.Items {
		feed[it.JobName] = it.Agencies
	}
	if a := feed["ship"]; len(a) != 1 || a[0] != "Alpha" {
		t.Errorf("activity of ship (Alpha's row, scope shared): agencies %v, want [Alpha]", a)
	}
	if a := feed["old"]; len(a) != 1 {
		t.Errorf("activity of old (scope legacy, the built-in agency's): agencies %v, want that scope's one agency", a)
	}
	// A row that records no agency, on a name two agencies hold: no guess.
	if a := feed["unknown"]; len(a) != 0 {
		t.Errorf("unattributed activity on scope shared (two agencies hold the name): agencies %v, want none", a)
	}

	// A scope two agencies shared before 2.3.0 (a supported state, written raw
	// as the upgrade left it): both names, as two names. The join's separator
	// was the four characters '\x1f' (a raw Go string), so they came back as
	// one name with a literal "\x1f" in it.
	exec(`INSERT INTO scopes (id, name, source, created_at) VALUES ('sc-two', 'both', 'cronomicon', 't')`)
	exec(`DELETE FROM scope_agencies WHERE scope_id = 'sc-two'`)
	exec(`INSERT INTO scope_agencies (scope_id, agency_id) VALUES ('sc-two', 'ag-a'), ('sc-two', 'ag-b')`)
	exec(`UPDATE scopes SET owner_agency = 'global' WHERE id = 'sc-two'`)
	exec(`INSERT INTO activity (kind, actor, job_name, job_uid, scope, agency_id, at, created_at) VALUES
	       ('run-end', 'ops@x', 'two', 'u-two', 'both', 'ag-a', '2026-08-14T00:00:02Z', 't')`)
	getJSON(t, client, ts.URL+"/api/v1/activity?pageSize=200", &page)
	seenTwo := false
	for _, it := range page.Items {
		if it.JobName == "two" {
			seenTwo = true
			if len(it.Agencies) != 2 || it.Agencies[0] == "" || it.Agencies[1] == "" {
				t.Errorf("activity on a scope two agencies share: agencies %q, want two names", it.Agencies)
			}
		}
	}
	if !seenTwo {
		t.Error("the activity row on the shared scope is not in the feed")
	}
}

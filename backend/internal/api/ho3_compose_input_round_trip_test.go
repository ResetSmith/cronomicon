package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/gitlab"
)

// 2.6.1 HO3: the editor's input built from a row (gitlab.ComposeInputOf) is
// what a save of the definition, unchanged, would send. Saved through the
// editor's own route, it leaves the row as it was: nothing it carries is lost
// or changed, which is what the return's revision and its judgement rely on.
func TestHO3_TheComposeInputOfARowSavesTheRowUnchanged(t *testing.T) {
	h, pool := becomeGateServer(t)
	if _, err := pool.Exec(`INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency, created_at)
	                         VALUES ('s-p', 'nightly', 'cronomicon', '0 2 * * *', 'h', 'ag:prod', 't')`); err != nil {
		t.Fatal(err)
	}
	create := `{"name":"j-full","scriptRef":"play","scope":"prod","description":"every field",
	  "env":{"A":"1","B":"two"},"scheduleRefs":["nightly"],
	  "schedules":[{"name":"morning","cron":"0 6 * * *","env":{"C":"3"},"startAt":"2027-01-01T00:00:00Z"}],
	  "enabled":false,"requestable":true,"warnAfterSeconds":60,"mustFinishBy":"06:30",
	  "timeoutSeconds":300,"retries":2,"backoffSeconds":30,"continueOnError":true,
	  "concurrencyPolicy":"Forbid","concurrencyKey":"k1","promptEnforcement":"block",
	  "tags":["t1"],"prompts":[{"name":"TARGET","label":"Target","required":true,"options":["a","b"]}],
	  "requires":["vault"],"sshUser":"deploy","becomePasswordSecret":"BECOME_PASSWORD",
	  "vaultPasswordSecret":"BECOME_PASSWORD","envPassthrough":["HOME_DIR"]}`
	if rec := reqAs(t, h, http.MethodPost, "/api/v1/jobs", "sec-admins", create); rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	var uid string
	if err := pool.QueryRow(`SELECT uid FROM jobs WHERE name = 'j-full'`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	before := rowOf(t, pool, `SELECT * FROM jobs WHERE uid = ?`, uid)
	entriesBefore := rowsOf(t, pool, `SELECT owner_source, name, cron, env, position, source_ref, start_at, end_at, interval,
	       skip_calendars, only_calendars, schedule_uid FROM definition_schedules WHERE owner_uid = ? ORDER BY position`, uid)

	in, why, err := gitlab.ComposeInputOf(context.Background(), pool, "job", uid)
	if err != nil || why != "" {
		t.Fatalf("the compose input: %v %s", err, why)
	}
	body, _ := json.Marshal(in)
	if rec := reqAs(t, h, http.MethodPut, vpJobPath(t, pool, "j-full"), "sec-admins", string(body)); rec.Code != http.StatusOK {
		t.Fatalf("saving the compose input = %d %s\n%s", rec.Code, rec.Body, body)
	}
	after := rowOf(t, pool, `SELECT * FROM jobs WHERE uid = ?`, uid)
	for col, v := range before {
		if col == "last_modified_at" || col == "last_modified_by" {
			continue
		}
		if after[col] != v {
			t.Errorf("jobs.%s = %q after the save, was %q", col, after[col], v)
		}
	}
	if got := rowsOf(t, pool, `SELECT owner_source, name, cron, env, position, source_ref, start_at, end_at, interval,
	       skip_calendars, only_calendars, schedule_uid FROM definition_schedules WHERE owner_uid = ? ORDER BY position`, uid); fmt.Sprint(got) != fmt.Sprint(entriesBefore) {
		t.Errorf("the entries after the save:\n  %v\nwere\n  %v", got, entriesBefore)
	}
}

func rowOf(t *testing.T, pool *sql.DB, q string, args ...any) map[string]string {
	t.Helper()
	rows := rowsOf(t, pool, q, args...)
	if len(rows) != 1 {
		t.Fatalf("%d rows for %s", len(rows), q)
	}
	return rows[0]
}

func rowsOf(t *testing.T, pool *sql.DB, q string, args ...any) []map[string]string {
	t.Helper()
	rows, err := pool.Query(q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var out []map[string]string
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		m := map[string]string{}
		for i, c := range cols {
			m[c] = fmt.Sprintf("%v:%s", vals[i].Valid, vals[i].String)
		}
		out = append(out, m)
	}
	return out
}

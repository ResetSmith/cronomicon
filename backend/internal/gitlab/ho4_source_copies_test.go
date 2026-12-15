package gitlab

import (
	"database/sql"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
)

// 2.6.1 HO-4: every copy of a definition's source is carried by a move, or is
// history and stays as it was written, or is a source of something else. A
// copy left behind is a reference that silently stops resolving, which is the
// defect 2.6.0 exists to end, so a new column fails here until it is put on
// one of the three lists with its reason (as TestEveryWriteRouteIsClassified
// fails on an unclassified route).
//
// "Carried" says what carries it in each direction: the takeover
// (handover.go, takeOver), or the upsert that follows it, which rewrites a
// definition's own rows by its uid; and the return (return.go, returnDef).
// TestHO2_AJobHandedOverStaysItself and TestHO3_AJobKeptInTheAppStaysItself
// check each of them on a real move.

var sourceCopiesCarried = map[string]string{
	"jobs.source":                       "the row itself: the takeover and the return set it",
	"workflows.source":                  "the row itself: the takeover and the return set it",
	"schedules.source":                  "the row itself: the takeover and the return set it",
	"reactions.on_source":               "the takeover and the return rewrite the reactions that watch it (on_uid, and by name with none)",
	"reactions.owner_source":            "its own reactions: the file's from a handover (the upsert replaces them by its uid); the app's from a return, which rewrites them",
	"definition_schedules.owner_source": "its own entries: the file's from a handover (the upsert replaces them by its uid); the app's from a return, which rewrites them",
	"paused_jobs.source":                "the takeover and the return; sync's sweep deletes a 'git' pause whose uid is not a Git definition",
	"reference_bindings.owner_source":   "the takeover and the return (the usage count joins on it)",
	"pending_runs.source":               "the takeover and the return, with JobSource in params_json, which promotion stamps on the run",
	"entity_codes.source":               "the takeover and the return, with its repository",
	"retired_runner_pins.job_source":    "written and cleared by sync for a Git job only: a job built in the app has none to carry, and the return deletes the job's",
}

var sourceCopiesHistory = map[string]string{
	"runs.job_source":                  "what the job's source was when the run was made (the matcher and History read the uid)",
	"workflow_runs.workflow_source":    "what the workflow's source was when the run was made",
	"reaction_deliveries.owner_source": "the delivery log; the rate brake reads it by owner_uid since 2.6.1",
	"file_watch_sightings.job_source":  "the sightings ledger, read by job_uid",
	"definition_revisions.source":      "the app's history of a definition: 'cronomicon', also for a definition handed over (HO-11)",
}

var sourceColumnsOfSomethingElse = map[string]string{
	"calendars.source":              "a calendar's own source",
	"calendar_days.calendar_source": "its calendar's",
	"scopes.source":                 "a scope's own source",
	"secrets.source":                "where a secret's value is kept (stored or a store)",
	"ssh_credentials.source":        "where a key is kept",
	"ssh_hosts.source":              "where a host record came from",
	"host_key_ledger.source":        "how a host key was learned",
}

func TestHO4_EveryCopyOfASourceIsCarriedOrHistory(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "schema.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(pool); err != nil {
		t.Fatal(err)
	}
	found := sourceColumns(t, pool)
	listed := map[string]bool{}
	for _, list := range []map[string]string{sourceCopiesCarried, sourceCopiesHistory, sourceColumnsOfSomethingElse} {
		for col, why := range list {
			if strings.TrimSpace(why) == "" {
				t.Errorf("%s is listed with no reason", col)
			}
			if listed[col] {
				t.Errorf("%s is on two lists", col)
			}
			listed[col] = true
		}
	}
	for _, col := range found {
		if !listed[col] {
			t.Errorf("%s names a source and is on no list: is it carried by a move (handover.go), history, or a source of "+
				"something else? Put it on one, with the reason", col)
		}
	}
	have := map[string]bool{}
	for _, col := range found {
		have[col] = true
	}
	for col := range listed {
		if !have[col] {
			t.Errorf("%s is listed and is not a column", col)
		}
	}
}

// sourceColumns is every column named `source` or `<something>_source`.
func sourceColumns(t *testing.T, pool *sql.DB) []string {
	t.Helper()
	rows, err := pool.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, n)
	}
	rows.Close()
	var out []string
	for _, table := range tables {
		cols, err := pool.Query(`SELECT name FROM pragma_table_info(?)`, table)
		if err != nil {
			t.Fatal(err)
		}
		for cols.Next() {
			var c string
			if err := cols.Scan(&c); err != nil {
				t.Fatal(err)
			}
			if c == "source" || strings.HasSuffix(c, "_source") {
				out = append(out, table+"."+c)
			}
		}
		cols.Close()
	}
	sort.Strings(out)
	return out
}

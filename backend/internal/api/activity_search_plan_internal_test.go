package api

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/db"
)

// 2.7.2 phase 12 (the reviews): a search of Activity also finds a step's row by
// its workflow's name. Written as a join, SQLite read all of `runs` for every
// search, whatever was searched for: two seconds at a million runs.
func TestTheActivitySearchDoesNotReadEveryRun(t *testing.T) {
	seeksRuns(t, "sr", "SELECT id FROM activity WHERE trace_id IN ("+stepRunsOfWorkflowSQL+")", "%x%")
}

// The Dashboard asks which runs ended with each stopped workflow every few
// seconds, and the join chose the same way.
func TestTheDashboardsPollDoesNotReadEveryRun(t *testing.T) {
	seeksRuns(t, "r", runsEndedWithSQL(2), "a", "b")
}

// 2.7.3: counting the failures no workflow's row stands for is asked as often.
// It walks up from a run by keys, and reads neither table whole.
func TestTheFailedCountSeeksARunsWorkflow(t *testing.T) {
	for _, query := range []string{
		"SELECT COUNT(*) FROM runs WHERE status = 'failure' AND created_at >= ? AND NOT " + runEndedWithWorkflowSQL,
		overviewRunsSQL,
	} {
		plan := queryPlan(t, query, "a")
		for _, table := range []string{"runs", "workflow_runs", "c"} {
			if strings.Contains(plan, "SCAN "+table+"\n") || !strings.Contains(plan, "SEARCH "+table+" USING") {
				t.Errorf("%s is read whole:\n%s", table, plan)
			}
		}
	}
}

// seeksRuns fails unless the statement finds the runs it calls `alias` by
// index. Nothing runs ANALYZE, so a new database plans as a large one does.
func seeksRuns(t *testing.T, alias, query string, args ...any) {
	t.Helper()
	all := queryPlan(t, query, args...)
	if strings.Contains(all, "SCAN "+alias) || !strings.Contains(all, "SEARCH "+alias+" USING INDEX idx_runs_workflow") {
		t.Errorf("every run is read:\n%s", all)
	}
}

// queryPlan is how SQLite would run the statement on a new database.
func queryPlan(t *testing.T, query string, args ...any) string {
	t.Helper()
	pool, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(pool); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var a, b, c int
		var step string
		if err := rows.Scan(&a, &b, &c, &step); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, step)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(plan, "\n") + "\n"
}

// 2.7.3: a workflow run's page finds its sub-workflows' runs by their parent,
// and the list names a parent by its key, not by reading every workflow run.
func TestSubWorkflowReadsSeekTheParent(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(pool); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]string{
		subWorkflowRunsSQL: "SEARCH c USING INDEX idx_workflow_runs_parent",
		`SELECT ` + agencyid.ParentWorkflowNameSQL("workflow_runs") + ` FROM workflow_runs WHERE id = ?`: "SEARCH pw USING",
	} {
		rows, err := pool.Query("EXPLAIN QUERY PLAN "+q, "x")
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var a, b, c int
			var step string
			if err := rows.Scan(&a, &b, &c, &step); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, step)
		}
		rows.Close()
		if all := strings.Join(plan, "\n"); strings.Contains(all, "SCAN") || !strings.Contains(all, want) {
			t.Errorf("want %q:\n%s", want, all)
		}
	}
}

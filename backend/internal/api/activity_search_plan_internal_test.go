package api

import (
	"path/filepath"
	"strings"
	"testing"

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

// seeksRuns fails unless the statement finds the runs it calls `alias` by
// index. Nothing runs ANALYZE, so a new database plans as a large one does.
func seeksRuns(t *testing.T, alias, query string, args ...any) {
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
	all := strings.Join(plan, "\n")
	if strings.Contains(all, "SCAN "+alias) || !strings.Contains(all, "SEARCH "+alias+" USING INDEX idx_runs_workflow") {
		t.Errorf("every run is read:\n%s", all)
	}
}

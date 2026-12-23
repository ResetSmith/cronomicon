package api

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
)

// 2.7.2 phase 12 (the review): a search of Activity also finds a step's row by
// its workflow's name. Written as a join, SQLite read all of `runs` for every
// search, whatever was searched for: two seconds at a million runs.
func TestTheActivitySearchDoesNotReadEveryRun(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(pool); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query("EXPLAIN QUERY PLAN SELECT id FROM activity WHERE trace_id IN ("+stepRunsOfWorkflowSQL+")", "%x%")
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
	all := strings.Join(plan, "\n")
	if strings.Contains(all, "SCAN sr") || !strings.Contains(all, "SEARCH sr USING") {
		t.Errorf("the search reads every run:\n%s", all)
	}
}

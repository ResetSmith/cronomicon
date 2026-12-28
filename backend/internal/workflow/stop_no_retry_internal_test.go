package workflow

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
)

// Asked at every failed attempt of a step with retries: it must not read every run.
func TestTheStopQuestionReadsNoWholeTable(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(pool); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query("EXPLAIN QUERY PLAN "+stoppedByAPersonSQL, "x")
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
	// SCAN w is the walk's own list of a run and its sub-workflows.
	if strings.Contains(strings.ReplaceAll(all, "SCAN w", ""), "SCAN r") || strings.Contains(all, "SCAN c") || strings.Contains(all, "SCAN workflow_runs") ||
		!strings.Contains(all, "SEARCH r USING INDEX idx_runs_workflow") || !strings.Contains(all, "idx_workflow_runs_parent") {
		t.Errorf("plan:\n%s", all)
	}
}

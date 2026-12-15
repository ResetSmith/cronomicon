package notices_test

import (
	"context"
	"database/sql"
	"regexp"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/notices"
)

// SpanningWorkflows runs twice inside the write transaction of every save of
// a job or a workflow (the API's refuseNewSpan), so each of its lookups of a
// job, a workflow or a repository must be a seek. 2.6.0 DS3a rewrote the
// lookups of a workflow built in the app (a name is read in the workflow's own
// agency, both sources at once): this holds them to the indexes, as the cost
// test beside it holds the whole to its time.

// planOf runs a query for SpanningWorkflows and keeps its plan.
type planOf struct {
	db   *sql.DB
	plan []string
}

func (p *planOf) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	rows, err := p.db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			rows.Close()
			return nil, err
		}
		p.plan = append(p.plan, detail)
	}
	rows.Close()
	return p.db.QueryContext(ctx, query, args...)
}

func TestSpanningWorkflowsSeeksEveryJobAndWorkflow(t *testing.T) {
	pool := open(t)
	p := &planOf{db: pool}
	if _, err := notices.SpanningWorkflows(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if len(p.plan) == 0 {
		t.Fatal("no plan was read")
	}
	// j: jobs; c: a child workflow; g: git_repos. (The CTEs' own rows, the
	// roots and the steps' JSON are scanned: that is the graph, read once.)
	scan := regexp.MustCompile(`^SCAN (j|c|g|jobs|workflows|git_repos)\b`)
	seeks := 0
	for _, line := range p.plan {
		if scan.MatchString(line) {
			t.Errorf("the check scans a table it must seek: %s", line)
		}
		if regexp.MustCompile(`^SEARCH j USING INDEX idx_jobs_source_name \(source=\? AND name=\?\)`).MatchString(line) {
			seeks++
		}
	}
	// A Git workflow's two places and a workflow's built in the app.
	if seeks != 3 {
		t.Errorf("%d lookups of a job by source and name, want 3:\n%v", seeks, p.plan)
	}
}

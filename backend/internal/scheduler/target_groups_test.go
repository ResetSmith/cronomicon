package scheduler

import (
	"context"
	"database/sql"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/execspec"
)

// 2.7.0: the one run writer stamps a run with its job's target groups, from
// the job's row, whatever produced the run: no producer fills a field for it,
// so none can forget it and run a job against its whole scope. A run that
// names targeting of its own does not take them.
func TestInsertRunStampsTheJobsTargetGroups(t *testing.T) {
	pool := mustPool(t)
	seedGoldenJob(t, pool)
	ctx := context.Background()
	if _, err := pool.Exec(`UPDATE jobs SET target_groups = '["web","db"]', target_host = NULL WHERE uid = 'uid-golden'`); err != nil {
		t.Fatal(err)
	}
	base := func() EnqueueParams {
		return EnqueueParams{JobName: "golden-job", JobSource: "git", JobUID: "uid-golden", RunType: "ansible", Scope: "prod",
			TriggerKind: "scheduled", TriggeredBy: "system", AgenciesJSON: `["finance"]`}
	}
	stored := func(id string) sql.NullString {
		t.Helper()
		var g sql.NullString
		if err := pool.QueryRow(`SELECT target_groups FROM runs WHERE id = ?`, id).Scan(&g); err != nil {
			t.Fatal(err)
		}
		return g
	}
	for _, tc := range []struct {
		name   string
		change func(*EnqueueParams)
		want   string // "" = NULL
	}{
		{"a scheduled run takes them", func(*EnqueueParams) {}, `["web","db"]`},
		{"with only an env override it still takes them", func(p *EnqueueParams) { p.OverrideJSON = `{"env":{"A":"b"}}` }, `["web","db"]`},
		{"groups picked for the run replace them", func(p *EnqueueParams) { p.OverrideJSON = `{"groups":["cache"]}` }, ""},
		{"a host subset replaces them", func(p *EnqueueParams) { p.OverrideJSON = `{"hosts":["web1"]}` }, ""},
		{"a raw --limit replaces them", func(p *EnqueueParams) { p.OverrideJSON = `{"ansibleLimit":"a:&b"}` }, ""},
		{"a target host for this run replaces them", func(p *EnqueueParams) { p.TargetHost = "web1" }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := base()
			tc.change(&p)
			id, err := InsertRun(ctx, pool, RunRow{EnqueueParams: p})
			if err != nil {
				t.Fatalf("InsertRun: %v", err)
			}
			got := stored(id)
			if got.String != tc.want || (tc.want == "") == got.Valid {
				t.Fatalf("runs.target_groups = %q (valid %v), want %q", got.String, got.Valid, tc.want)
			}
			// And the row reads back, by the rule dispatch uses, as the same groups.
			var override, host sql.NullString
			_ = pool.QueryRow(`SELECT override_json, target_host FROM runs WHERE id = ?`, id).Scan(&override, &host)
			groups := execspec.RunGroups(override.String, host.String, got.String)
			if tc.want != "" && len(groups) != 2 {
				t.Errorf("dispatch reads %v, want the job's two groups", groups)
			}
		})
	}

	// A job with none: the run's column is NULL, as every run's was before.
	if _, err := pool.Exec(`UPDATE jobs SET target_groups = '[]' WHERE uid = 'uid-golden'`); err != nil {
		t.Fatal(err)
	}
	id, err := InsertRun(ctx, pool, RunRow{EnqueueParams: base()})
	if err != nil {
		t.Fatal(err)
	}
	if got := stored(id); got.Valid {
		t.Errorf("a job with no groups: runs.target_groups = %q, want NULL", got.String)
	}
}

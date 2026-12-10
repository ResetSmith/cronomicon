package runref

import (
	"context"
	"testing"
)

// TestAUseRecordsItsRunsScope: 2.5.7 RK-19. secret_uses names no host, and
// outlives its run, so each use keeps the run's scope (NULL for a run with
// none); a connection test's use keeps the scope its host was taken from.
func TestAUseRecordsItsRunsScope(t *testing.T) {
	database := openDB(t)
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO runs (id, job_name, run_type, scope, status, triggered_by, trigger_kind, executor, created_at)
		 VALUES ('r-scoped', 'j', 'bash', 'prod', 'running', 't', 'manual', 'runner', 't'),
		        ('r-bare', 'j', 'bash', '', 'running', 't', 'manual', 'runner', 't')`,
	} {
		if _, err := database.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for _, run := range []string{"r-scoped", "r-bare"} {
		if err := RecordUses(ctx, database, run, []ResolvedRef{{Kind: KindKey, Name: "k", RowID: "key1", Owner: "ag"}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := RecordTestUse(ctx, database, TestUse{TestID: "t1", CredentialID: "key1", Label: "k", Owner: "ag", RunnerID: "rn", RunnerName: "r", Scope: "web"}); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"r-scoped": "prod", "r-bare": "", "test:t1": "web"}
	for trace, scope := range want {
		var got *string
		var via string
		if err := database.QueryRow(`SELECT scope, via FROM secret_uses WHERE trace_id = ?`, trace).Scan(&got, &via); err != nil {
			t.Fatalf("%s: %v", trace, err)
		}
		if (scope == "" && got != nil) || (scope != "" && (got == nil || *got != scope)) {
			t.Errorf("%s: scope %v, want %q", trace, got, scope)
		}
		if trace == "test:t1" && via != "test" {
			t.Errorf("a test's use has via %q", via)
		}
	}
}

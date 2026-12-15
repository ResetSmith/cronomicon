package main

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
)

// 2.6.1 HO-14: the first start logs, once, the refused files 2.6.1 accepts,
// from the problems the last 2.6.0 sync stored, and sets its marker; the next
// start logs nothing.
func TestTheFirstStartOf261LogsWhatItAcceptsOnce(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "accepts.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := db.Migrate(pool); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'FIN', 't')`,
		`INSERT INTO git_repos (id, agency_id, url, branch) VALUES ('repo-fin', 'ag-fin', 'https://git.example/fin.git', 'main')`,
		`INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency, created_at) VALUES ('s-n', 'night', 'cronomicon', '0 2 * * *', 'h', 'ag-fin', 't')`,
		`INSERT INTO git_sync_problems (repo_id, path, kind, severity, message, first_seen, last_seen, pass)
		 VALUES ('repo-fin', 'jobs/uses-night.yaml', 'job', 'error', 'spec.scheduleRefs: scheduleRef "night" does not resolve to any schedules/*.yaml', 't', 't', 'p')`,
	} {
		if _, err := pool.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	var out bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&out, nil))
	logAcceptsReport(context.Background(), pool, logger)
	if !strings.Contains(out.String(), "upgrade 2.6.1") || !strings.Contains(out.String(), "jobs/uses-night.yaml") ||
		!strings.Contains(out.String(), "starts to sync") {
		t.Errorf("the first start's log:\n%s", out.String())
	}
	out.Reset()
	logAcceptsReport(context.Background(), pool, logger)
	if out.Len() != 0 {
		t.Errorf("the second start logged again:\n%s", out.String())
	}
}

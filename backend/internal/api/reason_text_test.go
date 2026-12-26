package api

import (
	"database/sql"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/config"
	"github.com/ResetSmith/cronomicon/internal/db"
)

// 2.7.2 P12-2: a stored code keeps its place in statusReason, with its words
// beside it; a sentence, and a run with no reason, have no second field, so the
// rows' goldens stand.
func TestARunSaysItsReasonInWords(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "reason.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ClosePool(t, pool) })
	if err := db.Migrate(pool); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := &Server{cfg: &config.Config{}, log: log, db: pool}
	row := func(stored any) map[string]any {
		var rr runRaw
		rr.id, rr.jobName, rr.runType, rr.status, rr.kind = "t-1", "load", "bash", "failure", "job"
		if v, ok := stored.(string); ok {
			rr.queuedReason = sql.NullString{String: v, Valid: true}
		}
		return s.runToMap(rr, s.newRunMapCaches(t.Context(), nil))
	}
	lost := row("runner_lost")
	if lost["statusReason"] != "runner_lost" ||
		lost["statusReasonText"] != "its runner stopped answering, restarted or was removed while the job was running" {
		t.Errorf("a code: %v / %v", lost["statusReason"], lost["statusReasonText"])
	}
	for _, stored := range []any{nil, "Skipped: a run for this job is already active"} {
		if got, has := row(stored)["statusReasonText"]; has {
			t.Errorf("%v has words of its own: %v", stored, got)
		}
	}
}

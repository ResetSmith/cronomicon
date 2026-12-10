package runner

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/agent"
	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// TestRunnerAgentE2ETheReportIsCurrentFromTheStart: 2.5.7 RK-9 with the real
// agent. A new agent's registration fills its storage and features. Then the
// server is "upgraded" under it: its row is left at the old protocol with no
// storage (what a 2.5.6 agent's row looks like). The agent, restarted on its
// saved identity, re-declares before it asks for work, so the row is at 15 and
// says where the agent writes, without an operator's act. And a row at the
// current protocol whose storage is unknown is filled at the next start.
func TestRunnerAgentE2ETheReportIsCurrentFromTheStart(t *testing.T) {
	h := newE2EHarness(t, "irrelevant")
	cfg := h.agentConfig(t, "e2e-report", "AGENT_KEY")
	start := func() func() {
		a, err := agent.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		done := make(chan struct{})
		go func() { _ = a.Run(ctx); close(done) }()
		return func() { cancel(); <-done }
	}
	row := func() (protocol int, storage, features string) {
		_ = h.svc.db.QueryRow(`SELECT protocol_version, COALESCE(secret_storage, ''), features FROM runners WHERE name = 'e2e-report'`).
			Scan(&protocol, &storage, &features)
		return
	}
	reported := func() bool {
		p, s, f := row()
		return p == runnerproto.ProtocolVersion && (s == runnerproto.StorageMemory || s == runnerproto.StorageDisk) &&
			strings.Contains(f, runnerproto.FeatureStorageReport) && strings.Contains(f, runnerproto.FeatureLocalKeysSwitch)
	}

	// The waits allow for the agent's toolchain probes, each bounded at 15
	// seconds, which run before it registers and before it re-declares.
	stop := start()
	if !waitFor(t, 40*time.Second, reported) {
		p, s, f := row()
		t.Fatalf("after registration: protocol %d, storage %q, features %s", p, s, f)
	}
	stop()

	if _, err := h.svc.db.Exec(`UPDATE runners SET protocol_version = ?, secret_storage = NULL, features = '[]' WHERE name = 'e2e-report'`,
		runnerproto.ProtocolVersion-1); err != nil {
		t.Fatal(err)
	}
	stop = start()
	if !waitFor(t, 40*time.Second, reported) {
		p, s, f := row()
		t.Fatalf("after a restart on the saved identity: protocol %d, storage %q, features %s", p, s, f)
	}
	stop()

	// The row at the current protocol with no storage: nothing in a poll asks
	// for a report (the digest is unchanged), so only the re-declare a resumed
	// agent makes at its start fills it.
	if _, err := h.svc.db.Exec(`UPDATE runners SET secret_storage = NULL, features = '[]' WHERE name = 'e2e-report'`); err != nil {
		t.Fatal(err)
	}
	stop = start()
	defer stop()
	if !waitFor(t, 40*time.Second, reported) {
		p, s, f := row()
		t.Fatalf("after a restart with the storage unknown: protocol %d, storage %q, features %s", p, s, f)
	}
	var n int
	_ = h.svc.db.QueryRow(`SELECT COUNT(*) FROM runners WHERE name = 'e2e-report'`).Scan(&n)
	if n != 1 {
		t.Errorf("%d rows for the agent, want 1: it must re-declare, not register again", n)
	}
}

package gitlab

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// 2.6.1: sync rewrites a definition's reactions on every sync, so when each
// began watching is carried across the rewrite where it watches what it did.
// Without it every sync would make each reaction new, and a completion between
// the last scan and the sync would never fire anything.
func TestASyncKeepsWhenAReactionBeganWatching(t *testing.T) {
	pool := mustOpenDB(t)
	svc := &Service{db: pool, cloneDir: t.TempDir()}
	seedRxDefinition(t, pool, "job", "git", "extract")
	write := func(rs ...ReactionEntry) {
		t.Helper()
		tx, err := pool.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := svc.upsertJobs(context.Background(), tx, []JobYAML{rxJob("load", rs...)}, nil, nil,
			time.Now().UTC().Format(time.RFC3339), "sha1"); err != nil {
			t.Fatalf("upsertJobs: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	from := func() sql.NullString {
		t.Helper()
		var v sql.NullString
		if err := pool.QueryRow(`SELECT watch_from FROM reactions WHERE owner_name = 'load' AND name = 'r'`).Scan(&v); err != nil {
			t.Fatalf("read watch_from: %v", err)
		}
		return v
	}
	const then = "2026-01-01T00:00:00Z"
	e := ReactionEntry{Name: "r", OnKind: "job", OnName: "extract", OnOutcome: "success"}

	write(e)
	if v := from(); !v.Valid {
		t.Fatal("a reaction a sync made has no moment it began watching")
	}
	// The row as the app held it before a handover: the same identity, the
	// app's source. Rows are read by the owner's identity, not its source.
	if _, err := pool.Exec(`UPDATE reactions SET watch_from = ?, owner_source = 'cronomicon' WHERE owner_name = 'load'`, then); err != nil {
		t.Fatal(err)
	}
	write(e)
	if v := from(); v.String != then {
		t.Errorf("a sync that kept the reaction moved its watch to %v, want %s", v, then)
	}
	// A row from before 2.6.1 stays "always".
	if _, err := pool.Exec(`UPDATE reactions SET watch_from = NULL WHERE owner_name = 'load'`); err != nil {
		t.Fatal(err)
	}
	write(e)
	if v := from(); v.Valid {
		t.Errorf("a sync stamped an unstamped reaction %v", v)
	}
	// A file that now watches another outcome begins a new watch.
	wider := e
	wider.OnOutcome = "any"
	write(wider)
	v := from()
	at, err := time.Parse(time.RFC3339, v.String)
	if !v.Valid || err != nil || time.Since(at) > time.Minute {
		t.Errorf("a reaction that now watches any outcome began at %v, want this sync", v)
	}
}

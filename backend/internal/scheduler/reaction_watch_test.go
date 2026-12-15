package scheduler

import (
	"testing"
	"time"
)

// 2.6.1, found on the dev stack: a reaction made just after several upstream
// runs started its job once for each, because the reactor re-reads the last
// reactionLookback of completions on every pass and a new reaction had claimed
// none of them. A reaction fires on the NEXT matching completion (§2.1).
func TestANewReactionDoesNotFireForCompletionsBeforeIt(t *testing.T) {
	pool := mustPool(t)
	s := New(pool, quietLog(), nil)
	seedJobRow(t, pool, "up", 1)
	seedJobRow(t, pool, "down", 1)
	seedReaction(t, pool, "down", "r", "up", "success")
	from := time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339)
	if _, err := pool.ExecContext(ctxb(), `UPDATE reactions SET watch_from = ? WHERE name = 'r'`, from); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"before-1", "before-2", "before-3", "before-4"} {
		seedFinishedRun(t, pool, id, "up", "success", 5*time.Minute)
	}

	primeCursor(t, s)
	s.ScanReactions(ctxb())
	if n := countPending(t, pool, "down"); n != 0 {
		t.Errorf("a new reaction fired %d times for completions from before it, want 0", n)
	}
	// Nothing was decided about them, as the first scan decides nothing about
	// history: no delivery rows.
	if d := deliveries(t, pool, "down"); len(d) != 0 {
		t.Errorf("deliveries for completions before the reaction: %+v", d)
	}

	// The next completion fires it, once.
	seedFinishedRun(t, pool, "after", "up", "success", time.Minute)
	s.ScanReactions(ctxb())
	if n := countPending(t, pool, "down"); n != 1 {
		t.Errorf("the next completion fired %d times, want 1", n)
	}

	// A reaction from before 2.6.1 (no stamp) is as it was: it fires on what
	// the window holds that it has not claimed.
	seedJobRow(t, pool, "down2", 1)
	seedReaction(t, pool, "down2", "r2", "up", "success")
	s.ScanReactions(ctxb())
	if n := countPending(t, pool, "down2"); n != 5 {
		t.Errorf("an unstamped reaction fired %d times, want 5 (every completion in the window)", n)
	}
}

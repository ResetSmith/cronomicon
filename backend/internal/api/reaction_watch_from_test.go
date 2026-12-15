package api_test

import (
	"context"
	"database/sql"
	"net/http"
	"testing"
	"time"
)

// 2.6.1: the PUT replaces an owner's reactions wholesale, so when each began
// watching is carried across it where the entry watches what it did, and a new
// entry, or one that watches something else now, begins at the save.
func TestAReactionSaveKeepsWhenItBeganWatching(t *testing.T) {
	api, pool := newRxAPI(t)
	seedRxJob(t, pool, "up")
	seedRxJob(t, pool, "down")
	put := func(rs ...map[string]any) {
		t.Helper()
		if code, body := api.doRaw(http.MethodPut, "/api/v1/reactions/job/down", map[string]any{"reactions": rs}); code != http.StatusOK {
			t.Fatalf("PUT = %d (%s)", code, body)
		}
	}
	from := func(name string) sql.NullString {
		t.Helper()
		var v sql.NullString
		if err := pool.QueryRowContext(context.Background(),
			`SELECT watch_from FROM reactions WHERE owner_name = 'down' AND name = ?`, name).Scan(&v); err != nil {
			t.Fatalf("read watch_from of %s: %v", name, err)
		}
		return v
	}
	recent := func(name string) {
		t.Helper()
		v := from(name)
		at, err := time.Parse(time.RFC3339, v.String)
		if !v.Valid || err != nil || time.Since(at) > time.Minute {
			t.Errorf("%s began watching at %v, want this save", name, v)
		}
	}
	const then = "2026-01-01T00:00:00Z"
	backdate := func(name string, to any) {
		t.Helper()
		if _, err := pool.ExecContext(context.Background(),
			`UPDATE reactions SET watch_from = ? WHERE owner_name = 'down' AND name = ?`, to, name); err != nil {
			t.Fatal(err)
		}
	}

	a := rx("a", "job", "up", "success")
	put(a)
	recent("a")

	// The same entry saved again, with a second added beside it.
	backdate("a", then)
	put(a, rx("b", "job", "up", "failure"))
	if got := from("a"); got.String != then {
		t.Errorf("a save that kept a's watch moved it to %v, want %s", got, then)
	}
	recent("b")

	// A change that is not what it watches keeps it (the delay, the switch).
	changed := rx("a", "job", "up", "success")
	changed["delaySeconds"] = 60
	changed["enabled"] = false
	put(changed)
	if got := from("a"); got.String != then {
		t.Errorf("a change of delay and switch moved a's watch to %v, want %s", got, then)
	}

	// A row from before 2.6.1 (no stamp) stays "always".
	backdate("a", nil)
	put(a)
	if got := from("a"); got.Valid {
		t.Errorf("an unstamped reaction was stamped %v by a save that kept its watch", got)
	}

	// What it watches: the outcome, the steps of workflows, the upstream.
	for _, c := range []struct {
		name string
		edit func(map[string]any)
	}{
		{"a wider outcome", func(m map[string]any) { m["onOutcome"] = "any" }},
		{"a workflow's steps counted", func(m map[string]any) { m["includeWorkflowChildren"] = true }},
		{"another upstream", func(m map[string]any) { m["onName"] = "down2" }},
	} {
		seedRxJob(t, pool, "down2")
		backdate("a", then)
		e := rx("a", "job", "up", "success")
		c.edit(e)
		put(e)
		recent("a")
		put(a) // and back, which is a change too
		recent("a")
		_, _ = pool.ExecContext(context.Background(), `DELETE FROM jobs WHERE name = 'down2'`)
	}
}

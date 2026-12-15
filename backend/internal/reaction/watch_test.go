package reaction

import (
	"testing"
	"time"
)

// 2.6.1: a reaction fires on no completion from before it began watching, and
// a rewrite of the same entry watching the same thing keeps the moment.
func TestWatchFromIsCarriedOnlyForTheSameWatch(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	const then = "2026-12-01T08:00:00Z"
	w := Watch{OnKind: "job", OnName: "up", OnOutcome: "success"}
	prior := map[string]Prior{
		"r":     {Watch: w, From: then},
		"older": {Watch: w}, // a row from before 2.6.1
	}
	for _, c := range []struct {
		name  string
		entry string
		w     Watch
		want  any
	}{
		{"the same entry, the same watch", "r", w, then},
		{"a row from before 2.6.1 stays always", "older", w, nil},
		{"a new entry", "new", w, "2026-12-13T10:00:00Z"},
		{"another upstream", "r", Watch{OnKind: "job", OnName: "up2", OnOutcome: "success"}, "2026-12-13T10:00:00Z"},
		{"another kind", "r", Watch{OnKind: "workflow", OnName: "up", OnOutcome: "success"}, "2026-12-13T10:00:00Z"},
		{"a wider outcome", "r", Watch{OnKind: "job", OnName: "up", OnOutcome: "any"}, "2026-12-13T10:00:00Z"},
		{"a workflow's steps now count", "r", Watch{OnKind: "job", OnName: "up", OnOutcome: "success", IncludeWorkflowChildren: true}, "2026-12-13T10:00:00Z"},
		{"an old row watching something else", "older", Watch{OnKind: "job", OnName: "up", OnOutcome: "failure"}, "2026-12-13T10:00:00Z"},
	} {
		if got := WatchFrom(prior, c.entry, c.w, now); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestPredates(t *testing.T) {
	from := "2026-12-13T10:00:00Z"
	at := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		at   time.Time
		from string
		want bool
	}{
		{"a second before", at.Add(-time.Second), from, true},
		{"the same second fires", at, from, false},
		{"after", at.Add(time.Minute), from, false},
		{"always watching", at.Add(-time.Hour), "", false},
	} {
		if got := Predates(c.at, c.from); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

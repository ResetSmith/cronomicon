package reaction

import "time"

// Watch is what a reaction watches. A reaction fires on the next matching
// completion and never on one that had already happened (§2.1), so each
// reaction records when it began watching (reactions.watch_from, 2.6.1), and
// the reactor drops a completion from before that moment before it claims a
// delivery.
//
// Both writers of reactions (the API's PUT and sync) delete an owner's rows and
// insert them again, sync on every sync, so the moment is CARRIED from the row
// being replaced when the entry of that name watches the same thing. A change
// to any field here starts a new watch: the completions it newly matches were
// never claimed (the reactor skips a non-matching one before its claim), and
// would otherwise fire at once. The upstream's source is not here on purpose: a
// handover or return rewrites it and the reaction watches the same definition.
// Neither is `enabled`: a disabled reaction's completions are claimed and
// recorded as suppressed, so turning it on again fires none of them.
type Watch struct {
	OnKind, OnName, OnOutcome string
	IncludeWorkflowChildren   bool
}

// Prior is a reaction entry as stored before a rewrite: what it watched and
// since when ("" is always: a row from before 2.6.1).
type Prior struct {
	Watch
	From string
}

// WatchFrom is the value to store in watch_from for the entry `name` watching
// `w`, given the owner's rows before the rewrite: the prior moment, carried
// (nil for "always"), when the entry watched the same thing, else now.
func WatchFrom(prior map[string]Prior, name string, w Watch, now time.Time) any {
	if p, ok := prior[name]; ok && p.Watch == w {
		if p.From == "" {
			return nil
		}
		return p.From
	}
	return now.UTC().Format(time.RFC3339)
}

// Predates reports whether a completion at `completedAt` happened before a
// reaction that began watching at `from` existed ("" is always: false). A
// completion in the same second as the write is not before it: the stamps have
// one-second grain, and of the two errors firing once is the one a person can
// see and explain.
func Predates(completedAt time.Time, from string) bool {
	if from == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, from)
	if err != nil {
		return false
	}
	return completedAt.Before(t)
}

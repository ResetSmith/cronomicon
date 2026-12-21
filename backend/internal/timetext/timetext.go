// Package timetext is the one way Cronomicon writes a moment as stored text
// (2.7.2 B4): RFC 3339, in UTC, to the second ("2026-12-21T14:22:05Z").
//
// Every TEXT time column is written in this form, and the code compares and
// orders them as strings, which is right only while every writer writes the
// same form: a "2026-12-21 14:22:05" (SQLite's datetime('now')) sorts before
// "2026-12-21T…" whatever the times. Two kinds of row keep the other form from
// before 2.7.2, and nothing reads their time: migration 810's
// access_grants.created_at, and the 2.6.1 upgrade-report markers in settings
// (an ON CONFLICT DO NOTHING insert never rewrites one). Before 2.7.2 the form was written by 138
// inline copies and five private helpers; a source scan
// (TestNoInlineNowAsText) now fails on a new copy outside this package.
//
// A leaf: it imports nothing of Cronomicon's, so every package can use it
// (internal/db could not be used: auth, auditlog and entitycode do not import
// it and would gain the SQLite stack for one function).
package timetext

import "time"

// Layout is the stored form's layout.
const Layout = time.RFC3339

// Now is the current moment as stored text.
func Now() string { return Of(time.Now()) }

// Of is t as stored text: converted to UTC, to the second.
func Of(t time.Time) string { return t.UTC().Format(Layout) }

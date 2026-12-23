package scheduler

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"
)

// A start due before its schedule was there (as it is now) is not a missed one:
// the detector looks back past its grace, and on 2026-12-22 told of 21:30 starts
// of jobs created at 21:38.
func TestAStartDueBeforeItsScheduleWasThereIsNotMissed(t *testing.T) {
	ago := func(m int) string {
		return time.Now().UTC().Add(-time.Duration(m) * time.Minute).Format(time.RFC3339)
	}
	exec := func(t *testing.T, pool *sql.DB, q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, kind := range []string{"job", "workflow"} {
		table := kind + "s"
		seed := func(t *testing.T, pool *sql.DB) {
			if kind == "job" {
				seedJobRow(t, pool, "it", 1)
			} else {
				// An agency's repository's: the built-in agency's are not watched.
				seedOpsRepo(t, pool)
				exec(t, pool, `INSERT INTO workflows (name, source, steps, synced_at, repo_id)
					VALUES ('it', 'git', '[]', '2026-01-01T00:00:00Z', ?)`, opsRepo)
			}
			seedSchedule(t, pool, kind, "it", "default", "* * * * *", 0)
		}
		for _, tc := range []struct {
			name           string
			before, change func(t *testing.T, pool *sql.DB)
		}{
			{"created", func(*testing.T, *sql.DB) {}, seed},
			{"its schedule edited", func(t *testing.T, pool *sql.DB) {
				seed(t, pool)
				exec(t, pool, `UPDATE definition_schedules SET cron = '0 0 1 1 *'`)
			}, func(t *testing.T, pool *sql.DB) { exec(t, pool, `UPDATE definition_schedules SET cron = '* * * * *'`) }},
			{"its interval edited", func(t *testing.T, pool *sql.DB) {
				seed(t, pool)
				exec(t, pool, `UPDATE definition_schedules SET cron = '', interval = '1000h', start_at = '2026-01-01T00:00:00Z'`)
			}, func(t *testing.T, pool *sql.DB) { exec(t, pool, `UPDATE definition_schedules SET interval = '1m'`) }},
			{"its window opened", func(t *testing.T, pool *sql.DB) {
				seed(t, pool)
				exec(t, pool, `UPDATE definition_schedules SET end_at = '2026-01-01T00:00:00Z'`)
			}, func(t *testing.T, pool *sql.DB) { exec(t, pool, `UPDATE definition_schedules SET end_at = NULL`) }},
			{"enabled", func(t *testing.T, pool *sql.DB) {
				seed(t, pool)
				exec(t, pool, `UPDATE `+table+` SET enabled = 0`)
			}, func(t *testing.T, pool *sql.DB) { exec(t, pool, `UPDATE `+table+` SET enabled = 1`) }},
			{"resumed", func(t *testing.T, pool *sql.DB) {
				seed(t, pool)
				pauseDef(t, pool, "git", kind, "it")
			}, func(t *testing.T, pool *sql.DB) { exec(t, pool, `DELETE FROM paused_jobs`) }},
			{"restored from the bin", func(t *testing.T, pool *sql.DB) {
				seed(t, pool)
				exec(t, pool, `UPDATE `+table+` SET deleted_at = ?`, ago(60))
			}, func(t *testing.T, pool *sql.DB) { exec(t, pool, `UPDATE `+table+` SET deleted_at = NULL`) }},
		} {
			t.Run(kind+" "+tc.name, func(t *testing.T) {
				ctx, pool := context.Background(), mustPool(t)
				s, alerts := New(pool, quietLog(), nil), &captureAlerts{}
				s.SetNotifier(alerts)
				exec(t, pool, `INSERT INTO settings(key, value) VALUES (?, ?)`, settingsKeyMissedCursor, ago(20))
				tc.before(t, pool)
				if _, _, _, err := s.noteWatched(ctx); err != nil {
					t.Fatal(err)
				}
				tc.change(t, pool)

				s.ScanMissedRuns(ctx)
				if len(alerts.events) != 0 {
					t.Fatalf("told of %d starts due before the change: %q", len(alerts.events), alerts.events[0].Detail)
				}

				// Ten minutes on, with nothing started: what was due SINCE the
				// change is told of, and nothing before it.
				_, watch, _, err := s.noteWatched(ctx)
				if err != nil {
					t.Fatal(err)
				}
				since := ago(10)
				for k := range watch {
					watch[k] = since
				}
				b, _ := json.Marshal(watch)
				exec(t, pool, `UPDATE settings SET value = ? WHERE key = ?`, string(b), settingsKeyMissedWatch)
				exec(t, pool, `UPDATE settings SET value = ? WHERE key = ?`, ago(20), settingsKeyMissedCursor)
				New(pool, quietLog(), nil).ScanMissedRuns(ctx) // a restart keeps the record; no notifier on this one
				var n, early int
				rowsOf := map[string]string{"job": "runs", "workflow": "workflow_runs"}[kind]
				if err := pool.QueryRow(`SELECT COUNT(*), COALESCE(SUM(created_at < ?), 0) FROM `+rowsOf+` WHERE status = 'skipped'`, since).Scan(&n, &early); err != nil {
					t.Fatal(err)
				}
				if n == 0 || early != 0 {
					t.Errorf("%d missed starts recorded, %d of them from before the change; want some and 0", n, early)
				}
			})
		}
	}
}

// What was watched before an outage is still told of after it: with a record of
// an earlier moment, with none (the first scan of a release that keeps one), and
// where the definition was renamed meanwhile, which is the same definition.
func TestAnOutageIsStillToldOf(t *testing.T) {
	for _, tc := range []string{"recorded", "no record yet", "renamed"} {
		t.Run(tc, func(t *testing.T) {
			ctx, pool := context.Background(), mustPool(t)
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := pool.Exec(q, args...); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			seedJobRow(t, pool, "nightly", 1)
			seedSchedule(t, pool, "job", "nightly", "default", "* * * * *", 0)
			exec(`UPDATE definition_schedules SET owner_uid = (SELECT uid FROM jobs WHERE name = 'nightly')`)
			exec(`INSERT INTO settings(key, value) VALUES (?, ?)`, settingsKeyMissedCursor,
				time.Now().UTC().Add(-20*time.Minute).Format(time.RFC3339))
			if tc != "no record yet" {
				_, watch, _, err := New(pool, quietLog(), nil).noteWatched(ctx)
				if err != nil {
					t.Fatal(err)
				}
				for k := range watch {
					watch[k] = time.Now().UTC().Add(-3 * time.Hour).Format(time.RFC3339)
				}
				b, _ := json.Marshal(watch)
				exec(`UPDATE settings SET value = ? WHERE key = ?`, string(b), settingsKeyMissedWatch)
			}
			if tc == "renamed" {
				exec(`UPDATE jobs SET name = 'renamed'`)
				exec(`UPDATE definition_schedules SET owner_name = 'renamed'`)
			}
			s, alerts := New(pool, quietLog(), nil), &captureAlerts{}
			s.SetNotifier(alerts)
			s.ScanMissedRuns(ctx)
			if len(alerts.events) == 0 {
				t.Error("an outage over a schedule that was already there raised nothing")
			}
		})
	}
}

// Another zone gives a cron other fire times, so it is watched anew; an
// interval's do not move.
func TestAZoneChangeWatchesACronAnew(t *testing.T) {
	ctx, pool := context.Background(), mustPool(t)
	seedJobRow(t, pool, "nightly", 1)
	seedSchedule(t, pool, "job", "nightly", "cron", "0 2 * * *", 0)
	seedSchedule(t, pool, "job", "nightly", "every", "", 1)
	if _, err := pool.Exec(`UPDATE definition_schedules SET interval = '1h', start_at = '2026-01-01T00:00:00Z' WHERE name = 'every'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`INSERT INTO settings(key, value) VALUES (?, '2026-12-23T00:00:00Z')`, settingsKeyMissedCursor); err != nil {
		t.Fatal(err)
	}
	for i, zone := range []string{"UTC", "America/New_York"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		entries, watch, used, err := New(pool, quietLog(), loc).noteWatched(ctx)
		if err != nil || used != loc || len(entries) != 2 || len(watch) != 2 {
			t.Fatalf("%s: zone %v, %d entries, %d watched, %v", zone, used, len(entries), len(watch), err)
		}
		for _, e := range entries {
			since, there := watch[e.watchKey(used)]
			if anew := since != ""; !there || anew != (i == 1 && e.name == "cron") {
				t.Errorf("%s: %s is watched since %q (on record %v)", zone, e.name, since, there)
			}
		}
	}
}

// Where the record cannot be written the scan judges nothing and leaves its
// cursor, so the next one judges the same starts.
func TestAFailedWatchRecordLeavesTheCursor(t *testing.T) {
	ctx, pool := context.Background(), mustPool(t)
	seedJobRow(t, pool, "nightly", 1)
	seedSchedule(t, pool, "job", "nightly", "default", "* * * * *", 0)
	back := time.Now().UTC().Add(-20 * time.Minute).Format(time.RFC3339)
	for _, q := range []string{
		`INSERT INTO settings(key, value) VALUES ('` + settingsKeyMissedCursor + `', '` + back + `')`,
		`CREATE TRIGGER no_record BEFORE INSERT ON settings WHEN NEW.key = '` + settingsKeyMissedWatch + `' BEGIN SELECT RAISE(ABORT, 'full'); END`,
	} {
		if _, err := pool.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s, alerts := New(pool, quietLog(), nil), &captureAlerts{}
	s.SetNotifier(alerts)
	s.ScanMissedRuns(ctx)
	if at, _ := s.missedCursor(ctx); at.Format(time.RFC3339) != back || len(alerts.events) != 0 {
		t.Fatalf("cursor %s (want %s), %d alerts", at.Format(time.RFC3339), back, len(alerts.events))
	}
	if _, err := pool.Exec(`DROP TRIGGER no_record`); err != nil {
		t.Fatal(err)
	}
	s.ScanMissedRuns(ctx)
	if len(alerts.events) == 0 {
		t.Error("the starts the failed scan left were never told of")
	}
}

package scheduler

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/calendar"
	"github.com/ResetSmith/cronomicon/internal/cronutil"
)

// 2.7.2: every fire Forbid stops is explained to missed-run detection, which
// takes a skip only from the same job, entry and day. "The newest row of the key
// is a skip" said it was recorded already where that skip was yesterday's, or
// another job's that shares the custom key, and the fire was alerted as missed.
func TestAForbidSkipIsRecordedForEachDayAndEachJobOfAKey(t *testing.T) {
	const reason = "Skipped: a run for this job is already active (Forbid policy)"
	at := func(d time.Time) string { return d.UTC().Format(time.RFC3339) }
	for _, tc := range []struct {
		name             string
		firstJob, second string
		secondEntry      string
		apart            time.Duration
		wantSecond       bool
	}{
		{"the same job a minute later", "a", "a", "hourly", time.Minute, false},
		{"the same job the next day", "a", "a", "hourly", 24 * time.Hour, true},
		{"another job of the key", "a", "b", "hourly", time.Minute, true},
		{"another schedule of the job", "a", "a", "nightly", time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := mustPool(t)
			ctx := context.Background()
			s := New(pool, quietLog(), nil)
			loc := s.location()
			seedQueueJob(t, pool, "a", cronutil.PolicyForbid)
			seedQueueJob(t, pool, "b", cronutil.PolicyForbid)
			seedActiveKeyedRun(t, pool, "active", "a", "shared")
			noon := time.Date(2026, 9, 1, 12, 0, 0, 0, loc)
			skip := func(job, entry string, when time.Time) bool {
				t.Helper()
				wrote, err := recordSkippedFire(ctx, pool, EnqueueParams{JobName: job, JobSource: "git", JobUID: "uid-" + job, RunType: "bash",
					TriggerKind: "scheduled", TriggeredBy: "scheduler", ConcurrencyKey: "shared", ScheduleName: entry},
					skipRecord{Reason: reason, Mode: dedupeEpisode, At: at(when), Day: calendar.DayOf(when, loc), Loc: loc})
				if err != nil {
					t.Fatal(err)
				}
				return wrote
			}
			if !skip(tc.firstJob, "hourly", noon) {
				t.Fatal("the first skip was not written")
			}
			fire := noon.Add(tc.apart)
			if got := skip(tc.second, tc.secondEntry, fire); got != tc.wantSecond {
				t.Errorf("the second skip: written %v, want %v", got, tc.wantSecond)
			}
			ok, err := s.fireExplained(ctx, detectionEntry{ownerKind: "job", ownerSource: "git", ownerName: tc.second, ownerUID: "uid-" + tc.second,
				name: tc.secondEntry, cron: "0 * * * *"}, fire, loc)
			if err != nil || !ok {
				t.Errorf("the second fire is explained=%v (%v): it would be alerted as missed", ok, err)
			}
			// What stops at yesterday's skip stops at one a day, not one a fire.
			if tc.wantSecond && skip(tc.second, tc.secondEntry, fire.Add(time.Minute)) {
				t.Error("a third skip was written the same day")
			}
		})
	}
}

// The whole of it, through a fire and the detector: a job still running from
// two days ago, whose skip of that day is the newest row of its key.
func TestAForbidJobRunningOverMidnightIsNotReportedAsMissed(t *testing.T) {
	pool := mustPool(t)
	s := New(pool, quietLog(), nil)
	alerts := &captureAlerts{}
	s.SetNotifier(alerts)
	loc := s.location()
	now := time.Now()
	if calendar.DayOf(now.Add(-30*time.Minute), loc) != calendar.DayOf(now, loc) {
		t.Skip("too close to midnight to tell the days apart")
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	stamp := func(d time.Duration) string { return now.Add(d).UTC().Format(time.RFC3339) }
	seedQueueJob(t, pool, "patch", cronutil.PolicyForbid)
	seedActiveKeyedRun(t, pool, "active", "patch", "uid-patch")
	exec(`UPDATE runs SET created_at = ?, job_uid = 'uid-patch' WHERE id = 'active'`, stamp(-54*time.Hour))
	fire := now.Add(-10 * time.Minute)
	seedSchedule(t, pool, "job", "patch", "daily", fire.In(loc).Format("4 15 * * *"), 0)
	do := func(age time.Duration) {
		s.fire("git", "patch", "uid-patch", "bash", "prod", cronutil.PolicyForbid, "uid-patch", "daily", "")
		exec(`UPDATE runs SET created_at = ? WHERE status = 'skipped' AND created_at >= ?`, stamp(age), stamp(-time.Minute))
	}
	do(-48 * time.Hour)
	do(-10 * time.Minute)
	if n := countRuns(t, pool, "patch", "skipped"); n != 2 {
		t.Errorf("%d skips recorded, want the earlier day's and today's", n)
	}
	exec(`INSERT INTO settings(key, value) VALUES (?, ?)`, settingsKeyMissedCursor, stamp(-20*time.Minute))
	s.ScanMissedRuns(context.Background())
	if len(alerts.events) != 0 {
		t.Errorf("alerted: %+v", alerts.events)
	}
}

// A job refused for its credentials leaves one skip a day for each schedule,
// whatever its policy: under Allow it left one at every fire, under Forbid one
// for as long as the refusal stood, and was then alerted as missed.
func TestAJobRefusedForItsCredentialsIsRecordedOnceADay(t *testing.T) {
	for _, policy := range []string{cronutil.PolicyAllow, cronutil.PolicyForbid} {
		t.Run(policy, func(t *testing.T) {
			pool, exec := unboundFireDB(t)
			exec(`INSERT INTO reference_bindings(owner_kind,owner_source,owner_name,ref_kind,ref_name,created_at)
			      VALUES('job','git','unscoped-job','secret','DEPT_PASSWORD','t')`)
			s := New(pool, quietLog(), nil)
			fire := func() {
				for range 3 {
					s.fire("git", "unscoped-job", "", "bash", "", policy, "unscoped-job", "nightly", "")
				}
			}
			fire()
			if n := countRuns(t, pool, "unscoped-job", "skipped"); n != 1 {
				t.Errorf("%d skips after three fires, want 1", n)
			}
			exec(`UPDATE runs SET created_at = ?`, time.Now().Add(-48*time.Hour).UTC().Format(time.RFC3339))
			fire()
			if n := countRuns(t, pool, "unscoped-job", "skipped"); n != 2 {
				t.Errorf("%d skips on the second day, want 2", n)
			}
		})
	}
}

// The question is asked at every fire a long run holds back: it seeks the job's
// rows of one day.
func TestTheSkipOfTheDayIsSoughtByJobAndDay(t *testing.T) {
	pool := mustPool(t)
	for uid, want := range map[string]string{"uid-a": "(job_uid=? AND created_at>? AND created_at<?)", "": "(job_name=? AND job_source=? AND created_at>? AND created_at<?)"} {
		query, args, err := skipOfTheDaySQL(EnqueueParams{JobName: "a", JobUID: uid}, skipRecord{Day: "2026-09-01", Loc: time.UTC})
		if err != nil {
			t.Fatal(err)
		}
		rows, err := pool.Query("EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			t.Fatal(err)
		}
		plan := ""
		for rows.Next() {
			var id, parent, x int
			var detail string
			if err := rows.Scan(&id, &parent, &x, &detail); err != nil {
				t.Fatal(err)
			}
			plan += detail + "\n"
		}
		rows.Close()
		if !strings.Contains(plan, want) {
			t.Errorf("uid %q: plan is\n%swant a search by %s", uid, plan, want)
		}
	}
}

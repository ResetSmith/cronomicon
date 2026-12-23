package runner

import (
	"context"
	"strings"
	"testing"
)

// An arrival for a job that is active waits under Queue and is refused, with
// the reason, under Forbid: whether the arrival finds the run or loses the job
// to it between its check and its own insert (2.7.2; that was refused with the
// database's error, under either policy).
func TestAnArrivalForAnActiveJobWaitsOrIsRefused(t *testing.T) {
	for _, policy := range []string{"Queue", "Forbid"} {
		for _, race := range []bool{false, true} {
			name := policy + " held"
			if race {
				name = policy + " race"
			}
			t.Run(name, func(t *testing.T) {
				svc := newTestService(t)
				insertRunner(t, svc, "r1", "one", "online", []string{"bash"})
				seedWatchJob(t, svc, "git", "ingest", "", `[{"path":"/srv/incoming/*.csv"}]`)
				ownWatchJobs(t, svc)
				if _, err := svc.db.Exec(`UPDATE jobs SET concurrency_policy = ? WHERE name = 'ingest'`, policy); err != nil {
					t.Fatal(err)
				}
				hold := `INSERT INTO runs (id, job_name, job_source, run_type, status, concurrency_key, triggered_by, trigger_kind, created_at)
					VALUES ('holder', 'other', 'git', 'bash', 'running', %KEY%, 't', 'workflow', '2026-08-11T00:00:00Z')`
				if race {
					hold = `CREATE TRIGGER race BEFORE INSERT ON runs WHEN NEW.id <> 'holder' AND NEW.status = 'queued' BEGIN ` +
						strings.Replace(strings.Replace(hold, "INSERT", "INSERT OR IGNORE", 1), "%KEY%", "NEW.concurrency_key", 1) + `; END`
				} else {
					hold = strings.Replace(hold, "%KEY%", "'uid-ingest'", 1)
				}
				if _, err := svc.db.Exec(hold); err != nil {
					t.Fatal(err)
				}
				sg := sightingIn{JobSource: "git", JobName: "ingest", Path: "/srv/incoming/a.csv", SizeBytes: 42, MTime: "2026-08-11T00:00:00Z"}
				ok, err := svc.recordAndFireSighting(context.Background(), "r1", sg, specFor(sg))
				if err != nil || ok != (policy == "Queue") {
					t.Errorf("fired = %v, %v", ok, err)
				}
				want, parked := "a run for this job is already active (concurrency policy)", 0
				if policy == "Queue" {
					want, parked = "queued behind an active run", 1
				}
				if got := sightingReason(t, svc, sg.Path); got != want {
					t.Errorf("reason = %q, want %q", got, want)
				}
				var n int
				if err := svc.db.QueryRow(`SELECT COUNT(*) FROM pending_runs WHERE name = 'ingest'`).Scan(&n); err != nil || n != parked {
					t.Errorf("parked = %d (%v), want %d", n, err, parked)
				}
				if n := runCountFor(t, svc, "ingest"); n != 0 {
					t.Errorf("%d runs started beside the active one", n)
				}
			})
		}
	}
}

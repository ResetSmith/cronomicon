package scheduler

import (
	"testing"
	"time"
)

// 2.6.1 HO-5: a run that was made before its job changed owner and ended after
// it still fires the reactions that watch the job. The run carries the job's
// source as it was when the run was made; the move rewrote the reactions to
// the job's new source. Matched by identity, they agree; asked of the source
// first, as the matcher did until 2.6.1, the run's end matched nothing.
func TestHO2_ARunThatStraddlesAMoveFiresWhatWatchesIt(t *testing.T) {
	pool := mustPool(t)
	s := New(pool, quietLog(), nil)
	seedJobRow(t, pool, "up", 1)
	seedJobRow(t, pool, "down", 1)
	seedReaction(t, pool, "down", "on-up", "up", "success")
	var upUID string
	if err := pool.QueryRowContext(ctxb(), `SELECT uid FROM jobs WHERE name = 'up'`).Scan(&upUID); err != nil {
		t.Fatal(err)
	}
	// The reaction watches `up` by identity, and the move made it Git's.
	if _, err := pool.ExecContext(ctxb(), `UPDATE reactions SET on_uid = ?, on_source = 'git' WHERE name = 'on-up'`, upUID); err != nil {
		t.Fatal(err)
	}
	// The run was made while `up` was built in the app.
	seedFinishedRun(t, pool, "r1", "up", "success", time.Minute)
	if _, err := pool.ExecContext(ctxb(), `UPDATE runs SET job_source = 'cronomicon', job_uid = ? WHERE id = 'r1'`, upUID); err != nil {
		t.Fatal(err)
	}

	primeCursor(t, s)
	s.ScanReactions(ctxb())
	if n := countPending(t, pool, "down"); n != 1 {
		t.Errorf("pending runs for down = %d, want 1: the run of the job that changed owner fired nothing", n)
	}

	// The name arm keeps the source: a reaction that pins nothing is not
	// matched by a run of another source.
	seedJobRow(t, pool, "other", 1)
	seedReaction(t, pool, "other", "on-up-by-name", "up", "success")
	if _, err := pool.ExecContext(ctxb(), `UPDATE reactions SET on_uid = NULL WHERE name = 'on-up-by-name'`); err != nil {
		t.Fatal(err)
	}
	seedFinishedRun(t, pool, "r2", "up", "success", 30*time.Second)
	if _, err := pool.ExecContext(ctxb(), `UPDATE runs SET job_source = 'cronomicon', job_uid = ? WHERE id = 'r2'`, upUID); err != nil {
		t.Fatal(err)
	}
	s.ScanReactions(ctxb())
	if n := countPending(t, pool, "other"); n != 0 {
		t.Errorf("a reaction by name matched a run of another source: %d pending", n)
	}
}

// 2.6.1 HO-4: the rate brake's anchor is the reaction's owner by identity. A
// move changes the owner's source, and the delivery rows keep the old one.
func TestHO2_TheRateBrakeKeepsItsAnchorAcrossAMove(t *testing.T) {
	pool := mustPool(t)
	s := New(pool, quietLog(), nil)
	seedJobRow(t, pool, "up", 1)
	seedJobRow(t, pool, "down", 1)
	seedReaction(t, pool, "down", "r", "up", "success", withMinInterval(3600))
	seedFinishedRun(t, pool, "r1", "up", "success", 3*time.Minute)
	primeCursor(t, s)
	s.ScanReactions(ctxb())
	if n := countPending(t, pool, "down"); n != 1 {
		t.Fatalf("pending = %d, want the first event fired", n)
	}
	// `down` changes owner: its reaction's source is rewritten, the delivery
	// row keeps the source it was written with.
	if _, err := pool.ExecContext(ctxb(), `UPDATE reactions SET owner_source = 'cronomicon' WHERE name = 'r'`); err != nil {
		t.Fatal(err)
	}
	seedFinishedRun(t, pool, "r2", "up", "success", time.Minute)
	s.ScanReactions(ctxb())
	if n := countPending(t, pool, "down"); n != 1 {
		t.Errorf("pending = %d, want 1: the brake lost its anchor when the owner's source changed", n)
	}
}

// 2.6.1 HO-5, the other direction (HO3): a run made while its job was a file
// of its repository and ended after the job was kept in the app fires the
// reactions that watch the job, which the return rewrote to the app's source.
func TestHO3_ARunThatStraddlesAReturnFiresWhatWatchesIt(t *testing.T) {
	pool := mustPool(t)
	s := New(pool, quietLog(), nil)
	seedJobRow(t, pool, "up", 1)
	seedJobRow(t, pool, "down", 1)
	seedReaction(t, pool, "down", "on-up", "up", "success")
	var upUID string
	if err := pool.QueryRowContext(ctxb(), `SELECT uid FROM jobs WHERE name = 'up'`).Scan(&upUID); err != nil {
		t.Fatal(err)
	}
	// `up` is the app's now, and so is the reaction's statement of it.
	for _, q := range []string{
		`UPDATE jobs SET source = 'cronomicon', repo_id = NULL, source_path = NULL WHERE name = 'up'`,
		`UPDATE reactions SET on_uid = '` + upUID + `', on_source = 'cronomicon' WHERE name = 'on-up'`,
	} {
		if _, err := pool.ExecContext(ctxb(), q); err != nil {
			t.Fatal(err)
		}
	}
	// The run was made while `up` was a file of its repository.
	seedFinishedRun(t, pool, "r1", "up", "success", time.Minute)
	if _, err := pool.ExecContext(ctxb(), `UPDATE runs SET job_source = 'git', job_uid = ? WHERE id = 'r1'`, upUID); err != nil {
		t.Fatal(err)
	}
	primeCursor(t, s)
	s.ScanReactions(ctxb())
	if n := countPending(t, pool, "down"); n != 1 {
		t.Errorf("pending runs for down = %d, want 1: the run of the job kept in the app fired nothing", n)
	}
}

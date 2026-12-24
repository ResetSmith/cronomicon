package workflow

import (
	"context"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/runreason"
)

// 2.7.2: no skipped step holds its job's overlap key. The newest row of a key
// decides whether a cron fire's own Forbid skip was recorded already, so a step
// skipped for its branch's other arm swallowed the skip of the next fire, and
// the detector sent "did not run" for it
// (scheduler.TestAStepsSkippedRowDoesNotHideAFiresOwn).
func TestNoSkippedStepHoldsItsJobsKey(t *testing.T) {
	e := identityPool(t)
	ctx := context.Background()
	defs := map[string]jobDef{StepKey(Step{Name: "load"}): {runType: "bash", concurrencyKey: "shared", uid: "uid-load"}}
	for _, reason := range []string{runreason.UntakenArm, reasonStepJobActive} {
		e.recordSkippedStep(ctx, "", Step{Name: "load"}, "", "t@example.com", defs, reason)
	}
	var rows, keyed int
	if err := e.db.QueryRow(`SELECT COUNT(*), COUNT(concurrency_key) FROM runs WHERE status = 'skipped'`).Scan(&rows, &keyed); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || keyed != 0 {
		t.Errorf("%d skipped rows, %d with a key; want 2 and 0", rows, keyed)
	}
}

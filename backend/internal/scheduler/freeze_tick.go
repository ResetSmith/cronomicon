package scheduler

import (
	"context"

	"github.com/ResetSmith/cronomicon/internal/auditlog"
	"github.com/ResetSmith/cronomicon/internal/calendar"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/timetext"
)

// The freeze tick (2.5.9 FO-13, question 266 (a)): a run already queued when a
// freeze comes into force is not taken by any runner (the claim reads
// execspec.FreezeRuleSQL), and this pass, every promotion tick, ENDS it:
// skipped, the freeze named, as the same run would have been recorded or
// refused a moment later at production. It frees the run's concurrency key,
// its place under the caps and (a setup run) its scope's setup slot, so it
// never stands in the way of an override, and nothing lands all at once when
// the freeze ends. Exempt as at the claim, by the same rule: a step of a
// running workflow (question 267), and any run started during a freeze (the
// owner, 2026-12-10: an overridden run is never stopped while it waits). A running run is not touched (a freeze stops starts; Stop is a
// person's). Beside the row: a run-end activity row and no alert (question
// 272: the freeze announced itself, and a freeze over a full queue would page
// once per run).

// ReasonEndedByFreeze is the stored reason's start; the freezes follow.
const ReasonEndedByFreeze = "Skipped: a freeze came into force before a runner took it"

// EndFrozenQueuedRuns ends every queued run a freeze in force stops. A read
// that fails ends nothing (fail-open, logged), as the claim admits.
func (s *Scheduler) EndFrozenQueuedRuns(ctx context.Context) {
	f, err := execspec.FreezesNowForClaim(ctx, s.db)
	if err != nil {
		s.log.Error("freeze tick: read the freezes in force — ending nothing", "err", err)
		return
	}
	if !f.Any() {
		return
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, r.job_name, COALESCE(r.job_uid, ''), COALESCE(r.scope, ''), COALESCE(r.owner_agency, 'global'),
		       COALESCE(r.freeze_override, '')
		  FROM runs r
		 WHERE r.status = 'queued' AND r.executor = 'runner' AND NOT `+execspec.FreezeRuleSQL("r"),
		execspec.FreezeArgs(f)...)
	if err != nil {
		s.log.Error("freeze tick: find the runs a freeze stops", "err", err)
		return
	}
	type stopped struct{ id, job, uid, scope, agency, override string }
	var runs []stopped
	for rows.Next() {
		var r stopped
		if rows.Scan(&r.id, &r.job, &r.uid, &r.scope, &r.agency, &r.override) == nil {
			runs = append(runs, r)
		}
	}
	rows.Close()
	for _, r := range runs {
		// The freezes that stop it: not one it was started through (the
		// review of FO1, finding 5).
		var fs []calendar.FreezeInForce
		o, _ := ParseFreezeOverride(r.override)
		for _, fz := range f.For(r.agency) {
			if !o.Covers([]calendar.FreezeInForce{fz}) {
				fs = append(fs, fz)
			}
		}
		reason := ReasonEndedByFreeze
		byCal := calendar.FreezeCalendar
		if len(fs) > 0 {
			reason += " (" + FreezeWords(fs) + ")"
			if fs[0].Kind == calendar.FreezeKindCalendar {
				byCal = fs[0].Name
			}
		}
		now := timetext.Now()
		res, err := s.db.ExecContext(ctx, `
			UPDATE runs SET status = 'skipped', completed_at = ?, queued_reason = ?, suppressed_by_calendar = ?
			 WHERE id = ? AND status = 'queued'`, now, reason, byCal, r.id)
		if err != nil {
			s.log.Error("freeze tick: end a run", "trace", r.id, "err", err)
			continue
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue // taken or ended meanwhile
		}
		// Outcome warning (the activity table's outcomes are success, failure
		// and warning; nothing failed), the reason as the summary.
		if err := auditlog.WriteActivity(ctx, s.db, auditlog.ActivityParams{
			At: now, Kind: "run-end", Outcome: "warning", Actor: "scheduler",
			JobName: r.job, JobUID: r.uid, TraceID: r.id, Scope: r.scope, AgencyID: r.agency, Summary: reason,
		}); err != nil {
			s.log.Error("freeze tick: record a run's end", "trace", r.id, "err", err)
		}
		s.log.Info("freeze tick: ended a queued run a freeze stops", "trace", r.id, "job", r.job, "agency", r.agency)
	}
}

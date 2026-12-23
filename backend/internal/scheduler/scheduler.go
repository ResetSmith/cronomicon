// Package scheduler owns the cron scheduler and the run-enqueue logic.
//
// The scheduler reads the `jobs` table (populated by B3/gitlab), registers
// cron entries for jobs that have a schedule, and fires them by inserting a
// `runs` row with status='queued'.  B4 (runner) drains the queue; scheduler
// never imports B3, B4, or B6.
//
// Lifecycle: call New(...).Start(ctx); the orchestrator (main.go) is
// responsible for calling Start — this package exposes the seam but cannot
// self-register because it cannot import the main package.
//
// S16 concurrency: if a job has concurrency_policy='Forbid' and an active run
// (queued or running) shares the concurrency_key (default = job name), the
// scheduler skips that fire and logs the reason.
package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ResetSmith/cronomicon/internal/agencyid"

	"github.com/robfig/cron/v3"

	"github.com/ResetSmith/cronomicon/internal/calendar"
	"github.com/ResetSmith/cronomicon/internal/cronutil"
	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/envmerge"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/notify"
	"github.com/ResetSmith/cronomicon/internal/runcap"
	"github.com/ResetSmith/cronomicon/internal/runref"
	"github.com/ResetSmith/cronomicon/internal/timetext"
)

const (
	// settingsKeyMax is the installation's cap's settings row (runcap.Max reads it).
	settingsKeyMax = "maxConcurrent"
	// reloadBackstopInterval is the low-frequency fallback reload cadence; the
	// primary reload trigger is the onSyncComplete callback (ReloadIfChanged).
	reloadBackstopInterval = 5 * time.Minute
)

// WorkflowFirer dispatches a scheduled workflow. It is injected via
// SetWorkflowFirer so the scheduler need not import the workflow package
// (which itself imports scheduler).
type WorkflowFirer func(ctx context.Context, f WorkflowFire)

// WorkflowFire is one scheduled fire of a workflow, as the firer is handed it.
//
// UID is WHICH workflow: the row the schedule entry belongs to. Until 2.4.0
// the firer was handed a source and a name and looked the workflow up by
// them, and two agencies may each hold a workflow of one name: one agency's
// schedule ran the other's steps, and its own workflow never ran on its
// schedule (present defect 34). Source and Name are what the run is called.
type WorkflowFire struct {
	UID          string
	Source       string
	Name         string
	ScheduleName string
	EnvJSON      string
}

// Scheduler wraps the cron engine and the enqueue logic.
type Scheduler struct {
	db  *sql.DB
	log *slog.Logger
	cr  *cron.Cron

	// reloadMu makes a reload one step: read the entries, remove the old, add the
	// new. Reloads are asked for from several goroutines (every in-app save, the
	// hook after every sync, the backstop), and two that overlapped could each
	// remove the entries and then each add its set: every schedule in the engine
	// twice, and every job on the default concurrency policy enqueued twice at
	// each of its times, until the next reload. Taken before mu, never after.
	reloadMu sync.Mutex
	watchMu  sync.Mutex // noteWatched: both SLA loops read and rewrite the record

	mu                sync.Mutex
	loc               *time.Location       // effective app zone the engine fires in (never nil)
	loadedGeneration  string               // definitions generation the current cron entries were loaded at
	loadedFingerprint string               // DB fingerprint of the loaded job/workflow definitions
	reloads           int                  // count of reloads (for testing reload gating)
	wfFirer           WorkflowFirer        // set via SetWorkflowFirer; nil ⇒ workflows don't fire
	pendingWfFirer    PendingWorkflowFirer // set via SetPendingWorkflowFirer; nil ⇒ pending workflow rows retry
	notifier          notify.Notifier      // SL — set via SetNotifier; nil ⇒ no SLA/missed-run alerts

	// ownerlessLogged is the schedule entries already reported by
	// logOwnerlessEntries, so that each is said once and not at every reload.
	// Read and written under reloadMu.
	ownerlessLogged map[string]bool
}

// newCronEngine builds a cron engine that fires in loc. robfig/cron fixes its
// location at construction (it cannot be re-zoned in place), so a zone change
// rebuilds the engine via RebuildWithLocation.
func newCronEngine(log *slog.Logger, loc *time.Location) *cron.Cron {
	return cron.New(
		cron.WithSeconds(), // 6-field expressions like GitLab CI; fall back to 5-field
		cron.WithLogger(cron.VerbosePrintfLogger(newCronLogger(log))),
		cron.WithLocation(loc),
	)
}

// New constructs a Scheduler firing in loc (the effective app zone, resolved at
// startup via settings.ResolveEffectiveTimezone). A nil loc degrades to
// time.Local. Call Start to begin scheduling.
func New(database *sql.DB, log *slog.Logger, loc *time.Location) *Scheduler {
	if loc == nil {
		loc = time.Local
	}
	return &Scheduler{
		db:  database,
		log: log,
		loc: loc,
		cr:  newCronEngine(log, loc),
	}
}

// RebuildWithLocation replaces the cron engine with one that fires in newLoc and
// re-registers every entry. robfig/cron fixes its location at construction, so a
// zone change cannot be applied in place — the engine is swapped wholesale. The
// call is idempotent (a no-op when newLoc already matches the active zone) and
// mutex-guarded against concurrent rebuilds. It is wired to the
// ScheduleTimezoneReload hook and fired after the operator saves a new zone.
func (s *Scheduler) RebuildWithLocation(ctx context.Context, newLoc *time.Location) error {
	if newLoc == nil {
		newLoc = time.Local
	}
	s.mu.Lock()
	if s.loc != nil && s.loc.String() == newLoc.String() {
		s.mu.Unlock()
		return nil // idempotent: zone unchanged
	}
	old := s.cr
	s.cr = newCronEngine(s.log, newLoc)
	s.loc = newLoc
	s.mu.Unlock()

	// Stop the old engine (lets in-flight fires finish) before re-registering and
	// starting the new one. Reload re-adds every entry from the DB into s.cr.
	if old != nil {
		old.Stop()
	}
	reloadErr := s.Reload(ctx)
	// ALWAYS start the new engine, even if the reload failed — mirroring Start()'s
	// non-fatal philosophy. The zone is already adopted (s.loc/s.cr swapped above);
	// a failed reload means the engine runs with no/partial entries until the next
	// backstop or callback reload re-populates it, rather than wedging scheduling
	// entirely (principle §2.2: the scheduler never wedges). A retry to the same
	// zone is then a safe no-op (idempotency check) because the backstop converges.
	s.cr.Start()
	if reloadErr != nil {
		// The new engine has no entries (the old one's went with it), so what
		// the backstop compares is forgotten: its next pass finds a difference
		// and reloads. Without this it found none, and the engine stayed empty.
		s.mu.Lock()
		s.loadedGeneration, s.loadedFingerprint = "", ""
		s.mu.Unlock()
		s.log.Error("scheduler: timezone rebuild reload failed; engine started, entries reload via backstop", "zone", newLoc.String(), "err", reloadErr)
		return reloadErr
	}
	s.log.Info("scheduler: rebuilt for timezone change", "zone", newLoc.String())
	return nil
}

// SetWorkflowFirer installs the callback used to dispatch scheduled workflows.
// Call before Start (or before the first reload that registers workflows).
func (s *Scheduler) SetWorkflowFirer(f WorkflowFirer) {
	s.mu.Lock()
	s.wfFirer = f
	s.mu.Unlock()
}

// Start loads enabled scheduled jobs/workflows and starts the cron loop.
// It blocks until ctx is cancelled. A low-frequency backstop ticker reloads if
// the git SHA changed without an onSyncComplete callback reaching us.
func (s *Scheduler) Start(ctx context.Context) error {
	if err := s.Reload(ctx); err != nil {
		s.log.Error("scheduler: initial load failed", "err", err)
		// Non-fatal: cron will still run, just with no entries until the next
		// reload (callback or backstop).
	}
	s.cr.Start()
	go s.backstopLoop(ctx)
	go s.pendingLoop(ctx) // AR — deferred ad-hoc runs; first pass is restart catch-up
	// RX — reactions. A separate loop from pendingLoop even though both end at
	// pending_runs: this one is a PRODUCER (it decides what to park) and that one
	// is the consumer (it decides what to fire). Its first pass anchors the
	// cursor rather than discharging history.
	go s.reactionLoop(ctx)
	// SL — the two retrospective scans. Neither fires anything: one warns that a
	// run is late, the other that one never started. Both anchor on their first
	// pass rather than discharging history (see sla.go).
	go s.slaLoop(ctx)
	go s.missedLoop(ctx)
	<-ctx.Done()
	stopCtx := s.cr.Stop()
	select {
	case <-stopCtx.Done():
	case <-time.After(10 * time.Second):
		s.log.Warn("scheduler: cron stop timed out after 10s")
	}
	return nil
}

// backstopLoop periodically reloads if the definitions generation advanced or
// the tables changed, as a fallback for a missed/failed onSyncComplete callback.
func (s *Scheduler) backstopLoop(ctx context.Context) {
	t := time.NewTicker(reloadBackstopInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.ReloadIfChanged(ctx, s.currentGeneration(ctx))
		}
	}
}

// currentGeneration reads the definitions generation: a counter that every
// sync of every repository advances in its transaction (GR-29, migration
// 1330). Empty if it cannot be read. Until 2.4.0 this half of the reload gate
// was the commit of the last sync, of the one repository there was.
func (s *Scheduler) currentGeneration(ctx context.Context) string {
	var n sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT n FROM definitions_generation WHERE id = 1`).Scan(&n); err != nil || !n.Valid {
		return ""
	}
	return strconv.FormatInt(n.Int64, 10)
}

// ReloadIfChanged reloads only when generation differs from the one the
// current cron entries were loaded at, or if the database-level fingerprint has
// drifted. This is the onSyncComplete hook — it avoids tearing down and
// re-adding all entries when nothing changed. An empty generation forces a
// reload.
func (s *Scheduler) ReloadIfChanged(ctx context.Context, generation string) {
	fp := s.dbFingerprint(ctx)

	s.mu.Lock()
	cur := s.loadedGeneration
	curFP := s.loadedFingerprint
	s.mu.Unlock()

	if generation != "" && generation == cur && fp == curFP {
		return
	}
	if err := s.Reload(ctx); err != nil {
		s.log.Error("scheduler: reload-if-changed failed", "err", err)
	}
}

// scheduleEntry is one cron entry read from the tables and ready to be
// registered: its schedule, what it fires, and the log line that says so.
type scheduleEntry struct {
	sched      cron.Schedule
	job        cron.Job
	registered func()
}

// Reload replaces the cron entries with what the tables say now. Safe to call
// multiple times (e.g. after a git sync rebuilds the definition tables). It
// reads jobs and workflows from definition_schedules.
//
// It READS FIRST and removes the entries that are firing only once the new set
// is in hand. A reload whose read fails returns its error and changes nothing:
// what was firing goes on firing. Until 2.4.0 it removed every entry and then
// read, so a read that failed (its context had ended: the request that asked
// for the reload was abandoned) left the scheduler with no entries; and since
// what it compares to decide whether to reload was as it had been, neither the
// next caller nor the backstop put them back. Every schedule had stopped.
//
// One reload at a time (reloadMu). The read is inside it too, so that of two
// reloads asked for together the one that swaps last is also the one that read
// last, and the entries left are the newest reading of the tables.
func (s *Scheduler) Reload(ctx context.Context) error {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()

	// What this reload will be remembered as having loaded, read BEFORE the
	// entries: a sync that commits while the entries are being read or swapped
	// is then newer than what is remembered, and its hook (or the backstop)
	// reloads. Read afterwards, as it was until 2.4.0, such a sync was
	// remembered as loaded when it was not, and nothing loaded it.
	gen := s.currentGeneration(ctx)
	fp := s.dbFingerprint(ctx)

	jobs, err := s.loadJobEntries(ctx)
	if err != nil {
		return err
	}
	wfs, err := s.loadWorkflowEntries(ctx)
	if err != nil {
		return err
	}
	s.logOwnerlessEntries(ctx)

	// The engine as it is now. A timezone change swaps the engine for a new one
	// and then reloads; if it swaps while this reload is under way, this one
	// fills the engine that was replaced and the timezone change's own reload,
	// which waits its turn behind this one, fills the new.
	s.mu.Lock()
	cr := s.cr
	s.mu.Unlock()
	for _, e := range cr.Entries() {
		cr.Remove(e.ID)
	}
	for _, e := range append(jobs, wfs...) {
		cr.Schedule(e.sched, e.job)
		e.registered()
	}

	s.mu.Lock()
	s.loadedGeneration = gen
	s.loadedFingerprint = fp
	s.reloads++
	s.mu.Unlock()
	return nil
}

// logOwnerlessEntries says, once for each, which schedule entries the two
// loaders left out because they record no owner and two definitions hold
// their name (see loadJobEntries). Such an entry does not fire. The notice
// schedule_entry_no_owner says so in the inbox, with the agencies of the
// definitions; this line is the server's own record of it. Called by Reload,
// under reloadMu.
func (s *Scheduler) logOwnerlessEntries(ctx context.Context) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT ds.owner_kind, ds.owner_source, ds.owner_name, ds.name
		  FROM definition_schedules ds
		 WHERE ds.owner_uid IS NULL
		   AND CASE ds.owner_kind
		         WHEN 'job' THEN (SELECT COUNT(*) FROM jobs o WHERE o.name = ds.owner_name AND o.source = ds.owner_source)
		         ELSE            (SELECT COUNT(*) FROM workflows o WHERE o.name = ds.owner_name AND o.source = ds.owner_source)
		       END > 1
		 ORDER BY ds.owner_kind, ds.owner_source, ds.owner_name, ds.name`)
	if err != nil {
		s.log.Error("scheduler: read schedule entries with no owner", "err", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var kind, source, owner, entry string
		if err := rows.Scan(&kind, &source, &owner, &entry); err != nil {
			s.log.Error("scheduler: read schedule entries with no owner", "err", err)
			return
		}
		key := kind + "\x00" + source + "\x00" + owner + "\x00" + entry
		if s.ownerlessLogged[key] {
			continue
		}
		if s.ownerlessLogged == nil {
			s.ownerlessLogged = map[string]bool{}
		}
		s.ownerlessLogged[key] = true
		s.log.Warn("scheduler: a schedule entry records no owner and more than one definition holds its name: it does not fire. "+
			"Add the schedule to the definition it belongs to; the notice schedule_entry_no_owner names the entry and the definitions",
			"kind", kind, "source", source, "definition", owner, "entry", entry)
	}
	if err := rows.Err(); err != nil {
		s.log.Error("scheduler: read schedule entries with no owner", "err", err)
	}
}

// dbFingerprint generates a simple string fingerprint of the jobs, workflows, and
// definition_schedules count and maximum modification timestamp. This is used by
// the backstop loop to detect DB-authored changes that bypassed onSyncComplete.
func (s *Scheduler) dbFingerprint(ctx context.Context) string {
	var jobCount, wfCount, schedCount int
	var maxJobTime, maxWfTime sql.NullString
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs`).Scan(&jobCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM workflows`).Scan(&wfCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM definition_schedules`).Scan(&schedCount)
	_ = s.db.QueryRowContext(ctx, `SELECT MAX(COALESCE(last_modified_at, created_at, synced_at, '')) FROM jobs`).Scan(&maxJobTime)
	_ = s.db.QueryRowContext(ctx, `SELECT MAX(COALESCE(last_modified_at, created_at, synced_at, '')) FROM workflows`).Scan(&maxWfTime)
	return fmt.Sprintf("%d:%d:%d:%s:%s", jobCount, wfCount, schedCount, maxJobTime.String, maxWfTime.String)
}

// loadJobEntries reads every job schedule that should fire and builds its
// entry. It registers nothing.
func (s *Scheduler) loadJobEntries(ctx context.Context) ([]scheduleEntry, error) {
	type jobRow struct {
		schedName, cron   string
		envJSON           sql.NullString
		startAt, endAt    sql.NullString
		interval          sql.NullString
		name, source      string
		runType           string
		scope             sql.NullString
		concurrencyPolicy string
		concurrencyKey    sql.NullString
		uid               string
	}

	// Source-aware join (A9): a (source,name) job binds only to its own
	// (owner_source,owner_name) schedules, so same-named git/cronomicon jobs don't
	// cross-fire each other's schedules.
	// R2-3 — joined on the entry's owner_uid, with the (name, source) pair kept
	// as the arm for entries that carry no uid. The fallback is not optional
	// here: a schedule entry that drops out of THIS join simply stops firing,
	// with no error and nothing in the log, so a uid-only join would turn any
	// missed writer into silently unscheduled work. Same shape as the cascade
	// triggers (migration 1020), for the same reason.
	//
	// The name arm holds only where ONE job holds the name (2.4.0; the owner's
	// decision of 2026-10-13, R5's question 11). Since a name can be held by a
	// job in each agency, an entry with no owner under a name two jobs hold
	// joined them both, and each ran at the other's times, on its own hosts.
	// Which of them the entry belongs to is not recorded (the upgrade to
	// schedule identity, migration 1300, left such an entry as it found it),
	// so it fires neither, and logOwnerlessEntries says so. Every job of the
	// name counts, one in the recycle bin too: the entry may be its.
	rows, err := s.db.QueryContext(ctx, `
		SELECT ds.name, ds.cron, ds.env, ds.start_at, ds.end_at, ds.interval,
		       j.name, j.source, j.run_type, j.scope, j.concurrency_policy, j.concurrency_key,
		       COALESCE(j.uid,'')
		FROM definition_schedules ds
		JOIN jobs j ON (ds.owner_uid IS NOT NULL AND j.uid = ds.owner_uid)
		            OR (ds.owner_uid IS NULL AND j.name = ds.owner_name AND j.source = ds.owner_source
		                AND (SELECT COUNT(*) FROM jobs o WHERE o.name = ds.owner_name AND o.source = ds.owner_source) = 1)
		-- RH: a binned definition must stop firing. The soft delete is an UPDATE,
		-- so the AFTER DELETE cascade never ran and ds still has its rows — this
		-- filter is what actually retires the entry.
		WHERE ds.owner_kind = 'job' AND j.enabled = 1 AND j.deleted_at IS NULL
	`)
	if err != nil {
		return nil, fmt.Errorf("query scheduled jobs: %w", err)
	}
	defer rows.Close()

	var jobs []jobRow
	for rows.Next() {
		var j jobRow
		if err := rows.Scan(&j.schedName, &j.cron, &j.envJSON, &j.startAt, &j.endAt, &j.interval,
			&j.name, &j.source, &j.runType, &j.scope, &j.concurrencyPolicy, &j.concurrencyKey,
			&j.uid); err != nil {
			s.log.Error("scheduler: scan job schedule row", "err", err)
			continue
		}
		jobs = append(jobs, j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate scheduled jobs: %w", err)
	}

	entries := make([]scheduleEntry, 0, len(jobs))
	for _, j := range jobs {
		// One seam for all three modes (cron / interval / once): ParseSpec
		// resolves the mode and applies the activation window, so the engine
		// registers every entry identically.
		spec := cronutil.Spec{Cron: j.cron, Interval: j.interval.String, Window: parseWindowCols(j.startAt, j.endAt)}
		sched, err := cronutil.ParseSpec(spec)
		if err != nil {
			s.log.Error("scheduler: invalid schedule spec", "job", j.name, "schedule", j.schedName,
				"spec", cronutil.DescribeSpec(spec), "err", err)
			continue
		}
		scope := ""
		if j.scope.Valid {
			scope = j.scope.String
		}
		concKey := cronutil.ConcurrencyKey(j.concurrencyKey.String, keyAgency(ctx, s.db, j.concurrencyKey.String, j.uid, j.source, j.name), j.uid, j.source, j.name)
		envJSON := j.envJSON.String
		entries = append(entries, scheduleEntry{
			sched: sched,
			job: cron.FuncJob(func() {
				s.fire(j.source, j.name, j.uid, j.runType, scope, j.concurrencyPolicy, concKey, j.schedName, envJSON)
			}),
			registered: func() {
				s.log.Info("scheduler: registered job schedule", "job", j.name, "schedule", j.schedName,
					"spec", cronutil.DescribeSpec(spec), "window", windowLogState(spec.Window, time.Now()))
			},
		})
	}
	return entries, nil
}

// loadWorkflowEntries is loadJobEntries for workflows.
func (s *Scheduler) loadWorkflowEntries(ctx context.Context) ([]scheduleEntry, error) {
	type wfRow struct {
		schedName, cron string
		envJSON         sql.NullString
		startAt, endAt  sql.NullString
		interval        sql.NullString
		name, source    string
		uid             string
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT ds.name, ds.cron, ds.env, ds.start_at, ds.end_at, ds.interval, w.name, w.source,
		       COALESCE(w.uid, '')
		FROM definition_schedules ds
		-- R2-3 — uid-keyed with a name arm, exactly as loadJobEntries above; see the
		-- comment there for why the fallback is mandatory rather than defensive,
		-- and why it holds only where one workflow holds the name.
		JOIN workflows w ON (ds.owner_uid IS NOT NULL AND w.uid = ds.owner_uid)
		                 OR (ds.owner_uid IS NULL AND w.name = ds.owner_name AND w.source = ds.owner_source
		                     AND (SELECT COUNT(*) FROM workflows o WHERE o.name = ds.owner_name AND o.source = ds.owner_source) = 1)
		WHERE ds.owner_kind = 'workflow' AND w.enabled = 1 AND w.deleted_at IS NULL -- RH
	`)
	if err != nil {
		return nil, fmt.Errorf("query scheduled workflows: %w", err)
	}
	defer rows.Close()

	var wfs []wfRow
	for rows.Next() {
		var wf wfRow
		if err := rows.Scan(&wf.schedName, &wf.cron, &wf.envJSON, &wf.startAt, &wf.endAt, &wf.interval, &wf.name, &wf.source, &wf.uid); err != nil {
			s.log.Error("scheduler: scan workflow schedule row", "err", err)
			continue
		}
		wfs = append(wfs, wf)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate scheduled workflows: %w", err)
	}

	entries := make([]scheduleEntry, 0, len(wfs))
	for _, wf := range wfs {
		spec := cronutil.Spec{Cron: wf.cron, Interval: wf.interval.String, Window: parseWindowCols(wf.startAt, wf.endAt)}
		sched, err := cronutil.ParseSpec(spec)
		if err != nil {
			s.log.Error("scheduler: invalid workflow schedule spec", "workflow", wf.name, "schedule", wf.schedName,
				"spec", cronutil.DescribeSpec(spec), "err", err)
			continue
		}
		envJSON := wf.envJSON.String
		entries = append(entries, scheduleEntry{
			sched: sched,
			job: cron.FuncJob(func() {
				// The uid of the row this entry joined: the entry's own workflow,
				// whatever else is called the same.
				s.fireWorkflow(wf.uid, wf.source, wf.name, wf.schedName, envJSON)
			}),
			registered: func() {
				s.log.Info("scheduler: registered workflow schedule", "workflow", wf.name, "schedule", wf.schedName,
					"spec", cronutil.DescribeSpec(spec), "window", windowLogState(spec.Window, time.Now()))
			},
		})
	}
	return entries, nil
}

// fire is called by the cron engine on each tick.  It honors operator pause,
// the global concurrency cap, and the S16 Forbid policy, then enqueues the run
// tagged with the schedule entry name and its env snapshot.
func (s *Scheduler) fire(source, jobName, jobUID, runType, scope, policy, concKey, scheduleName, envJSON string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Every run is written for the runner executor (LR-42): where it runs is
	// decided at claim time by agency, scope binding and capability, and the
	// server takes its share as the local runner. There is no executor to
	// resolve, and nothing on a job or a run chooses one.
	executor := execspec.ExecutorRunner

	// Central runs nothing (2.5.3, CA-1): a leftover of the built-in agency's is
	// skipped and recorded, as a pause is, so the schedule shows why.
	if DefinitionIsCentral(ctx, s.db, "job", source, jobName, jobUID) {
		s.log.Info("scheduler: skip fire — the built-in agency runs nothing", "job", jobName, "source", source, "schedule", scheduleName)
		if err := s.recordSuppression(ctx, EnqueueParams{
			JobName: jobName, JobSource: source, JobUID: jobUID, RunType: runType, Scope: scope,
			ScheduleName: scheduleName, Executor: executor,
		}, skipRecord{Reason: reasonCentralRunsNothing, Mode: dedupeEpisodeReason}); err != nil {
			s.log.Error("scheduler: record central skip", "job", jobName, "err", err)
		}
		return
	}

	// Operator pause (migration 030; 170 made it source/owner_kind aware): a
	// paused job's cron fires are skipped.
	if s.isPaused(ctx, source, "job", jobName, jobUID) {
		s.log.Info("scheduler: skip fire — job paused", "job", jobName, "source", source, "schedule", scheduleName)
		// SL-A: record it. A pause is an EXPECTED miss, and the missed-run
		// detector can only call a fire expected if the suppression left a row —
		// before this, pause and "the scheduler was dead" were indistinguishable.
		// ConcurrencyKey is deliberately left unset, as on the calendar path: PP-L8
		// assigns it only to Forbid runs, and dedupeEpisodeReason must not be
		// visible to the key-based Forbid de-dupe.
		if err := s.recordSuppression(ctx, EnqueueParams{
			JobName: jobName, JobSource: source, JobUID: jobUID, RunType: runType, Scope: scope,
			ScheduleName: scheduleName, Executor: executor,
		}, skipRecord{Reason: reasonJobPaused, Mode: dedupeEpisodeReason}); err != nil {
			s.log.Error("scheduler: record paused skip", "job", jobName, "err", err)
		}
		return
	}

	// CAL-6 — working calendars. Sits immediately after the pause check and
	// BEFORE the concurrency cap on purpose: a fire suppressed by policy must be
	// recorded as suppressed-by-policy, not swallowed by a cap that happened to be
	// full at the same moment. Bindings are read fresh per fire (calendar_gate.go).
	if g := s.calendarVerdict(ctx, source, "job", jobName, jobUID, scheduleName); g.Suppressed() {
		v := g.Verdict
		s.log.Info("scheduler: skip fire — suppressed by calendar",
			"job", jobName, "source", source, "schedule", scheduleName, "day", g.Day,
			"calendar", v.Calendar, "polarity", v.Polarity, "label", v.Label, "recorded", v.Record)
		// CAL-Q4: skip-polarity suppressions always record — that is the compliance
		// question. Only-polarity ones record solely when the calendar opted in,
		// or a weekdays-only entry would write ten audit rows every weekend.
		if v.Record {
			// ConcurrencyKey is deliberately left unset: PP-L8 assigns it only to
			// Forbid-policy runs, and the calendar de-dupe is keyed on the day
			// rather than the key precisely because most jobs carry neither.
			if err := s.recordSuppression(ctx, EnqueueParams{
				JobName: jobName, JobSource: source, JobUID: jobUID, RunType: runType, Scope: scope,
				ScheduleName: scheduleName, Executor: executor,
			}, g.record()); err != nil {
				s.log.Error("scheduler: record calendar suppression", "job", jobName, "err", err)
			}
		}
		return
	}

	// The concurrency cap (2.5.0 C6, internal/runcap): every agency's running
	// runs and this job's agency's waiting ones against the installation's
	// cap, and the agency's own runs against its cap when it has one.
	if v := runcap.AtProduction(ctx, s.db, definitionAgency(ctx, s.db, jobUID, "job")); v.Reached {
		s.log.Info("scheduler: skip fire — concurrency cap reached",
			"job", jobName, "agencyCap", v.Agency, "cap", v.Cap)
		// SL-A: same argument as the pause skip above. The cap is transient, so
		// the episode rule re-records once a real run lands in between — a fleet
		// at cap for an hour leaves one row, but two separate cap episodes on the
		// same day leave two.
		if err := s.recordSuppression(ctx, EnqueueParams{
			JobName: jobName, JobSource: source, JobUID: jobUID, RunType: runType, Scope: scope,
			ScheduleName: scheduleName, Executor: executor,
		}, skipRecord{Reason: capReason(v), Mode: dedupeEpisodeReason}); err != nil {
			s.log.Error("scheduler: record capped skip", "job", jobName, "err", err)
		}
		return
	}

	// Job-level env (JC10/JC11): the BASE layer beneath the firing schedule's env
	// (schedule wins on key collision, Q-JC9). Read fresh per fire, so an edit takes effect without waiting for the next
	// scheduler reload. NULL/empty job-env ⇒ MergeJSON returns the schedule env
	// unchanged (R2 no-op).
	//
	// TG-1: target_host rides the SAME per-fire read. The definition's single-host
	// pin is meaningless unless every trigger path delivers it onto the run — before
	// this, only the manual handler did, so a pinned job's cron fires resolved
	// targetHost="" and fanned out across the WHOLE scope (execspec.ResolveTargets).
	// Freshness semantics match env exactly: editing the pin applies on the next
	// fire, with no scheduler reload.
	// CA-10: the job-spec "connect as" identity rides the same per-fire read,
	// with the same freshness semantics — folded onto the run only for
	// identity-capable run types (RP-7; terraform authenticates through its
	// providers, and the stored field is advisory-warned at sync).
	// R2-5 — the per-fire read keys on the identity the reload resolved, never
	// on the (name, source) pair a sibling may now share.
	var jobEnv, jobTargetHost, jobSSHUser, jobSSHCred sql.NullString
	// A read that fails stops the fire (2.4.2, present defect 66): read as
	// nothing, the run lost its target host (and fanned out over the whole
	// scope, the TG-1 class) and its connect-as identity.
	if err := s.db.QueryRowContext(ctx,
		`SELECT env_json, target_host, ssh_user, ssh_credential FROM jobs
		  WHERE CASE WHEN ? != '' THEN uid = ? ELSE name = ? AND source = ? END`,
		jobUID, jobUID, jobName, source).
		Scan(&jobEnv, &jobTargetHost, &jobSSHUser, &jobSSHCred); err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.log.Error("scheduler: read the job — fire not enqueued", "job", jobName, "err", err)
		return
	}
	if !execspec.IdentityCapableRunType(runType) {
		jobSSHUser.String, jobSSHCred.String = "", ""
	}

	// Shared params: both the Forbid skip-record path and the enqueue success
	// path below mirror the same field assembly.
	// PP-L8: only GATE-HOLDING policies set ConcurrencyKey, so the partial unique
	// index (which excludes NULL) fires for them and not for Allow runs.
	//
	// QP widened this from "Forbid" to HoldsGate: a Queue run must carry the key
	// too, or the next fire has nothing to queue behind and the policy silently
	// degrades to Allow. The unique index is then what actually enforces
	// one-at-a-time; Forbid and Queue differ only in what happens to the fire
	// that meets it.
	effectiveConcKey := ""
	if cronutil.HoldsGate(policy) {
		effectiveConcKey = concKey
	}
	// M3/T3.6 — snapshot the agency SET the effective scope belongs to onto the run,
	// frozen at enqueue and intersected against runner membership at claim time
	// (hard isolation). A scope belongs to one agency (a shared one is Global's
	// since 1410), and the set is kept because a run's agencies are a set.
	scopeAgencies, aerr := execspec.ScopeAgencies(ctx, s.db, jobAgencyFor(ctx, s.db, jobUID, source, jobName), scope)
	if aerr != nil {
		// Not enqueued: a run written with a guessed agency set would be dispatched
		// to the wrong runners. Missed-run detection reports the fire that did not
		// happen, and the next fire tries again.
		s.log.Error("scheduler: read the scope's agencies — fire not enqueued", "job", jobName, "scope", scope, "err", aerr)
		return
	}
	// M4 — advisory: a scheduled run whose agencies have no online runner will sit
	// queued until one comes online. Log it (no human is watching an automated fire).
	if ok, _ := execspec.AgenciesHaveOnlineRunner(ctx, s.db, scopeAgencies); !ok && len(scopeAgencies) > 0 {
		s.log.Warn("scheduler: no online runner in the run's agencies — run will wait",
			"job", jobName, "agencies", scopeAgencies)
	}

	// RA-24 — the SCHEDULED half, and the one that actually matters under the ops
	// model (§13): admins wire jobs and SCHEDULE them; the ad-hoc trigger is the
	// exception. An unbound fire of a credential-consuming job resolves nothing and
	// is claimable by no departmental runner, with NO HUMAN WATCHING — so unlike the
	// trigger, there is nobody to hand a 422 to.
	//
	// Recorded as a terminal skipped run rather than dropped with a log line, for
	// exactly the reason recordSkippedFire exists: a fire that vanishes into the log
	// is a fire nobody knows didn't happen. The operator sees it in History with the
	// reason attached, next to the runs that did work.
	// R2F-1 — by identity, like every other per-fire read above: the script whose
	// bindings this probe checks must be the one THIS job references, not a
	// same-named sibling's.
	var scriptRef, scriptUID sql.NullString
	// As above: read as nothing, the script's bindings were not asked about.
	if err := s.db.QueryRowContext(ctx,
		`SELECT script_ref, script_uid FROM jobs WHERE CASE WHEN ? != '' THEN uid = ? ELSE name = ? AND source = ? END`,
		jobUID, jobUID, jobName, source).Scan(&scriptRef, &scriptUID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.log.Error("scheduler: read the job's script — fire not enqueued", "job", jobName, "err", err)
		return
	}
	owners := runref.RunOwners(source, jobName, jobUID, scriptRef.String, scriptUID.String)
	blocked, berr := runref.UnboundRunBlocked(ctx, s.db, owners, scope, scopeAgencies)
	if berr != nil {
		s.log.Error("scheduler: check unbound references", "job", jobName, "err", berr)
		return
	}
	if len(blocked) > 0 {
		s.log.Warn("scheduler: skip fire — unbound run consumes department-owned credentials",
			"job", jobName, "reference", blocked[0].Reference, "detail", runref.UnboundRefusal(blocked))
		if err := s.recordSuppression(ctx, EnqueueParams{
			JobName: jobName, JobSource: source, JobUID: jobUID, RunType: runType, Scope: scope,
			TargetHost: jobTargetHost.String, ScheduleName: scheduleName,
			ConcurrencyKey: effectiveConcKey, Executor: executor,
		}, skipRecord{Reason: runref.QueuedReasonUnboundReferences, Mode: dedupeEpisode,
			Day: calendar.DayOf(time.Now(), s.location()), Loc: s.location()}); err != nil {
			s.log.Error("scheduler: record unbound-reference skip", "job", jobName, "err", err)
		}
		return
	}
	// GR-15 — a job of an agency's repository whose scope is not that agency's
	// (the scope was given to another agency after the sync that accepted the
	// job). Recorded as skipped like the refusals around it, and as a STANDING
	// refusal: it holds until somebody moves the scope back or the repository
	// syncs, and one row a day says so.
	if stranded, serr := runref.RepoScopeMismatch(ctx, s.db, jobUID, source, jobName, scope); serr != nil {
		s.log.Error("scheduler: check the job's repository against its scope", "job", jobName, "err", serr)
		return
	} else if stranded {
		s.log.Warn("scheduler: skip fire — the job's scope does not belong to its repository's agency",
			"job", jobName, "scope", scope)
		if err := s.recordSuppression(ctx, EnqueueParams{
			JobName: jobName, JobSource: source, JobUID: jobUID, RunType: runType, Scope: scope,
			TargetHost: jobTargetHost.String, ScheduleName: scheduleName, Executor: executor,
		}, s.standingRefusal(runref.ReasonRepoScopeMismatch)); err != nil {
			s.log.Error("scheduler: record repository-scope skip", "job", jobName, "err", err)
		}
		return
	}
	// SB — the executor could not be resolved, or the resolution refuses the
	// fire. An unreadable binding must not be guessed at: the one wrong guess
	// available is "this scope is not bound", which sends a confined job out
	// from the control plane. And a job that asks for ssh on a scope bound to
	// runners is recorded as skipped rather than run from the server — the same
	// shape as the refusals around it, and for the same reason: nobody is
	// watching a cron fire, so the row in History is the only notice there is.
	// LR-47 — a key-bound shell job with no agent to deliver the key: the local
	// runner cannot, so the fire is recorded as skipped (same shape as the
	// unbound refusal above, same argument — nobody is watching a cron fire, and
	// a row that waits for a runner that does not exist holds the fleet cap).
	keys, kerr := runref.KeyBindingsNeedAgent(ctx, s.db, owners, nil, runType, jobAgencyFor(ctx, s.db, jobUID, source, jobName), scope)
	if kerr != nil {
		s.log.Error("scheduler: check key bindings", "job", jobName, "err", kerr)
		return
	}
	if len(keys) > 0 {
		s.log.Warn("scheduler: skip fire — key-bound job with no agent to deliver the key",
			"job", jobName, "reference", keys[0].Reference, "detail", runref.KeyBindingRefusal(keys))
		// No ConcurrencyKey, and a day-bounded episode: see standingRefusal. This
		// record used to carry the key and one unbounded episode, and had both of
		// the defects that function describes.
		if err := s.recordSuppression(ctx, EnqueueParams{
			JobName: jobName, JobSource: source, JobUID: jobUID, RunType: runType, Scope: scope,
			TargetHost: jobTargetHost.String, ScheduleName: scheduleName, Executor: executor,
		}, s.standingRefusal(runref.KeyBindingReason(keys))); err != nil {
			s.log.Error("scheduler: record key-binding skip", "job", jobName, "err", err)
		}
		return
	}
	// Present defect 44 — a project job with no agent that allows checkout to
	// wait for. The same shape and the same argument as the key-bound job
	// above: nobody is watching a cron fire, and a run that waits for an agent
	// that does not exist holds the installation's cap at every fire.
	if stuck, cerr := runref.CheckoutNeedsAgent(ctx, s.db, jobUID, source, jobName, scope); cerr != nil {
		s.log.Error("scheduler: check for an agent that allows checkout", "job", jobName, "err", cerr)
		return
	} else if stuck {
		s.log.Warn("scheduler: skip fire — a project job with no agent that allows checkout",
			"job", jobName, "scope", scope)
		if err := s.recordSuppression(ctx, EnqueueParams{
			JobName: jobName, JobSource: source, JobUID: jobUID, RunType: runType, Scope: scope,
			TargetHost: jobTargetHost.String, ScheduleName: scheduleName, Executor: executor,
		}, s.standingRefusal(runref.ReasonCheckoutNeedsAgent)); err != nil {
			s.log.Error("scheduler: record checkout skip", "job", jobName, "err", err)
		}
		return
	}
	params := EnqueueParams{
		JobName:        jobName,
		JobSource:      source,
		JobUID:         jobUID,
		RunType:        runType,
		Scope:          scope,
		TargetHost:     jobTargetHost.String,
		TriggerKind:    "scheduled",
		TriggeredBy:    "scheduler",
		ConcurrencyKey: effectiveConcKey,
		ScheduleName:   scheduleName,
		EnvJSON:        envmerge.MergeJSON(jobEnv.String, envJSON),
		Executor:       executor,
		SSHUser:        jobSSHUser.String,
		SSHCredential:  jobSSHCred.String,
		AgenciesJSON:   execspec.MarshalAgencies(scopeAgencies),
	}

	// S16 gate check. Forbid loses the fire; Queue parks it (QP).
	if cronutil.HoldsGate(policy) {
		conflict, err := s.hasActiveRunForKey(ctx, concKey)
		if err != nil {
			s.log.Error("scheduler: concurrency gate check", "err", err)
			return
		}
		if conflict {
			s.holdOrSkip(ctx, params, jobName, concKey, policy)
			return
		}
	}

	if err := EnqueueRun(ctx, s.db, params); err != nil {
		// PP-L8: the partial unique index on runs.concurrency_key catches any
		// check-then-insert race that slipped past the explicit check above (two
		// producers both reading no active run, then racing to insert). It is the
		// same conflict and is answered the same way: parked under Queue, a
		// skipped run under Forbid.
		if IsForbidConflict(err) {
			s.holdOrSkip(ctx, params, jobName, concKey, policy)
			return
		}
		s.log.Error("scheduler: enqueue run", "job", jobName, "err", err)
	}
}

// holdOrSkip answers a fire whose job is already active: parked behind the
// active run under Queue, else recorded as a skipped run.
func (s *Scheduler) holdOrSkip(ctx context.Context, params EnqueueParams, jobName, concKey, policy string) {
	if policy == cronutil.PolicyQueue {
		queued, qerr := TryQueue(ctx, s.db, params)
		if qerr != nil {
			s.log.Error("scheduler: queue fire", "job", jobName, "err", qerr)
			return
		}
		if queued {
			s.log.Info("scheduler: queued fire behind an active run",
				"job", jobName, "concurrency_key", concKey, "depth", QueueDepth(ctx, s.db, concKey))
			return
		}
		// Cap reached — fall back to Forbid's behaviour and SAY so. An
		// unbounded queue behind a wedged job is the runaway this cap
		// exists to prevent (the reaction-brake instinct), but a refusal
		// that leaves no trace is the invisible failure this file keeps
		// having to fix.
		// dedupeEpisodeReason, not dedupeEpisode, and the key is dropped
		// for the same reason the pause and cap paths drop it: keyed
		// de-dupe cannot tell a queue-full refusal from a Forbid skip, so
		// whichever landed first would swallow the other — and two jobs
		// sharing a custom concurrency key would refuse in silence. The
		// reason text is load-bearing here (see QueueFullReason).
		capParams := params
		capParams.ConcurrencyKey = ""
		if err := s.recordSuppression(ctx, capParams, skipRecord{
			Reason: QueueFullReason,
			Mode:   dedupeEpisodeReason,
		}); err != nil {
			s.log.Error("scheduler: record queue-full skip", "job", jobName, "err", err)
		}
		s.log.Warn("scheduler: skip fire — concurrency queue is full",
			"job", jobName, "concurrency_key", concKey, "cap", QueueCap)
		return
	}
	// V1.1-12: surface the suppressed fire in History as a terminal
	// 'skipped' run (best-effort; de-duped per blocking episode and day).
	if err := s.recordSuppression(ctx, params, skipRecord{
		Reason: "Skipped: a run for this job is already active (Forbid policy)",
		Mode:   dedupeEpisode,
		Day:    calendar.DayOf(time.Now(), s.location()), Loc: s.location(),
	}); err != nil {
		s.log.Error("scheduler: record skipped fire", "job", jobName, "err", err)
	}
	s.log.Info("scheduler: skip fire — Forbid concurrency conflict",
		"job", jobName, "concurrency_key", concKey)
}

// standingRefusal is the skip record for a fire refused because of how the JOB
// is defined — it asks for ssh on a scope bound to runners, or binds a key the
// ssh executor cannot deliver. Two things set such a refusal apart from the
// pause and cap skips it shares dedupeEpisodeReason with, and both were learned
// the hard way:
//
//   - It must carry NO concurrency key (the caller leaves it off the params).
//     dedupeEpisodeReason must not be visible to the key-based Forbid de-dupe:
//     carrying the key makes this row "the latest run for that key", and another
//     job sharing a custom key then has its own Forbid skip swallowed in silence.
//     The pause and cap paths drop the key for the same reason.
//   - Its episode is bounded by the DAY. A pause is excluded from missed-run
//     detection outright and a cap clears by itself; this refusal stands for as
//     long as the definition does, with detection still watching the job, and
//     detection accepts a skip row only from the same app-zone day as the fire it
//     explains. One row for the whole episode explains day one and is then
//     reported as a missed run, with an alert, every day after. One row a day
//     keeps History honest and the pager quiet.
func (s *Scheduler) standingRefusal(reason string) skipRecord {
	loc := s.location()
	return skipRecord{
		Reason: reason, Mode: dedupeEpisodeReason,
		Day: calendar.DayOf(time.Now(), loc), Loc: loc,
	}
}

// fireWorkflow dispatches a scheduled workflow via the injected firer, honoring
// the workflow pause sentinel ("__wf__"+name) and the global concurrency cap.
// uid is the workflow the entry belongs to ("" only where a caller has none):
// it is what the firer starts and what a suppressed fire is stamped with.
func (s *Scheduler) fireWorkflow(uid, source, workflowName, scheduleName, envJSON string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	s.mu.Lock()
	firer := s.wfFirer
	s.mu.Unlock()
	if firer == nil {
		s.log.Warn("scheduler: no workflow firer set — skipping", "workflow", workflowName)
		return
	}

	if DefinitionIsCentral(ctx, s.db, "workflow", source, workflowName, uid) {
		s.log.Info("scheduler: skip fire — the built-in agency runs nothing", "workflow", workflowName, "source", source, "schedule", scheduleName)
		if err := s.recordWorkflowSuppression(ctx, uid, source, workflowName, scheduleName,
			skipRecord{Reason: reasonCentralRunsNothing, Mode: dedupeEpisodeReason}); err != nil {
			s.log.Error("scheduler: record central skip", "workflow", workflowName, "err", err)
		}
		return
	}

	if s.isPaused(ctx, source, "workflow", workflowName, uid) {
		s.log.Info("scheduler: skip fire — workflow paused", "workflow", workflowName, "source", source, "schedule", scheduleName)
		// SL-A — the workflow half. CAL-32 already argued why this cannot reuse
		// recordSkippedFire: that one is job-shaped throughout.
		if err := s.recordWorkflowSuppression(ctx, uid, source, workflowName, scheduleName,
			skipRecord{Reason: reasonWorkflowPaused, Mode: dedupeEpisodeReason}); err != nil {
			s.log.Error("scheduler: record paused skip", "workflow", workflowName, "err", err)
		}
		return
	}

	// CAL-6 — the workflow half of the calendar gate. Suppressing the workflow's
	// own schedule entry suppresses the WHOLE run; the step jobs' calendars are
	// deliberately not consulted (§2.6), because a per-step calendar would mean a
	// workflow that half-runs, which is worse than either outcome.
	if g := s.calendarVerdict(ctx, source, "workflow", workflowName, uid, scheduleName); g.Suppressed() {
		v := g.Verdict
		s.log.Info("scheduler: skip fire — suppressed by calendar",
			"workflow", workflowName, "source", source, "schedule", scheduleName, "day", g.Day,
			"calendar", v.Calendar, "polarity", v.Polarity, "label", v.Label, "recorded", v.Record)
		if v.Record {
			if err := s.recordWorkflowSuppression(ctx, uid, source, workflowName, scheduleName, g.record()); err != nil {
				s.log.Error("scheduler: record calendar suppression", "workflow", workflowName, "err", err)
			}
		}
		return
	}

	if v := runcap.AtProduction(ctx, s.db, definitionAgency(ctx, s.db, uid, "workflow")); v.Reached {
		s.log.Info("scheduler: skip fire — concurrency cap reached",
			"workflow", workflowName, "agencyCap", v.Agency, "cap", v.Cap)
		// SL-A. CAL-32's header noted fireWorkflow "dropped even its
		// concurrency-cap skips with a log line" — this is that gap closed.
		if err := s.recordWorkflowSuppression(ctx, uid, source, workflowName, scheduleName,
			skipRecord{Reason: capReason(v), Mode: dedupeEpisodeReason}); err != nil {
			s.log.Error("scheduler: record capped skip", "workflow", workflowName, "err", err)
		}
		return
	}

	firer(ctx, WorkflowFire{UID: uid, Source: source, Name: workflowName, ScheduleName: scheduleName, EnvJSON: envJSON})
}

// isPaused reports whether a paused_jobs row exists for a definition, keyed by
// (source, owner_kind, name) since migration 170 (Q-G retired the "__wf__" name
// prefix in favor of an explicit owner_kind column).
//
// By the definition's IDENTITY where the caller has it (2.4.0): see IsPausedUID.
func (s *Scheduler) isPaused(ctx context.Context, source, ownerKind, name, uid string) bool {
	return IsPausedUID(ctx, s.db, source, ownerKind, name, uid)
}

// IsPausedUID is IsPaused for ONE definition (2.4.0).
//
// A pause is written with the identity of the definition it pauses
// (paused_jobs.owner_uid), and was read by source, kind and NAME. A name can be
// held by a definition in each agency: pausing one agency's `nightly` paused
// every agency's, and resuming it resumed none of the others' own pauses
// correctly either. A caller that has the definition's uid is answered for
// that definition: the pause that records it, or a pause of the name that
// records no owner (written before a pause recorded one, when there was one
// definition of the name). A caller with no uid is answered by the name, as
// before.
func IsPausedUID(ctx context.Context, database *sql.DB, source, ownerKind, name, uid string) bool {
	var n int
	_ = database.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM paused_jobs
		 WHERE owner_kind = ?1
		   AND ((?2 <> '' AND owner_uid = ?2)
		        OR ((owner_uid IS NULL OR ?2 = '') AND source = ?3 AND name = ?4))`,
		ownerKind, uid, source, name).Scan(&n)
	return n > 0
}

// AtCapacity reports whether the concurrency cap refuses a run of agency (an
// id) now (2.5.0 C6, runcap.AtProduction). Exported for the same reason as
// IsPaused: every producer applies it. Since 2.5.0 the claim asks too
// (runcap.ClaimSQL), so a run that escaped a producer still waits for a slot.
func AtCapacity(ctx context.Context, database *sql.DB, agency string) bool {
	return runcap.AtProduction(ctx, database, agency).Reached
}

// capReason is a capped fire's recorded reason: the installation's cap in the
// words it has always had, an agency's naming the agency.
func capReason(v runcap.Verdict) string {
	if v.Agency {
		return fmt.Sprintf("Skipped: %s's concurrency cap was reached", v.AgencyName)
	}
	return reasonConcurrencyCap
}

// EnqueueParams holds the fields for an enqueued run.
type EnqueueParams struct {
	JobName   string
	JobSource string // git | cronomicon (A9); empty ⇒ 'git'. Snapshotted on the run + used to resolve the job's denormalized fields by (name,source).
	// JobUID is the job's permanent identity (R2-5). Producers that resolved a
	// real job row pass it, and every denormalizing subselect in the run INSERT
	// keys on it — the only key that stays unambiguous now that a (source,
	// name) pair may match two jobs. Empty falls back to the pair, which the
	// enqueue resolves ONCE up front rather than per-subselect.
	JobUID         string
	RunType        string
	Scope          string
	TargetHost     string // EX.3/EX.5 — single-host target (empty ⇒ scope fan-out)
	TriggerKind    string // manual | scheduled | workflow | webhook
	TriggeredBy    string // email or "scheduler"
	ConcurrencyKey string
	WorkflowRunID  string // FK to workflow_runs.id; empty if standalone
	Executor       string // EX.3 — runner | ssh; empty ⇒ runs-table default ('ssh')
	ScheduleName   string // which schedule entry fired (empty ⇒ NULL)
	EnvJSON        string // env snapshot for this run as a JSON string (empty ⇒ NULL)
	OverrideJSON   string // F3 — ad-hoc override envelope (the env/hosts/scope/executor an operator supplied at trigger time) as JSON; empty ⇒ NULL. Set only on the manual run path; sibling to EnvJSON.
	// SSHUser / SSHCredential (CA, the ssh-user plan) — the run's frozen
	// effective "connect as" identity: remote login and ssh_credentials LABEL
	// (names only, CA-Q2). Phase A sets them from the manual trigger's per-run
	// override; Phase B folds a job-spec default in at every producer. Empty ⇒
	// NULL ⇒ the pre-CA per-host resolution.
	SSHUser       string
	SSHCredential string
	// AgenciesJSON is the run's frozen agency SET snapshot (migration 680, AG-Q2b) —
	// the JSON array claimRun intersects against runner membership. It REPLACES the
	// scalar Agency field, which was dual-written through v0.52.2 and dropped with
	// runs.agency in migration 700. Empty ⇒ the column default '[]'; callers use
	// execspec.MarshalAgencies so the value is always a well-formed array — malformed
	// JSON here would make json_each throw inside the claim query.
	AgenciesJSON string
	// ScheduledFor (FX-B1) is the instant a SCHEDULE expected this run, carried
	// across a Queue-policy park so the missed-run detector can recognise a
	// late-promoted run as the fire it was. Empty ⇒ NULL ⇒ this run did not
	// originate as a parked scheduled fire, which is true of every immediate
	// path. Only promoteOne sets it.
	ScheduledFor string `json:",omitempty"`
	// FreezeOverride (2.5.9 FO-6) is the record of a person's start through a
	// freeze (the JSON of FreezeOverride), written to runs.freeze_override by
	// the one run writer at insert. It rides a parked row's params_json (Queue
	// policy, FO-5), and promotion rewrites it from what the gate overrode then
	// (never a stale one). "" for every other run.
	FreezeOverride string `json:",omitempty"`
	// Priority reorders the runner claim: higher goes first, ties break oldest-
	// first (QP). Per-TRIGGER only (PF-Q11) — there is deliberately no job-spec
	// default, because a standing priority is how one job starves another
	// forever rather than merely going first today.
	Priority int
	// Policy is the job's concurrency policy, carried ONLY so a deferred
	// (pending) run can re-judge Forbid at promotion time without a jobs-table
	// join. The immediate paths judge Forbid before calling enqueue and leave
	// this empty; enqueue itself never reads it.
	Policy string `json:",omitempty"`
	// ReactionDepth / ReactedToRunID (RX) — the reaction chain's position and
	// the upstream run that caused this one.
	//
	// ReactionDepth is the runaway backstop: each hop inherits upstream+1 and the
	// reactor refuses at the ceiling. ReactedToRunID is the DURABLE provenance
	// link History renders in both directions; it lives on the run row because
	// the only other record of it is the retention-pruned delivery log, and a
	// because-of link that evaporates on retention is not a trail.
	//
	// Both are zero for every non-reaction path, which is every path today.
	ReactionDepth  int    `json:",omitempty"`
	ReactedToRunID string `json:",omitempty"`
}

// agenciesJSONOrDefault is the snapshot of a run that WILL execute. A producer
// that set none — or set the empty array — gets Global (LR-22, migration 1220):
// a run with no agency is Global's, never nobody's and never "anyone's". Every
// producer does set it (execspec.ScopeAgencies never returns an empty set), so
// this is the backstop, and it agrees with the database's own (the birth
// trigger on runs). The built-in agency's name is read by id (2.5.2 GR: it may
// be renamed, and the claim matches names), in the compact form
// execspec.MarshalAgencies produces.
func (p EnqueueParams) agenciesJSONOrDefault(ctx context.Context, q agencyid.Queryer) string {
	if p.AgenciesJSON == "" || p.AgenciesJSON == "[]" {
		return execspec.MarshalAgencies([]string{agencyid.CurrentGlobalName(ctx, q)})
	}
	return p.AgenciesJSON
}

// executorOrDefault is the value of runs.executor for a NEW row: always the
// runner executor (LR-42). The parameter is not consulted. A parked run's
// frozen snapshot (pending_runs.params_json) may still say "ssh" from before
// 2.3.0, and promotion replays it through here, so the one writer of runs is
// where the old value stops — a row written 'ssh' would have nothing left to
// claim it. runs.executor stays a column: History reads it.
func (p EnqueueParams) executorOrDefault() string {
	return execspec.ExecutorRunner
}

func (p EnqueueParams) jobSourceOrDefault() string {
	if p.JobSource == "" {
		return "git"
	}
	return p.JobSource
}

// resolveEnqueueUID pins the job identity for an enqueue. The pair fallback is
// single-row; if the pair is ambiguous (two cronomicon siblings) the produced uid
// is whichever row SQLite returns — which is why every real producer passes
// p.JobUID and this fallback exists for tests and legacy callers only.
func resolveEnqueueUID(ctx context.Context, database *sql.DB, p EnqueueParams) string {
	if p.JobUID != "" {
		return p.JobUID
	}
	// Only when ONE job holds the name (2.4.2, with present defect 58): this
	// took whichever row of the name SQLite returned first, so a producer with
	// no identity was stamped with one of two agencies' twins — and a workflow
	// step refused for being another agency's, written with no identity on
	// purpose, was stamped with that agency's job again.
	var uid sql.NullString
	_ = database.QueryRowContext(ctx,
		`SELECT CASE WHEN COUNT(*) = 1 THEN MAX(uid) END FROM jobs WHERE name = ? AND source = ?`,
		p.JobName, p.jobSourceOrDefault()).Scan(&uid)
	return uid.String
}

// EnqueueRun inserts a runs row with status='queued'.  This is the only write
// path into the runs table from B5; B4 updates status to running/terminal.
func EnqueueRun(ctx context.Context, database *sql.DB, p EnqueueParams) error {
	// RR-2: one body. This was a second copy of EnqueueRunWithID's INSERT that
	// discarded the trace id, and the two drifted (RR-0a, RR-0d). The name stays
	// for its caller and tests; the row it writes is now the same by construction.
	_, err := EnqueueRunWithID(ctx, database, p)
	return err
}

// skipDedupe selects how a suppressed fire collapses against the ones before it.
//
// CAL-8 made this explicit rather than leaving one hard-coded rule, because the
// original rule was stated in terms of THE LAST RUN'S STATUS rather than the
// episode it belonged to — so every later reason for skipping silently inherited
// a de-dupe policy written for Forbid. Adding a reason must now mean choosing its
// de-dupe rule.
type skipDedupe int

const (
	// dedupeEpisode collapses a storm of suppressions into one record per
	// blocking episode: a no-op while the most recent non-calendar run for this
	// concurrency key is already skipped. Correct for Forbid, where the same
	// blocker suppresses every fire until it clears. With Day set (every
	// production caller), one record per schedule entry and day of the episode:
	// that is what missed-run detection asks for (see skipAlreadyRecorded).
	dedupeEpisode skipDedupe = iota
	// dedupeDay collapses to one record per suppressed DAY per schedule entry.
	// Correct for calendar suppression, where the "episode" rule would record a
	// three-day holiday weekend as a single skip — and where an unrelated Forbid
	// skip landing in between would swallow the calendar skip entirely.
	dedupeDay
	// dedupeEpisodeReason is dedupeEpisode for suppressions that carry NO
	// concurrency key: a no-op while the most recent non-calendar outcome for
	// this (job/workflow, schedule entry) is already a skip carrying THIS SAME
	// reason. Correct for pause and the global cap (SL-A). A record that sets
	// Day additionally ends the episode at midnight (see skipAlreadyRecorded).
	//
	// dedupeEpisode cannot serve them. It keys on concurrency_key, which PP-L8
	// assigns only to Forbid-policy runs — every Allow job carries NULL, and
	// `concurrency_key = NULL` matches nothing in SQL, so a paused `* * * * *`
	// entry would write ~1,440 audit rows a day. Matching on the reason instead
	// keeps the CAL-8 independence rule intact in both directions: a pause skip
	// can never stand in for a cap skip, and neither can be mistaken for a
	// Forbid skip, whose query stays key-based and therefore cannot see these
	// key-less rows at all.
	dedupeEpisodeReason
)

// Reasons for the suppressions recorded under dedupeEpisodeReason.
//
// Unlike every other skipRecord.Reason these strings are LOAD-BEARING: the
// de-dupe compares them, so editing one starts a fresh episode bucket (at worst
// one extra audit row) and two reasons sharing a string would collapse into each
// other. They are constants for exactly that reason — copy-edit deliberately.
const (
	reasonJobPaused      = "Skipped: the job is paused"
	reasonWorkflowPaused = "Skipped: the workflow is paused"
	reasonConcurrencyCap = "Skipped: the global concurrency cap was reached"
)

// skipRecord is everything a suppressed fire needs to leave an audit row.
type skipRecord struct {
	// Reason is the human-readable queued_reason. Free to be copy-edited under
	// dedupeEpisode and dedupeDay; no query depends on its text there.
	// EXCEPTION: under dedupeEpisodeReason the de-dupe compares it, so the text
	// is load-bearing — use the reason* constants above, don't inline a string.
	Reason string
	// Mode is this reason's de-dupe rule. Required — see skipDedupe.
	Mode skipDedupe
	// Calendar is the suppressing calendar's name, written to
	// suppressed_by_calendar. Empty for non-calendar skips, which is what the
	// dedupeEpisode query filters on to stay independent of this path.
	Calendar string
	// Day is the app-zone day the fire landed on ('YYYY-MM-DD'), used by
	// dedupeDay. Empty disables day de-duping (every suppression records), which
	// is the correct degradation for callers that do not use dedupeDay.
	// Under the two episode modes it is optional and bounds the episode by the day.
	Day string
	// TriggerKind and TriggeredBy are the start the record stands for, when it
	// was not the schedule's (2.5.3, CA-32: a service account's trigger, a
	// promotion its definition's calendars dropped). Empty: scheduled, by the
	// scheduler.
	TriggerKind, TriggeredBy string
	// Loc is the zone Day was rendered in, so stored UTC timestamps can be
	// re-rendered the same way when comparing. Nil degrades to time.Local, never
	// to UTC — a day comparison in UTC is the bug this feature exists to avoid.
	Loc *time.Location
	// At overrides the recorded timestamp (RFC3339 UTC); empty means now.
	//
	// Only the missed-run detector sets it, and it must: a miss is DISCOVERED
	// minutes after the fire it describes, and stamping discovery time would put
	// the row somewhere History does not match the gap it explains.
	At string
}

// recordSkippedFire inserts a terminal skipped run so a cron fire suppressed by a
// Forbid concurrency conflict (V1.1-12) or a working calendar (CAL-6) is visible
// in History instead of vanishing with only a log line.
//
// A skipped run never executes, so this INSERT intentionally omits env_json — the
// merged job/schedule env on p.EnvJSON (JC11) is not persisted onto skipped rows;
// the column stays NULL, exactly as before the job-level-env feature.
// recordSuppression is the ONE place a suppression becomes both a durable row
// and a notification (FX-D4, FX-Q7).
//
// `skipped` has been a valid, selectable notification trigger since the feature
// shipped — the API validates it, the UI offers it — and nothing could ever emit
// it: the only producers of a notify event were the two executor paths, which by
// definition run only when a run actually ran. An operator could author a rule
// on "skipped", see it listed, and never hear from it again. Silence is the one
// failure mode a notification system cannot afford, because a rule that never
// fires looks exactly like a system that never suppressed anything.
//
// Two deliberate exclusions:
//
//   - A DE-DUPED record emits nothing. recordSkippedFire collapses repeats per
//     day or per episode precisely so a per-minute schedule suppressed on a
//     holiday writes one row and not 1,440; emitting per attempt would undo that
//     in the one medium where volume is most expensive.
//   - A "Missed:" row emits nothing HERE. Those already notify through
//     TriggerMissedRun, which is a different and louder question ("a fire we
//     expected never happened") than the one this trigger answers ("a fire we
//     expected was deliberately stopped"). Emitting both would page twice for
//     one event.
func (s *Scheduler) recordSuppression(ctx context.Context, p EnqueueParams, rec skipRecord) error {
	wrote, err := recordSkippedFire(ctx, s.db, p, rec)
	if err != nil || !wrote {
		return err
	}
	s.notifySuppressed(ctx, "job", p.jobSourceOrDefault(), p.JobName, p.Scope, rec.Reason, rec.Mode)
	return nil
}

// recordWorkflowSuppression is recordSuppression's twin. Written at the same
// time deliberately: a guard added to one of these and not the other is how the
// last several defects in this area survived review.
func (s *Scheduler) recordWorkflowSuppression(ctx context.Context, uid, source, workflowName, scheduleName string, rec skipRecord) error {
	wrote, err := recordSkippedWorkflowFire(ctx, s.db, uid, source, workflowName, scheduleName, rec)
	if err != nil || !wrote {
		return err
	}
	s.notifySuppressed(ctx, "workflow", source, workflowName, "", rec.Reason, rec.Mode)
	return nil
}

func (s *Scheduler) notifySuppressed(ctx context.Context, ownerKind, source, name, scope, reason string, mode skipDedupe) {
	_ = ctx
	_ = source
	// The exact constant, not a prefix. reasonMissedFire is not in the
	// load-bearing-strings list at the top of this file, so it reads as free
	// text — and a copy-edit that broke a "Missed:" prefix match would double-page
	// every missed fire (once here, once through TriggerMissedRun) with nothing
	// failing.
	if reason == reasonMissedFire {
		return
	}
	// VOLUME. dedupeEpisode is the Forbid path, and its episode ENDS as soon as a
	// real run lands — so a per-minute Forbid job whose runs take 90s alternates
	// run, skip, run, skip and would emit something like 720 notifications a day
	// for one job. The rows are wanted (History must show every refusal); the
	// pages are not. Only the bounded modes notify: dedupeDay collapses to one per
	// job per day, and dedupeEpisodeReason to one per reason per episode.
	if mode == dedupeEpisode {
		return
	}
	n := s.notifierRef()
	if n == nil {
		return
	}
	n.RunEnded(notify.RunEvent{
		JobName:   name,
		Scope:     scope,
		OwnerKind: ownerKind,
		Status:    "skipped",
		Reason:    reason,
	})
}

func recordSkippedFire(ctx context.Context, database *sql.DB, p EnqueueParams, rec skipRecord) (bool, error) {
	dupe, err := skipAlreadyRecorded(ctx, database, p, rec)
	if err != nil {
		return false, err
	}
	if dupe {
		return false, nil
	}
	// A skipped fire carries WHAT was suppressed, not HOW it would have run: no
	// env, no override, no connect-as identity, no agencies, no priority. Built
	// field by field rather than from p wholesale so that stays a decision and
	// not an accident of a shorter column list (RR-2).
	_, err = InsertRun(ctx, database, RunRow{
		EnqueueParams: EnqueueParams{
			JobName:        p.JobName,
			JobSource:      p.JobSource,
			JobUID:         p.JobUID,
			RunType:        p.RunType,
			Scope:          p.Scope,
			TargetHost:     p.TargetHost,
			TriggerKind:    orDefault(rec.TriggerKind, "scheduled"),
			TriggeredBy:    orDefault(rec.TriggeredBy, "scheduler"),
			ConcurrencyKey: p.ConcurrencyKey,
			Executor:       p.Executor,
			ScheduleName:   p.ScheduleName,
		},
		Status:               "skipped",
		QueuedReason:         rec.Reason,
		Terminal:             true,
		SuppressedByCalendar: rec.Calendar,
		CreatedAt:            rec.At,
	})
	if err != nil {
		return false, fmt.Errorf("insert skipped run: %w", err)
	}
	return true, nil
}

// skipAlreadyRecorded applies the record's de-dupe rule.
//
// The two modes are deliberately INDEPENDENT of each other — each filters to its
// own kind of skip — so a Forbid suppression landing between two calendar
// suppressions swallows neither, and vice versa. That independence is the actual
// fix behind CAL-8; before it, "the most recent run is already skipped" made
// every reason inherit whichever one happened to fire last.
//
// "The definition" is p.JobUID where the caller has one (2.4.0), as the
// workflow arm's is: one agency's recorded skip does not stand for another
// agency's job of the same name. A row that carries no identity is still found
// by its name and source.
func skipAlreadyRecorded(ctx context.Context, database *sql.DB, p EnqueueParams, rec skipRecord) (bool, error) {
	switch rec.Mode {
	case dedupeDay:
		// One record per (job, schedule entry, app-zone day). NOT keyed on
		// concurrency_key: PP-L8 sets that only for Forbid-policy runs, so every
		// Allow/Replace job carries NULL and a key-based rule would never collapse
		// anything — a `* * * * *` entry suppressed on a holiday would write ~1,440
		// audit rows for one suppressed day.
		//
		// The stored day is derived from created_at rather than kept in its own
		// column: created_at is written in UTC, so it is re-rendered here in the
		// SAME zone the verdict used. (A timezone change between two fires on the
		// same day can therefore let a second row through. That is a boundary
		// case of an operator action, and an extra audit row is the harmless side
		// to err toward.)
		day := rec.Day
		if day == "" {
			return false, nil // no day to compare against; record it
		}
		// LIMIT 50 is sufficient rather than arbitrary: this rule guarantees at
		// most ONE calendar-skip row per (job, entry, day), so today's row — if it
		// exists — is always among the newest few. The bound only matters if a
		// clock rollback leaves dozens of future-dated rows ahead of today's.
		rows, err := database.QueryContext(ctx, `
			SELECT created_at FROM runs
			 WHERE `+jobRowsOfEntrySQL+` AND COALESCE(schedule_name,'') = ?4
			   AND status = 'skipped' AND suppressed_by_calendar IS NOT NULL
			 ORDER BY created_at DESC, rowid DESC LIMIT 50`,
			p.JobUID, p.JobName, p.jobSourceOrDefault(), p.ScheduleName)
		if err != nil {
			return false, fmt.Errorf("check recorded calendar skips: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var createdAt string
			if err := rows.Scan(&createdAt); err != nil {
				return false, fmt.Errorf("scan recorded calendar skip: %w", err)
			}
			if calendar.DayOf(parseStamp(createdAt), rec.Loc) == day {
				return true, nil
			}
		}
		return false, rows.Err()

	case dedupeEpisodeReason:
		// Keyed on the definition + entry rather than the concurrency key, and
		// matched on the reason so each suppression kind de-dupes only against
		// itself. Calendar rows are excluded for the same reason dedupeEpisode
		// excludes them: they are a different reason with a different rule.
		//
		// A record that carries a Day bounds its episode by it: yesterday's row
		// does not stand for today's fires. That is for refusals that can stand
		// indefinitely while missed-run detection is still watching the job —
		// detection accepts a skip only from the same app-zone day as the fire.
		// Records with no Day (pause, cap, queue-full) keep the unbounded episode.
		var status, reason, createdAt string
		err := database.QueryRowContext(ctx, `
			SELECT status, COALESCE(queued_reason,''), created_at FROM runs
			 WHERE `+jobRowsOfEntrySQL+` AND COALESCE(schedule_name,'') = ?4
			   AND suppressed_by_calendar IS NULL
			 ORDER BY created_at DESC, rowid DESC LIMIT 1`,
			p.JobUID, p.JobName, p.jobSourceOrDefault(), p.ScheduleName).Scan(&status, &reason, &createdAt)
		if err != nil {
			return false, nil // no prior run (or unreadable): record it
		}
		if status != "skipped" || reason != rec.Reason {
			return false, nil
		}
		if rec.Day != "" && calendar.DayOf(parseStamp(createdAt), rec.Loc) != rec.Day {
			return false, nil // same reason, but an earlier day: a new episode
		}
		return true, nil

	default: // dedupeEpisode
		if p.ConcurrencyKey == "" && rec.Day == "" {
			return false, nil // nothing to tell an episode by: record it
		}
		if p.ConcurrencyKey != "" {
			// Ignore calendar-suppressed rows entirely: they are a different reason
			// with a different rule, and letting one of them stand in for "the most
			// recent run" is precisely how the Forbid rule used to leak.
			var last string
			err := database.QueryRowContext(ctx, `
				SELECT status FROM runs
				 WHERE concurrency_key = ? AND suppressed_by_calendar IS NULL
				 ORDER BY created_at DESC, rowid DESC LIMIT 1`, p.ConcurrencyKey).Scan(&last)
			if err != nil {
				return false, nil // no prior run (or unreadable): record it
			}
			if last != "skipped" || rec.Day == "" {
				return last == "skipped", nil
			}
		}
		// 2.7.2: that skip may be another job's that shares the custom key, or
		// yesterday's for a job that has run past midnight. Missed-run detection
		// takes neither for this fire (fireExplained, check 3) and alerted it as
		// missed: the episode is recorded once per entry and day. A run with no key
		// (an Allow job refused for its credentials) has the day alone.
		query, args, err := skipOfTheDaySQL(p, rec)
		if err != nil {
			return false, err
		}
		var found bool
		if err := database.QueryRowContext(ctx, query, args...).Scan(&found); err != nil {
			return false, fmt.Errorf("check recorded skips: %w", err)
		}
		return found, nil
	}
}

// skipOfTheDaySQL asks whether this entry has a skip for this reason and key on
// rec.Day. It runs at every fire a long run holds back, so it seeks the job's
// rows of that day (idx_runs_job_uid_created, idx_runs_job_created): by status, or
// with the two ways to know a job in one OR, it read every skip or every run of
// the job. A record written with a uid is found by it.
func skipOfTheDaySQL(p EnqueueParams, rec skipRecord) (string, []any, error) {
	loc := rec.Loc
	if loc == nil {
		loc = time.Local
	}
	day, err := time.ParseInLocation(time.DateOnly, rec.Day, loc)
	if err != nil {
		return "", nil, fmt.Errorf("the day of a skipped run: %w", err)
	}
	stamp := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	whose, args := `job_uid = ?`, []any{p.JobUID}
	if p.JobUID == "" {
		whose, args = `job_name = ? AND job_source = ?`, []any{p.JobName, p.jobSourceOrDefault()}
	}
	return `SELECT EXISTS (SELECT 1 FROM runs
		 WHERE ` + whose + ` AND created_at >= ? AND created_at < ?
		   AND COALESCE(schedule_name,'') = ? AND COALESCE(concurrency_key,'') = ?
		   AND status = 'skipped' AND queued_reason = ? AND suppressed_by_calendar IS NULL)`,
		append(args, stamp(day), stamp(day.AddDate(0, 0, 1)), p.ScheduleName, p.ConcurrencyKey, rec.Reason), nil
}

// recordSkippedWorkflowFire is the workflow half of the audit trail (CAL-32).
//
// recordSkippedFire cannot serve here: it is job-shaped throughout, inserting
// into `runs` with correlated subqueries against `jobs` (script_ref,
// content_hash) and `entity_codes WHERE kind='job'`. Called for a workflow it
// would mint a bogus job run named after the workflow, with every one of those
// subqueries resolving NULL.
//
// Before this, a scheduled workflow fire that did not happen left NOTHING behind
// — fireWorkflow dropped even its concurrency-cap skips with a log line. Without
// this function the whole compliance story would silently cover jobs only.
//
// workflow_runs.status has always permitted 'skipped' (migration 001), so no
// table rebuild was needed; queued_reason and suppressed_by_calendar arrive with
// migration 870.
func recordSkippedWorkflowFire(ctx context.Context, database *sql.DB, uid, source, workflowName, scheduleName string, rec skipRecord) (bool, error) {
	dupe, err := workflowSkipAlreadyRecorded(ctx, database, uid, source, workflowName, scheduleName, rec)
	if err != nil {
		return false, err
	}
	if dupe {
		return false, nil
	}
	if source == "" {
		source = "git"
	}
	traceID := db.NewTraceID()
	// FX-B3 — honour rec.At, as the job twin has since it was written. Stamping
	// at DETECTION time instead was invisible while the only callers were the
	// calendar and pause gates (which record as they suppress, so the two are the
	// same instant), and became load-bearing the moment the missed-run detector
	// started writing here: its markers describe fires in the PAST, and its check
	// 3 asks whether a marker exists on the same application-zone DAY as the fire.
	// A marker stamped "now" answers that question wrongly for every fire on an
	// earlier day, so a catch-up scan after an overnight outage re-recorded — and
	// re-alerted for — every enumerated fire instead of one per episode.
	now := rec.At
	if now == "" {
		now = timetext.Now()
	}
	// workflow_id is left NULL: it is a nullable convenience join (migration 030)
	// and a suppressed fire has no run to correlate. workflow_name + source is the
	// identity every read path already resolves by.
	_, err = database.ExecContext(ctx, `
		INSERT INTO workflow_runs
			(id, workflow_name, workflow_source, status, queued_reason,
			 triggered_by, trigger_kind, schedule_name, suppressed_by_calendar,
			 started_at, completed_at, created_at, workflow_uid)
		VALUES (?, ?, ?, 'skipped', ?, ?, ?, ?, ?, ?, ?, ?,
			-- The workflow whose fire this was, when the caller knows (the clock
			-- does: present defect 34). A caller that has only the name (the
			-- missed-fire detector) gets the uid when one workflow holds the name
			-- and none when two do: a row that names nobody, not the wrong one.
			COALESCE(NULLIF(?, ''),
			         (SELECT CASE WHEN COUNT(*) = 1 THEN MAX(uid) END FROM workflows WHERE name = ? AND source = ?)))`,
		traceID, workflowName, source, rec.Reason,
		orDefault(rec.TriggeredBy, "scheduler"), orDefault(rec.TriggerKind, "scheduled"),
		nullStr(scheduleName), nullStr(rec.Calendar), now, now, now,
		uid, workflowName, source)
	if err != nil {
		return false, fmt.Errorf("insert skipped workflow run: %w", err)
	}
	return true, nil
}

// workflowSkipAlreadyRecorded mirrors skipAlreadyRecorded's dedupeDay and
// dedupeEpisodeReason rules, keyed on the workflow instead of the job. There is
// still no plain episode mode: workflows have no Forbid path, so no workflow
// skip ever carries a concurrency key.
//
// THIS workflow's rows (2.4.0): a row is stamped with the workflow it is of
// (workflow_uid), and the question was asked by name and source. Two agencies'
// workflows of one name, each with a schedule entry of one name: one's recorded
// skip passed for the other's, whose own was then never written. With the
// workflow's uid the rows are the ones stamped with it, and the ones of the
// name that are stamped with none (written before a row was stamped). With no
// uid, by the name, as before.
func workflowSkipAlreadyRecorded(ctx context.Context, database *sql.DB, uid, source, workflowName, scheduleName string, rec skipRecord) (bool, error) {
	if source == "" {
		source = "git"
	}
	const mine = `((?1 <> '' AND workflow_uid = ?1)
	               OR ((workflow_uid IS NULL OR ?1 = '') AND workflow_name = ?2 AND COALESCE(workflow_source,'git') = ?3))`
	if rec.Mode == dedupeEpisodeReason {
		var status, reason string
		err := database.QueryRowContext(ctx, `
			SELECT status, COALESCE(queued_reason,'') FROM workflow_runs
			 WHERE `+mine+`
			   AND COALESCE(schedule_name,'') = ?4
			   AND suppressed_by_calendar IS NULL
			 ORDER BY created_at DESC, rowid DESC LIMIT 1`,
			uid, workflowName, source, scheduleName).Scan(&status, &reason)
		if err != nil {
			return false, nil // no prior run (or unreadable): record it
		}
		return status == "skipped" && reason == rec.Reason, nil
	}
	if rec.Mode != dedupeDay || rec.Day == "" {
		return false, nil
	}
	rows, err := database.QueryContext(ctx, `
		SELECT created_at FROM workflow_runs
		 WHERE `+mine+`
		   AND COALESCE(schedule_name,'') = ?4
		   AND status = 'skipped' AND suppressed_by_calendar IS NOT NULL
		 ORDER BY created_at DESC, rowid DESC LIMIT 50`,
		uid, workflowName, source, scheduleName)
	if err != nil {
		return false, fmt.Errorf("check recorded workflow calendar skips: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var createdAt string
		if err := rows.Scan(&createdAt); err != nil {
			return false, fmt.Errorf("scan recorded workflow calendar skip: %w", err)
		}
		if calendar.DayOf(parseStamp(createdAt), rec.Loc) == rec.Day {
			return true, nil
		}
	}
	return false, rows.Err()
}

// parseStamp reads a stored RFC3339 timestamp. An unparseable value yields the
// zero time, whose day matches nothing — so a corrupt row makes the de-dupe
// record an extra audit entry rather than silently swallow a real suppression.
func parseStamp(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// EnqueueRunWithID inserts a run and returns the minted trace ID.
func EnqueueRunWithID(ctx context.Context, database *sql.DB, p EnqueueParams) (string, error) {
	return EnqueueRowWithID(ctx, database, RunRow{EnqueueParams: p})
}

// EnqueueRowWithID is EnqueueRunWithID for a producer that sets more of the
// row than EnqueueParams says (2.5.8 SC-19: a setup run's action, its become
// password, no definition).
func EnqueueRowWithID(ctx context.Context, database *sql.DB, row RunRow) (string, error) {
	p := row.EnqueueParams
	traceID, err := InsertRun(ctx, database, row)
	if err != nil {
		return "", err
	}
	// RA-20(b) — stamp WHY this run cannot be claimed, if it cannot. Advisory: it
	// never blocks the enqueue, and a runner appearing a moment later claims the run
	// normally. Every producer that goes through here gets it for free; the workflow
	// engine calls the same helper itself after its own InsertRun.
	if _, rerr := execspec.StampUnclaimableReason(ctx, database, traceID); rerr != nil {
		// A missing hint is not a failed enqueue. The run is already inserted and
		// valid; swallowing this keeps a diagnostic from becoming an outage.
		_ = rerr
	}
	if err := execspec.SyncRunAgencies(ctx, database, traceID, p.agenciesJSONOrDefault(ctx, database)); err != nil {
		// The row is committed and its agencies are not: no runner would ever
		// claim it, and it counted toward the cap until retention (2.4.2,
		// present defect 66). It is closed, failed, with the reason.
		now := timetext.Now()
		if _, uerr := database.ExecContext(ctx,
			`UPDATE runs SET status = 'failure', queued_reason = ?, started_at = COALESCE(started_at, ?), completed_at = ?
			  WHERE id = ? AND status = 'queued'`, ReasonRunAgenciesUnwritten, now, now, traceID); uerr != nil {
			return "", fmt.Errorf("%w (and the run %s could not be closed: %v)", err, traceID, uerr)
		}
		return "", err
	}
	return traceID, nil
}

// ReasonRunAgenciesUnwritten is the stored reason of a run closed because the
// agencies it runs for could not be written.
const ReasonRunAgenciesUnwritten = "Refused: the agencies this run runs for could not be recorded, so no runner could claim it"

// IsForbidConflict reports whether err is a UNIQUE constraint violation on the
// runs.concurrency_key partial index (uq_runs_active_concurrency), indicating a
// concurrent Forbid-policy race was caught at the DB level (PP-L8).
//
// SQLite names the COLUMN of such an index, not the index (2.7.2: this looked
// for the index's name, so it was never true).
func IsForbidConflict(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed: runs.concurrency_key")
}

// CheckForbid returns true (conflict) if the job's Forbid policy would block
// a new run for the given concurrency key.
func CheckForbid(ctx context.Context, database *sql.DB, concKey string) (bool, error) {
	return hasActiveRunForKeyDB(ctx, database, concKey)
}

func hasActiveRunForKeyDB(ctx context.Context, database *sql.DB, concKey string) (bool, error) {
	var n int
	err := database.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM runs
		WHERE concurrency_key = ? AND status IN ('queued','running')
	`, concKey).Scan(&n)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *Scheduler) hasActiveRunForKey(ctx context.Context, concKey string) (bool, error) {
	return hasActiveRunForKeyDB(ctx, s.db, concKey)
}

func maxConcurrentDB(ctx context.Context, database *sql.DB) int {
	return runcap.Max(ctx, database)
}

// nullStr converts an empty string to sql.NullString (NULL in DB).
func nullStr(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

// cronLogger bridges robfig/cron logging to slog.
type cronLogger struct{ log *slog.Logger }

func newCronLogger(log *slog.Logger) *cronLogger { return &cronLogger{log: log} }
func (l *cronLogger) Printf(format string, args ...any) {
	l.log.Debug(fmt.Sprintf(format, args...))
}

// orDefault is s, or def when s is empty.
func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

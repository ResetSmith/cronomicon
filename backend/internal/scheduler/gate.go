package scheduler

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"
	"time"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/calendar"
	"github.com/ResetSmith/cronomicon/internal/runcap"
)

// The run-admission gates, and the one place that says which producer applies
// which (FX-C, the review-fixes plan §3).
//
// Cronomicon has five things that can start a run — a clock, a click, a reaction, a
// pending-run promotion and a file arrival — and until this file there was no
// shared seam where the gates were applied. Every producer re-applied pause, the
// fleet-wide cap, calendars and concurrency by hand, so each new one had to
// rediscover the full list from the others' source. Predictably they did not:
// the v1.0.0 review found the newest producer missing pause and the cap, and the
// FX audit that followed found five more misses spread across three producers.
//
// The recurring failure is not that someone forgot a check. It is that "which
// gates apply to this producer" was never written down anywhere, so it could
// only be reconstructed — and a reconstruction that comes out one gate short
// looks exactly like a correct one. originPolicy below is that missing
// statement. A new producer declares its origin and gets the right answer; if
// the right answer is genuinely different, the difference is a line in a table
// with a reason next to it rather than an omission nobody can see.
//
// WHAT THIS FILE DOES NOT DO YET. It evaluates the gates and returns a decision;
// it does not perform the enqueue, and the cron and reaction producers still
// call their own inlined checks rather than routing through it. Those two are
// the producers whose gates were already complete, so migrating them buys no
// bug fix and risks the most safety-critical path in the app. The conformance
// matrix in gate_test.go pins all five producers' BEHAVIOUR regardless of which
// code path each one takes, which is the property that actually matters; moving
// the remaining two onto this seam is a refactor that can happen behind it.

// RunOrigin names the thing that is trying to start a run.
type RunOrigin string

const (
	// OriginCron — the scheduler's own tick, firing a schedule entry.
	OriginCron RunOrigin = "cron"
	// OriginManual — a person clicking Run in the UI.
	OriginManual RunOrigin = "manual"
	// OriginToken — a service account calling the machine trigger endpoint.
	OriginToken RunOrigin = "token"
	// OriginReaction — another run finishing.
	OriginReaction RunOrigin = "reaction"
	// OriginPromotion — a parked pending_runs row coming due.
	OriginPromotion RunOrigin = "promotion"
	// OriginPromotionAdHoc — a parked row coming due whose PROVENANCE is a
	// person (or token) deferring a run from the Run dialog, rather than a
	// queue park or a reaction (FX2-B).
	OriginPromotionAdHoc RunOrigin = "promotion-adhoc"
	// OriginFileArrival — a watched file landing on a runner.
	OriginFileArrival RunOrigin = "file"
	// OriginSetup — a scope's setup run (2.5.8 SC-19): Prepare hosts, Prepare
	// new hosts, Retire the static key, the break-glass key, publishing a
	// next CA. No definition is behind it; GateRequest.Agency says whose.
	OriginSetup RunOrigin = "setup"
)

// originPolicy declares which gates bind a producer, and why any exemption is
// an exemption rather than an oversight.
type originPolicy struct {
	// pause — does an operator's pause stop this producer?
	pause bool
	// globalFreeze — does a fleet-wide calendar freeze stop it? (FX-Q2)
	globalFreeze bool
	// entryCalendars — do the schedule entry's own skip/only calendars apply?
	//
	// DOCUMENTS THE MATRIX; Evaluate does not implement it. The only producer for
	// which it is true is cron, which resolves its entry's bindings itself in
	// calendarVerdict (they hang off the definition_schedules row, which Evaluate
	// is not given). It stays in the table because the matrix is the deliverable:
	// a reader asking "does a reaction inherit its target's calendars?" must find
	// the answer here. If a future producer sets this true AND routes through
	// Evaluate, TestGateMatrix_EntryCalendarsAreCronOnly fails, which is the
	// intended way to discover that this needs implementing.
	entryCalendars bool
	// definitionCalendars — do the definition's own Forbid and Allow calendars
	// apply (2.5.3, CA-32)? Every automatic start: yes. A person's Run, and the
	// promotion of a run a person deferred: no (the Run dialog warns instead).
	// The cron path reads them in calendarVerdict beside its entry's; every
	// other producer through Evaluate.
	definitionCalendars bool
	// fleetCap — is it subject to settings.maxConcurrent?
	fleetCap bool
	// enabledCheck — must the definition still be enabled in the catalog?
	//
	// Separate from pause because they answer different questions: pause is an
	// operator saying "not now", enabled=0 is the catalog saying "not at all".
	// Promotion was missing this one — it re-checked deleted_at and not enabled,
	// so a job disabled after a run was parked still ran.
	enabledCheck bool
	// why documents the exemptions. Read it before adding a producer.
	why string
}

// originPolicies is the table. FX-Q1 and FX-Q2 are the decisions it encodes.
var originPolicies = map[RunOrigin]originPolicy{
	OriginCron: {
		pause: true, enabledCheck: true, globalFreeze: true, entryCalendars: true, definitionCalendars: true, fleetCap: true,
		why: "The reference producer: every gate applies. A cron fire is the case all the others are compared against.",
	},
	OriginManual: {
		pause: false, enabledCheck: false, globalFreeze: true, entryCalendars: false, fleetCap: true,
		why: "FX-Q1: a person clicking Run OVERRIDES a pause — pause exists to stop " +
			"automation, not the operator standing in front of it — but the UI names the " +
			"pause in a confirmation first, so it is a choice rather than a surprise. A " +
			"fleet-wide freeze still binds (FX-Q2): a change freeze that a click can " +
			"walk through is not a freeze. Entry calendars need a schedule entry, and a " +
			"manual run has none. enabledCheck is off for BOTH HTTP producers, " +
			"preserving behaviour that predates this table: a disabled job has always " +
			"been runnable by hand (the UI simply hides it), and quietly closing that " +
			"here would be a product change smuggled in as a refactor. It is written " +
			"down now, which is the point, and can be decided on its own.",
	},
	OriginToken: {
		pause: true, enabledCheck: false, globalFreeze: true, entryCalendars: false, definitionCalendars: true, fleetCap: true,
		why: "FX-Q1: the machine half of the manual path, and the one that must NOT " +
			"inherit the click's pause override — a service account cannot see the " +
			"confirmation dialog that makes the override deliberate, so for it a pause " +
			"is simply a pause. This was the gap: the token route delegates to the same " +
			"handler as the UI and silently inherited its exemption.",
	},
	OriginReaction: {
		pause: true, enabledCheck: true, globalFreeze: true, entryCalendars: false, definitionCalendars: true, fleetCap: true,
		why: "Entry calendars deliberately do not apply (RX): a reaction has no schedule " +
			"entry of its own, and inheriting the upstream job's would bind the " +
			"downstream to a calendar nobody wrote for it. The reacting definition's OWN " +
			"calendars do (2.5.3, CA-32): they were written for it. The fleet cap is applied at " +
			"promotion rather than delivery, since a reaction parks first.",
	},
	OriginPromotion: {
		pause: true, enabledCheck: true, globalFreeze: true, entryCalendars: false, definitionCalendars: true, fleetCap: true,
		why: "Judged at the PROMOTION instant, not when the row was parked. 'The system " +
			"is busy now' says nothing about tomorrow at 5pm, and neither does 'nobody " +
			"had declared a freeze yet'. A pause or a freeze applied AFTER a row was " +
			"parked must still stop it — the gap that let a paused job's deferred run " +
			"fire, since delay can be arbitrarily long and rows survive restarts.",
	},
	OriginPromotionAdHoc: {
		pause: true, enabledCheck: false, globalFreeze: true, entryCalendars: false, fleetCap: true,
		why: "FX2-B: the promotion of a HAND deferral inherits the hand's enabled " +
			"exemption. The manual and token origins accept a deferred run of a " +
			"disabled job at park time (enabledCheck=false, 'runnable by hand'); " +
			"promoting that row under the strict promotion policy meant the system " +
			"accepted a run it then guaranteed would miss — held by the disabled gate " +
			"for the full 24h grace, then paged on-call about it. Provenance decides: " +
			"a queue-parked or reaction-parked row keeps strict OriginPromotion, so " +
			"disabling a job still stops its queued backlog. PAUSE stays strict for " +
			"both (FX2-Q2, deliberate asymmetry): pause is 'stop everything now' and " +
			"the hold is visible and clears on resume; disable is a catalog state the " +
			"hand already chose to override when it parked the row.",
	},
	OriginSetup: {
		pause: true, enabledCheck: false, globalFreeze: true, entryCalendars: false, definitionCalendars: false, fleetCap: true,
		why: "2.5.8 SC-19: a person's action on a scope, with no definition to " +
			"disable or give calendars (pause stays on: there is nothing to pause, and " +
			"only a person's Run may override one). A freeze stops it as it stops a person's Run " +
			"(the only way through in 2.5.8 is to lift the freeze; 2.5.9 adds a " +
			"recorded override). The cap applies. Asked with the scope's agency " +
			"(GateRequest.Agency): with no definition, definitionAgency would answer " +
			"the administration.",
	},
	OriginFileArrival: {
		pause: true, enabledCheck: true, globalFreeze: true, entryCalendars: false, definitionCalendars: true, fleetCap: true,
		why: "An external event is still subject to the operator's controls. A watch has " +
			"no schedule entry, so entry calendars cannot apply; everything else does, " +
			"including the freeze this producer was missing.",
	},
}

// PolicyFor returns a producer's gate policy. Unknown origins get the strictest
// answer rather than a permissive default — a producer nobody has classified
// should refuse loudly, not run through every gate unchecked.
func PolicyFor(o RunOrigin) originPolicy {
	if p, ok := originPolicies[o]; ok {
		return p
	}
	return originPolicy{pause: true, globalFreeze: true, entryCalendars: true, definitionCalendars: true, fleetCap: true, enabledCheck: true,
		why: "unknown origin — every gate applied, deliberately"}
}

// GateRequest is what the gates are asked about.
type GateRequest struct {
	Origin    RunOrigin
	Source    string // git | cronomicon
	OwnerKind string // job | workflow
	Name      string
	// UID is the definition's identity, where the producer has it (2.4.0). The
	// catalog state and the pause are then THAT definition's: a name can be
	// held by a definition in each agency, and by the name one's pause, or its
	// being switched off, was the other's too.
	UID string
	// Hand marks a start a person asked for that the origin does not say: a
	// person's Run parked behind an active one (gate_kind concurrency) is
	// promoted under OriginPromotion, and the definition's own calendars do
	// not gate a person's start (2.5.3, CA-32; the review of CA4b).
	Hand bool
	// Agency is the run's agency for a run with no definition (2.5.8 SC-19,
	// a setup run: its scope's). Set, it answers whose freeze and cap apply.
	Agency string
	// OverrideFreeze (2.5.9 FO-8) skips the freeze tier, and the freeze tier
	// only: every freeze in force is returned in GateOutcome.Overrode for the
	// caller to record. The CALLER has judged the person's authority over each
	// freeze (FO-2) first. Only a person's start of a job (OriginManual), a
	// setup run (OriginSetup) and a person's parked start promoted
	// (OriginPromotion with Hand) may carry it (FO-3, FO-5); any other request
	// that sets it is refused (Gate "override_not_allowed"), a programming
	// error. None of those origins judges a definition's own calendars, so an
	// override never lets them through.
	OverrideFreeze bool
}

// overrideAllowed is FO-3 and FO-5's list of the starts an override may ride.
func (req GateRequest) overrideAllowed() bool {
	switch req.Origin {
	case OriginManual:
		return req.OwnerKind != "workflow"
	case OriginSetup:
		return req.OwnerKind != "workflow"
	case OriginPromotion:
		return req.Hand && req.OwnerKind != "workflow"
	}
	return false
}

// agencyOf is whose freeze and cap judge the request: Agency when the run
// has no definition, else the definition's.
func (req GateRequest) agencyOf(ctx context.Context, database *sql.DB, uid, kind string) string {
	if req.Agency != "" {
		return req.Agency
	}
	return definitionAgency(ctx, database, uid, kind)
}

// GateOutcome is what the gates decided.
type GateOutcome struct {
	// Allowed is the only field a caller must check.
	Allowed bool
	// Gate names which gate refused ("pause", "calendar", "cap"); empty when allowed.
	Gate string
	// Reason is the human sentence, suitable for a log line, an HTTP body or a
	// skipped run's queued_reason.
	Reason string
	// Calendar is the suppressing calendar's label, when Gate == "calendar".
	Calendar string
	// Day is the application-zone day the calendar verdict was taken on.
	Day string
	// CapAgency names the agency whose own cap refused the run, when Gate ==
	// "cap" and it was not the installation's (2.5.0 C6).
	CapAgency string
	// Level is "job" or "workflow" when the definition's own calendars
	// refused it (2.5.3, CA-31): a start they stop is dropped, never held for
	// another day (CA-32), where a freeze is held and re-judged.
	Level string
	// Freezes (2.5.9 FO-4) is every freeze in force for the run's agency when
	// a freeze refused it (Gate "calendar", Level ""): the installation's and
	// each freeze calendar of the agency, for the refusal to list. Empty when
	// they could not be read (the verdict stands).
	Freezes []calendar.FreezeInForce
	// Overrode (2.5.9 FO-8) is every freeze in force that an OverrideFreeze
	// request walked through, for the caller to record (FO-6). Empty when none
	// was in force, or none could be read (fail-open: the record says only
	// what was judged).
	Overrode []calendar.FreezeInForce
	// FreezesUnread (2.5.9) is an OverrideFreeze request the gate admitted
	// without reading the freezes (the read failed: fail-open). The caller
	// records the freezes it judged; otherwise an empty Overrode means none
	// was in force.
	FreezesUnread bool
}

func allowed() GateOutcome { return GateOutcome{Allowed: true} }

// Evaluate applies every gate the request's origin is subject to, in the same
// order the cron path applies them: pause, then calendars, then the fleet cap.
//
// The order is load-bearing and is the cron path's, deliberately. A fire
// suppressed by policy must be RECORDED as suppressed by policy rather than
// swallowed by a cap that happened to be full at the same instant — the cap is
// transient and re-fires, a policy suppression is a decision someone made, and
// reversing the two makes the audit trail lie about why a run did not happen.
//
// Per-job concurrency (Forbid/Queue) is deliberately NOT here. It is not an
// admission gate but a routing decision — Queue parks rather than refuses — and
// its two callers need different outcomes from the same verdict (a 409 for the
// API, a parked row for the scheduler). Keeping it out leaves this function
// total: every gate here either allows or refuses.
func Evaluate(ctx context.Context, database *sql.DB, log logger, req GateRequest, appLoc *time.Location) GateOutcome {
	pol := PolicyFor(req.Origin)
	kind := req.OwnerKind
	if kind == "" {
		kind = "job"
	}

	// Catalog state first: "this definition must not run at all" outranks "not
	// right now", and reporting the weaker reason for the stronger condition
	// sends an operator to resume a job that would still not have run.
	if pol.enabledCheck && definitionDisabled(ctx, database, kind, req.Source, req.Name, req.UID) {
		return GateOutcome{Gate: "disabled", Reason: reasonDefinitionDisabled}
	}

	// Every origin, a person's Run included: Central runs nothing (2.5.3, CA-1).
	// A catalog fact like disabled, so callers refuse rather than park.
	if DefinitionIsCentral(ctx, database, kind, req.Source, req.Name, req.UID) {
		return GateOutcome{Gate: "central", Reason: reasonCentralRunsNothing}
	}

	if pol.pause && IsPausedUID(ctx, database, req.Source, kind, req.Name, req.UID) {
		return GateOutcome{Gate: "pause", Reason: reasonJobPaused}
	}

	if req.OverrideFreeze && !req.overrideAllowed() {
		return GateOutcome{Gate: "override_not_allowed",
			Reason: "a freeze override is a person's start of one job or setup run (2.5.9 FO-3)"}
	}

	if pol.globalFreeze && req.OverrideFreeze {
		// The freeze tier is skipped; what it would have judged is returned,
		// every freeze in force (FO-8: freezeTier stops at the first).
		agency := req.agencyOf(ctx, database, req.UID, kind)
		now, err := calendar.ReadFreezesNow(ctx, database, time.Now(), appLocationOrDB(ctx, database, appLoc))
		if err != nil {
			logErr(log, "gate: read the freezes for an override — admitting the run with what the caller judged", "err", err)
			if pol.fleetCap {
				if v := runcap.AtProduction(ctx, database, agency); v.Reached {
					out := GateOutcome{Gate: "cap", Reason: capReason(v)}
					if v.Agency {
						out.CapAgency = v.AgencyName
					}
					return out
				}
			}
			out := allowed()
			out.FreezesUnread = true
			return out
		} else {
			overrode := now.For(agency)
			if pol.fleetCap {
				if v := runcap.AtProduction(ctx, database, agency); v.Reached {
					out := GateOutcome{Gate: "cap", Reason: capReason(v)}
					if v.Agency {
						out.CapAgency = v.AgencyName
					}
					return out
				}
			}
			out := allowed()
			out.Overrode = overrode
			return out
		}
	} else if pol.globalFreeze {
		var b calendar.Bindings
		uid := req.UID
		if pol.definitionCalendars && !req.Hand {
			b, uid = definitionBindings(ctx, database, kind, req.Source, req.Name, req.UID)
		}
		if v, day, ok := globalFreezeVerdict(ctx, database, log, appLoc, req.agencyOf(ctx, database, uid, kind), b); ok && v.Suppressed {
			reason := calendarReason(v)
			if v.Level != "" || v.AlsoAllowedBy != "" {
				reason = calendar.Reason(v) // the definition's own, said as such
			}
			out := GateOutcome{
				Gate:     "calendar",
				Reason:   reason,
				Calendar: v.Calendar,
				Day:      day,
				Level:    v.Level,
			}
			// A freeze (not the definition's own calendars): every freeze in
			// force, for the refusal to list (FO-4).
			if v.Level == "" {
				if now, err := calendar.ReadFreezesNow(ctx, database, time.Now(), appLocationOrDB(ctx, database, appLoc)); err == nil {
					out.Freezes = now.For(req.agencyOf(ctx, database, uid, kind))
				}
			}
			return out
		}
	}

	if pol.fleetCap {
		if v := runcap.AtProduction(ctx, database, req.agencyOf(ctx, database, req.UID, kind)); v.Reached {
			out := GateOutcome{Gate: "cap", Reason: capReason(v)}
			if v.Agency {
				out.CapAgency = v.AgencyName
			}
			return out
		}
	}

	return allowed()
}

// logger is the narrow slice of *slog.Logger this file needs, so a caller
// without one can pass nil.
type logger interface {
	Error(msg string, args ...any)
}

// logErr logs only when there is something to log on.
//
// The nil check cannot be `log != nil`: a typed nil — a (*slog.Logger)(nil)
// stored in this interface — is non-nil as an interface value and panics on
// call. api.Server.log is nil-able and guarded for exactly that elsewhere, so a
// calendar-load failure would otherwise take down a request.
func logErr(log logger, msg string, args ...any) {
	if l, ok := log.(*slog.Logger); ok && l == nil {
		return
	}
	if log == nil {
		return
	}
	log.Error(msg, args...)
}

// reasonDefinitionDisabled is the refusal when the catalog says a definition is
// off. It shares the "Skipped: " prefix the rest of this package's reasons use.
const reasonDefinitionDisabled = "Skipped: the definition is disabled"

// reasonCentralRunsNothing is the refusal of a definition the built-in agency
// owns (2.5.3, CA-1, CA-5). It does not name the agency: the name may change
// (2.5.2 GR), and the string is a de-dupe key (see reasonJobPaused).
const reasonCentralRunsNothing = "Skipped: the built-in administration agency runs nothing; move this definition to an agency"

// DefinitionIsCentral reports whether the definition EXISTS and is the
// built-in agency's (2.5.3, CA-1). Since 2.5.3 nothing new can be made Central's
// through the app, so what it finds is an upgrade's leftover, or a row written
// past the app (CA-4's documented limit); either way it does not run. Absence,
// or an unreadable row, is not this gate's question, as for definitionDisabled:
// a run is never refused on a guess about whose it is.
func DefinitionIsCentral(ctx context.Context, database *sql.DB, kind, source, name, uid string) bool {
	owner := `(SELECT ` + agencyid.JobSQL("dj") + ` FROM jobs dj WHERE `
	if kind == "workflow" {
		owner = `(SELECT ` + agencyid.WorkflowSQL + ` FROM workflows w WHERE `
	}
	// By name, a live definition before a binned one of the same name (the
	// review of CA1): a binned leftover of Central's must not refuse an
	// agency's parked row that recorded no uid.
	q, args := owner+`source = ? AND name = ? ORDER BY deleted_at IS NOT NULL, rowid LIMIT 1)`, []any{source, name}
	if uid != "" {
		q, args = owner+`uid = ?)`, []any{uid}
	}
	var agency sql.NullString
	if err := database.QueryRowContext(ctx, `SELECT `+q, args...).Scan(&agency); err != nil || !agency.Valid {
		return false
	}
	return agency.String == agencyid.Global
}

// definitionDisabled reports whether the definition EXISTS and is switched off.
//
// Absence deliberately reads as NOT disabled, which looks backwards and is not.
// This gate answers "may this run?" for conditions that can CLEAR — a disabled
// job can be re-enabled, so its callers hold the run and retry. A definition
// that is absent (renamed, purged) is terminal, and every producer already has
// its own handling for that with the right shape: promotion marks the parked run
// missed and says so, file arrival refuses the sighting, cron and the reactor
// filter it out of their candidate sets before they ever get here. Answering
// "disabled" for an absent definition would preempt all of that and hold a row
// forever, waiting for something that is never coming back.
//
// deleted_at is likewise not consulted: the recycle bin is its own state with
// its own handling (FX-A3 holds the row and names the bin on expiry), and
// collapsing it into "disabled" would report the wrong remedy — restore, not
// re-enable.
func definitionDisabled(ctx context.Context, database *sql.DB, kind, source, name, uid string) bool {
	table := "jobs"
	if kind == "workflow" {
		table = "workflows"
	}
	var enabled int
	q, args := "SELECT enabled FROM "+table+" WHERE source = ? AND name = ?", []any{source, name}
	if uid != "" {
		// The definition itself, where the producer says which.
		q, args = "SELECT enabled FROM "+table+" WHERE uid = ?", []any{uid}
	}
	//nolint:gosec // table is a package-local constant chosen by the kind switch
	err := database.QueryRowContext(ctx, q, args...).Scan(&enabled)
	if err != nil {
		return false // absent, or unreadable — not this gate's question
	}
	return enabled == 0
}

// appLocationOrDB resolves the zone the freeze day is computed in.
//
// A caller that already holds the engine's location (the scheduler) passes it;
// one that does not (the file-watch ingest, which lives in the runner package
// and has no Scheduler) passes nil and gets it read from the same settings key
// the engine was built from. Nobody gets to skip it and land on UTC by default:
// computing a calendar DAY in the wrong zone is the FX-B #11 defect class, and
// on a UTC deployment the mistake is invisible.
func appLocationOrDB(ctx context.Context, database *sql.DB, loc *time.Location) *time.Location {
	if loc != nil {
		return loc
	}
	// UTC when the key is absent, matching what the APP resolves to:
	// assembleGlobalSettings defaults `timezone` to "UTC", and the row is
	// written only when an operator saves General Settings (or the demo seeder
	// runs), so a production install that never opens that page has no row at
	// all. Falling back to time.Local instead would put this gate in the
	// machine's zone while every other schedule surface was in UTC: the FX-B
	// #11 defect class, invisible on a UTC box. One reader since 2.5.9, shared
	// with the claim's freeze (calendar.AppLocation).
	return calendar.AppLocation(ctx, database)
}

// globalFreezeVerdict evaluates ONLY the global calendar tier — the fleet-wide
// freeze — with no entry bindings. It is the reactor's rule (RX), generalised:
// a freeze declared for the whole installation must stop every producer, while
// a schedule entry's own skip/only calendars belong to that entry and cannot be
// inherited by a producer that has no entry.
//
// A load failure returns ok=false rather than a suppression: a calendar the
// process cannot read must not become an outage that stops every run.
//
// Since §0a (2.4.0) it is the installation-wide freeze first, then the global
// calendars of the definition's OWN agency (until then every global calendar,
// whoever's).
//
// Since 2.5.3 (CA-32) with the definition's own Forbid and Allow calendars,
// for an origin they gate (b; empty for one they do not).
func globalFreezeVerdict(ctx context.Context, database *sql.DB, log logger, loc *time.Location, agency string, b calendar.Bindings) (calendar.Verdict, string, bool) {
	now := time.Now()
	day := calendar.DayOf(now, appLocationOrDB(ctx, database, loc))
	v, err := freezeTier(ctx, database, agency, b, day, now)
	if err != nil {
		logErr(log, "gate: load calendars — admitting the run without calendar suppression", "err", err)
		return calendar.Verdict{}, day, false
	}
	return v, day, true
}

// freezeTier is the verdict for a fire of an agency's definition at a moment
// (on its day): the installation-wide freeze when it is in effect then (2.5.2
// FZ-2: a freeze may carry a window), else the calendars (the definition's
// own Forbid and Allow since 2.5.3, the entry's skip and only, and its
// agency's global ones), by one rule (calendar.EvaluateBindings).
func freezeTier(ctx context.Context, database *sql.DB, agency string, b calendar.Bindings, day string, at time.Time) (calendar.Verdict, error) {
	f, err := calendar.ReadFreeze(ctx, database)
	if err != nil {
		return calendar.Verdict{}, err
	}
	if v, on := calendar.FreezeVerdictAt(f, at); on {
		return v, nil
	}
	sets, err := calendar.Load(ctx, database, agency, b.Names())
	if err != nil {
		return calendar.Verdict{}, err
	}
	return calendar.EvaluateBindings(sets, agency, b, day), nil
}

// jobAgencyFor is the agency of the job a fire runs, found as the fire finds
// it: by uid, or by source and name for a row with none. The agency its scope
// is looked for in (I2). Global's when it cannot be told.
func jobAgencyFor(ctx context.Context, database *sql.DB, uid, source, name string) string {
	var agency sql.NullString
	err := database.QueryRowContext(ctx, `SELECT `+agencyid.JobSQL("j")+` FROM jobs j
		WHERE CASE WHEN ?1 != '' THEN j.uid = ?1 ELSE j.name = ?2 AND j.source = ?3 END
		ORDER BY j.rowid LIMIT 1`, uid, name, source).Scan(&agency)
	if err != nil || !agency.Valid {
		return agencyid.Global
	}
	return agency.String
}

// keyAgency is the agency a job's custom concurrency key is shared within
// (question 56), read only when the job has one: a key it composes itself is
// its own identity, which no other agency's job holds.
func keyAgency(ctx context.Context, database *sql.DB, custom, uid, source, name string) string {
	if custom == "" {
		return ""
	}
	return jobAgencyFor(ctx, database, uid, source, name)
}

// definitionAgency is the agency of a definition by uid and kind; Global's when
// it cannot be told (no uid, a row that is gone), as such a run is.
func definitionAgency(ctx context.Context, database *sql.DB, uid, kind string) string {
	if uid == "" {
		return agencyid.Global
	}
	if kind == "" {
		kind = "job"
	}
	var agency sql.NullString
	if err := database.QueryRowContext(ctx, `SELECT `+agencyid.DefinitionSQL, uid, kind).Scan(&agency); err != nil || !agency.Valid {
		return agencyid.Global
	}
	return agency.String
}

// calendarReason renders a calendar verdict in the SAME vocabulary the cron path
// records, so an operator comparing a refused trigger to a suppressed fire is not
// left working out whether two sentences mean the same thing.
//
// Verdict.Calendar is the calendar's NAME and Verdict.Label is the DAY's label
// inside it ("Independence Day"); naming the label alone reads as if the day were
// the calendar. Both are carried, and the "Skipped: " prefix every other refusal
// in this package uses is kept.
func calendarReason(v calendar.Verdict) string {
	name := strings.TrimSpace(v.Calendar)
	label := strings.TrimSpace(v.Label)
	switch {
	case name == "" && label == "":
		return "Skipped: suppressed by a working calendar"
	case name == "":
		return "Skipped: suppressed by a working calendar (" + label + ")"
	case label == "":
		return `Skipped: suppressed by calendar "` + name + `"`
	default:
		return `Skipped: suppressed by calendar "` + name + `" (` + label + `)`
	}
}

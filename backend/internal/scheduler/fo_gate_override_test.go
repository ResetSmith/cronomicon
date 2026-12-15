package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/calendar"
)

// 2.5.9 FO-8: an override skips the freeze tier and only it, returning every
// freeze in force; only a person's start of a job, a setup run and a person's
// parked start promoted may carry one; every other request that sets it is a
// programming error, refused. Walked over every origin of the matrix.
func TestFO_TheGateOverridesAFreezeForTheStartsThatMay(t *testing.T) {
	pool := mustPool(t)
	ctx := context.Background()
	seedQueueJob(t, pool, "patch", "Allow")
	f, _ := json.Marshal(calendar.Freeze{On: true, Reason: "year-end", SetAt: "2026-12-01T00:00:00Z"})
	if _, err := pool.Exec(`INSERT INTO settings (key, value) VALUES (?, ?)`, calendar.FreezeKey, string(f)); err != nil {
		t.Fatal(err)
	}
	may := map[RunOrigin]bool{OriginManual: true, OriginSetup: true, OriginPromotion: true}
	for origin := range originPolicies {
		for _, kind := range []string{"job", "workflow"} {
			for _, hand := range []bool{false, true} {
				label := fmt.Sprintf("%s %s hand=%v", origin, kind, hand)
				g := Evaluate(ctx, pool, quietLog(), GateRequest{
					Origin: origin, Source: "git", OwnerKind: kind, Name: "patch", Hand: hand, OverrideFreeze: true,
				}, time.UTC)
				want := may[origin] && kind == "job" && (origin != OriginPromotion || hand)
				if origin == OriginSetup {
					want = kind == "job" // a setup run is written with OwnerKind "job"
				}
				if !want {
					if g.Allowed || g.Gate != "override_not_allowed" {
						t.Errorf("%s: an override was not refused as a programming error: %+v", label, g)
					}
					continue
				}
				if g.Gate == "override_not_allowed" || g.Gate == "calendar" {
					t.Errorf("%s: the override did not pass the freeze: %+v", label, g)
					continue
				}
				if g.Allowed && (len(g.Overrode) != 1 || g.Overrode[0].Kind != calendar.FreezeKindInstallation || g.Overrode[0].SetAt != "2026-12-01T00:00:00Z") {
					t.Errorf("%s: overrode %+v", label, g.Overrode)
				}
			}
		}
	}
	// Without the flag the freeze refuses, and lists itself (FO-4).
	g := Evaluate(ctx, pool, quietLog(), GateRequest{Origin: OriginManual, Source: "git", OwnerKind: "job", Name: "patch"}, time.UTC)
	if g.Allowed || g.Gate != "calendar" || len(g.Freezes) != 1 {
		t.Errorf("without the override: %+v", g)
	}
}

// 2.5.9 FO-5: a person's start parked by Queue policy carries its override,
// honoured at promotion only while every freeze in force is one it named; a
// lapsed one is held; with no freeze it starts with nothing recorded. The
// record and the change-log row are written at promotion.
func TestFO_AParkedOverrideIsHonouredWhileItsFreezeHolds(t *testing.T) {
	pool := mustPool(t)
	s := New(pool, quietLog(), nil)
	ctx := context.Background()
	seedQueueJob(t, pool, "patch", "Allow")
	setFreeze := func(f calendar.Freeze) {
		b, _ := json.Marshal(f)
		if _, err := pool.Exec(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, calendar.FreezeKey, string(b)); err != nil {
			t.Fatal(err)
		}
	}
	park := func(setAt string) {
		o := FreezeOverride{By: "op@example.com", Reason: "incident", At: "t", Relation: "member",
			Freezes: []calendar.FreezeInForce{{Kind: calendar.FreezeKindInstallation, SetAt: setAt}}}
		if _, err := InsertPendingRun(ctx, pool, "job", "patch", "git", "", timeNowUTCMinus(time.Minute), "op@example.com",
			&EnqueueParams{JobName: "patch", JobSource: "git", JobUID: "uid-patch", RunType: "bash", TriggerKind: "manual",
				TriggeredBy: "op@example.com", FreezeOverride: o.JSON()}); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(`UPDATE pending_runs SET gate_kind = 'concurrency'`); err != nil {
			t.Fatal(err)
		}
	}
	reset := func() {
		for _, q := range []string{`DELETE FROM runs`, `DELETE FROM pending_runs`, `DELETE FROM change_log`} {
			if _, err := pool.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
	}

	// The freeze it named: started, recorded at promotion.
	setFreeze(calendar.Freeze{On: true, Reason: "year-end", SetAt: "2026-12-01T00:00:00Z"})
	park("2026-12-01T00:00:00Z")
	s.PromotePending(ctx)
	var rec string
	if err := pool.QueryRow(`SELECT COALESCE(freeze_override, '') FROM runs WHERE job_name = 'patch' AND status = 'queued'`).Scan(&rec); err != nil {
		t.Fatalf("the parked override was not promoted: %v", err)
	}
	var logged int
	_ = pool.QueryRow(`SELECT COUNT(*) FROM change_log WHERE category = 'Runs' AND action = 'Started during a freeze' AND actor_relation = 'member'`).Scan(&logged)
	if rec == "" || logged != 1 {
		t.Errorf("record %q, change log %d (with the person's relation)", rec, logged)
	}
	reset()

	// The freeze was saved again (a new setAt): lapsed, held.
	setFreeze(calendar.Freeze{On: true, Reason: "year-end", SetAt: "2026-12-02T00:00:00Z"})
	park("2026-12-01T00:00:00Z")
	s.PromotePending(ctx)
	var runs int
	_ = pool.QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&runs)
	if status, _, _ := pendingState(t, pool); runs != 0 || status != "pending" {
		t.Errorf("a lapsed override: %d runs, pending %s", runs, status)
	}
	reset()

	// No freeze in force: started, nothing recorded as overridden.
	setFreeze(calendar.Freeze{On: false})
	park("2026-12-01T00:00:00Z")
	s.PromotePending(ctx)
	rec = "x"
	_ = pool.QueryRow(`SELECT COALESCE(freeze_override, '') FROM runs WHERE job_name = 'patch'`).Scan(&rec)
	if rec != "" {
		t.Errorf("with no freeze in force the run records %q", rec)
	}
}

// FO-1 (the review of FO1): an override walks through the freeze and nothing
// else. Under one, the pause (a parked person's start promoted is paused like
// any promotion), the agency's cap and Central still refuse.
func TestFO_AnOverrideLetsNoOtherGateThrough(t *testing.T) {
	pool := mustPool(t)
	ctx := context.Background()
	seedQueueJob(t, pool, "patch", "Allow")
	f, _ := json.Marshal(calendar.Freeze{On: true, Reason: "year-end", SetAt: "2026-12-01T00:00:00Z"})
	if _, err := pool.Exec(`INSERT INTO settings (key, value) VALUES (?, ?)`, calendar.FreezeKey, string(f)); err != nil {
		t.Fatal(err)
	}
	eval := func(o RunOrigin) GateOutcome {
		return Evaluate(ctx, pool, quietLog(), GateRequest{Origin: o, Source: "git", OwnerKind: "job", Name: "patch", UID: "uid-patch",
			Hand: true, OverrideFreeze: true}, time.UTC)
	}
	if g := eval(OriginPromotion); !g.Allowed {
		t.Fatalf("a clean override = %+v", g)
	}
	// Paused.
	if _, err := pool.Exec(`INSERT INTO paused_jobs (source, owner_kind, name, paused_by, paused_at, uid) VALUES ('git','job','patch','op','t','uid-patch')`); err != nil {
		if _, err2 := pool.Exec(`INSERT INTO paused_jobs (source, owner_kind, name, paused_by, paused_at) VALUES ('git','job','patch','op','t')`); err2 != nil {
			t.Fatal(err2)
		}
	}
	if g := eval(OriginPromotion); g.Allowed || g.Gate != "pause" {
		t.Errorf("a paused job's promotion under an override = %+v", g)
	}
	if _, err := pool.Exec(`DELETE FROM paused_jobs`); err != nil {
		t.Fatal(err)
	}
	// The agency's cap.
	if _, err := pool.Exec(`UPDATE agencies SET max_concurrent = 1 WHERE id = ?`, opsAgency); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`INSERT INTO runs (id, job_name, run_type, status, triggered_by, trigger_kind, executor, agencies_json, owner_agency, created_at)
	                        VALUES ('busy', 'x', 'bash', 'running', 't', 'manual', 'runner', '[]', ?, 't')`, opsAgency); err != nil {
		t.Fatal(err)
	}
	for _, o := range []RunOrigin{OriginManual, OriginPromotion} {
		if g := eval(o); g.Allowed || g.Gate != "cap" {
			t.Errorf("%s at the agency's cap under an override = %+v", o, g)
		}
	}
	if _, err := pool.Exec(`DELETE FROM runs; UPDATE agencies SET max_concurrent = NULL`); err != nil {
		t.Fatal(err)
	}
	// Central runs nothing: a job born with no owner is the built-in agency's.
	if _, err := pool.Exec(`INSERT INTO jobs (uid, name, source, run_type, scope, concurrency_policy, enabled, synced_at)
	                        VALUES ('uid-central', 'central', 'git', 'bash', 'prod', 'Allow', 1, 't')`); err != nil {
		t.Fatal(err)
	}
	if g := Evaluate(ctx, pool, quietLog(), GateRequest{Origin: OriginManual, Source: "git", OwnerKind: "job", Name: "central", UID: "uid-central",
		OverrideFreeze: true}, time.UTC); g.Allowed || g.Gate != "central" {
		t.Errorf("Central's job under an override = %+v", g)
	}
}

// The review of FO1, findings 1 and 6: an override walks through only the
// freezes it was judged on, and an empty identity names no freeze.
func TestFO_AnOverrideCoversOnlyWhatItNames(t *testing.T) {
	inst := calendar.FreezeInForce{Kind: calendar.FreezeKindInstallation, SetAt: "s"}
	cal := calendar.FreezeInForce{Kind: calendar.FreezeKindCalendar, UID: "u", Day: "d"}
	if !FreezesCovered([]calendar.FreezeInForce{inst, cal}, []calendar.FreezeInForce{cal}) {
		t.Error("a judged freeze not covered")
	}
	if FreezesCovered([]calendar.FreezeInForce{cal}, []calendar.FreezeInForce{inst, cal}) {
		t.Error("a freeze that came into force after the judgement was covered")
	}
	if SameFreeze(calendar.FreezeInForce{Kind: calendar.FreezeKindInstallation}, calendar.FreezeInForce{Kind: calendar.FreezeKindInstallation}) ||
		SameFreeze(calendar.FreezeInForce{Kind: calendar.FreezeKindCalendar, Day: "d"}, calendar.FreezeInForce{Kind: calendar.FreezeKindCalendar, Day: "d"}) {
		t.Error("an empty identity matched")
	}
}

// The owner, 2026-12-10: a Queue-parked start's override names a freeze
// calendar by its uid alone, so it does not lapse at midnight while the same
// calendar still holds; another calendar of the agency still holds it.
func TestFO_AParkedOverrideOutlivesMidnightUnderTheSameCalendar(t *testing.T) {
	pool := mustPool(t)
	s := New(pool, quietLog(), nil)
	ctx := context.Background()
	seedQueueJob(t, pool, "patch", "Allow")
	today := calendar.DayOf(time.Now(), s.location()) // the scheduler's zone, which promotion judges in
	for _, name := range []string{"ops-freeze", "ops-other"} {
		if _, err := pool.Exec(`INSERT INTO calendars (source, name, global, record_suppressed, created_at, owner_agency, uid) VALUES ('cronomicon', ?, 1, 0, 't', ?, ?)`,
			name, opsAgency, "uid-"+name); err != nil {
			t.Fatal(err)
		}
	}
	holds := func(name string) {
		if _, err := pool.Exec(`INSERT INTO calendar_days (calendar_owner, calendar_source, calendar_name, day, label) VALUES (?, 'cronomicon', ?, ?, 'L')`, opsAgency, name, today); err != nil {
			t.Fatal(err)
		}
	}
	park := func() {
		o := FreezeOverride{By: "op", Reason: "incident", Relation: "member",
			Freezes: []calendar.FreezeInForce{{Kind: calendar.FreezeKindCalendar, UID: "uid-ops-freeze", Day: "2000-01-01"}}} // yesterday's, or any day
		if _, err := InsertPendingRun(ctx, pool, "job", "patch", "git", "", timeNowUTCMinus(time.Minute), "op",
			&EnqueueParams{JobName: "patch", JobSource: "git", JobUID: "uid-patch", RunType: "bash", TriggerKind: "manual", TriggeredBy: "op",
				FreezeOverride: o.JSON()}); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(`UPDATE pending_runs SET gate_kind = 'concurrency'`); err != nil {
			t.Fatal(err)
		}
	}
	holds("ops-freeze")
	park()
	s.PromotePending(ctx)
	var n int
	_ = pool.QueryRow(`SELECT COUNT(*) FROM runs WHERE job_name = 'patch' AND status = 'queued' AND freeze_override IS NOT NULL`).Scan(&n)
	if n != 1 {
		t.Fatalf("the same calendar on another day held the parked override (%d runs)", n)
	}
	if _, err := pool.Exec(`DELETE FROM runs; DELETE FROM pending_runs`); err != nil {
		t.Fatal(err)
	}
	holds("ops-other")
	park()
	s.PromotePending(ctx)
	_ = pool.QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&n)
	if status, _, _ := pendingState(t, pool); n != 0 || status != "pending" {
		t.Errorf("another calendar of the agency: %d runs, pending %s", n, status)
	}
}

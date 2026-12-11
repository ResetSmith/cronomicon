package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/calendar"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/scheduler"
)

// 2.5.9 FO-13: a freeze in force stops a queued run at the claim, and the
// freeze tick ends it, skipped. One rule (execspec.FreezeRuleSQL) read four
// ways: the claim, EligibleOnlineRunnerForRun, UnclaimableReason and the tick.
// Walked over the freezes in force (none, the installation's, the run's
// agency's freeze calendar, another agency's, both) crossed with the override
// the run carries (none, of the installation freeze in force, of an earlier
// save of it, of the agency's calendar today, of the same calendar another
// day, of both) and whether it is a step of a running workflow (exempt,
// question 267). A run that carries any override is exempt too (the owner,
// 2026-12-10: once started through a freeze it goes ahead, midnight or
// another freeze notwithstanding). In every cell: the claim and both mirrors
// agree, the run is claimed exactly when no freeze stops it, and the tick
// ends it exactly when the claim declined it for the freeze.
func TestFO13_AFreezeStopsAQueuedRunAndTheTickEndsIt(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	insertAgencyRow(t, svc, "a1", "alpha")
	insertAgencyRow(t, svc, "a2", "beta")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := svc.db.Exec(q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	sched := scheduler.New(svc.db, svc.log, nil)
	today := calendar.DayOf(time.Now(), time.UTC)
	yesterday := calendar.DayOf(time.Now().Add(-24*time.Hour), time.UTC)
	const setAt = "2026-12-01T00:00:00Z"
	for _, c := range [][2]string{{"a1", "fz-alpha"}, {"a2", "fz-beta"}} {
		exec(`INSERT INTO calendars (source, name, global, record_suppressed, created_at, owner_agency, uid) VALUES ('cronomicon', ?, 1, 0, 't', ?, ?)`, c[1], c[0], "uid-"+c[1])
	}
	exec(`INSERT INTO workflow_runs (id, workflow_name, workflow_source, workflow_uid, status, triggered_by, trigger_kind, created_at)
	      VALUES ('wfr', 'flow', 'cronomicon', 'wf', 'running', 't', 'manual', 't')`)

	type freezes struct{ inst, own, other bool }
	type override struct{ inst, instOld, cal, calOld bool }
	var fzs []freezes
	for _, i := range []bool{false, true} {
		for _, o := range []bool{false, true} {
			for _, x := range []bool{false, true} {
				fzs = append(fzs, freezes{i, o, x})
			}
		}
	}
	ovs := []override{{}, {inst: true}, {instOld: true}, {cal: true}, {calOld: true}, {inst: true, cal: true}}
	checked, claimedN, ended := 0, 0, 0
	for _, fz := range fzs {
		for _, ov := range ovs {
			for _, step := range []bool{false, true} {
				for _, q := range []string{`DELETE FROM runs`, `DELETE FROM runners`, `DELETE FROM calendar_days`, `DELETE FROM settings WHERE key = 'freeze.installation'`} {
					exec(q)
				}
				if fz.inst {
					b, _ := json.Marshal(calendar.Freeze{On: true, Reason: "year-end", SetAt: setAt})
					exec(`INSERT INTO settings (key, value) VALUES (?, ?)`, calendar.FreezeKey, string(b))
				}
				if fz.own {
					exec(`INSERT INTO calendar_days (calendar_owner, calendar_source, calendar_name, day, label) VALUES ('a1', 'cronomicon', 'fz-alpha', ?, 'L')`, today)
				}
				if fz.other {
					exec(`INSERT INTO calendar_days (calendar_owner, calendar_source, calendar_name, day, label) VALUES ('a2', 'cronomicon', 'fz-beta', ?, 'L')`, today)
				}
				insertRunner(t, svc, "r1", "r1", "online", []string{"bash"})
				addRunnerAgency(t, svc, "r1", "a1")

				o := scheduler.FreezeOverride{By: "op", Reason: "x"}
				if ov.inst {
					o.Freezes = append(o.Freezes, calendar.FreezeInForce{Kind: calendar.FreezeKindInstallation, SetAt: setAt})
				}
				if ov.instOld {
					o.Freezes = append(o.Freezes, calendar.FreezeInForce{Kind: calendar.FreezeKindInstallation, SetAt: "2026-11-01T00:00:00Z"})
				}
				if ov.cal {
					o.Freezes = append(o.Freezes, calendar.FreezeInForce{Kind: calendar.FreezeKindCalendar, UID: "uid-fz-alpha", Day: today})
				}
				if ov.calOld {
					o.Freezes = append(o.Freezes, calendar.FreezeInForce{Kind: calendar.FreezeKindCalendar, UID: "uid-fz-alpha", Day: yesterday})
				}
				rec := ""
				if len(o.Freezes) > 0 {
					rec = o.JSON()
				}
				var wfr any
				if step {
					wfr = "wfr"
				}
				exec(`INSERT INTO runs (id, job_name, job_source, run_type, status, triggered_by, trigger_kind, executor, created_at, agencies_json, workflow_run_id, freeze_override)
				      VALUES ('run', 'deploy', 'cronomicon', 'bash', 'queued', 't', 'manual', 'runner', 't', '["alpha"]', ?, NULLIF(?, ''))`, wfr, rec)
				exec(`INSERT OR IGNORE INTO run_agencies (run_id, agency) VALUES ('run', 'alpha')`)

				// A run that carries an override is exempt, whatever it names
				// (the owner, 2026-12-10), as a workflow's step is.
				overridden := ov != override{}
				frozen := !step && !overridden && (fz.inst || fz.own)
				label := fmt.Sprintf("freezes %+v override %+v step=%v", fz, ov, step)

				eligible, _, err := execspec.EligibleOnlineRunnerForRun(ctx, svc.db, "run")
				if err != nil {
					t.Fatalf("%s: EligibleOnlineRunnerForRun: %v", label, err)
				}
				reason, err := execspec.UnclaimableReason(ctx, svc.db, "run")
				if err != nil {
					t.Fatalf("%s: UnclaimableReason: %v", label, err)
				}
				got, err := Claim(ctx, svc.db, svc.log, ClaimRequest{RunnerID: "r1", Caps: []string{"bash"}, Actor: "test"})
				if err != nil {
					t.Fatalf("%s: Claim: %v", label, err)
				}
				claimed := got != nil
				checked++
				if eligible != claimed || (reason == "") != claimed {
					t.Errorf("%s\n  claimed=%v  Eligible=%v  Unclaimable=%q", label, claimed, eligible, reason)
				}
				if claimed == frozen {
					t.Errorf("%s: claimed=%v, want %v (reason %q)", label, claimed, !frozen, reason)
				}
				if frozen && reason != execspec.ReasonFrozenInstallation && reason != execspec.ReasonFrozenCalendar {
					t.Errorf("%s: a frozen run's reason %q", label, reason)
				}
				if frozen && fz.inst && reason != execspec.ReasonFrozenInstallation {
					t.Errorf("%s: the installation freeze not named: %q", label, reason)
				}
				// The tick ends exactly the runs the freeze kept from the claim.
				sched.EndFrozenQueuedRuns(ctx)
				var status, why, byCal string
				_ = svc.db.QueryRow(`SELECT status, COALESCE(queued_reason, ''), COALESCE(suppressed_by_calendar, '') FROM runs WHERE id = 'run'`).Scan(&status, &why, &byCal)
				switch {
				case claimed && status != "running":
					t.Errorf("%s: the tick touched a claimed run: %s", label, status)
				case !claimed && frozen && (status != "skipped" || byCal == ""):
					t.Errorf("%s: a frozen run was not ended: %s %q %q", label, status, why, byCal)
				case !claimed && !frozen && status != "queued":
					t.Errorf("%s: the tick ended a run no freeze stops: %s", label, status)
				}
				if claimed {
					claimedN++
				}
				if status == "skipped" {
					ended++
				}
			}
		}
	}
	if claimedN == 0 || ended == 0 {
		t.Fatalf("%d claimed, %d ended: the grid does not tell them apart", claimedN, ended)
	}
	t.Logf("%d arrangements: %d claimed, %d ended by the tick; four readers agree", checked, claimedN, ended)
}

// FO-13: the local runner claims through the same statement, so a run queued
// before a freeze came into force is not taken by the server either.
func TestFO13_TheLocalRunnerTakesNothingAFreezeStops(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := svc.db.Exec(q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	insertAgencyRow(t, svc, "a1", "alpha")
	shell := []string{"bash", "perl", "powershell", "python"}
	insertRunner(t, svc, "local", "Local runner", "online", shell)
	exec(`UPDATE runners SET kind = 'server', allow_secret_injection = 1 WHERE id = 'local'`)
	addRunnerAgency(t, svc, "local", "a1")
	exec(`INSERT INTO runs(id, job_name, job_source, run_type, agencies_json, status, triggered_by, trigger_kind, executor, created_at)
	      VALUES ('run', 'j', 'cronomicon', 'bash', '["alpha"]', 'queued', 'test', 'manual', 'runner', ?)`, now())
	exec(`INSERT OR IGNORE INTO run_agencies(run_id, agency) VALUES('run', 'alpha')`)
	// The freeze came into force after the run was queued.
	b, _ := json.Marshal(calendar.Freeze{On: true, Reason: "year-end", SetAt: "2026-12-01T00:00:00Z"})
	exec(`INSERT INTO settings (key, value) VALUES (?, ?)`, calendar.FreezeKey, string(b))
	local := ClaimRequest{RunnerID: "local", Caps: shell, InjectionOK: true, Local: true, Actor: "local-runner"}
	if got, err := Claim(ctx, svc.db, svc.log, local); err != nil || got != nil {
		t.Fatalf("the local runner took a run the freeze stops: %+v %v", got, err)
	}
	exec(`DELETE FROM settings WHERE key = ?`, calendar.FreezeKey)
	if got, err := Claim(ctx, svc.db, svc.log, local); err != nil || got == nil {
		t.Fatalf("with the freeze lifted the local runner did not take it: %v", err)
	}
}

// The review of FO1: what the grid left out. A run queued before a freeze
// window opens is taken before it and refused inside it; with no runner
// online the freeze is still the reason named, before "no runner"; a running
// run is never touched by the tick; the tick writes the run-end activity row.
func TestFO13_TheWindowTheReasonAndARunningRun(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	insertAgencyRow(t, svc, "a1", "alpha")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := svc.db.Exec(q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	sched := scheduler.New(svc.db, svc.log, nil)
	queue := func(id, status string) {
		exec(`INSERT INTO runs (id, job_name, job_source, run_type, status, triggered_by, trigger_kind, executor, created_at, agencies_json)
		      VALUES (?, 'deploy', 'cronomicon', 'bash', ?, 't', 'manual', 'runner', 't', '["alpha"]')`, id, status)
		exec(`INSERT OR IGNORE INTO run_agencies (run_id, agency) VALUES (?, 'alpha')`, id)
	}
	setFreeze := func(f calendar.Freeze) {
		b, _ := json.Marshal(f)
		exec(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, calendar.FreezeKey, string(b))
	}
	insertRunner(t, svc, "r1", "r1", "online", []string{"bash"})
	addRunnerAgency(t, svc, "r1", "a1")
	claim := func() bool {
		got, err := Claim(ctx, svc.db, svc.log, ClaimRequest{RunnerID: "r1", Caps: []string{"bash"}, Actor: "test"})
		if err != nil {
			t.Fatal(err)
		}
		return got != nil
	}

	// A window that opens in an hour: not yet in force.
	setFreeze(calendar.Freeze{On: true, Reason: "cutover", SetAt: "s1", From: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	queue("before", "queued")
	if !claim() {
		t.Fatal("a run before the window opens was not taken")
	}
	// The window has opened (From in the past): a run queued before it is not taken.
	setFreeze(calendar.Freeze{On: true, Reason: "cutover", SetAt: "s1", From: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)})
	queue("inside", "queued")
	if claim() {
		t.Fatal("a run was taken inside the window")
	}
	// With no runner online the freeze is the reason, not "no runner".
	exec(`UPDATE runners SET status = 'offline'`)
	if why, err := execspec.UnclaimableReason(ctx, svc.db, "inside"); err != nil || why != execspec.ReasonFrozenInstallation {
		t.Errorf("the reason with no runner online = %q (%v)", why, err)
	}
	exec(`UPDATE runners SET status = 'online'`)
	// The tick ends the queued one, leaves the running one (taken before), and
	// records the end.
	sched.EndFrozenQueuedRuns(ctx)
	status := func(id string) string {
		var s string
		_ = svc.db.QueryRow(`SELECT status FROM runs WHERE id = ?`, id).Scan(&s)
		return s
	}
	if status("inside") != "skipped" || status("before") != "running" {
		t.Errorf("after the tick: inside %s, before %s", status("inside"), status("before"))
	}
	var ends int
	_ = svc.db.QueryRow(`SELECT COUNT(*) FROM activity WHERE kind = 'run-end' AND trace_id = 'inside' AND outcome = 'warning' AND summary LIKE 'Skipped: a freeze%'`).Scan(&ends)
	if ends != 1 {
		t.Errorf("%d run-end activity rows for the ended run", ends)
	}
}

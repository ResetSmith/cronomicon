package scheduler

import (
	"context"
	"testing"
)

// 2.5.8 SC-19: a setup run is written with no definition, its action and its
// become password, and requires the become-file token when it names one; a
// same-named job's requirements are not its.
func TestASetupRunIsWrittenAsItsOwn(t *testing.T) {
	ctx := context.Background()
	pool := mustPool(t)
	if _, err := pool.Exec(`INSERT INTO jobs (uid, name, source, run_type, command, synced_at, become_password_secret, requires_json)
	                        VALUES ('u-1', ?, 'cronomicon', 'ansible', 'x', 't', 'job_pw', '["collection:x.y"]')`, SetupJobName("prepare")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		become, wantReq string
	}{{"setup_pw", `["become-file"]`}, {"", ""}} {
		id, err := InsertRun(ctx, pool, RunRow{
			EnqueueParams: EnqueueParams{JobName: SetupJobName("prepare"), JobSource: "cronomicon", RunType: "ansible", Scope: "web",
				TriggeredBy: "alice", TriggerKind: "manual"},
			NoDefinition: true, SetupAction: "prepare", BecomeSecret: c.become,
		})
		if err != nil {
			t.Fatal(err)
		}
		var action, become, uid, req string
		if err := pool.QueryRow(`SELECT setup_action, COALESCE(become_secret, ''), COALESCE(job_uid, ''), COALESCE(requires_json, '') FROM runs WHERE id = ?`, id).
			Scan(&action, &become, &uid, &req); err != nil {
			t.Fatal(err)
		}
		if action != "prepare" || become != c.become || uid != "" || req != c.wantReq {
			t.Errorf("become %q: action %q become %q uid %q requires %q", c.become, action, become, uid, req)
		}
	}
}

// The gate is asked with the run's agency when it has no definition.
func TestASetupRunsGateIsItsScopesAgency(t *testing.T) {
	ctx := context.Background()
	pool := mustPool(t)
	if got := (GateRequest{Origin: OriginSetup, Agency: "ag-ops"}).agencyOf(ctx, pool, "", "job"); got != "ag-ops" {
		t.Errorf("agency %q", got)
	}
	p := PolicyFor(OriginSetup)
	if !p.globalFreeze || !p.fleetCap || p.definitionCalendars || p.enabledCheck {
		t.Errorf("policy %+v", p)
	}
}

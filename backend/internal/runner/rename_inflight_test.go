package runner

import (
	"context"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/rename"
	"github.com/ResetSmith/cronomicon/internal/secrets"
)

// TestARunWaitingWhenItsJobIsRenamedRunsAsItsJob (2.7.1 NM-Q6): a rename is
// allowed with runs waiting. The run keeps the name it was made under; the
// claim and the manifest find its job, and the job's bound references, by the
// run's frozen identity, so it is taken and handed what its job binds.
func TestARunWaitingWhenItsJobIsRenamedRunsAsItsJob(t *testing.T) {
	ctx := context.Background()
	svc := newTestService(t)
	enableInjection(svc)
	as := authSvc(t, svc)
	runnerID, tok := "runner-rn", "crn_run_rn"
	insertRunner(t, svc, runnerID, "rn", "online", []string{"bash"})
	bindRunnerToken(t, svc, tok, runnerID)
	if _, err := svc.db.Exec(`UPDATE runners SET protocol_version = 15, allow_secret_injection = 1 WHERE id = ?`, runnerID); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.db.Exec(`INSERT INTO jobs(uid, name, source, run_type, command, concurrency_policy, synced_at)
		VALUES('u-j1', 'j1', 'cronomicon', 'bash', 'echo hi', 'Allow', ?)`, now()); err != nil {
		t.Fatal(err)
	}
	const secretVal = "RENAMED-JOB-SECRET-123"
	if _, err := secrets.New(svc.db, svc.cfg, svc.log).Create(ctx,
		secrets.CreateInput{Key: "DB_PASS", Source: "stored", Scope: new("prod"), Value: secretVal}, "tester"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.db.Exec(`INSERT INTO reference_bindings(owner_kind, owner_source, owner_name, owner_uid, ref_kind, ref_name, created_at)
		VALUES('job', 'cronomicon', 'j1', 'u-j1', 'secret', 'DB_PASS', ?)`, now()); err != nil {
		t.Fatal(err)
	}
	traceID := db.NewTraceID()
	if _, err := svc.db.Exec(`
		INSERT INTO runs(id, job_name, job_uid, job_source, run_type, scope, status, executor, triggered_by, trigger_kind, created_at)
		VALUES(?, 'j1', 'u-j1', 'cronomicon', 'bash', 'prod', 'queued', 'runner', 'ops@x', 'manual', ?)`, traceID, now()); err != nil {
		t.Fatal(err)
	}

	tx, err := svc.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rename.Apply(ctx, tx, rename.Request{Kind: "job", UID: "u-j1", NewName: "j1-renamed", Actor: "t", At: now()}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	if why, err := execspec.UnclaimableReason(ctx, svc.db, traceID); err != nil || why != "" {
		t.Fatalf("the claim's mirror says the run waits: %q (%v)", why, err)
	}
	// The runner is flagged to take secret material, as its poll says.
	got, err := Claim(ctx, svc.db, svc.log, ClaimRequest{RunnerID: runnerID, Caps: []string{"bash"}, InjectionOK: true, Actor: "runner:" + runnerID})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.TraceID != traceID {
		t.Fatalf("the waiting run was not claimed after its job was renamed (claimed %+v)", got)
	}
	m := getManifest(t, svc, as, traceID, tok)
	if m.Secrets["CRONOMICON_SECRET_DB_PASS"] != secretVal {
		t.Fatalf("the renamed job's bound secret was not handed to its waiting run: %v", m.Secrets)
	}
	var name string
	if err := svc.db.QueryRow(`SELECT job_name FROM runs WHERE id = ?`, traceID).Scan(&name); err != nil || name != "j1" {
		t.Fatalf("the run's own name = %q (%v), want the name it was made under", name, err)
	}
}

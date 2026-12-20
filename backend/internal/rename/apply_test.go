package rename_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/rename"
	"github.com/ResetSmith/cronomicon/internal/workflow"
)

const (
	agency = "ag-work"
	other  = "ag-other"
	at     = "2026-12-19T00:00:00Z"
)

func pool(t *testing.T) *sql.DB {
	t.Helper()
	p, err := db.Open(filepath.Join(t.TempDir(), "rename.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	if err := db.Migrate(p); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO agencies (id, name, created_at) VALUES ('ag-work', 'Work', 't')`,
		`INSERT INTO agencies (id, name, created_at) VALUES ('ag-other', 'Other', 't')`,
		`INSERT INTO git_repos (id, agency_id, url, branch) VALUES ('repo-work', 'ag-work', 'https://git.example/w', 'main')`,
	} {
		exec(t, p, q)
	}
	return p
}

func exec(t *testing.T, p *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := p.Exec(q, args...); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
}

func job(t *testing.T, p *sql.DB, uid, name, source, owner string) {
	t.Helper()
	repo := any(nil)
	if source == "git" {
		repo = "repo-work"
	}
	exec(t, p, `INSERT INTO jobs (uid, name, source, run_type, command, scope, content_hash, created_at, owner_agency, repo_id)
		VALUES (?, ?, ?, 'bash', 'true', 'work-hosts', 'h', 't', ?, ?)`, uid, name, source, owner, repo)
}

func wf(t *testing.T, p *sql.DB, uid, name, source, owner, steps string) {
	t.Helper()
	repo := any(nil)
	path := any(nil)
	if source == "git" {
		repo, path = "repo-work", "workflows/"+name+".yaml"
	}
	exec(t, p, `INSERT INTO workflows (uid, name, source, steps, created_at, owner_agency, repo_id, source_path)
		VALUES (?, ?, ?, ?, 't', ?, ?, ?)`, uid, name, source, steps, owner, repo, path)
}

func apply(t *testing.T, p *sql.DB, req rename.Request) (*rename.Report, error) {
	t.Helper()
	tx, err := p.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if req.At == "" {
		req.At = at
	}
	if req.Actor == "" {
		req.Actor = "tester"
	}
	rep, err := rename.Apply(context.Background(), tx, req)
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return rep, nil
}

func one(t *testing.T, p *sql.DB, q string, args ...any) string {
	t.Helper()
	var s sql.NullString
	if err := p.QueryRow(q, args...).Scan(&s); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
	return s.String
}

// TestARenameReachesEveryCopy renames a job that a workflow pins, a reaction
// watches, an alert rule names, a schedule entry, a binding, a pause and a
// parked run hang off, and checks each copy, and that what is history stays.
func TestARenameReachesEveryCopy(t *testing.T) {
	p := pool(t)
	job(t, p, "u-build", "build", "cronomicon", agency)
	wf(t, p, "u-flow", "flow", "cronomicon", agency, `[
		{"type":"job","name":"build","jobUid":"u-build"},
		{"type":"job","name":"deploy","jobUid":"u-deploy","inputs":{"V":{"fromStep":"build","fromOutput":"ver"}}},
		{"type":"branch","condition":{"type":"job_status","jobRef":"build"},"pass":{"steps":[{"type":"job","name":"build","jobUid":"u-build"}]}}]`)
	job(t, p, "u-deploy", "deploy", "cronomicon", agency)
	exec(t, p, `INSERT INTO definition_schedules (owner_source, owner_kind, owner_name, name, cron, position, owner_uid)
		VALUES ('cronomicon', 'job', 'build', 'nightly', '0 1 * * *', 0, 'u-build')`)
	exec(t, p, `INSERT INTO reactions (owner_source, owner_kind, owner_name, name, on_source, on_kind, on_name, on_outcome, position, owner_uid, on_uid, watch_from)
		VALUES ('cronomicon', 'job', 'deploy', 'after-build', 'cronomicon', 'job', 'build', 'success', 0, 'u-deploy', 'u-build', '2026-01-01T00:00:00Z')`)
	exec(t, p, `INSERT INTO paused_jobs (source, owner_kind, name, paused_by, paused_at, owner_uid) VALUES ('cronomicon', 'job', 'build', 'x', 't', 'u-build')`)
	exec(t, p, `INSERT INTO pending_runs (id, kind, name, source, run_at, scheduled_by, created_at, status, params_json, owner_uid)
		VALUES ('pr1', 'job', 'build', 'cronomicon', 't', 'x', 't', 'pending', '{"JobName":"build","JobUID":"u-build"}', 'u-build')`)
	exec(t, p, `INSERT INTO runs (id, job_name, job_source, job_uid, run_type, triggered_by, trigger_kind, status, created_at) VALUES ('r1', 'build', 'cronomicon', 'u-build', 'bash', 'x', 'manual', 'success', 't')`)

	rep, err := apply(t, p, rename.Request{Kind: "job", UID: "u-build", NewName: "compile"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.OldName != "build" || len(rep.Workflows) != 1 || rep.ScheduleEntries != 1 || rep.Watching != 1 || rep.ParkedRuns != 1 {
		t.Fatalf("report: %+v", rep)
	}
	for q, want := range map[string]string{
		`SELECT name FROM jobs WHERE uid = 'u-build'`:                                      "compile",
		`SELECT owner_name FROM definition_schedules WHERE owner_uid = 'u-build'`:          "compile",
		`SELECT on_name FROM reactions WHERE on_uid = 'u-build'`:                           "compile",
		`SELECT watch_from FROM reactions WHERE on_uid = 'u-build'`:                        "2026-01-01T00:00:00Z",
		`SELECT name FROM paused_jobs WHERE owner_uid = 'u-build'`:                         "compile",
		`SELECT name FROM pending_runs WHERE id = 'pr1'`:                                   "compile",
		`SELECT json_extract(params_json, '$.JobName') FROM pending_runs WHERE id = 'pr1'`: "compile",
		`SELECT job_name FROM runs WHERE id = 'r1'`:                                        "build",
		`SELECT name FROM definition_former_names WHERE uid = 'u-build'`:                   "build",
	} {
		if got := one(t, p, q); got != want {
			t.Errorf("%s = %q, want %q", q, got, want)
		}
	}
	steps, err := workflow.ParseSteps(one(t, p, `SELECT steps FROM workflows WHERE uid = 'u-flow'`))
	if err != nil {
		t.Fatal(err)
	}
	if steps[0].Name != "compile" || steps[1].Inputs["V"].FromStep != "compile" ||
		steps[2].Condition.JobRef != "compile" || steps[2].Pass.Steps[0].Name != "compile" || steps[1].Name != "deploy" {
		t.Fatalf("graph not rewritten as meant: %+v", steps)
	}
}

// TestARenameIsRefused covers the refusals.
func TestARenameIsRefused(t *testing.T) {
	p := pool(t)
	job(t, p, "u-a", "alpha", "cronomicon", agency)
	job(t, p, "u-b", "beta", "cronomicon", agency)
	job(t, p, "u-g", "gitty", "git", agency)
	job(t, p, "u-o", "omega", "cronomicon", other)
	job(t, p, "u-binned", "binned", "cronomicon", agency)
	exec(t, p, `UPDATE jobs SET deleted_at = 't' WHERE uid = 'u-binned'`)
	job(t, p, "u-m", "marked", "cronomicon", agency)
	exec(t, p, `INSERT INTO definition_moves (kind, uid, direction, marked_by, marked_at) VALUES ('job', 'u-m', 'handover', 'x', 't')`)
	for _, c := range []struct {
		uid, to string
		want    error
	}{
		{"u-a", "beta", rename.ErrNameInUse},
		{"u-a", "gitty", rename.ErrNameInUse},
		{"u-a", "binned", rename.ErrNameInUse},
		{"u-a", "alpha", rename.ErrSameName},
		{"u-a", "Bad Name", rename.ErrBadName},
		{"u-g", "fresh", rename.ErrNotInApp},
		{"u-binned", "fresh", rename.ErrBinned},
		{"u-m", "fresh", rename.ErrMoveMarked},
		{"u-none", "fresh", rename.ErrNotFound},
	} {
		if _, err := apply(t, p, rename.Request{Kind: "job", UID: c.uid, NewName: c.to}); !errors.Is(err, c.want) {
			t.Errorf("%s → %s: %v, want %v", c.uid, c.to, err, c.want)
		}
	}
	// Another agency's name is free here.
	if _, err := apply(t, p, rename.Request{Kind: "job", UID: "u-a", NewName: "omega"}); err != nil {
		t.Errorf("a name another agency holds: %v", err)
	}
}

// TestAStepKeyedByTheNameRefusesTheRename: another step of a pinning graph
// keyed by the old or new name would make a reference mean another step.
func TestAStepKeyedByTheNameRefusesTheRename(t *testing.T) {
	p := pool(t)
	job(t, p, "u-a", "alpha", "cronomicon", agency)
	wf(t, p, "u-flow", "flow", "cronomicon", agency, `[
		{"type":"job","name":"alpha","jobUid":"u-a"},
		{"type":"workflow","name":"later","workflow":"sub"}]`)
	_, err := apply(t, p, rename.Request{Kind: "job", UID: "u-a", NewName: "later"})
	var clash *rename.StepClash
	if !errors.As(err, &clash) || clash.WorkflowUID != "u-flow" {
		t.Fatalf("err = %v, want a step clash naming u-flow", err)
	}
	if got := one(t, p, `SELECT name FROM jobs WHERE uid = 'u-a'`); got != "alpha" {
		t.Fatalf("a refused rename changed the job: %s", got)
	}
}

// TestAKeySpelledInAnotherCaseRefusesTheRename: the engine reads "JobUid";
// the rewrite would not, so the rename fails rather than leave half a graph.
func TestAKeySpelledInAnotherCaseRefusesTheRename(t *testing.T) {
	p := pool(t)
	job(t, p, "u-a", "alpha", "cronomicon", agency)
	wf(t, p, "u-flow", "flow", "cronomicon", agency, `[{"type":"job","name":"alpha","JobUid":"u-a"}]`)
	_, err := apply(t, p, rename.Request{Kind: "job", UID: "u-a", NewName: "fresh"})
	var bad *rename.GraphUnreadable
	if !errors.As(err, &bad) {
		t.Fatalf("err = %v, want GraphUnreadable", err)
	}
}

// TestRenamingAWorkflowRewritesItsParents: a parent's sub-workflow step says
// what it runs by name beside the pin; its own key stays.
func TestRenamingAWorkflowRewritesItsParents(t *testing.T) {
	p := pool(t)
	wf(t, p, "u-child", "child", "cronomicon", agency, `[]`)
	wf(t, p, "u-parent", "parent", "cronomicon", agency, `[{"type":"workflow","name":"child","workflow":"child","workflowUid":"u-child"}]`)
	rep, err := apply(t, p, rename.Request{Kind: "workflow", UID: "u-child", NewName: "kid"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Workflows) != 1 {
		t.Fatalf("report: %+v", rep)
	}
	steps, _ := workflow.ParseSteps(one(t, p, `SELECT steps FROM workflows WHERE uid = 'u-parent'`))
	if steps[0].Workflow != "kid" || steps[0].Name != "child" {
		t.Fatalf("parent: %+v", steps[0])
	}
}

// TestThePreviewNamesWhatItCannotRewriteAndWhatItCaptures.
func TestThePreviewNamesWhatItCannotRewriteAndWhatItCaptures(t *testing.T) {
	p := pool(t)
	job(t, p, "u-a", "alpha", "cronomicon", agency)
	wf(t, p, "u-git", "gitflow", "git", agency, `[{"type":"job","name":"alpha"}]`)
	wf(t, p, "u-wait", "waiting", "cronomicon", agency, `[{"type":"job","name":"fresh"}]`)
	wf(t, p, "u-elsewhere", "elsewhere", "cronomicon", other, `[{"type":"job","name":"fresh"}]`)
	wf(t, p, "u-gitnew", "gitnew", "git", agency, `[{"type":"job","name":"fresh"}]`)
	rep, err := apply(t, p, rename.Request{Kind: "job", UID: "u-a", NewName: "fresh"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.GitSteps) != 1 || rep.GitSteps[0].Path != "workflows/gitflow.yaml" {
		t.Errorf("Git steps: %+v", rep.GitSteps)
	}
	// The agency's app workflow with an unpinned step, and its Git workflow
	// (always by name); never another agency's.
	var captured []string
	for _, r := range rep.NameOnlySteps {
		captured = append(captured, r.UID)
	}
	if strings.Join(captured, ",") != "u-wait,u-gitnew" {
		t.Errorf("captured steps: %+v", rep.NameOnlySteps)
	}
	if names := one(t, p, `SELECT group_concat(name) FROM definition_former_names WHERE kind = 'job' AND uid = 'u-a'`); names != "alpha" {
		t.Errorf("former names: %v", names)
	}
}

// TestTakingAFormerNameIsSaid: a rename onto a name another definition had
// before says so (its trigger alias ends).
func TestTakingAFormerNameIsSaid(t *testing.T) {
	p := pool(t)
	job(t, p, "u-a", "alpha", "cronomicon", agency)
	job(t, p, "u-b", "beta", "cronomicon", agency)
	if _, err := apply(t, p, rename.Request{Kind: "job", UID: "u-a", NewName: "gamma"}); err != nil {
		t.Fatal(err)
	}
	rep, err := apply(t, p, rename.Request{Kind: "job", UID: "u-b", NewName: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.TakesFormerNameOf) != 1 || rep.TakesFormerNameOf[0].UID != "u-a" {
		t.Fatalf("takes the former name of: %+v", rep.TakesFormerNameOf)
	}
}

// The review of 2.7.1: a workflow that runs the job and is marked to move to
// its repository holds the rename (its handover file names the old name).
func TestApplyRefusesAWorkflowMarkedToMove(t *testing.T) {
	p := pool(t)
	job(t, p, "u-build", "build", "cronomicon", agency)
	wf(t, p, "w-flow", "flow", "cronomicon", agency, `[{"type":"job","name":"build","jobUid":"u-build"}]`)
	exec(t, p, `INSERT INTO definition_moves (kind, uid, direction, marked_by, marked_at) VALUES ('workflow', 'w-flow', 'handover', 'x', 't')`)
	var moving *rename.WorkflowMoving
	if _, err := apply(t, p, rename.Request{Kind: "job", UID: "u-build", NewName: "compile", Actor: "x"}); !errors.As(err, &moving) || moving.WorkflowUID != "w-flow" {
		t.Fatalf("a workflow marked to move: %v", err)
	}
	if got := one(t, p, `SELECT name FROM jobs WHERE uid = 'u-build'`); got != "build" {
		t.Errorf("the refused rename renamed the job: %q", got)
	}
	exec(t, p, `DELETE FROM definition_moves WHERE uid = 'w-flow'`)
	if _, err := apply(t, p, rename.Request{Kind: "job", UID: "u-build", NewName: "compile", Actor: "x"}); err != nil {
		t.Fatalf("once the mark is withdrawn: %v", err)
	}
}

// The same for a workflow's rename: a parent workflow marked to move that runs
// it as a sub-workflow holds it.
func TestApplyRefusesAParentWorkflowMarkedToMove(t *testing.T) {
	p := pool(t)
	wf(t, p, "w-child", "child", "cronomicon", agency, `[]`)
	wf(t, p, "w-parent", "parent", "cronomicon", agency, `[{"type":"workflow","name":"child","workflow":"child","workflowUid":"w-child"}]`)
	exec(t, p, `INSERT INTO definition_moves (kind, uid, direction, marked_by, marked_at) VALUES ('workflow', 'w-parent', 'handover', 'x', 't')`)
	var moving *rename.WorkflowMoving
	if _, err := apply(t, p, rename.Request{Kind: "workflow", UID: "w-child", NewName: "child-two", Actor: "x"}); !errors.As(err, &moving) || moving.WorkflowUID != "w-parent" {
		t.Fatalf("a parent marked to move: %v", err)
	}
}

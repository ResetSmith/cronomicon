package gitlab

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 2.6.0 DS-8: a Git-owned job can say what an app-owned one can. A job's env
// and its defaults for a workflow step that runs it (backoff_seconds,
// continue_on_error) had no key in a job's file; the composer took all three.

func ds8Job(name, extra string) string {
	return "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: " + name +
		"\nspec:\n  run_type: bash\n  command: echo hi\n" + extra
}

// Sync stores them where every fire and every workflow step reads them
// (jobs.env_json, backoff_seconds, continue_on_error: scheduler.go and
// workflow/engine.go read the job's row whatever its source), and takes them
// away again when the file stops saying them.
func TestDS8_SyncStoresAJobsEnvAndStepDefaults(t *testing.T) {
	svc, repo, remote := newSyncFixture(t)
	ctx := context.Background()
	gitCommitFile(t, repo, remote, "jobs/full.yaml", ds8Job("full",
		"  env:\n    REGION: eu-west-1\n    MODE: \"nightly\"\n  backoff_seconds: 30\n  continue_on_error: true\n"), "full")
	gitCommitFile(t, repo, remote, "jobs/plain.yaml", ds8Job("plain", ""), "plain")
	// Malformed: a reserved name, a negative backoff. The job still syncs.
	gitCommitFile(t, repo, remote, "jobs/bad.yaml", ds8Job("bad",
		"  env:\n    CRONOMICON_SECRET_X: spoofed\n    OK: fine\n  backoff_seconds: -5\n  continue_on_error: true\n"), "bad")
	// A step's spelling of the two keys: not read, and said.
	gitCommitFile(t, repo, remote, "jobs/camel.yaml", ds8Job("camel", "  backoffSeconds: 30\n  continueOnError: true\n"), "camel")
	r := svc.SyncBlocking(ctx, "manual")
	if r.Status == "failed" {
		t.Fatalf("sync: %s", r.ErrorMessage)
	}
	stored := func(name string) (env string, backoff int, cont bool) {
		t.Helper()
		if err := svc.db.QueryRow(`SELECT COALESCE(env_json, '(null)'), COALESCE(backoff_seconds, -1), COALESCE(continue_on_error, 0)
		                             FROM jobs WHERE source = 'git' AND name = ?`, name).Scan(&env, &backoff, &cont); err != nil {
			t.Fatalf("job %s: %v", name, err)
		}
		return
	}
	if env, backoff, cont := stored("full"); env != `{"MODE":"nightly","REGION":"eu-west-1"}` || backoff != 30 || !cont {
		t.Errorf("full stored env %s, backoff %d, continue %v", env, backoff, cont)
	}
	if env, backoff, cont := stored("plain"); env != "(null)" || backoff != 0 || cont {
		t.Errorf("a job that says none stored env %s, backoff %d, continue %v", env, backoff, cont)
	}
	// The whole env is refused, not the one name: a file is not half-read.
	if env, backoff, cont := stored("bad"); env != "(null)" || backoff != 0 || !cont {
		t.Errorf("a malformed job stored env %s, backoff %d, continue %v; want no env, no backoff, and the job synced", env, backoff, cont)
	}
	if env, backoff, cont := stored("camel"); env != "(null)" || backoff != 0 || cont {
		t.Errorf("a step's spelling was read on a job: env %s, backoff %d, continue %v", env, backoff, cont)
	}
	// Said where a repository's problems are shown, not only in the log.
	var all []string
	rows, err := svc.db.Query(`SELECT path || ': ' || message FROM git_sync_problems WHERE severity = 'warning'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		all = append(all, line)
	}
	rows.Close()
	warned := strings.Join(all, "\n")
	for _, want := range []string{"CRONOMICON_SECRET_X", "backoff_seconds must be", "write backoff_seconds", "write continue_on_error"} {
		if !strings.Contains(warned, want) {
			t.Errorf("the sync did not warn of %q:\n%s", want, warned)
		}
	}

	// The file stops saying them: they go.
	gitCommitFile(t, repo, remote, "jobs/full.yaml", ds8Job("full", ""), "full says nothing")
	if r := svc.SyncBlocking(ctx, "manual"); r.Status == "failed" {
		t.Fatalf("sync: %s", r.ErrorMessage)
	}
	if env, backoff, cont := stored("full"); env != "(null)" || backoff != 0 || cont {
		t.Errorf("after the keys were removed: env %s, backoff %d, continue %v", env, backoff, cont)
	}
}

// `cronomicon validate` makes the malformed values errors, so CI stops them
// before a merge, and the misspelt keys and an unknown step key warnings.
func TestDS8_ValidateHoldsAJobsNewKeys(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("inventory/hosts.ini", "# cronomicon:v1 owner=t\n[web]\nweb1 ansible_host=10.0.0.1\n")
	write("jobs/good.yaml", ds8Job("good", "  scope: hosts\n  env:\n    REGION: eu\n  backoff_seconds: 10\n  continue_on_error: true\n"))
	write("jobs/bad.yaml", ds8Job("bad", "  scope: hosts\n  env:\n    CRONOMICON_RUN_ID: x\n  backoff_seconds: -1\n"))
	write("jobs/camel.yaml", ds8Job("camel", "  scope: hosts\n  backoffSeconds: 30\n  continueOnError: false\n"))
	write("workflows/w.yaml", "apiVersion: cronomicon.io/v1\nkind: Workflow\nmetadata:\n  name: w\nspec:\n  steps:\n"+
		"    - type: job\n      name: good\n      backoff_seconds: 5\n      retries: 2\n"+
		"    - type: parallel\n      name: both\n      jobs:\n        - type: job\n          name: camel\n          job_source: git\n"+
		"    - type: branch\n      name: b\n      condition:\n        type: job_status\n        jobRef: good\n        opperator: eq\n      pass:\n        steps:\n          - type: job\n            name: bad\n            continueOnError: true\n")
	errs, warnings, err := ValidateRepoWith(dir, ValidateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	said := func(list []ValidationError) string {
		var out []string
		for _, e := range list {
			out = append(out, e.File+" "+e.Field+": "+e.Message)
		}
		return strings.Join(out, "\n")
	}
	gotErrs, gotWarnings := said(errs), said(warnings)
	for _, want := range []string{"jobs/bad.yaml spec.env: ", "CRONOMICON_RUN_ID", "jobs/bad.yaml spec.backoff_seconds: "} {
		if !strings.Contains(gotErrs, want) {
			t.Errorf("validate does not refuse %q:\n%s", want, gotErrs)
		}
	}
	if strings.Contains(gotErrs, "jobs/good.yaml") || strings.Contains(gotErrs, "jobs/camel.yaml") {
		t.Errorf("validate refuses a well-formed job:\n%s", gotErrs)
	}
	for _, want := range []string{
		"jobs/camel.yaml spec.backoffSeconds: ", "jobs/camel.yaml spec.continueOnError: ",
		"workflows/w.yaml spec.steps[0].backoff_seconds: backoff_seconds is not a key of a workflow step",
		"workflows/w.yaml spec.steps[1].jobs[0].job_source: ",
		"workflows/w.yaml spec.steps[2].condition.opperator: ",
	} {
		if !strings.Contains(gotWarnings, want) {
			t.Errorf("validate does not warn %q:\n%s", want, gotWarnings)
		}
	}
	// What a step may say is not warned about.
	for _, known := range []string{"steps[0].retries", "steps[2].pass", "continueOnError is not a key"} {
		if strings.Contains(gotWarnings, "spec."+known) || strings.Contains(gotWarnings, known+" is not a key") {
			t.Errorf("validate warns of a key a step may carry (%s):\n%s", known, gotWarnings)
		}
	}
}

// A file an assignment committed before 2.6.0 carries metadata.origin. Nothing
// writes the stamp any more (question 278: a download stamps nothing), and
// sync goes on accepting it: recognised by nobody, refused by nobody.
func TestSyncGoesOnAcceptingAnOriginStamp(t *testing.T) {
	svc, repo, remote := newSyncFixture(t)
	stamped := "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: handed-over\n  origin:\n    agency: ag-fin\n" +
		"    repository: https://git.example.com/fin.git\n    path: jobs/handed-over.yaml\n    commit: 0123456789abcdef0123456789abcdef01234567\n" +
		"spec:\n  run_type: bash\n  command: echo hi\n"
	gitCommitFile(t, repo, remote, "jobs/handed-over.yaml", stamped, "a file an assignment committed")
	gitCommitFile(t, repo, remote, "workflows/handed.yaml",
		"apiVersion: cronomicon.io/v1\nkind: Workflow\nmetadata:\n  name: handed\n  origin:\n    agency: ag-fin\nspec:\n  steps:\n    - type: job\n      name: handed-over\n", "and a workflow")
	if r := svc.SyncBlocking(context.Background(), "manual"); r.Status != "success" {
		t.Fatalf("the sync of a stamped file: %s %s %v", r.Status, r.ErrorMessage, r.Errors)
	}
	if n := grString(t, svc.db, `SELECT COUNT(*) FROM jobs WHERE source = 'git' AND name = 'handed-over'`); n != "1" {
		t.Errorf("the stamped job was not synced (%s)", n)
	}
	if n := grString(t, svc.db, `SELECT COUNT(*) FROM workflows WHERE source = 'git' AND name = 'handed'`); n != "1" {
		t.Errorf("the stamped workflow was not synced (%s)", n)
	}
	errs, _, err := ValidateRepoWith(remote, ValidateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range errs {
		if strings.Contains(e.File, "handed") {
			t.Errorf("validate refuses a stamped file: %+v", e)
		}
	}
}

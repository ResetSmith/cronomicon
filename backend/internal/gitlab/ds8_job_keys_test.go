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
	// Values of the wrong shape. Until 2.6.0 these keys were not keys, and a
	// file could say anything under them and sync: it still syncs (the
	// review of DS4: a typed field failed the file's decode and took the job
	// out of sync), with the key stored as none.
	wrong := map[string]string{
		"env-list":   "  env:\n    - REGION=eu\n",
		"env-nested": "  env:\n    A:\n      b: c\n",
		"backoff-w":  "  backoff_seconds: soon\n",
		"backoff-f":  "  backoff_seconds: 1.5\n",
		"continue-w": "  continue_on_error: maybe\n",
		"camel-w":    "  backoffSeconds: soon\n  continueOnError: maybe\n",
	}
	for name, extra := range wrong {
		gitCommitFile(t, repo, remote, "jobs/"+name+".yaml", ds8Job(name, extra+"  timeout_seconds: 30\n"), name)
	}
	// Anchors and a merge, as a file may say a schedule's env: read as YAML
	// means them (the hand-typed read of the review's fix did not resolve
	// them at first, and stored none).
	gitCommitFile(t, repo, remote, "jobs/anchored.yaml",
		"apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: anchored\ncommon: &common\n  REGION: eu\n  TIER: \"1\"\nwait: &wait 15\n"+
			"spec:\n  run_type: bash\n  command: echo hi\n  env:\n    <<: *common\n    TIER: \"2\"\n    MODE: nightly\n  backoff_seconds: *wait\n", "anchored")
	gitCommitFile(t, repo, remote, "jobs/aliased.yaml",
		"apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: aliased\ncommon: &common\n  REGION: eu\n"+
			"spec:\n  run_type: bash\n  command: echo hi\n  env: *common\n", "aliased")
	// Plain values that are not text are stored as written.
	gitCommitFile(t, repo, remote, "jobs/typed.yaml", ds8Job("typed", "  env:\n    PORT: 8080\n    ON: true\n    EMPTY:\n"), "typed")
	r := svc.SyncBlocking(ctx, "manual")
	if r.Status != "success" {
		t.Fatalf("sync: %s %s %v", r.Status, r.ErrorMessage, r.Errors)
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
	for name := range wrong {
		if env, backoff, cont := stored(name); env != "(null)" || backoff != 0 || cont {
			t.Errorf("%s: a value of the wrong shape stored env %s, backoff %d, continue %v; want none, and the job synced", name, env, backoff, cont)
		}
		if n := grString(t, svc.db, `SELECT COALESCE(timeout_seconds, 0) FROM jobs WHERE source = 'git' AND name = ?`, name); n != "30" {
			t.Errorf("%s: the rest of the file was not read (timeout_seconds %s)", name, n)
		}
	}
	if env, backoff, _ := stored("anchored"); env != `{"MODE":"nightly","REGION":"eu","TIER":"2"}` || backoff != 15 {
		t.Errorf("a merged env and an aliased backoff stored %s, %d", env, backoff)
	}
	if env, _, _ := stored("aliased"); env != `{"REGION":"eu"}` {
		t.Errorf("an aliased env stored %s", env)
	}
	if env, _, _ := stored("typed"); env != `{"EMPTY":"","ON":"true","PORT":"8080"}` {
		t.Errorf("plain values that are not text stored %s", env)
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
	for _, want := range []string{"CRONOMICON_SECRET_X", "backoff_seconds must be ≥ 0", "write backoff_seconds", "write continue_on_error",
		"env must be a mapping", "must be a plain value", "must be a whole number", "must be true or false"} {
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
	write("jobs/env-list.yaml", ds8Job("env-list", "  scope: hosts\n  env:\n    - REGION=eu\n"))
	write("jobs/backoff-w.yaml", ds8Job("backoff-w", "  scope: hosts\n  backoff_seconds: soon\n"))
	write("jobs/continue-w.yaml", ds8Job("continue-w", "  scope: hosts\n  continue_on_error: maybe\n"))
	// A typed key of the wrong shape, which sync refuses the file on.
	write("jobs/retries-w.yaml", ds8Job("retries-w", "  scope: hosts\n  retries: many\n"))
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
	for _, want := range []string{"jobs/bad.yaml spec.env: ", "CRONOMICON_RUN_ID", "jobs/bad.yaml spec.backoff_seconds: ",
		"jobs/env-list.yaml spec.env: env must be a mapping", "jobs/backoff-w.yaml spec.backoff_seconds: ", "jobs/continue-w.yaml spec.continue_on_error: ",
		"jobs/retries-w.yaml : the file does not read as a Job"} {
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

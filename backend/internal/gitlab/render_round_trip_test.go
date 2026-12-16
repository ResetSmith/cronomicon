package gitlab

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// 2.6.1 HO-6, the standing round-trip test of the renderer.
//
// A file is synced into a database; its row is made a definition built in the
// app (what a return does, and the state a handover starts from); the renderer
// writes that row as a file; the file is synced into a SECOND, empty
// database; and the two rows are compared column by column. So
// render(row) is a file whose sync is the row, for every column a file
// decides.
//
// Two guards keep it complete when a column or a key is added:
//
//   - every column of each table is either compared or on a short list of
//     columns a file does not decide, each with its reason
//     (TestEveryWriteRouteIsClassified's pattern): a new column fails here
//     until it is put on one or the other;
//   - every compared column is exercised: some fixture row holds a value in it
//     that is not the column's empty value. A compared column nothing fills
//     proves nothing, and that is how a renderer goes on ignoring a key.
//
// With api.TestDS8_AFileCanSayWhatTheEditorCan (a compose field has a YAML
// key) and api.TestHO1_ARenderedJobSaysWhatWasComposed (a row the composer
// wrote renders as what was composed) it is what holds the renderer to the
// editors.

const (
	rtScripts = "scripts/play.yaml"
	rtPlay    = "apiVersion: cronomicon.io/v1\nkind: Script\nmetadata:\n  name: play\nspec:\n  run_type: ansible\n  command: site.yml\n"
)

// rtFiles is a repository that says everything a file can say.
func rtFiles() map[string]string {
	head := func(kind, name string) string {
		return "apiVersion: cronomicon.io/v1\nkind: " + kind + "\nmetadata:\n  name: " + name + "\nspec:\n"
	}
	return map[string]string{
		rtScripts: rtPlay,
		"schedules/nightly.yaml": head("Schedule", "nightly") +
			"  description: Every night.\n  cron: \"0 2 * * *\"\n  startAt: \"2027-01-01T00:00:00Z\"\n  endAt: \"2027-12-31T00:00:00Z\"\n" +
			"  env:\n    MODE: nightly\n    PORT: \"8080\"\n  skipCalendars:\n    - holidays\n",
		"schedules/weekly.yaml": head("Schedule", "weekly") +
			"  interval: 7d\n  startAt: \"2027-01-04T02:00:00Z\"\n  onlyCalendars:\n    - month-end\n",
		"schedules/cutover.yaml": head("Schedule", "cutover") + "  startAt: \"2027-03-01T06:00:00Z\"\n",
		"jobs/up.yaml":           head("Job", "up") + "  scope: " + fixtureScope + "\n  script_ref: play\n",
		"jobs/full.yaml": head("Job", "full") +
			"  description: |-\n    Loads the nightly feed.\n    Second line: with a colon, and a # that is not a comment.\n" +
			"  scope: " + fixtureScope + "\n  target_host: h1\n  script_ref: play\n  enabled: false\n" +
			"  timeout_seconds: 600\n  retries: 2\n  requestable: true\n  concurrency_policy: Queue\n  concurrency_key: feed\n" +
			"  env:\n    REGION: eu-west-1\n    PORT: \"8080\"\n    EMPTY: \"\"\n    FLAG: \"true\"\n    NOTHING: \"null\"\n    TILDE: \"~\"\n" +
			"  backoff_seconds: 30\n  continue_on_error: true\n" +
			"  prompts:\n    - name: TICKET\n      label: Change ticket\n      required: true\n      default: none\n      options:\n        - a\n        - b\n" +
			"  prompt_enforcement: block\n  requires:\n    - collection:community.general\n  env_passthrough:\n    - HTTP_PROXY\n" +
			"  ssh_user: deploy\n  ssh_credential: deploy-key\n  become_password_secret: BECOME\n" +
			"  vault_passwords:\n    - id: prod\n      secret: VP_PROD\n    - id: dev\n      secret: VP_DEV\n" +
			"  warn_after_seconds: 300\n  must_finish_by: \"06:00\"\n  watch:\n    - path: /drop/*.csv\n      stable_seconds: 20\n" +
			"  forbidCalendars:\n    - holidays\n  allowCalendars:\n    - month-end\n" +
			"  schedules:\n    - name: own-nightly\n      cron: \"30 1 * * *\"\n      env:\n        MODE: own\n      startAt: \"2027-01-01T00:00:00Z\"\n" +
			"      endAt: \"2027-06-01T00:00:00Z\"\n      skipCalendars:\n        - holidays\n" +
			"    - name: own-weekly\n      interval: 36h\n      startAt: \"2027-01-04T02:00:00Z\"\n      onlyCalendars:\n        - month-end\n" +
			"  scheduleRefs:\n    - nightly\n    - weekly\n    - cutover\n" +
			"  reactions:\n    - name: after-up\n      onKind: job\n      onName: up\n      onOutcome: success\n      delaySeconds: 5\n" +
			"      minIntervalSeconds: 60\n      enabled: false\n" +
			"    - name: after-sub\n      onKind: workflow\n      onName: sub\n      onOutcome: any\n      includeWorkflowChildren: true\n" +
			// A definition the app builds and no file holds (rtInApp): a
			// rendered file states no source, and the sync resolves it to the
			// app's (2.6.1 HO4, question 287).
			"    - name: after-app\n      onKind: job\n      onName: " + rtInApp + "\n      onSource: cronomicon\n      onOutcome: success\n",
		// A job from before a job was built on a script: its own body, and
		// the one-entry form of the Vault password.
		"jobs/inline.yaml": head("Job", "inline") +
			"  scope: " + fixtureScope + "\n  run_type: ansible\n  script: |\n    - hosts: all\n      tasks: []\n  vault_password_secret: VP_ONE\n",
		"jobs/byfile.yaml": head("Job", "byfile") +
			"  scope: " + fixtureScope + "\n  run_type: bash\n  scriptPath: scripts/body.sh\n" +
			// 2.6.3: inventory groups in place of one target_host.
			"  target_groups:\n    - webservers\n    - dbservers\n",
		"jobs/oneline.yaml": head("Job", "oneline") + "  scope: " + rtSecondScope + "\n  run_type: bash\n  command: echo hi\n",
		"scripts/body.sh":   "#!/bin/sh\necho body\n",
		// A script that is a project directory: its job's row carries the
		// directory, copied from the script.
		"scripts/site.yaml":     head("Script", "site") + "  run_type: ansible\n  project_root: scripts/site\n  entry: scripts/site/site.yml\n",
		"scripts/site/site.yml": "- hosts: all\n  tasks: []\n",
		"jobs/project.yaml":     head("Job", "project") + "  scope: " + fixtureScope + "\n  script_ref: site\n",
		"workflows/sub.yaml": head("Workflow", "sub") +
			"  steps:\n    - type: job\n      name: up\n",
		"workflows/chain.yaml": head("Workflow", "chain") +
			"  description: The nightly chain.\n  enabled: false\n  forbidCalendars:\n    - holidays\n  allowCalendars:\n    - month-end\n" +
			"  schedules:\n    - name: wf-nightly\n      cron: \"0 3 * * *\"\n      skipCalendars:\n        - holidays\n" +
			"  scheduleRefs:\n    - nightly\n" +
			"  reactions:\n    - name: after-full\n      onKind: job\n      onName: full\n      onOutcome: failure\n" +
			"  steps:\n    - type: job\n      name: up\n      id: n1\n      label: First\n      retries: 3\n      backoffSeconds: 10\n      continueOnError: true\n" +
			"    - type: parallel\n      id: n2\n      jobs:\n        - type: job\n          name: full\n          inputs:\n            TICKET:\n              fromStep: n1\n              fromOutput: ticket\n" +
			"        - type: sequence\n          steps:\n            - type: job\n              name: inline\n" +
			"    - type: branch\n      id: n3\n      name: decide\n      pass:\n        steps:\n          - type: workflow\n            workflow: sub\n          - type: job\n            name: oneline\n" +
			"      fail:\n        steps:\n          - type: job\n            name: byfile\n",
	}
}

// rtInApp is a job the agency builds in the app in every database rtSync
// makes, which no file holds and nothing renders: what a file's reaction
// watches when it watches a definition built in the app.
const rtInApp = "in-app"

// rtSecondScope is a second scope of the fixture's agency, so that a job's
// scope is a column the fixture says two things in.
const rtSecondScope = "second-scope"

// rtSync makes a repository of the files and syncs it into its own database.
func rtSync(t *testing.T, files map[string]string) *Service {
	t.Helper()
	svc, repo, remote := newSyncFixture(t)
	grAgencyScope(t, svc.db, fixtureAgency, rtSecondScope)
	for _, cal := range []string{"holidays", "month-end"} {
		if _, err := svc.db.Exec(`INSERT INTO calendars (source, name, global, record_suppressed, created_at, owner_agency)
		                          VALUES ('cronomicon', ?, 0, 0, 't', ?)`, cal, fixtureAgency); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.db.Exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, created_at, owner_agency)
	                          VALUES ('u-in-app', ?, 'cronomicon', 'bash', 'true', ?, 1, 't', ?)`, rtInApp, fixtureScope, fixtureAgency); err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		gitCommitFile(t, repo, remote, p, files[p], p)
	}
	if r := svc.SyncBlocking(context.Background(), "manual"); r.Status != "success" {
		t.Fatalf("sync = %s (%s) %v", r.Status, r.ErrorMessage, r.Errors)
	}
	return svc
}

// notAFilesToDecide are the columns a file does not decide, each with why.
var notAFilesToDecide = map[string]map[string]string{
	"jobs": {
		"uid":              "identity, minted at first sight",
		"source":           "whose it is, not what it says",
		"source_path":      "where the file is",
		"synced_at":        "when it was synced",
		"repo_id":          "the repository",
		"owner_agency":     "the repository's agency",
		"script_uid":       "the script's identity in this database",
		"content_hash":     "the script's body, compared through script_ref",
		"tags":             "operator-owned, kept in the app (sync never reads a file's)",
		"created_by":       "the app's stamps",
		"created_at":       "the app's stamps",
		"last_modified_by": "the app's stamps",
		"last_modified_at": "the app's stamps",
		"deleted_at":       "the recycle bin",
		"deleted_by":       "the recycle bin",
		"executor":         "retired (2.3.0): a file's is ignored with a warning, and the renderer writes none",
	},
	"workflows": {
		"uid": "identity", "source": "whose it is", "source_path": "where the file is", "synced_at": "when",
		"repo_id": "the repository", "owner_agency": "the repository's agency",
		"tags": "operator-owned", "layout_json": "the canvas positions; a Git workflow is laid out automatically",
		"created_by": "the app's stamps", "created_at": "the app's stamps",
		"last_modified_by": "the app's stamps", "last_modified_at": "the app's stamps",
		"deleted_at": "the recycle bin", "deleted_by": "the recycle bin",
	},
	"schedules": {
		"uid": "identity", "source": "whose it is", "source_path": "where the file is", "synced_at": "when",
		"repo_id": "the repository", "owner_agency": "the repository's agency", "tags": "operator-owned",
		"created_by": "the app's stamps", "created_at": "the app's stamps",
		"last_modified_by": "the app's stamps", "last_modified_at": "the app's stamps",
		"deleted_at": "the recycle bin", "deleted_by": "the recycle bin",
	},
	"definition_schedules": {
		"owner_uid": "identity", "schedule_uid": "the schedule's identity in this database",
		"owner_source": "whose the owner is",
	},
	"reactions": {
		"owner_uid": "identity", "on_uid": "the upstream's identity in this database",
		"owner_source": "whose the owner is",
		// What on_source resolved to is compared; whether the file wrote it
		// is the file's wording, and a rendered file writes no source.
		"on_source_stated": "whether the file states the source: a rendered file states none (2.6.1 HO4)",
		"watch_from":       "when the reaction began watching: the database's record, never the file's (2.6.1)",
	},
}

// rtRows reads a table's rows as column → text, keyed by the row's name (and
// its owner's, for what hangs off a definition).
func rtRows(t *testing.T, pool *sql.DB, table, key string) (cols []string, rows map[string]map[string]string) {
	t.Helper()
	info, err := pool.Query(`SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		t.Fatal(err)
	}
	for info.Next() {
		var c string
		if err := info.Scan(&c); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, c)
	}
	info.Close()
	sel := make([]string, len(cols))
	for i, c := range cols {
		sel[i] = `COALESCE(CAST("` + c + `" AS TEXT), '')`
	}
	res, err := pool.Query(`SELECT ` + key + `, ` + strings.Join(sel, ", ") + ` FROM ` + table)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	rows = map[string]map[string]string{}
	for res.Next() {
		var k string
		vals := make([]string, len(cols))
		dest := []any{&k}
		for i := range vals {
			dest = append(dest, &vals[i])
		}
		if err := res.Scan(dest...); err != nil {
			t.Fatal(err)
		}
		row := map[string]string{}
		for i, c := range cols {
			row[c] = vals[i]
		}
		rows[k] = row
	}
	return cols, rows
}

// exercisedBy reports whether the fixture rows say anything in a column: they
// hold at least two different values in it. One value everywhere, even a
// non-empty one, proves only that the column is constant in the fixture: the
// review of HO1 found reactions.on_source passing that way while no fixture
// reaction watched a definition built in the app. A column that is the same
// for every definition a file can make is excused in constantForFiles, with
// the reason.
func exercisedBy(values map[string]bool) bool { return len(values) > 1 }

// constantForFiles are compared columns that every row synced from a file
// holds the same value in, whatever the file says. None since 2.6.1's HO4:
// reactions.on_source was the one, until an omitted onSource came to mean the
// agency's definition of the name whichever owns it (question 287), and the
// fixture's reaction to a job built in the app (rtInApp) exercises it.
var constantForFiles = map[string]string{}

func TestHO6_ARenderedFileSyncsToTheRowItWasRenderedFrom(t *testing.T) {
	ctx := context.Background()
	first := rtSync(t, rtFiles())

	tables := []struct{ name, key string }{
		{"jobs", "name"},
		{"workflows", "name"},
		{"schedules", "name"},
		{"definition_schedules", "owner_kind || '/' || owner_name || '/' || name"},
		{"reactions", "owner_kind || '/' || owner_name || '/' || name"},
	}
	want := map[string]map[string]map[string]string{}
	cols := map[string][]string{}
	for _, tb := range tables {
		cols[tb.name], want[tb.name] = rtRows(t, first.db, tb.name, tb.key)
	}

	// Every definition becomes one built in the app, as a return would leave
	// it; and a workflow's steps are pinned by identity, with the source the
	// editor writes beside each, as a save in the app leaves them.
	for _, q := range []string{
		`UPDATE jobs SET source = 'cronomicon', repo_id = NULL, source_path = NULL, synced_at = NULL WHERE source = 'git' AND name <> 'keep'`,
		`UPDATE workflows SET source = 'cronomicon', repo_id = NULL, source_path = NULL, synced_at = NULL`,
		`UPDATE schedules SET source = 'cronomicon', repo_id = NULL, source_path = NULL, synced_at = NULL`,
		`UPDATE definition_schedules SET owner_source = 'cronomicon'`,
		`UPDATE reactions SET owner_source = 'cronomicon'`,
	} {
		if _, err := first.db.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	pinSteps(t, first.db)

	// The scripts are code and stay as the repository's files.
	rendered := map[string]string{}
	for p, content := range rtFiles() {
		if strings.HasPrefix(p, "scripts/") {
			rendered[p] = content
		}
	}
	for _, kind := range []struct {
		table, dir string
		render     func(context.Context, RenderQuerier, string) (*Rendered, error)
	}{
		{"jobs", "jobs/", RenderJob}, {"workflows", "workflows/", RenderWorkflow}, {"schedules", "schedules/", RenderSchedule},
	} {
		rows, err := first.db.Query(`SELECT uid, name FROM ` + kind.table + ` WHERE source = 'cronomicon' AND uid <> 'u-in-app'`)
		if err != nil {
			t.Fatal(err)
		}
		var uids, names []string
		for rows.Next() {
			var uid, name string
			if err := rows.Scan(&uid, &name); err != nil {
				t.Fatal(err)
			}
			uids, names = append(uids, uid), append(names, name)
		}
		rows.Close()
		for i, uid := range uids {
			r, err := kind.render(ctx, first.db, uid)
			if err != nil {
				t.Fatalf("render the %s %s: %v", kind.table, names[i], err)
			}
			for _, word := range []string{"jobUid", "workflowUid", "jobSource", "onSource"} {
				if strings.Contains(string(r.Content), word) {
					t.Errorf("the rendered %s %s states %s:\n%s", kind.table, names[i], word, r.Content)
				}
			}
			rendered[kind.dir+names[i]+".yaml"] = string(r.Content)
		}
	}

	second := rtSync(t, rendered)
	seen := map[string]map[string]map[string]bool{} // table → column → the values the fixture rows hold
	for _, tb := range tables {
		gotCols, got := rtRows(t, second.db, tb.name, tb.key)
		if !reflect.DeepEqual(gotCols, cols[tb.name]) {
			t.Fatalf("%s: the two databases' columns differ", tb.name)
		}
		seen[tb.name] = map[string]map[string]bool{}
		for key, w := range want[tb.name] {
			if key == "keep" || strings.HasPrefix(key, "job/keep/") || key == rtInApp { // the fixture's own jobs
				continue
			}
			g, ok := got[key]
			if !ok {
				t.Errorf("%s %s: synced from the first files, and not from the rendered ones", tb.name, key)
				continue
			}
			for _, c := range cols[tb.name] {
				if _, skip := notAFilesToDecide[tb.name][c]; skip {
					continue
				}
				wv, gv := w[c], g[c]
				if tb.name == "workflows" && c == "steps" {
					wv, gv = canonicalJSON(t, wv), canonicalJSON(t, gv)
				}
				if wv != gv {
					t.Errorf("%s %s, column %s:\n  from the first file:    %q\n  from the rendered file: %q", tb.name, key, c, wv, gv)
				}
				if seen[tb.name][c] == nil {
					seen[tb.name][c] = map[string]bool{}
				}
				seen[tb.name][c][w[c]] = true
			}
		}
		for key := range got {
			if _, ok := want[tb.name][key]; !ok {
				t.Errorf("%s %s: synced from the rendered files, and not from the first", tb.name, key)
			}
		}
	}

	for _, tb := range tables {
		for _, c := range cols[tb.name] {
			if _, skip := notAFilesToDecide[tb.name][c]; skip {
				continue
			}
			if _, constant := constantForFiles[tb.name+"."+c]; !constant && !exercisedBy(seen[tb.name][c]) {
				t.Errorf("%s.%s is compared and no fixture row fills it: say it in rtFiles (and in the renderer), "+
					"or put it in notAFilesToDecide with the reason a file does not decide it", tb.name, c)
			}
		}
		for c := range notAFilesToDecide[tb.name] {
			found := false
			for _, have := range cols[tb.name] {
				found = found || have == c
			}
			if !found {
				t.Errorf("notAFilesToDecide names %s.%s, which is not a column", tb.name, c)
			}
		}
	}
}

// pinSteps gives every job step and sub-workflow step of the stored
// workflows its identity and, on a job step, the source the editor writes
// (views/WorkflowEditor.tsx), as a save in the app does (workflow.PinJobSteps).
func pinSteps(t *testing.T, pool *sql.DB) {
	t.Helper()
	uidOf := func(table, name string) string {
		var uid string
		if err := pool.QueryRow(`SELECT uid FROM `+table+` WHERE name = ?`, name).Scan(&uid); err != nil {
			t.Fatalf("the %s %s: %v", table, name, err)
		}
		return uid
	}
	var walk func(steps []any)
	walk = func(steps []any) {
		for _, raw := range steps {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			switch m["type"] {
			case "job":
				if name, _ := m["name"].(string); name != "" {
					m["jobUid"], m["jobSource"] = uidOf("jobs", name), "cronomicon"
				}
			case "workflow":
				if name, _ := m["workflow"].(string); name != "" {
					m["workflowUid"] = uidOf("workflows", name)
				}
			}
			for _, k := range []string{"jobs", "steps"} {
				if nested, ok := m[k].([]any); ok {
					walk(nested)
				}
			}
			for _, k := range []string{"pass", "fail"} {
				if arm, ok := m[k].(map[string]any); ok {
					if nested, ok := arm["steps"].([]any); ok {
						walk(nested)
					}
				}
			}
		}
	}
	rows, err := pool.Query(`SELECT uid, steps FROM workflows`)
	if err != nil {
		t.Fatal(err)
	}
	type wf struct{ uid, steps string }
	var all []wf
	for rows.Next() {
		var w wf
		if err := rows.Scan(&w.uid, &w.steps); err != nil {
			t.Fatal(err)
		}
		all = append(all, w)
	}
	rows.Close()
	for _, w := range all {
		var steps []any
		if err := json.Unmarshal([]byte(w.steps), &steps); err != nil {
			t.Fatal(err)
		}
		walk(steps)
		out, _ := json.Marshal(steps)
		if !strings.Contains(string(out), "jobUid") {
			t.Fatalf("the workflow's steps were not pinned: %s", out)
		}
		if _, err := pool.Exec(`UPDATE workflows SET steps = ? WHERE uid = ?`, string(out), w.uid); err != nil {
			t.Fatal(err)
		}
	}
}

func canonicalJSON(t *testing.T, raw string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, raw)
	}
	out, _ := json.Marshal(v)
	return string(out)
}

// A step is written with the name its job has now, and refused when that name
// would not find the same job from a file.
func TestHO6_AStepIsWrittenByTheNameOfTheJobItIsPinnedTo(t *testing.T) {
	ctx := context.Background()
	svc := rtSync(t, rtFiles())
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := svc.db.Exec(q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	exec(`UPDATE jobs SET source = 'cronomicon', repo_id = NULL, source_path = NULL, synced_at = NULL WHERE name <> 'keep'`)
	exec(`UPDATE workflows SET source = 'cronomicon', repo_id = NULL, source_path = NULL, synced_at = NULL`)
	var upUID, subUID string
	if err := svc.db.QueryRow(`SELECT uid FROM jobs WHERE name = 'up'`).Scan(&upUID); err != nil {
		t.Fatal(err)
	}
	if err := svc.db.QueryRow(`SELECT uid FROM workflows WHERE name = 'sub'`).Scan(&subUID); err != nil {
		t.Fatal(err)
	}
	set := func(steps string) {
		exec(`UPDATE workflows SET steps = ? WHERE name = 'sub'`, steps)
	}

	// The stored name is a stale copy: the pin is what the step means.
	set(fmt.Sprintf(`[{"type":"job","name":"an-old-name","jobUid":%q,"jobSource":"cronomicon","retries":3}]`, upUID))
	r, err := RenderWorkflow(ctx, svc.db, subUID)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(r.Content); !strings.Contains(got, "name: up\n") || strings.Contains(got, "an-old-name") || !strings.Contains(got, "retries: 3\n") {
		t.Errorf("the step is not written by its job's name, or its number is not a whole one:\n%s", got)
	}

	// A job of another agency: a file's step would look in the workflow's own.
	exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-other', 'Other', 't')`)
	exec(`UPDATE jobs SET owner_agency = 'ag-other' WHERE name = 'up'`)
	if _, err := RenderWorkflow(ctx, svc.db, subUID); err == nil || !strings.Contains(err.Error(), "another agency") {
		t.Errorf("a step pinned to another agency's job renders: %v", err)
	}
	exec(`UPDATE jobs SET owner_agency = ? WHERE name = 'up'`, fixtureAgency)

	// A job that is gone, or in the recycle bin.
	exec(`UPDATE jobs SET deleted_at = 't' WHERE name = 'up'`)
	var re *RenderError
	if _, err := RenderWorkflow(ctx, svc.db, subUID); err == nil || !asRenderError(err, &re) || !strings.Contains(re.Message, "no longer exists") {
		t.Errorf("a step pinned to a binned job renders: %v", err)
	}

	// A definition managed in Git is not the renderer's.
	exec(`UPDATE workflows SET source = 'git' WHERE name = 'sub'`)
	if _, err := RenderWorkflow(ctx, svc.db, subUID); err == nil || !strings.Contains(err.Error(), "managed in Git") {
		t.Errorf("a Git workflow renders: %v", err)
	}
}

func asRenderError(err error, into **RenderError) bool {
	re, ok := err.(*RenderError)
	if ok {
		*into = re
	}
	return ok
}

package api_test

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/ResetSmith/cronomicon/internal/gitlab"
)

// 2.6.1 HO-6: a definition the COMPOSER wrote renders as what was composed.
//
// gitlab.TestHO6_ARenderedFileSyncsToTheRowItWasRenderedFrom holds the
// renderer to sync, on rows sync wrote. The rows a handover starts from are
// the editors', which store some things another way (NULL where sync stores
// an empty string, the one-entry Vault password as a list of one). This makes
// a job, a schedule and a workflow through the real routes, renders each from
// its row, and reads the file back against what was sent.
func TestHO1_ARenderedJobSaysWhatWasComposed(t *testing.T) {
	h, pool := becomeGateServer(t)
	ctx := context.Background()
	for _, name := range []string{"holidays", "month-end"} {
		if _, err := pool.Exec(`INSERT INTO calendars (source, name, global, record_suppressed, created_at, owner_agency)
		                        VALUES ('cronomicon', ?, 0, 0, 't', 'ag:prod')`, name); err != nil {
			t.Fatal(err)
		}
	}
	post := func(path, body string) {
		t.Helper()
		if rec := reqAs(t, h, http.MethodPost, path, "sec-admins", body); rec.Code != http.StatusCreated {
			t.Fatalf("POST %s = %d (%s)", path, rec.Code, rec.Body.String())
		}
	}
	uidOf := func(table, name string) string {
		t.Helper()
		var uid string
		if err := pool.QueryRow(`SELECT uid FROM `+table+` WHERE source = 'cronomicon' AND name = ?`, name).Scan(&uid); err != nil {
			t.Fatalf("the %s %s: %v", table, name, err)
		}
		return uid
	}

	// A schedule of each mode.
	post("/api/v1/schedule-defs", `{"name":"nightly","ownerAgency":"ag:prod","cron":"0 2 * * *","description":"Every night.","env":{"MODE":"nightly","PORT":"8080"},
	      "startAt":"2027-01-01T00:00:00Z","endAt":"2027-12-31T00:00:00Z","skipCalendars":["holidays"]}`)
	post("/api/v1/schedule-defs", `{"name":"weekly","ownerAgency":"ag:prod","cron":"","interval":"7d","startAt":"2027-01-04T02:00:00Z","onlyCalendars":["month-end"]}`)
	post("/api/v1/schedule-defs", `{"name":"cutover","ownerAgency":"ag:prod","cron":"","startAt":"2027-03-01T06:00:00Z"}`)

	// The upstream of the reaction, then a job that says everything the
	// composer takes.
	post("/api/v1/jobs", `{"name":"up","scriptRef":"play","scope":"prod"}`)
	post("/api/v1/jobs", `{"name":"full","scriptRef":"play","scope":"prod",
	  "description":"Loads the nightly feed.\nSecond line: with a colon.",
	  "enabled":false,"timeoutSeconds":600,"retries":2,"backoffSeconds":30,"continueOnError":true,"requestable":true,
	  "concurrencyPolicy":"Queue","concurrencyKey":"feed",
	  "env":{"REGION":"eu-west-1","PORT":"8080","EMPTY":"","FLAG":"true","NOTHING":"null"},
	  "prompts":[{"name":"TICKET","label":"Change ticket","required":true,"default":"none","options":["a","b"]}],
	  "promptEnforcement":"block","requires":["collection:community.general"],"envPassthrough":["HTTP_PROXY"],
	  "sshUser":"deploy","becomePasswordSecret":"BECOME_PASSWORD","vaultPasswordSecret":"BECOME_PASSWORD",
	  "warnAfterSeconds":300,"mustFinishBy":"06:00","watch":[{"path":"/drop/*.csv","stableSeconds":20}],
	  "forbidCalendars":["holidays"],"allowCalendars":["month-end"],
	  "schedules":[{"name":"own-nightly","cron":"30 1 * * *","env":{"MODE":"own"},"startAt":"2027-01-01T00:00:00Z","skipCalendars":["holidays"]},
	               {"name":"own-weekly","cron":"","interval":"36h","startAt":"2027-01-04T02:00:00Z","onlyCalendars":["month-end"]}],
	  "scheduleRefs":["nightly","weekly","cutover"]}`)
	if rec := reqAs(t, h, http.MethodPut, "/api/v1/reactions/job/full", "sec-admins",
		`{"reactions":[{"name":"after-up","onKind":"job","onName":"up","onSource":"cronomicon","onOutcome":"success",
		                "delaySeconds":5,"minIntervalSeconds":60,"enabled":false}]}`); rec.Code != http.StatusOK {
		t.Fatalf("the job's reactions = %d (%s)", rec.Code, rec.Body.String())
	}

	r, err := gitlab.RenderJob(ctx, pool, uidOf("jobs", "full"))
	if err != nil {
		t.Fatal(err)
	}
	var job struct {
		APIVersion string `yaml:"apiVersion"`
		Kind       string
		Metadata   struct{ Name string }
		Spec       map[string]any
	}
	if err := yaml.Unmarshal(r.Content, &job); err != nil {
		t.Fatalf("%v\n%s", err, r.Content)
	}
	if job.APIVersion != "cronomicon.io/v1" || job.Kind != "Job" || job.Metadata.Name != "full" {
		t.Errorf("the document's head: %+v", job)
	}
	want := map[string]any{
		"description": "Loads the nightly feed.\nSecond line: with a colon.",
		"scope":       "prod", "script_ref": "play", "enabled": false,
		"timeout_seconds": 600, "retries": 2, "backoff_seconds": 30, "continue_on_error": true, "requestable": true,
		"concurrency_policy": "Queue", "concurrency_key": "feed",
		"env": map[string]any{"REGION": "eu-west-1", "PORT": "8080", "EMPTY": "", "FLAG": "true", "NOTHING": "null"},
		"prompts": []any{map[string]any{"name": "TICKET", "label": "Change ticket", "required": true, "default": "none",
			"options": []any{"a", "b"}}},
		"prompt_enforcement": "block", "requires": []any{"collection:community.general"}, "env_passthrough": []any{"HTTP_PROXY"},
		"ssh_user": "deploy", "become_password_secret": "BECOME_PASSWORD", "vault_password_secret": "BECOME_PASSWORD",
		"warn_after_seconds": 300, "must_finish_by": "06:00",
		"watch":           []any{map[string]any{"path": "/drop/*.csv", "stable_seconds": 20}},
		"forbidCalendars": []any{"holidays"}, "allowCalendars": []any{"month-end"},
		"schedules": []any{
			map[string]any{"name": "own-nightly", "cron": "30 1 * * *", "env": map[string]any{"MODE": "own"},
				"startAt": "2027-01-01T00:00:00Z", "skipCalendars": []any{"holidays"}},
			map[string]any{"name": "own-weekly", "cron": "", "interval": "36h", "startAt": "2027-01-04T02:00:00Z",
				"onlyCalendars": []any{"month-end"}},
		},
		"scheduleRefs": []any{"nightly", "weekly", "cutover"},
		"reactions": []any{map[string]any{"name": "after-up", "onKind": "job", "onName": "up", "onOutcome": "success",
			"delaySeconds": 5, "minIntervalSeconds": 60, "enabled": false}},
	}
	for k, w := range want {
		if got, ok := job.Spec[k]; !ok {
			t.Errorf("the rendered job does not say %s (composed as %v)", k, w)
		} else if !reflect.DeepEqual(got, w) {
			t.Errorf("the rendered job's %s = %#v, composed as %#v", k, got, w)
		}
	}
	for k, got := range job.Spec {
		if _, ok := want[k]; !ok {
			t.Errorf("the rendered job says %s: %v, which was not composed", k, got)
		}
	}
	// Text that would read back as something else is quoted.
	for _, s := range []string{`PORT: "8080"`, `EMPTY: ""`, `FLAG: "true"`, `NOTHING: "null"`} {
		if !strings.Contains(string(r.Content), s) {
			t.Errorf("the rendered job does not write %s:\n%s", s, r.Content)
		}
	}

	// The schedules, one of each mode.
	for name, want := range map[string]map[string]any{
		"nightly": {"description": "Every night.", "cron": "0 2 * * *", "startAt": "2027-01-01T00:00:00Z", "endAt": "2027-12-31T00:00:00Z",
			"env": map[string]any{"MODE": "nightly", "PORT": "8080"}, "skipCalendars": []any{"holidays"}},
		"weekly":  {"interval": "7d", "startAt": "2027-01-04T02:00:00Z", "onlyCalendars": []any{"month-end"}},
		"cutover": {"startAt": "2027-03-01T06:00:00Z"},
	} {
		r, err := gitlab.RenderSchedule(ctx, pool, uidOf("schedules", name))
		if err != nil {
			t.Fatalf("the schedule %s: %v", name, err)
		}
		var doc struct{ Spec map[string]any }
		if err := yaml.Unmarshal(r.Content, &doc); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(doc.Spec, want) {
			t.Errorf("the rendered schedule %s says %#v, composed as %#v", name, doc.Spec, want)
		}
	}

	// A workflow: the save pins its step by identity (2.6.0 DS-10), and the
	// file names the job and carries no identity and no source.
	post("/api/v1/workflows", `{"name":"chain","description":"The chain.","enabled":false,
	  "steps":[{"type":"job","name":"up","jobSource":"cronomicon","retries":3,"backoffSeconds":10},{"type":"job","name":"full"}],
	  "schedules":[{"name":"wf-nightly","cron":"0 3 * * *"}],"scheduleRefs":["nightly"]}`)
	var stored string
	if err := pool.QueryRow(`SELECT steps FROM workflows WHERE name = 'chain'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stored, "jobUid") {
		t.Fatalf("the save did not pin the workflow's steps: %s", stored)
	}
	wr, err := gitlab.RenderWorkflow(ctx, pool, uidOf("workflows", "chain"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct{ Spec map[string]any }
	if err := yaml.Unmarshal(wr.Content, &wf); err != nil {
		t.Fatal(err)
	}
	wantWF := map[string]any{
		"description": "The chain.", "enabled": false,
		"schedules":    []any{map[string]any{"name": "wf-nightly", "cron": "0 3 * * *"}},
		"scheduleRefs": []any{"nightly"},
		"steps": []any{
			map[string]any{"type": "job", "name": "up", "retries": 3, "backoffSeconds": 10},
			map[string]any{"type": "job", "name": "full"},
		},
	}
	if !reflect.DeepEqual(wf.Spec, wantWF) {
		t.Errorf("the rendered workflow says\n%#v\ncomposed as\n%#v\n%s", wf.Spec, wantWF, wr.Content)
	}
}

// 2.6.1 HO-7: a schedule has a download route, addressed and read as its
// detail is.
func TestHO7_AScheduleDownloadsAsItsDetailIsRead(t *testing.T) {
	h, pool := gateServer(t) // FIN and TAX, and their people
	agenciesGetTheirOwnRepository(t, pool)
	body := `{"name":"weekly","ownerAgency":"ag:FIN","cron":"","interval":"7d","startAt":"2027-01-04T02:00:00Z","description":"Each week."}`
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/schedule-defs", gFinAdmin, body); rec.Code != http.StatusCreated {
		t.Fatalf("create = %d (%s)", rec.Code, rec.Body)
	}
	const path = "/api/v1/schedule-defs/weekly/download?source=cronomicon"
	for _, who := range []string{gFinViewer, gFinAdmin, gAllViewer, gRoot} {
		rec := gateReq(t, h, http.MethodGet, path, who, "")
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/zip" ||
			!strings.Contains(rec.Header().Get("Content-Disposition"), `filename="schedule-weekly.zip"`) {
			t.Fatalf("%s downloading FIN's schedule = %d %s (%s)", who, rec.Code, rec.Header().Get("Content-Disposition"), rec.Body)
		}
		files := unzipBody(t, rec.Body.Bytes())
		got := files["schedules/weekly.yaml"]
		if len(files) != 2 || !strings.Contains(got, "interval: 7d\n") || !strings.Contains(got, "description: Each week.\n") ||
			strings.Contains(got, "cron:") {
			t.Errorf("%s: the zip holds %d files, and the schedule's is:\n%s", who, len(files), got)
		}
	}
	// Another agency's people read it as absent, as its detail is.
	detail := gateReq(t, h, http.MethodGet, "/api/v1/schedule-defs/weekly?source=cronomicon", gTaxAdmin, "")
	rec := gateReq(t, h, http.MethodGet, path, gTaxAdmin, "")
	if rec.Code != http.StatusNotFound || rec.Body.String() != detail.Body.String() {
		t.Errorf("TAX downloading FIN's schedule = %d %s, want its detail's answer (%d %s)", rec.Code, rec.Body, detail.Code, detail.Body)
	}
	// The source is a statement that must hold: there is no Git schedule of the name.
	if rec := gateReq(t, h, http.MethodGet, "/api/v1/schedule-defs/weekly/download", gFinAdmin, ""); rec.Code != http.StatusNotFound {
		t.Errorf("downloading it as a Git schedule = %d, want 404", rec.Code)
	}
}

// unzipBody reads a zip answer as path → content.
func unzipBody(t *testing.T, body []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatalf("the answer is not a zip: %v", err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		out[f.Name] = string(b)
	}
	return out
}

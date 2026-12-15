package api_test

import (
	"archive/zip"
	"bytes"
	"net/http"
	"sort"
	"strings"
	"testing"
)

// The review of HO6, finding 6: the handover's download through the router.
// `?handover=1` on a job's download is the files the handover commits: the
// job and what it uses that is marked to go, rendered, and nothing of the
// repository's. A job not marked is 409 not_marked, a Git job 422
// not_built_in_app, and the zip is named for the handover. It is gated as the
// download is: a job the caller may not read is 404.
func TestHO6_TheHandoverDownloadThroughTheRouter(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	agenciesGetTheirOwnRepository(t, pool)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, created_at, owner_agency)
	      VALUES ('j-fin', 'fin-app', 'cronomicon', 'bash', 'echo hi', 'fin-hosts', 1, 't', 'ag:FIN')`)
	exec(`INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency, created_at)
	      VALUES ('s-fin', 'fin-night', 'cronomicon', '0 2 * * *', 'h', 'ag:FIN', 't'),
	             ('s-day', 'fin-day', 'cronomicon', '0 9 * * *', 'h', 'ag:FIN', 't')`)
	exec(`INSERT INTO definition_schedules (owner_source, owner_kind, owner_name, name, cron, position, source_ref, owner_uid, schedule_uid)
	      VALUES ('cronomicon', 'job', 'fin-app', 'fin-night', '0 2 * * *', 0, 'fin-night', 'j-fin', 's-fin'),
	             ('cronomicon', 'job', 'fin-app', 'fin-day', '0 9 * * *', 1, 'fin-day', 'j-fin', 's-day')`)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, synced_at, owner_agency, repo_id, source_path)
	      VALUES ('j-git', 'fin-git', 'git', 'bash', 'echo hi', 'fin-hosts', 1, 't', 'ag:FIN', 'repo-ag:FIN', 'jobs/fin-git.yaml')`)
	idOf := func(uid string) string { return rowID(t, pool, `SELECT rowid FROM jobs WHERE uid = '`+uid+`'`) }
	get := func(uid, who string) (int, string, []byte) {
		t.Helper()
		rec := gateReq(t, h, http.MethodGet, "/api/v1/jobs/"+idOf(uid)+"/download?handover=1", who, "")
		return rec.Code, rec.Header().Get("Content-Disposition"), rec.Body.Bytes()
	}

	if code, _, body := get("j-fin", gFinAdmin); code != http.StatusConflict || !strings.Contains(string(body), "not_marked") {
		t.Errorf("an unmarked job's handover download = %d %s, want 409 not_marked", code, body)
	}
	if code, _, body := get("j-git", gFinAdmin); code != http.StatusUnprocessableEntity || !strings.Contains(string(body), "not_built_in_app") {
		t.Errorf("a Git job's handover download = %d %s, want 422 not_built_in_app", code, body)
	}

	// The job and one of its schedules are marked; the other schedule stays.
	exec(`INSERT INTO definition_moves (kind, uid, direction, marked_by, marked_at) VALUES ('job', 'j-fin', 'handover', 'x', 't'),
	      ('schedule', 's-fin', 'handover', 'x', 't')`)
	if code, _, _ := get("j-fin", gTaxAdmin); code != http.StatusNotFound {
		t.Errorf("another agency's administrator's handover download = %d, want 404", code)
	}
	code, disposition, body := get("j-fin", gFinAdmin)
	if code != http.StatusOK || !strings.Contains(disposition, `filename="job-fin-app-handover.zip"`) {
		t.Fatalf("the handover download = %d %q %s", code, disposition, body)
	}
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	readme := ""
	for _, f := range zr.File {
		names = append(names, f.Name)
		if f.Name == "README.txt" {
			rc, _ := f.Open()
			var b bytes.Buffer
			_, _ = b.ReadFrom(rc)
			rc.Close()
			readme = b.String()
		}
	}
	sort.Strings(names)
	if got := strings.Join(names, ","); got != "README.txt,jobs/fin-app.yaml,schedules/fin-night.yaml" {
		t.Errorf("the handover's zip holds %s", got)
	}
	if !strings.Contains(readme, "  schedule fin-day") || !strings.Contains(readme, "TO HAND THEM OVER") {
		t.Errorf("the README:\n%s", readme)
	}

	// Without the parameter, the download is the whole one, as before.
	rec := gateReq(t, h, http.MethodGet, "/api/v1/jobs/"+idOf("j-fin")+"/download", gFinAdmin, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Disposition"), `filename="job-fin-app.zip"`) {
		t.Errorf("the plain download = %d %q %s", rec.Code, rec.Header().Get("Content-Disposition"), rec.Body)
	}
}

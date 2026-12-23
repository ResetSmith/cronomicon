package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/agencyctx"
	"github.com/ResetSmith/cronomicon/internal/runref"
)

// 2.7.2 — a script's tags, references and scan are those of the script the
// request means: ?repo=, else the repository of the agency in use, else
// Global's. Until then they meant Global's whatever was asked, and since 2.5.3
// (CA-6) Global's is never synced: 404 for every script an agency had.
func TestAScriptRouteMeansTheRepositoryAsked(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	for _, a := range []string{"FIN", "TAX"} {
		r := "repo-" + a
		exec(`INSERT INTO git_repos (id, agency_id, url, created_at) VALUES (?,?,?,'2026-01-01T00:00:00Z')`, r, "ag:"+a, "https://git.example/"+a+".git")
		exec(`INSERT INTO scripts(uid, repo_id, name, run_type, script, content_hash, synced_at)
		      VALUES(?,?,'ops/deploy','bash',?,'sha256:x','2026-01-01T00:00:00Z')`, "s-"+a, r, "echo $CRONOMICON_SECRET_OF_"+a)
	}
	const name = "ops%2Fdeploy"
	one := func(q string) string {
		t.Helper()
		var s string
		if err := pool.QueryRow(q).Scan(&s); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return s
	}
	in := func(method, path, who, body, agency string) *httptest.ResponseRecorder {
		if agency == "" {
			return gateReq(t, h, method, path, who, body)
		}
		return gateReqWithHeader(t, h, method, path, who, body, agencyctx.Header, agency)
	}
	want := func(rec *httptest.ResponseRecorder, code int, what string) {
		t.Helper()
		if rec.Code != code {
			t.Errorf("%s = %d, want %d (%s)", what, rec.Code, code, rec.Body)
		}
	}

	// Tags: by the repository named, by the agency in use, and not another's.
	want(in("PUT", "/api/v1/script-tags/"+name+"?repo=repo-FIN", gFinViewer, `{"tags":["a"]}`, ""), 200, "tags, repo named")
	want(in("PUT", "/api/v1/script-tags/"+name, gFinViewer, `{"tags":["b"]}`, "ag:FIN"), 200, "tags, agency in use")
	if got := one(`SELECT tags FROM scripts WHERE uid='s-FIN'`); got != `["b"]` {
		t.Errorf("FIN's tags = %s", got)
	}
	// The repository named wins over the agency in use, and is still judged.
	want(in("PUT", "/api/v1/script-tags/"+name+"?repo=repo-TAX", gFinAdmin, `{"tags":["x"]}`, "ag:FIN"), 404, "tags on TAX's by FIN")
	want(in("PUT", "/api/v1/script-tags/"+name, gFinAdmin, `{"tags":["x"]}`, "ag:TAX"), 404, "tags in TAX by FIN")
	want(in("PUT", "/api/v1/script-tags/"+name, gFinAdmin, `{"tags":["x"]}`, ""), 404, "tags, nothing named")
	if got := one(`SELECT tags FROM scripts WHERE uid='s-TAX'`); got != `[]` {
		t.Errorf("TAX's tags were changed: %s", got)
	}

	// An agency with no repository has no scripts, whatever another's is called.
	exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag:NEW','NEW','2026-01-01T00:00:00Z')`)
	want(in("PUT", "/api/v1/script-tags/"+name, gRoot, `{"tags":["x"]}`, "ag:NEW"), 404, "tags in an agency with no repository")

	// References: on the one script.
	set := `{"bindings":[{"kind":"var","name":"LOG_LEVEL"}]}`
	want(in("PUT", "/api/v1/script-reference-bindings/"+name+"?repo=repo-FIN", gRoot, set, "ag:TAX"), 200, "references, repo named")
	if got := one(`SELECT group_concat(owner_uid) FROM reference_bindings WHERE owner_kind='script'`); got != "s-FIN" {
		t.Errorf("references filed under %s, want s-FIN alone", got)
	}
	if got := one(`SELECT agency_id FROM change_log WHERE category='Scripts' ORDER BY rowid DESC LIMIT 1`); got != "ag:FIN" {
		t.Errorf("the change is logged as %s's, want ag:FIN", got)
	}
	count := func(rec *httptest.ResponseRecorder) int {
		t.Helper()
		var b struct {
			Bindings []any `json:"bindings"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &b); rec.Code != 200 || err != nil {
			t.Fatalf("references = %d %s", rec.Code, rec.Body)
		}
		return len(b.Bindings)
	}
	if n := count(in("GET", "/api/v1/script-reference-bindings/"+name, gFinViewer, "", "ag:FIN")); n != 1 {
		t.Errorf("FIN's script shows %d references, want 1", n)
	}
	if n := count(in("GET", "/api/v1/script-reference-bindings/"+name, gRoot, "", "ag:TAX")); n != 0 {
		t.Errorf("TAX's script of the name shows %d references, want 0", n)
	}

	// Every read: one's own is found, another agency's is absent, without its body.
	for _, p := range []string{"/api/v1/scripts/", "/api/v1/script-content/", "/api/v1/script-reference-bindings/", "/api/v1/script-reference-scan/"} {
		want(in("GET", p+name, gFinViewer, "", "ag:FIN"), 200, p+" in FIN")
		want(in("GET", p+name+"?repo=repo-FIN", gFinViewer, "", ""), 200, p+" repo named")
		for _, rec := range []*httptest.ResponseRecorder{
			in("GET", p+name+"?repo=repo-TAX", gFinViewer, "", "ag:FIN"),
			in("GET", p+name, gFinViewer, "", "ag:TAX"),
		} {
			want(rec, http.StatusNotFound, p+" TAX's by FIN")
			if strings.Contains(rec.Body.String(), "OF_TAX") {
				t.Errorf("%s leaked TAX's body", p)
			}
		}
	}
	// The scan reads the body of the script asked for.
	if b := in("GET", "/api/v1/script-reference-scan/"+name, gRoot, "", "ag:TAX").Body.String(); !strings.Contains(b, "OF_TAX") || strings.Contains(b, "OF_FIN") {
		t.Errorf("the scan in TAX read another body: %s", b)
	}
}

// 2.7.2 — a preview that names no agency is for the agency in use: no scope is
// that agency's (a script's references), and so is a scope name two agencies
// both have. Both were judged as the built-in agency's, and read "missing".
func TestAReferenceIsPreviewedInTheAgencyInUse(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	for _, a := range []string{"FIN", "TAX"} {
		exec(`INSERT INTO scopes (id,name,source,created_at) VALUES (?,'prod','cronomicon','2026-01-01T00:00:00Z')`, "sc:prod-"+a)
		exec(`INSERT INTO scope_agencies (scope_id,agency_id) VALUES (?,?)`, "sc:prod-"+a, "ag:"+a)
		exec(`INSERT INTO env_vars (id, key, value, owner_agency, created_by, created_at, last_modified_by, last_modified_at)
		      VALUES (?,?,'v',?,'t','2026-01-01T00:00:00Z','t','2026-01-01T00:00:00Z')`, "v-"+a, a+"_LEVEL", "ag:"+a)
		exec(`INSERT INTO env_var_agencies (env_var_id, agency_id) VALUES (?,?)`, "v-"+a, "ag:"+a)
	}
	ask := func(who, agency, scope, name string) string {
		t.Helper()
		rec := gateReqWithHeader(t, h, "POST", "/api/v1/references/validate", who,
			`{"scope":"`+scope+`","references":[{"kind":"var","name":"`+name+`"}]}`, agencyctx.Header, agency)
		var b struct {
			Results []struct {
				Outcome string `json:"outcome"`
			} `json:"results"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &b); rec.Code != 200 || err != nil || len(b.Results) != 1 {
			return http.StatusText(rec.Code)
		}
		return b.Results[0].Outcome
	}
	for _, c := range []struct{ who, agency, scope, name, want string }{
		{gRoot, "ag:FIN", "", "FIN_LEVEL", "resolved"},
		{gRoot, "ag:FIN", "prod", "FIN_LEVEL", "resolved"},
		{gFinAdmin, "ag:FIN", "", "FIN_LEVEL", "resolved"},
		{gFinAdmin, "ag:FIN", "prod", "FIN_LEVEL", "resolved"},
		{gRoot, "ag:TAX", "prod", "FIN_LEVEL", "not_found"},
		{gRoot, "ag:TAX", "", "FIN_LEVEL", "not_found"},
		// A scope nobody holds is free text: its run is the agency's own.
		{gRoot, "ag:FIN", "nowhere", "FIN_LEVEL", "resolved"},
		// A scope only another agency holds is judged as that agency's (a job
		// opened from another agency's page).
		{gRoot, "ag:FIN", "tax-hosts", "TAX_LEVEL", "resolved"},
		// Naming an agency one does not read opens nothing.
		{gFinAdmin, "ag:TAX", "", "TAX_LEVEL", "not_found"},
	} {
		if got := ask(c.who, c.agency, c.scope, c.name); got != c.want {
			t.Errorf("%s in %s, scope %q, %s = %s, want %s", c.who, c.agency, c.scope, c.name, got, c.want)
		}
	}
}

// 2.7.2 — nothing tells one agency's people a name another agency holds: not a
// scan of their own script, and not a preview that names the other agency.
func TestNoReferenceCheckTellsAnotherAgencysNames(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	const at = "2026-01-01T00:00:00Z"
	for _, a := range []string{"FIN", "TAX"} {
		exec(`INSERT INTO scopes (id,name,source,created_at) VALUES (?,'prod','cronomicon',?)`, "sc:prod-"+a, at)
		exec(`INSERT INTO scope_agencies (scope_id,agency_id) VALUES (?,?)`, "sc:prod-"+a, "ag:"+a)
		for _, scope := range []string{"", "prod"} {
			id, up := a+scope, a+strings.ToUpper(scope)
			exec(`INSERT INTO env_vars (id, key, value, scope, owner_agency, created_by, created_at, last_modified_by, last_modified_at)
			      VALUES (?,?,'v',NULLIF(?,''),?,'t',?,'t',?)`, "v-"+id, up+"_LEVEL", scope, "ag:"+a, at, at)
			exec(`INSERT INTO env_var_agencies (env_var_id, agency_id) VALUES (?,?)`, "v-"+id, "ag:"+a)
			exec(`INSERT INTO secrets (id, key, source, scope, owner_agency, created_by, created_at, last_modified_by, last_modified_at)
			      VALUES (?,?,'stored',NULLIF(?,''),?,'t',?,'t',?)`, "s-"+id, up+"_TOKEN", scope, "ag:"+a, at, at)
			exec(`INSERT INTO secret_agencies (secret_id, agency_id) VALUES (?,?)`, "s-"+id, "ag:"+a)
		}
		exec(`INSERT INTO ssh_credentials (id, label, source, owner_agency, created_at) VALUES (?,?,'stored',?,?)`, "k-"+a, a+"_KEY", "ag:"+a, at)
		exec(`INSERT INTO ssh_credential_agencies (credential_id, agency_id) VALUES (?,?)`, "k-"+a, "ag:"+a)
	}
	exec(`INSERT INTO git_repos (id, agency_id, url, created_at) VALUES ('repo-names','ag:FIN','https://git.example/names.git',?)`, at)
	exec(`INSERT INTO scripts(uid, repo_id, name, run_type, command, executor, content_hash, source_path, synced_at)
	      VALUES('s-names','repo-names','names','bash','echo $FIN_LEVEL $FIN_TOKEN $FIN_KEY $TAX_LEVEL $TAX_TOKEN $TAX_KEY $TAXPROD_LEVEL $TAXPROD_TOKEN','ssh','h','scripts/names.yaml',?)`, at)

	rec := gateReq(t, h, "GET", "/api/v1/script-reference-scan/names?repo=repo-names", gFinAdmin, "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "FIN_LEVEL") || !strings.Contains(rec.Body.String(), "FIN_TOKEN") || !strings.Contains(rec.Body.String(), "FIN_KEY") {
		t.Errorf("a scan does not name the agency's own rows: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "TAX") {
		t.Errorf("a scan names another agency's rows: %s", rec.Body.String())
	}

	// The same answer, but for the name asked, as for a name nobody holds.
	ask := func(who, header, body, kind, name string) string {
		t.Helper()
		rec := gateReqWithHeader(t, h, "POST", "/api/v1/references/validate", who,
			`{`+body+`"references":[{"kind":"`+kind+`","name":"`+name+`"}]}`, agencyctx.Header, header)
		return http.StatusText(rec.Code) + strings.ReplaceAll(rec.Body.String(), name, "<name>")
	}
	for _, c := range []struct{ what, header, body string }{
		{"the agency named", "ag:FIN", `"agencyId":"ag:TAX","scope":"",`},
		{"the agency named, its scope", "ag:FIN", `"agencyId":"ag:TAX","scope":"prod",`},
		{"the agency in use", "ag:TAX", `"scope":"",`},
		{"one's own agency", "ag:FIN", `"scope":"",`},
		{"one's own scope of the same name", "ag:FIN", `"scope":"prod",`},
	} {
		for _, ref := range [][3]string{{"var", "TAX_LEVEL", "NO_LEVEL"}, {"var", "TAXPROD_LEVEL", "NO_LEVEL"},
			{"secret", "TAX_TOKEN", "NO_TOKEN"}, {"secret", "TAXPROD_TOKEN", "NO_TOKEN"}, {"key", "TAX_KEY", "NO_KEY"}} {
			held, absent := ask(gFinAdmin, c.header, c.body, ref[0], ref[1]), ask(gFinAdmin, c.header, c.body, ref[0], ref[2])
			if held != absent {
				t.Errorf("%s: %s tells itself from a name nobody holds:\n %s\n %s", c.what, ref[1], held, absent)
			}
		}
	}
	// Two rows of one name (damage: nothing here writes them) are a verdict to
	// those who read the agency, and nothing to anyone else.
	for _, id := range []string{"v-d1", "v-d2"} {
		exec(`INSERT INTO env_vars (id, key, value, owner_agency, created_by, created_at, last_modified_by, last_modified_at) VALUES (?,'DUP_LEVEL','v','ag:TAX','t',?,'t',?)`, id, at, at)
		exec(`INSERT OR IGNORE INTO env_var_agencies (env_var_id, agency_id) VALUES (?,'ag:TAX')`, id)
	}
	inTax := `"agencyId":"ag:TAX","scope":"",`
	if held, absent := ask(gFinAdmin, "ag:FIN", inTax, "var", "DUP_LEVEL"), ask(gFinAdmin, "ag:FIN", inTax, "var", "NO_LEVEL"); held != absent {
		t.Errorf("a name held twice tells itself from one nobody holds:\n %s\n %s", held, absent)
	}
	if got := ask(gRoot, "ag:FIN", inTax, "var", "DUP_LEVEL"); !strings.HasPrefix(got, "OK") || !strings.Contains(got, `"invalid"`) {
		t.Errorf("a name held twice, to one who reads the agency: %s", got)
	}

	// The preview resolves exactly what the run would (runref.LookupEntityID, the
	// dispatch lookup), the built-in agency's rows included, for one who reads
	// their own agency only; and still says where in it a name is held.
	exec(`INSERT INTO env_vars (id, key, value, owner_agency, created_by, created_at, last_modified_by, last_modified_at) VALUES ('v-C','CENT_LEVEL','v','global','t',?,'t',?)`, at, at)
	exec(`INSERT INTO secrets (id, key, source, owner_agency, created_by, created_at, last_modified_by, last_modified_at) VALUES ('s-C','CENT_TOKEN','stored','global','t',?,'t',?)`, at, at)
	exec(`INSERT INTO ssh_credentials (id, label, source, owner_agency, created_at) VALUES ('k-C','CENT_KEY','stored','global',?)`, at)
	resolves := 0
	for _, scope := range []string{"", "prod"} {
		for _, ref := range [][2]string{
			{"var", "FIN_LEVEL"}, {"var", "FINPROD_LEVEL"}, {"var", "TAX_LEVEL"}, {"var", "TAXPROD_LEVEL"}, {"var", "CENT_LEVEL"},
			{"secret", "FIN_TOKEN"}, {"secret", "FINPROD_TOKEN"}, {"secret", "TAX_TOKEN"}, {"secret", "TAXPROD_TOKEN"}, {"secret", "CENT_TOKEN"},
			{"key", "FIN_KEY"}, {"key", "TAX_KEY"}, {"key", "CENT_KEY"},
		} {
			_, found, err := runref.LookupEntityID(t.Context(), pool, runref.Kind(ref[0]), ref[1], scope, []string{"FIN"})
			if err != nil {
				t.Fatal(err)
			}
			got := ask(gFinAdmin, "ag:FIN", `"scope":"`+scope+`",`, ref[0], ref[1])
			if strings.Contains(got, `"ok":true`) != found {
				t.Errorf("scope %q, %s: the run finds it = %v, the preview says %s", scope, ref[1], found, got)
			}
			if found {
				resolves++
			}
		}
	}
	if resolves != 8 {
		t.Errorf("%d of the names resolve for FIN's runs, want 8: its own", resolves)
	}
	if got := ask(gFinAdmin, "ag:FIN", `"scope":"",`, "var", "FINPROD_LEVEL"); !strings.Contains(got, `"out_of_scope"`) || !strings.Contains(got, "prod") {
		t.Errorf("one's own scope is not named: %s", got)
	}
	// Who reads both is still told whose the key is.
	if got := ask(gRoot, "ag:FIN", `"scope":"prod",`, "key", "TAX_KEY"); !strings.Contains(got, "the key belongs to") {
		t.Errorf("a global administrator is not told whose the key is: %s", got)
	}
}

// 2.7.2 — a reference the job or script declares is asked only whether it
// resolves: an operator or viewer who manages no variables read every one as
// out of scope, in the panels and in the Run dialog. One being added is still
// asked whether the caller may, and a declared name tells nobody more than the
// reading rule does.
func TestADeclaredReferenceIsNotAskedWhoMayAttachIt(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	const at = "2026-01-01T00:00:00Z"
	for _, a := range []string{"ag:FIN", "ag:TAX"} {
		exec(`INSERT INTO env_vars(id, key, value, owner_agency, created_by, created_at, last_modified_by, last_modified_at) VALUES (?, 'ONLY_'||substr(?,4), 'v', ?, 't', ?, 't', ?)`, "v-"+a, a, a, at, at)
		exec(`INSERT INTO env_var_agencies (env_var_id, agency_id) VALUES (?,?)`, "v-"+a, a)
	}
	ask := func(who, agency, name string, declared bool) string {
		rec := gateReqWithHeader(t, h, "POST", "/api/v1/references/validate", who,
			fmt.Sprintf(`{"scope":"","references":[{"kind":"var","name":%q,"declared":%v}]}`, name, declared), agencyctx.Header, agency)
		var out struct {
			Results []refVerdict `json:"results"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Results) != 1 {
			t.Fatalf("%s asks %s of %s: %d %s", who, name, agency, rec.Code, rec.Body)
		}
		return out.Results[0].Outcome
	}
	for _, c := range []struct{ who, declared, adding string }{
		{gFinOperator, "resolved", "out_of_scope"}, {gFinViewer, "resolved", "out_of_scope"},
		{gFinAdmin, "resolved", "resolved"}, {gTaxAdmin, "not_found", "not_found"},
	} {
		if d, a := ask(c.who, "ag:FIN", "ONLY_FIN", true), ask(c.who, "ag:FIN", "ONLY_FIN", false); d != c.declared || a != c.adding {
			t.Errorf("%s reads a declared one %s and one being added %s, want %s and %s", c.who, d, a, c.declared, c.adding)
		}
	}
	if got := ask(gFinOperator, "ag:FIN", "ONLY_TAX", true); got != "not_found" {
		t.Errorf("another agency's name, called declared, answers %s", got)
	}
}

// 2.7.2 — what a script declares is changed by who manages variables and
// secrets in the script's agency, on one grant; the row says so to the screen.
// A script of the built-in agency's repository stays a global administrator's.
func TestAScriptsReferencesAreItsAgencysToChange(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	const at = "2026-01-01T00:00:00Z"
	for repo, agency := range map[string]string{"r-FIN": "ag:FIN", "r-TAX": "ag:TAX"} {
		exec(`INSERT INTO git_repos (id, agency_id, url, created_at) VALUES (?,?,?,?)`, repo, agency, "https://git.example/"+repo+".git", at)
	}
	for _, repo := range []string{"r-FIN", "r-TAX", "global"} {
		exec(`INSERT INTO scripts(uid, repo_id, name, run_type, script, content_hash, synced_at) VALUES(?,?,'refs','bash','echo','h',?)`, "refs-"+repo, repo, at)
	}
	both := gFinAdmin + "," + gAllViewer // administers FIN, reads everything
	for _, c := range []struct {
		who, repo string
		want      int
	}{
		{gFinAdmin, "r-FIN", 200}, {gFinAdmin, "r-TAX", 404}, {gFinAdmin, "global", 404},
		{gFinViewer, "r-FIN", 403}, {gFinOperator, "r-FIN", 403},
		{gTaxAdmin, "r-FIN", 404}, {gTaxAdmin, "r-TAX", 200},
		{gAllViewer, "r-FIN", 403}, {gAllViewer, "global", 403},
		{both, "r-FIN", 200}, {both, "r-TAX", 403}, {both, "global", 403},
		{gRoot, "r-FIN", 200}, {gRoot, "r-TAX", 200}, {gRoot, "global", 200},
	} {
		exec(`DELETE FROM reference_bindings`)
		rec := gateReq(t, h, "PUT", "/api/v1/script-reference-bindings/refs?repo="+c.repo, c.who, `{"bindings":[{"kind":"var","name":"LOG_LEVEL"}]}`)
		if rec.Code != c.want {
			t.Errorf("%s on %s = %d, want %d (%s)", c.who, c.repo, rec.Code, c.want, rec.Body)
		}
		var n int
		if err := pool.QueryRow(`SELECT COUNT(*) FROM reference_bindings`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if (n == 1) != (c.want == 200) {
			t.Errorf("%s on %s answered %d and wrote %d rows", c.who, c.repo, rec.Code, n)
		}
		if c.want == 404 {
			continue
		}
		// The flag the screen reads is the same answer, on the row, the list and
		// a tag save's.
		type row struct {
			RepoID string `json:"repoId"`
			May    bool   `json:"canManageReferences"`
		}
		var one row
		var list struct {
			Items []row `json:"items"`
		}
		a, b := gateReq(t, h, "GET", "/api/v1/scripts/refs?repo="+c.repo, c.who, ""), gateReq(t, h, "GET", "/api/v1/scripts?repo="+c.repo, c.who, "")
		if json.Unmarshal(a.Body.Bytes(), &one) != nil || json.Unmarshal(b.Body.Bytes(), &list) != nil || len(list.Items) != 1 {
			t.Fatalf("%s reads %s: %d %d %s", c.who, c.repo, a.Code, b.Code, b.Body)
		}
		if may := c.want == 200; one.May != may || list.Items[0].May != may {
			t.Errorf("%s on %s: the row says %v, the list %v, want %v", c.who, c.repo, one.May, list.Items[0].May, may)
		}
		var tagged row
		if rec := gateReq(t, h, "PUT", "/api/v1/script-tags/refs?repo="+c.repo, c.who, `{"tags":["a"]}`); json.Unmarshal(rec.Body.Bytes(), &tagged) != nil || rec.Code != 200 || tagged.May != (c.want == 200) {
			t.Errorf("%s on %s: a tag save answers %d %v, want %v", c.who, c.repo, rec.Code, tagged.May, c.want == 200)
		}
	}
}

// 2.7.2 — the usage counts find a binding's job by its identity: by name, one
// agency's people were told what another agency's job of the same name declares.
func TestReferenceUsageTellsNoOtherAgencysJob(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	const at = "2026-01-01T00:00:00Z"
	for _, a := range []string{"FIN", "TAX"} {
		exec(`INSERT INTO scopes (id,name,source,created_at) VALUES (?,?,'cronomicon',?)`, "sc:u-"+a, "u-"+a, at)
		exec(`INSERT INTO scope_agencies (scope_id,agency_id) VALUES (?,?)`, "sc:u-"+a, "ag:"+a)
		exec(`INSERT INTO jobs (uid, name, source, run_type, scope, owner_agency, created_at) VALUES (?,'backup','cronomicon','bash',?,?,?)`, "j-"+a, "u-"+a, "ag:"+a, at)
		exec(`INSERT INTO reference_bindings (owner_kind, owner_source, owner_name, owner_uid, ref_kind, ref_name, created_at) VALUES ('job','cronomicon','backup',?,'secret',?,?)`, "j-"+a, "OF_"+a, at)
	}
	for who, want := range map[string]string{gFinAdmin: "OF_FIN 1", gTaxAdmin: "OF_TAX 1", gRoot: "OF_FIN 1, OF_TAX 1"} {
		var out struct {
			Usage []struct {
				Name string `json:"name"`
				Jobs int    `json:"jobs"`
			} `json:"usage"`
		}
		rec := gateReq(t, h, "GET", "/api/v1/reference-usage", who, "")
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, u := range out.Usage {
			got = append(got, fmt.Sprintf("%s %d", u.Name, u.Jobs))
		}
		if s := strings.Join(got, ", "); s != want {
			t.Errorf("%s is told %q, want %q", who, s, want)
		}
	}
}

// 2.7.2 — the preview and the trigger say the same of an operator who manages no
// variables: a run receives what its script declares, and may not be given it.
func TestAnOperatorRunsWhatAScriptDeclaresAndAddsNothing(t *testing.T) {
	h, pool := gateServer(t)
	exec := mustExec(t, pool)
	const at = "2026-01-01T00:00:00Z"
	exec(`INSERT INTO git_repos (id, agency_id, url, created_at) VALUES ('r-FIN','ag:FIN','https://git.example/f.git',?)`, at)
	exec(`INSERT INTO scripts(uid, repo_id, name, run_type, script, content_hash, synced_at) VALUES('s-run','r-FIN','run-me','bash','echo','h',?)`, at)
	exec(`INSERT INTO scopes (id,name,source,created_at) VALUES ('sc:run','run-hosts','cronomicon',?)`, at)
	exec(`INSERT INTO scope_agencies (scope_id,agency_id) VALUES ('sc:run','ag:FIN')`)
	exec(`INSERT INTO env_vars(id, key, value, owner_agency, created_by, created_at, last_modified_by, last_modified_at) VALUES ('v-run','RUN_LEVEL','v','ag:FIN','t',?,'t',?)`, at, at)
	exec(`INSERT INTO env_var_agencies (env_var_id, agency_id) VALUES ('v-run','ag:FIN')`)
	exec(`INSERT INTO jobs (uid, name, source, run_type, scope, owner_agency, script_ref, script_uid, synced_at) VALUES ('j-run','run-it','cronomicon','bash','run-hosts','ag:FIN','run-me','s-run',?)`, at)
	if rec := gateReq(t, h, "PUT", "/api/v1/script-reference-bindings/run-me?repo=r-FIN", gFinAdmin, `{"bindings":[{"kind":"var","name":"RUN_LEVEL"}]}`); rec.Code != 200 {
		t.Fatalf("declare: %d %s", rec.Code, rec.Body)
	}
	var id string
	if err := pool.QueryRow(`SELECT rowid FROM jobs WHERE uid = 'j-run'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	run := func(body string) *httptest.ResponseRecorder {
		exec(`DELETE FROM runs`)
		return gateReq(t, h, "POST", "/api/v1/jobs/"+id+"/run", gFinOperator, body)
	}
	if rec := run(`{}`); rec.Code/100 != 2 {
		t.Errorf("an operator runs the job = %d, want it queued (%s)", rec.Code, rec.Body)
	}
	if rec := run(`{"references":[{"kind":"var","name":"RUN_LEVEL"}]}`); rec.Code != 403 {
		t.Errorf("an operator adds the reference to a run = %d, want 403 (%s)", rec.Code, rec.Body)
	}
}

package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 2.6.1 HO4 (question 287): a reaction saved through the API that states no
// onSource watches the owner's agency's definition of that name, whichever
// owns it: its repository's, else the one built in the app. The source it
// resolved to is stored, and that it was not stated (on_source_stated). A
// stated source is a statement that must hold, as on 2.6.0.
func TestHO4_AnOmittedOnSourceIsTheAgencysDefinitionOfTheName(t *testing.T) {
	h, pool := gateServer(t)
	agenciesGetTheirOwnRepository(t, pool)
	exec := mustExec(t, pool)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, created_at, owner_agency)
	      VALUES ('j-owner', 'fin-owner', 'cronomicon', 'bash', 'true', 'fin-hosts', 1, 't', 'ag:FIN'),
	             ('j-app', 'fin-app', 'cronomicon', 'bash', 'true', 'fin-hosts', 1, 't', 'ag:FIN'),
	             ('j-tax', 'tax-only', 'cronomicon', 'bash', 'true', 'tax-hosts', 1, 't', 'ag:TAX')`)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, synced_at, owner_agency, repo_id, source_path)
	      VALUES ('j-git', 'fin-git', 'git', 'bash', 'true', 'fin-hosts', 1, 't', 'ag:FIN', 'repo-ag:FIN', 'jobs/fin-git.yaml')`)
	put := func(onName, onSource string) *httptest.ResponseRecorder {
		src := ""
		if onSource != "" {
			src = fmt.Sprintf(`, "onSource": %q`, onSource)
		}
		return gateReq(t, h, http.MethodPut, "/api/v1/reactions/job/fin-owner", gFinAdmin,
			fmt.Sprintf(`{"reactions": [{"name": "after", "onKind": "job", "onName": %q, "onOutcome": "success"%s}]}`, onName, src))
	}
	stored := func() string {
		var got string
		if err := pool.QueryRow(`SELECT on_source || '|' || on_source_stated || '|' || COALESCE(on_uid, '-') FROM reactions WHERE owner_uid = 'j-owner'`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, c := range []struct{ onName, onSource, want string }{
		{"fin-git", "", "git|0|j-git"},        // the agency's repository holds it
		{"fin-app", "", "cronomicon|0|j-app"}, // the agency builds it in the app
		{"fin-git", "git", "git|1|j-git"},     // stated, as on 2.6.0
		{"fin-app", "cronomicon", "cronomicon|1|j-app"},
	} {
		if rec := put(c.onName, c.onSource); rec.Code/100 != 2 {
			t.Errorf("a reaction to %s (onSource %q) = %d %s", c.onName, c.onSource, rec.Code, rec.Body)
			continue
		}
		if got := stored(); got != c.want {
			t.Errorf("a reaction to %s (onSource %q) is stored as %s, want %s", c.onName, c.onSource, got, c.want)
		}
	}
	// Refused: a stated source that does not hold, a name nobody in the agency
	// holds, another agency's.
	for _, c := range []struct{ onName, onSource, want string }{
		{"fin-app", "git", "no such job"},
		{"nobody", "", "no such job"},
		{"tax-only", "", "no such job"},
	} {
		rec := put(c.onName, c.onSource)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("a reaction to %s (onSource %q) = %d %s, want 422 %q", c.onName, c.onSource, rec.Code, rec.Body, c.want)
		}
	}
}

// HO-5 with HO4: the handover's read lists what in the agency's repository
// STATES the definition's source as the app's. A file's reaction that states
// nothing and resolved to the app's definition goes on resolving across the
// handover, needs no change, and is not listed.
func TestHO4_AReactionThatStatesNoSourceIsNotListedAsStatingIt(t *testing.T) {
	h, pool := gateServer(t)
	agenciesGetTheirOwnRepository(t, pool)
	exec := mustExec(t, pool)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, created_at, owner_agency)
	      VALUES ('j-fin', 'fin-app', 'cronomicon', 'bash', 'true', 'fin-hosts', 1, 't', 'ag:FIN')`)
	exec(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, synced_at, owner_agency, repo_id, source_path)
	      VALUES ('j-git', 'fin-git', 'git', 'bash', 'true', 'fin-hosts', 1, 't', 'ag:FIN', 'repo-ag:FIN', 'jobs/fin-git.yaml')`)
	exec(`INSERT INTO reactions (owner_source, owner_kind, owner_name, name, on_source, on_kind, on_name, on_outcome, owner_uid, on_uid, on_source_stated)
	      VALUES ('git', 'job', 'fin-git', 'says-it', 'cronomicon', 'job', 'fin-app', 'any', 'j-git', 'j-fin', 1),
	             ('git', 'job', 'fin-git', 'says-nothing', 'cronomicon', 'job', 'fin-app', 'any', 'j-git', 'j-fin', 0)`)
	rec := gateReq(t, h, http.MethodGet, "/api/v1/moves/job/j-fin", gFinAdmin, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "its reaction says-it says onSource: cronomicon") ||
		strings.Contains(rec.Body.String(), "says-nothing") {
		t.Errorf("the handover's read: %d %s", rec.Code, rec.Body)
	}
}

// The review of HO4, finding 4: two agencies may each build a job of the
// name in the app. A reaction that states no source is pointed at its owner
// agency's, not left with no identity because the name is held twice.
func TestHO4_AnOmittedOnSourceFindsItsOwnAgencysJobOfASharedName(t *testing.T) {
	h, pool := gateServer(t)
	agenciesGetTheirOwnRepository(t, pool)
	mustExec(t, pool)(`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, created_at, owner_agency)
	      VALUES ('j-owner', 'fin-owner', 'cronomicon', 'bash', 'true', 'fin-hosts', 1, 't', 'ag:FIN'),
	             ('j-fin-load', 'load', 'cronomicon', 'bash', 'true', 'fin-hosts', 1, 't', 'ag:FIN'),
	             ('j-tax-load', 'load', 'cronomicon', 'bash', 'true', 'tax-hosts', 1, 't', 'ag:TAX')`)
	for _, src := range []string{"", `, "onSource": "cronomicon"`} {
		rec := gateReq(t, h, http.MethodPut, "/api/v1/reactions/job/fin-owner", gFinAdmin,
			`{"reactions": [{"name": "after", "onKind": "job", "onName": "load", "onOutcome": "success"`+src+`}]}`)
		if rec.Code/100 != 2 {
			t.Fatalf("the reaction (%q) = %d %s", src, rec.Code, rec.Body)
		}
		var got string
		if err := pool.QueryRow(`SELECT COALESCE(on_uid, '-') FROM reactions WHERE owner_uid = 'j-owner'`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != "j-fin-load" {
			t.Errorf("the reaction (%q) watches %s, want FIN's load", src, got)
		}
	}
}

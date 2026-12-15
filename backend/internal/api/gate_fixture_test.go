package api_test

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/api"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/config"
	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/gitlab"
)

// The two-agency fixture (GC-18).
//
// Every cross-agency hole closed in v2.2.2 was invisible to a suite whose
// default actor is one unrestricted admin: with a single principal there is no
// "other agency" for a gate to keep out. This fixture is the standing cast for
// any test that has to tell "holds the permission somewhere" from "holds it
// here" from "holds it everywhere", so a new gate is tested against the actors
// that distinguish those three rather than against the one that passes all of
// them.
//
// Agencies and scopes:
//
//	FIN  ag:FIN  → scope fin-hosts (sc:fin)
//	TAX  ag:TAX  → scope tax-hosts (sc:tax)
//	—            → scope shared    (sc:shared, no agency)
//
// Principals, by the AD group a request presents (gateReq):
//
//	gRoot         admin    on every scope   — the global administrator
//	gFinAdmin     admin    on FIN           — an administrator of ONE agency
//	gTaxAdmin     admin    on TAX
//	gFinApprover  approver on FIN           — may run and publish, not configure
//	gFinOperator  operator on FIN
//	gFinViewer    viewer   on FIN
//	gAllViewer    viewer   on every scope   — reaches everything, holds no verb
//	gAllComposer  composer on every scope   — custom role: compose and nothing else
//	gAllFull      full     on every scope   — custom role: every permission
//	gFinFreezer   freezer  on FIN           — custom role: manageFreezes alone (2.5.9)
//	gFinComposer  composer on FIN           — custom role: compose alone (2.5.9)
//	gAllFreezer   freezer  on every scope
//	gAllNoFreezes nofreezes on every scope  — custom role: every permission but
//	                                          manageFreezes (a global administrator
//	                                          of everything else, 2.5.9)
//	gMixed        gAllViewer + gFinAdmin    — the permission-blind case: reads as
//	                                          "unrestricted" and is an admin of one
//	                                          agency, and is neither a global admin
const (
	gRoot        = "root-admins"
	gFinAdmin    = "fin-admins"
	gTaxAdmin    = "tax-admins"
	gFinApprover = "fin-approvers"
	gFinOperator = "fin-operators"
	gFinViewer   = "fin-viewers"
	gAllViewer   = "all-viewers"
	gAllComposer = "all-composers"
	gAllFull     = "all-full"
	// 2.5.9 FO: the eighth permission's holders and its one non-holder of
	// everything else.
	gFinFreezer   = "fin-freezers"
	gFinComposer  = "fin-composers"
	gAllFreezer   = "all-freezers"
	gAllNoFreezes = "all-nofreezes"
	gMixed        = gAllViewer + "," + gFinAdmin
)

// gateServer boots a trusted-header server over a migrated database seeded with
// the cast above. The KEK is set so secret and credential routes work.
func gateServer(t *testing.T) (http.Handler, *sql.DB) {
	t.Helper()
	return gateServerWith(t, nil)
}

// gateServerWith is gateServer with the configuration adjusted before the
// server is built — DevAuth, for a test that needs a cookie session beside the
// trusted-header cast.
func gateServerWith(t *testing.T, adjust func(*config.Config)) (http.Handler, *sql.DB) {
	t.Helper()
	return gateServerSeeded(t, adjust, nil)
}

// gateServerSeeded is gateServerWith with rows written after the cast and
// before the server is built: what the server reads once at its start (the
// repositories whose sync services it starts, for one) sees them.
func gateServerSeeded(t *testing.T, adjust func(*config.Config), seed func(exec func(string, ...any))) (http.Handler, *sql.DB) {
	t.Helper()
	pool, err := db.Open(filepath.Join(t.TempDir(), "gate.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := db.Migrate(pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	exec := mustExec(t, pool)

	exec(`INSERT INTO roles (name, description, builtin, rank,
	                         trigger_jobs, kill_jobs, manage_env_vars,
	                         publish_schedule, configure_app, manage_roles, compose, manage_freezes)
	      VALUES ('composer','Authors jobs and workflows; nothing else.',0,2, 0,0,0, 0,0,0, 1, 0),
	             ('full','Every permission, under a name that is not admin.',0,3, 1,1,1, 1,1,1, 1, 1),
	             ('freezer','Manages freezes; nothing else.',0,2, 0,0,0, 0,0,0, 0, 1),
	             ('nofreezes','Every permission but Manage freezes.',0,3, 1,1,1, 1,1,1, 1, 0)`)

	for _, a := range []string{"FIN", "TAX"} {
		exec(`INSERT INTO agencies (id,name,created_at) VALUES (?,?,'2026-01-01T00:00:00Z')`, "ag:"+a, a)
	}
	for _, s := range [][3]string{{"sc:fin", "fin-hosts", "ag:FIN"}, {"sc:tax", "tax-hosts", "ag:TAX"}, {"sc:shared", "shared", ""}} {
		exec(`INSERT INTO scopes (id,name,source,created_at) VALUES (?,?,'cronomicon','2026-01-01T00:00:00Z')`, s[0], s[1])
		if s[2] != "" {
			exec(`INSERT INTO scope_agencies (scope_id,agency_id) VALUES (?,?)`, s[0], s[2])
		}
	}
	grant := func(group, role, agency string) {
		var ag any
		all := 1
		if agency != "" {
			ag, all = "ag:"+agency, 0
		}
		exec(`INSERT INTO access_grants (id, ad_group, role, agency_id, all_scopes, created_at)
		      VALUES (?,?,?,?,?,'2026-01-01T00:00:00Z')`, "g:"+group, group, role, ag, all)
		// 2.5.0 C5: each agency grant's group is on its agency's list, so these
		// grants are as they were before the lists existed (no notice, and
		// editable by their delegates).
		if ag != nil {
			exec(`INSERT INTO agency_groups (agency_id, ad_group, created_at) VALUES (?,?,'2026-01-01T00:00:00Z')`, ag, group)
		}
	}
	grant(gRoot, "admin", "")
	grant(gFinAdmin, "admin", "FIN")
	grant(gTaxAdmin, "admin", "TAX")
	grant(gFinApprover, "approver", "FIN")
	grant(gFinOperator, "operator", "FIN")
	grant(gFinViewer, "viewer", "FIN")
	grant(gAllViewer, "viewer", "")
	grant(gAllComposer, "composer", "")
	grant(gAllFull, "full", "")
	grant(gFinFreezer, "freezer", "FIN")
	grant(gFinComposer, "composer", "FIN")
	grant(gAllFreezer, "freezer", "")
	grant(gAllNoFreezes, "nofreezes", "")
	if seed != nil {
		seed(exec)
	}

	cfg := &config.Config{
		AuthMode:       config.AuthModeTrustedHeader,
		TrustedProxies: []string{"192.0.2.0/24"},
		SecretKEKEnv:   "YTM0NTY3ODkwMTIzNDU2Nzg5MDEyMzQ1Njc4OTAxMjM=",
	}
	if adjust != nil {
		adjust(cfg)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	authSvc := auth.NewService(context.Background(), cfg, pool, log)
	if err := auth.RefreshRoles(context.Background(), pool); err != nil {
		t.Fatalf("refresh roles: %v", err)
	}
	// The roles cache is process-wide; put the built-in set back for the next test.
	t.Cleanup(func() { _ = auth.RefreshRoles(context.Background(), pool) })
	h := api.New(api.Options{Config: cfg, Logger: log, Auth: authSvc, DB: pool, RepoTest: fakeRepoTest}).Handler()
	return h, pool
}

// fakeRepoTest stands in for a remote (2.4.0 Phase I3): every connection
// answers and may push, except a URL that says it is read-only, or a token
// that does (may not push), or a URL that says it is unreachable (does not
// answer). The real check is the gitlab package's, tested there against git
// http-backend.
func fakeRepoTest(_ context.Context, _ *config.Config, url, token, branch string) gitlab.ConnectionTest {
	if strings.Contains(token, "read-only") {
		url += "/read-only"
	}
	res := gitlab.ConnectionTest{Branch: branch, Branches: []string{branch}}
	if strings.Contains(url, "unreachable") {
		res.Error = "dial tcp: connection refused"
		return res
	}
	res.OK, res.BranchFound = true, true
	if strings.Contains(url, "read-only") {
		res.PushError = "authorization failed"
		return res
	}
	res.CanPush = true
	return res
}

// gateReq issues one request as a member of the given AD group(s) — a
// comma-separated list presents several, as gMixed does.
func gateReq(t *testing.T, h http.Handler, method, path, groups, body string) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	req.RemoteAddr = "192.0.2.10:40000"
	req.Header.Set("Remote-User", strings.ReplaceAll(groups, ",", "+")+"@example.com")
	req.Header.Set("Remote-Groups", groups)
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", "tok")
		req.AddCookie(&http.Cookie{Name: "cronomicon_csrf", Value: "tok"})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// gateReqWithHeader is gateReq with one extra request header (If-Match, …).
func gateReqWithHeader(t *testing.T, h http.Handler, method, path, groups, body, header, value string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "192.0.2.10:40000"
	req.Header.Set("Remote-User", strings.ReplaceAll(groups, ",", "+")+"@example.com")
	req.Header.Set("Remote-Groups", groups)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", "tok")
	req.Header.Set(header, value)
	req.AddCookie(&http.Cookie{Name: "cronomicon_csrf", Value: "tok"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

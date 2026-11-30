package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/notices"
)

// 2.5.6 ON-1 (question 218): an agency's administrators' group is listed on
// the agency and granted `admin` there together, server side, whether the
// agency is being created (POST /agencies, adminGroup) or already exists
// (POST /agencies/{agencyId}/admin-group, the first-agency card).

// The 2.5.3 defect, reproduced, then closed. The first-agency card made its
// grant through POST /access-grants and listed nothing: the grant raised
// grant_group_unlisted at once, and the agency's own administrators could
// delete it but not change it. The route it uses now lists and grants in one
// write, and the notice never opens.
func TestON1_TheFirstAgencyCardsGroupIsListedWithItsGrant(t *testing.T) {
	h, pool := gateServerSeeded(t, nil, func(exec func(string, ...any)) {
		exec(`INSERT INTO agencies (id, name, created_by, created_at) VALUES ('ag:OPS', 'Operations', 'system (first start)', '2026-01-01T00:00:00Z')`)
		exec(`INSERT INTO agencies (id, name, created_by, created_at) VALUES ('ag:OLD', 'Old', 't', '2026-01-01T00:00:00Z')`)
	})
	ctx := context.Background()
	open := func(agencyID string) int {
		t.Helper()
		if err := notices.RunChecks(ctx, pool); err != nil {
			t.Fatal(err)
		}
		return count(t, pool, `SELECT COUNT(*) FROM notices WHERE kind = 'grant_group_unlisted' AND agency_id = ? AND resolved_at IS NULL`, agencyID)
	}

	// The defect: the grant alone, as the card sent it until 2.5.6.
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/access-grants", gRoot,
		`{"adGroup":"old-admins","role":"admin","agencyId":"ag:OLD"}`); rec.Code != http.StatusCreated {
		t.Fatalf("the grant alone = %d %s", rec.Code, rec.Body)
	}
	if n := open("ag:OLD"); n != 1 {
		t.Fatalf("a grant made without its listing: grant_group_unlisted = %d, want 1 (the defect)", n)
	}

	// The fix: listed and granted in one write.
	rec := gateReq(t, h, http.MethodPost, "/api/v1/agencies/ag:OPS/admin-group", gRoot, `{"adminGroup":"  ops-admins "}`)
	var got struct{ Groups []string }
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Groups) != 1 || got.Groups[0] != "ops-admins" {
		t.Fatalf("admin-group = %d %s", rec.Code, rec.Body)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM access_grants WHERE agency_id = 'ag:OPS' AND ad_group = 'ops-admins' AND role = 'admin' AND all_scopes = 0`); n != 1 {
		t.Fatalf("grants of ops-admins on Operations = %d, want 1", n)
	}
	if n := open("ag:OPS"); n != 0 {
		t.Fatalf("grant_group_unlisted under Operations = %d, want 0", n)
	}
	// A member of the group is the agency's administrator on the next request:
	// the group list is manageRoles on the agency to read.
	if rec := gateReq(t, h, http.MethodGet, "/api/v1/agencies/ag:OPS/groups", "ops-admins", ""); rec.Code != http.StatusOK {
		t.Fatalf("a member of ops-admins reading Operations' groups = %d %s", rec.Code, rec.Body)
	}
	// And may change the grant, which the defect's grant did not allow.
	var grantID string
	if err := pool.QueryRow(`SELECT id FROM access_grants WHERE agency_id = 'ag:OPS' AND ad_group = 'ops-admins'`).Scan(&grantID); err != nil {
		t.Fatal(err)
	}
	if rec := gateReq(t, h, http.MethodPut, "/api/v1/access-grants/"+grantID, "ops-admins",
		`{"adGroup":"ops-admins","role":"operator","agencyId":"ag:OPS"}`); rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
		t.Fatalf("its own administrators changing the grant = %d %s", rec.Code, rec.Body)
	}

	// Again is not an error, and adds nothing.
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/agencies/ag:OPS/admin-group", gRoot, `{"adminGroup":"ops-admins"}`); rec.Code != http.StatusOK {
		t.Fatalf("admin-group again = %d %s", rec.Code, rec.Body)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM agency_groups WHERE agency_id = 'ag:OPS'`); n != 1 {
		t.Fatalf("Operations' list after a second call = %d groups, want 1", n)
	}
}

// Who may call it, and what it refuses.
func TestON1_TheAdminGroupRouteIsAGlobalAdministrators(t *testing.T) {
	h, pool := gateServer(t)
	for _, c := range []struct {
		name, group, path, body string
		code                    int
	}{
		{"an administrator of one agency", gFinAdmin, "/api/v1/agencies/ag:FIN/admin-group", `{"adminGroup":"x"}`, http.StatusForbidden},
		{"no group", gRoot, "/api/v1/agencies/ag:FIN/admin-group", `{"adminGroup":"  "}`, http.StatusUnprocessableEntity},
		{"the built-in agency", gRoot, "/api/v1/agencies/global/admin-group", `{"adminGroup":"x"}`, http.StatusUnprocessableEntity},
		{"no such agency", gRoot, "/api/v1/agencies/ag:NONE/admin-group", `{"adminGroup":"x"}`, http.StatusNotFound},
	} {
		if rec := gateReq(t, h, http.MethodPost, c.path, c.group, c.body); rec.Code != c.code {
			t.Errorf("%s = %d %s, want %d", c.name, rec.Code, rec.Body, c.code)
		}
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM access_grants WHERE ad_group = 'x'`); n != 0 {
		t.Fatalf("a refused call wrote %d grants", n)
	}
}

// A create that names the group: listed, granted, and administering at once;
// one that does not: as before.
func TestON1_AnAgencyIsCreatedWithItsAdministratorsGroup(t *testing.T) {
	h, pool := gateServer(t)
	ctx := context.Background()
	create := func(body string) (string, string) {
		t.Helper()
		rec := gateReq(t, h, http.MethodPost, "/api/v1/agencies", gRoot, body)
		var made struct {
			ID                string
			AdminGroupWarning string
		}
		if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &made) != nil || made.ID == "" {
			t.Fatalf("create %s = %d %s", body, rec.Code, rec.Body)
		}
		return made.ID, made.AdminGroupWarning
	}

	gto, warn := create(`{"name":"GTO","adminGroup":"gto-admins"}`)
	if warn != "" {
		t.Fatalf("a create whose group was written warns: %q", warn)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM agency_groups WHERE agency_id = ? AND ad_group = 'gto-admins'`, gto); n != 1 {
		t.Fatalf("gto-admins on GTO's list = %d, want 1", n)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM access_grants WHERE agency_id = ? AND ad_group = 'gto-admins' AND role = 'admin'`, gto); n != 1 {
		t.Fatalf("gto-admins' grant on GTO = %d, want 1", n)
	}
	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM notices WHERE kind = 'grant_group_unlisted' AND agency_id = ? AND resolved_at IS NULL`, gto); n != 0 {
		t.Fatalf("grant_group_unlisted under GTO = %d", n)
	}
	if rec := gateReq(t, h, http.MethodGet, "/api/v1/agencies/"+gto+"/groups", "gto-admins", ""); rec.Code != http.StatusOK {
		t.Fatalf("a member of gto-admins reading GTO's groups = %d %s", rec.Code, rec.Body)
	}
	// The change log has the agency, the listing and the grant, the last two
	// on the new agency's own rows.
	if n := count(t, pool, `SELECT COUNT(*) FROM change_log WHERE agency_id = ? AND category = 'Roles' AND target = 'access grant: gto-admins'`, gto); n != 1 {
		t.Errorf("the grant's change-log row under GTO = %d, want 1", n)
	}

	plain, _ := create(`{"name":"Plain"}`)
	if n := count(t, pool, `SELECT (SELECT COUNT(*) FROM agency_groups WHERE agency_id = ?1) + (SELECT COUNT(*) FROM access_grants WHERE agency_id = ?1)`, plain); n != 0 {
		t.Fatalf("a create without a group wrote %d listing or grant rows", n)
	}
}

// Naming the group is granting access, so it asks for manageRoles on every
// agency besides the create's configureApp, and a refusal writes nothing. A
// create refused for its repository writes no listing or grant either: they
// come last (ON-1a).
func TestON1_ACreateNamingAGroupIsRefusedWholeOrMadeWhole(t *testing.T) {
	h, pool := gateServerSeeded(t, nil, func(exec func(string, ...any)) {
		exec(`INSERT INTO roles (name, description, builtin, rank,
		                         trigger_jobs, kill_jobs, manage_env_vars,
		                         publish_schedule, configure_app, manage_roles, compose)
		      VALUES ('configurer','configureApp and nothing else.',0,2, 0,0,0, 0,1,0, 0)`)
		exec(`INSERT INTO access_grants (id, ad_group, role, agency_id, all_scopes, created_at)
		      VALUES ('g:all-configurers', 'all-configurers', 'configurer', NULL, 1, '2026-01-01T00:00:00Z')`)
		exec(`INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES ('gitAllowedHosts', '["git.example.com"]', 't', 't')`)
	})
	nothing := func(what string) {
		t.Helper()
		if n := count(t, pool, `SELECT COUNT(*) FROM agencies WHERE name = 'Ops'`); n != 0 {
			t.Fatalf("%s: %d agency rows", what, n)
		}
		if n := count(t, pool, `SELECT (SELECT COUNT(*) FROM agency_groups WHERE ad_group = 'ops-admins') + (SELECT COUNT(*) FROM access_grants WHERE ad_group = 'ops-admins')`); n != 0 {
			t.Fatalf("%s: %d listing or grant rows", what, n)
		}
	}

	// configureApp on every agency creates an agency, and is not enough to
	// name who administers it.
	rec := gateReq(t, h, http.MethodPost, "/api/v1/agencies", "all-configurers", `{"name":"Ops","adminGroup":"ops-admins"}`)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "manageRoles") {
		t.Fatalf("a configurer naming the group = %d %s, want 403", rec.Code, rec.Body)
	}
	nothing("a configurer naming the group")
	if rec := gateReq(t, h, http.MethodPost, "/api/v1/agencies", "all-configurers", `{"name":"Ops"}`); rec.Code != http.StatusCreated {
		t.Fatalf("the same configurer naming none = %d %s", rec.Code, rec.Body)
	}
	if rec := gateReq(t, h, http.MethodDelete, "/api/v1/agencies/"+agencyIDByName(t, pool, "Ops"), gRoot, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete Ops = %d %s", rec.Code, rec.Body)
	}

	// A repository the create refuses: nothing is written, the group neither.
	for _, url := range []string{
		"https://git.example.com/ops/unreachable.git",
		"https://elsewhere.example.net/ops.git",
	} {
		body := `{"name":"Ops","adminGroup":"ops-admins","repository":{"repoUrl":"` + url + `","pat":"glpat-ops"}}`
		if rec := gateReq(t, h, http.MethodPost, "/api/v1/agencies", gRoot, body); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("create with %s = %d %s, want 422", url, rec.Code, rec.Body)
		}
		nothing("a create refused for " + url)
	}

	// With a repository that may push: the agency, its repository, and then
	// its administrators.
	rec = gateReq(t, h, http.MethodPost, "/api/v1/agencies", gRoot,
		`{"name":"Ops","adminGroup":"ops-admins","repository":{"repoUrl":"https://git.example.com/ops/defs.git","pat":"glpat-ops-1234"}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create with a repository and a group = %d %s", rec.Code, rec.Body)
	}
	ops := agencyIDByName(t, pool, "Ops")
	if n := count(t, pool, `SELECT COUNT(*) FROM access_grants WHERE agency_id = ? AND ad_group = 'ops-admins'`, ops); n != 1 {
		t.Fatalf("ops-admins' grant on Ops = %d, want 1", n)
	}
	if n := count(t, pool, `SELECT COUNT(*) FROM git_repos WHERE agency_id = ?`, ops); n != 1 {
		t.Fatalf("Ops' repository rows = %d, want 1", n)
	}
}

func agencyIDByName(t *testing.T, pool *sql.DB, name string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(`SELECT id FROM agencies WHERE name = ?`, name).Scan(&id); err != nil {
		t.Fatalf("agency %s: %v", name, err)
	}
	return id
}

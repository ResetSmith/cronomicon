package auth

import "testing"

// 2.5.9 FO-2 (scope-aware, FO0): the override's authority is several
// permissions from ONE grant, and for an agency's freeze that grant also
// covers the run's scope. Two grants never add up to one.
func TestFO_SeveralPermissionsComeFromOneGrant(t *testing.T) {
	registry.mu.Lock()
	saved := registry.byName
	m := indexRoles(builtinRoles())
	for _, r := range []Role{
		{Name: "freezer", Permissions: Permissions{ManageFreezes: true}},
		{Name: "runop", Permissions: Permissions{TriggerJobs: true}},
		{Name: "both", Permissions: Permissions{TriggerJobs: true, ManageFreezes: true}},
	} {
		m[r.Name] = r
	}
	registry.byName = m
	registry.mu.Unlock()
	t.Cleanup(func() { registry.mu.Lock(); registry.byName = saved; registry.mu.Unlock() })

	all := []string{AllScopes}
	split := Identity{Grants: []RoleGrant{{Role: "freezer", Scopes: all}, {Role: "runop", Scopes: all}}}
	if split.GlobalAdminAll(PermTriggerJobs, PermManageFreezes) {
		t.Error("two every-agency grants, one permission each, passed for one")
	}
	if !split.GlobalAdmin(PermManageFreezes) || !split.GlobalAdmin(PermTriggerJobs) {
		t.Error("each permission alone should pass")
	}
	one := Identity{Grants: []RoleGrant{{Role: "both", Scopes: all}}}
	if !one.GlobalAdminAll(PermTriggerJobs, PermManageFreezes) || !one.CanAgencyAll("ag-fin", PermTriggerJobs, PermManageFreezes) {
		t.Error("one every-agency grant carrying both")
	}
	if one.GlobalAdminAll() {
		t.Error("no permission asked is not a yes")
	}

	fin := Identity{Grants: []RoleGrant{{Role: "both", Agency: "ag-fin", Scopes: []string{"web"}}}}
	if !fin.CanInAll("ag-fin", "web", PermTriggerJobs, PermManageFreezes) {
		t.Error("FIN's grant on web, on web")
	}
	if fin.CanInAll("ag-fin", "db", PermTriggerJobs, PermManageFreezes) {
		t.Error("FIN's grant on web passed for db (another scope)")
	}
	if fin.CanInAll("ag-tax", "web", PermTriggerJobs, PermManageFreezes) {
		t.Error("FIN's grant passed for TAX's web")
	}
	if fin.GlobalAdminAll(PermTriggerJobs, PermManageFreezes) || fin.CanAgencyAll("global", PermManageFreezes) {
		t.Error("an agency's grant passed for every agency")
	}
	if !fin.CanAgencyAll("ag-fin", PermManageFreezes) || fin.CanAgencyAll("ag-tax", PermManageFreezes) || fin.CanAgencyAll("", PermManageFreezes) {
		t.Error("CanAgencyAll on the grant's agency only")
	}
	splitFin := Identity{Grants: []RoleGrant{{Role: "freezer", Agency: "ag-fin", Scopes: []string{"web"}}, {Role: "runop", Agency: "ag-fin", Scopes: []string{"web"}}}}
	if splitFin.CanInAll("ag-fin", "web", PermTriggerJobs, PermManageFreezes) {
		t.Error("two FIN grants, one permission each, passed for one")
	}
}

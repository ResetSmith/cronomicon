package execspec_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/execspec"
)

// 2.6.3: a job may name inventory groups as its target. RunGroups is the one
// rule for which groups a run is limited to; it is read by the local runner,
// the manifest's target set and the manifest's --limit, so the three cannot
// say different things.
func TestRunGroups(t *testing.T) {
	const own = `["web","db"]`
	cases := []struct {
		name, override, host, stored string
		want                         string
	}{
		{"the job's own groups, with nothing picked for the run", "", "", own, "web,db"},
		{"groups picked for the run replace them", `{"groups":["cache"]}`, "", own, "cache"},
		{"a host subset picked for the run replaces them", `{"hosts":["web1"]}`, "", own, ""},
		{"a raw --limit replaces them", `{"ansibleLimit":"web:&staged"}`, "", own, ""},
		{"a target host replaces them", "", "web1", own, ""},
		{"an env override alone leaves them", `{"env":{"A":"b"}}`, "", own, "web,db"},
		{"none stored", "", "", "", ""},
		{"an empty list stored", "", "", "[]", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := strings.Join(execspec.RunGroups(tc.override, tc.host, tc.stored), ","); got != tc.want {
				t.Errorf("RunGroups = %q, want %q", got, tc.want)
			}
		})
	}
}

// The --limit an agent on its own inventory is handed carries the job's
// groups, and a stored value that cannot be read never becomes "no limit":
// that agent would run its whole inventory.
func TestRunLimitCarriesTheJobsGroups(t *testing.T) {
	if got := execspec.RunLimit("", "", `["web","db"]`); got != "web,db" {
		t.Errorf("limit = %q, want web,db", got)
	}
	if got := execspec.RunLimit(`{"ansibleLimit":"x:&y"}`, "", `["web"]`); got != "x:&y" {
		t.Errorf("a raw limit wins: got %q", got)
	}
	if got := execspec.RunLimit("", "web1", `["web"]`); got != "web1" {
		t.Errorf("a target host wins: got %q", got)
	}
	for _, unreadable := range []string{`{"web":1}`, `"web"`, `not json`, `[1,2]`} {
		got := execspec.RunLimit("", "", unreadable)
		if got == "" {
			t.Errorf("stored %s: the limit is empty, so the run would be the whole inventory", unreadable)
		}
		if !execspec.ValidName(got) {
			t.Errorf("stored %s: the limit %q is not one plain name", unreadable, got)
		}
	}
	if _, err := execspec.ParseTargetGroups(`{"web":1}`); err == nil {
		t.Errorf("a stored value that is no list of names must be an error, not none")
	}
}

// A group the scope's inventory does not hold fails the run with a reason and
// never widens it: not when it is the run's only group (nothing would be left
// "requested"), and not beside a group that is still there.
func TestResolveRunDoesNotWidenWhenAGroupIsGone(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "gone.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := db.Migrate(pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	scopeID := db.NewID()
	exec(`INSERT INTO scopes(id,name,source,created_at,projection_status) VALUES (?,'Prod','git','t','ok')`, scopeID)
	for _, h := range []string{"web1", "web2", "db1"} {
		exec(`INSERT INTO scope_hosts(scope_id,host) VALUES (?,?)`, scopeID, h)
		exec(`INSERT INTO ssh_hosts(id,hostname,port,username,auth_key_env_var,created_at) VALUES (?,?,22,'deploy','','t')`, db.NewID(), h)
	}
	exec(`INSERT INTO scope_groups(scope_id,name) VALUES (?,'web')`, scopeID)
	exec(`INSERT INTO scope_group_hosts(scope_id,group_name,host) VALUES (?,'web','web1')`, scopeID)
	exec(`INSERT INTO scope_group_hosts(scope_id,group_name,host) VALUES (?,'web','web2')`, scopeID)
	// A scope that lists no groups: its hosts are in a runner's own inventory.
	exec(`INSERT INTO scopes(id,name,source,created_at,projection_status) VALUES (?,'Local','git','t','ok')`, db.NewID())
	owner := ownerOf(t, pool, "Prod")

	failed := func(ts []execspec.Target) (ok []string, bad []string) {
		for _, tg := range ts {
			if tg.ResolveErr != "" {
				bad = append(bad, tg.Name+": "+tg.ResolveErr)
			} else {
				ok = append(ok, tg.Name)
			}
		}
		return ok, bad
	}

	// The only group is gone: no host is run, and the run has a failed target.
	targets, limit, err := execspec.ResolveRun(ctx, pool, owner, "Prod", "", nil, execspec.RunGroups("", "", `["retired"]`))
	if err != nil {
		t.Fatal(err)
	}
	ok, bad := failed(targets)
	if len(ok) != 0 {
		t.Errorf("a run whose only group is gone ran on %v", ok)
	}
	if len(bad) != 1 || !strings.Contains(bad[0], "retired") || !strings.Contains(bad[0], "does not widen") {
		t.Errorf("failed targets = %v, want one that names the group and says the run does not widen", bad)
	}
	if limit != "retired" {
		t.Errorf("limit = %q: Ansible must still be handed the name, which matches nothing", limit)
	}

	// One of two is gone: the group that is there runs, the other is a failure.
	targets, _, err = execspec.ResolveRun(ctx, pool, owner, "Prod", "", nil, []string{"web", "retired"})
	if err != nil {
		t.Fatal(err)
	}
	ok, bad = failed(targets)
	if strings.Join(ok, ",") != "web1,web2" || len(bad) != 1 {
		t.Errorf("ran %v, failed %v; want web1,web2 and one failure", ok, bad)
	}

	// Stored groups that cannot be read: nothing runs, and it says why.
	targets, _, err = execspec.ResolveRun(ctx, pool, owner, "Prod", "", nil, execspec.RunGroups("", "", `not json`))
	if err != nil {
		t.Fatal(err)
	}
	ok, bad = failed(targets)
	if len(ok) != 0 || len(bad) != 1 || !strings.Contains(bad[0], "could not be read") {
		t.Errorf("unreadable groups: ran %v, failed %v", ok, bad)
	}

	// MissingGroups: known only where the scope lists groups.
	if missing, known, err := execspec.MissingGroups(ctx, pool, owner, "Prod", []string{"web", "retired"}); err != nil || !known || len(missing) != 1 || missing[0] != "retired" {
		t.Errorf("MissingGroups(Prod) = %v known=%v err=%v", missing, known, err)
	}
	if missing, known, err := execspec.MissingGroups(ctx, pool, ownerOf(t, pool, "Local"), "Local", []string{"web"}); err != nil || known || len(missing) != 0 {
		t.Errorf("a scope that lists no groups has no membership to ask about: %v known=%v err=%v", missing, known, err)
	}
	// There, a shell run of the group runs nothing (never the scope), and the
	// names pass to the runner's own inventory as its --limit.
	targets, limit, err = execspec.ResolveRun(ctx, pool, ownerOf(t, pool, "Local"), "Local", "", nil, []string{"web"})
	if err != nil || len(targets) != 0 || limit != "web" {
		t.Errorf("local-inventory scope: targets %v limit %q err %v", targets, limit, err)
	}
}

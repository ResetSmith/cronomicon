package api

import (
	"context"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/gitlab"
)

// 2.6.1 HO3: gitlab.ComposeInputOf is the editor's input built from a row:
// what the return's mark asks the editor about, and the revision a return
// records. It must write every field the editor's input has, or a field
// added to the editor would be judged as absent and dropped from the
// revision, as HO0a found the job detail did. The owner is the one field it
// leaves out (an edit keeps the definition's).
func TestHO3_TheComposeInputHasEveryFieldOfTheEditors(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "ho3.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(pool); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO agencies (id, name, created_at) VALUES ('ag-a', 'A', 't')`,
		// The job names target groups (2.6.3): targetGroups is the one key
		// written only when it has a value, since written empty it would move
		// the digest of every return mark judged before the upgrade
		// (gitlab.ReturnDigest). TestHO3_AJobWithNoGroupsOmitsTheKey holds
		// the other half.
		`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, created_at, owner_agency, script_ref, target_groups)
		 VALUES ('j', 'job', 'cronomicon', 'bash', 'true', 'hosts', 1, 't', 'ag-a', 'play', '["web"]')`,
		`INSERT INTO workflows (uid, name, source, steps, enabled, created_at, owner_agency) VALUES ('w', 'flow', 'cronomicon', '[]', 1, 't', 'ag-a')`,
		`INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency, created_at) VALUES ('s', 'night', 'cronomicon', '0 2 * * *', 'h', 'ag-a', 't')`,
	} {
		if _, err := pool.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	for _, c := range []struct {
		kind, uid string
		input     any
	}{
		{"job", "j", jobComposeInput{}},
		{"workflow", "w", workflowComposeInput{}},
		{"schedule", "s", scheduleInput{}},
	} {
		in, why, err := gitlab.ComposeInputOf(context.Background(), pool, c.kind, c.uid)
		if err != nil || why != "" {
			t.Fatalf("%s: %v %s", c.kind, err, why)
		}
		var got []string
		for k := range in {
			got = append(got, k)
		}
		sort.Strings(got)
		var want []string
		for _, k := range tagNames(reflect.TypeOf(c.input), "json") {
			if k != "ownerAgency" {
				want = append(want, k)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the %s's compose input built from its row has keys\n  %v\nthe editor's input has\n  %v", c.kind, got, want)
		}
	}
}

// 2.6.3: a job that names no target groups is written without the key, so the
// input of a definition from before the upgrade is byte for byte what it was
// and a return mark judged then still matches (gitlab.ReturnDigest).
func TestHO3_AJobWithNoGroupsOmitsTheKey(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "ho3b.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(pool); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO agencies (id, name, created_at) VALUES ('ag-a', 'A', 't')`,
		`INSERT INTO jobs (uid, name, source, run_type, command, scope, enabled, created_at, owner_agency, script_ref)
		 VALUES ('j', 'job', 'cronomicon', 'bash', 'true', 'hosts', 1, 't', 'ag-a', 'play')`,
	} {
		if _, err := pool.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	in, why, err := gitlab.ComposeInputOf(context.Background(), pool, "job", "j")
	if err != nil || why != "" {
		t.Fatalf("%v %s", err, why)
	}
	if _, has := in["targetGroups"]; has {
		t.Errorf("a job with no target groups writes the key: %v", in["targetGroups"])
	}
	if _, err := pool.Exec(`UPDATE jobs SET target_groups = 'not json' WHERE uid = 'j'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitlab.ComposeInputOf(context.Background(), pool, "job", "j"); err == nil {
		t.Errorf("stored groups that cannot be read must be an error, not an input with no groups")
	}
}

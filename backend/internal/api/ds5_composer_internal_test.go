package api

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/repoid"
	"github.com/ResetSmith/cronomicon/internal/workflow"
)

// 2.6.0 DS-5 for the composer: a workflow step's job, as the save authorizes
// it (stepJobRow), and a definition's scheduleRef (scheduleRefQuery) find
// exactly what 2.5.9 found (ds5_oracle259_internal_test.go) in every
// arrangement DS-3 allows. The places: the agency B's in-app definition and its
// repository's file, another agency C's of each, and the built-in agency's
// in-app one, each absent, live, disabled (jobs) or in the recycle bin; the
// composed workflow's agency B, C, the built-in one, or none (the lookup across
// agencies, where the order stays); every shape of reference.

type ds5ComposerSlot struct{ uid, source, owner, repo string }

// Who saves: a global administrator, and a composer of the agency B alone.
var (
	ds5GlobalAdmin = auth.Identity{Email: "root@test", Grants: []auth.RoleGrant{{Role: "admin", Scopes: []string{auth.AllScopes}}}}
	ds5ComposerOfB = auth.Identity{Email: "b@test", Grants: []auth.RoleGrant{{Role: "admin", Agency: "ag-b", Scopes: []string{"b-hosts"}}}}
)

var ds5ComposerSlots = []ds5ComposerSlot{
	{"u-ab", "cronomicon", "ag-b", ""},
	{"u-gb", "git", "ag-b", "repo-b"},
	{"u-ac", "cronomicon", "ag-c", ""},
	{"u-gc", "git", "ag-c", "repo-c"},
	{"u-ag", "cronomicon", "global", ""},
}

func ds5ComposerArrangements(states func(int) []int) [][]int {
	out := [][]int{{}}
	for i := range ds5ComposerSlots {
		var next [][]int
		for _, a := range out {
			for _, st := range states(i) {
				next = append(next, append(append([]int{}, a...), st))
			}
		}
		out = next
	}
	return out
}

// 0 absent, 1 live, 2 disabled, 3 binned.
func ds5ComposerSeedPool(t *testing.T) *sql.DB {
	t.Helper()
	pool, err := db.Open(filepath.Join(t.TempDir(), "ds5.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ClosePool(t, pool) })
	if err := db.Migrate(pool); err != nil {
		t.Fatal(err)
	}
	// The roles as the database holds them: the compiled-in fallback's admin
	// predates compose.
	if err := auth.RefreshRoles(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO agencies (id, name, created_at) VALUES ('ag-b', 'B', 't'), ('ag-c', 'C', 't')`,
		`INSERT INTO git_repos (id, agency_id, url, branch) VALUES ('repo-b', 'ag-b', 'u', 'main'), ('repo-c', 'ag-c', 'u', 'main')`,
	} {
		if _, err := pool.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	return pool
}

func TestDS5_TheComposerFindsAStepsJobAsBefore(t *testing.T) {
	pool := ds5ComposerSeedPool(t)
	s := &Server{db: pool}
	states := func(i int) []int {
		if i < 2 {
			return []int{0, 1, 2, 3}
		}
		return []int{0, 1, 3}
	}
	refs := []workflow.StepRef{{Name: "x"}, {Name: "x", Source: "git"}, {Name: "x", Source: "cronomicon"}, {Name: "x", UID: "u-none"}}
	for _, sl := range ds5ComposerSlots {
		refs = append(refs, workflow.StepRef{Name: "x", UID: sl.uid})
	}
	compared, illegal := 0, 0
	for _, arr := range ds5ComposerArrangements(states) {
		if _, err := pool.Exec(`DELETE FROM jobs WHERE name = 'x'`); err != nil {
			t.Fatal(err)
		}
		legal := true
		for i, sl := range ds5ComposerSlots {
			if arr[i] == 0 {
				continue
			}
			enabled, deleted, owner, repo := 1, any(nil), any(sl.owner), any(nil)
			if arr[i] == 2 {
				enabled = 0
			}
			if arr[i] == 3 {
				deleted = "2026-01-01T00:00:00Z"
			}
			if sl.source == "git" {
				owner, repo = nil, sl.repo
			}
			// Each slot's own scope, so the answer says which row it was.
			if _, err := pool.Exec(`INSERT INTO jobs (uid, name, source, run_type, command, enabled, scope, synced_at, owner_agency, repo_id, deleted_at)
			                        VALUES (?, 'x', ?, 'bash', 'true', ?, ?, 't', ?, ?, ?)`,
				sl.uid, sl.source, enabled, "scope-"+sl.uid, owner, repo, deleted); err != nil {
				t.Fatal(err)
			}
			for j, g := range ds5ComposerSlots {
				if arr[j] != 0 && sl.source == "cronomicon" && g.source == "git" && execspec.NameConflicts(sl.source, sl.owner, g.source, g.owner) {
					legal = false
				}
			}
		}
		if !legal {
			illegal++
			continue
		}
		for _, agency := range []string{"ag-b", "ag-c", "global", ""} {
			home := context.WithValue(context.Background(), composeAgencyKey{}, agency)
			// A global administrator's save reads as 2.5.9 did (a repair names
			// another agency's jobs by name).
			ctx := auth.WithIdentity(home, ds5GlobalAdmin)
			for _, ref := range refs {
				gs, ga, gok := s.stepJobRow(ctx, ref)
				ws, wa, wok := s.stepJobRow259(ctx, ref)
				compared++
				if gs != ws || ga != wa || gok != wok {
					t.Errorf("%v, agency %q, %+v: got %v %q %v, want %v %q %v", arr, agency, ref, gs, ga, gok, ws, wa, wok)
				}
				// A STORED graph (asStoredGraph; 2.6.0, the review of DS3a): a
				// step by name is its workflow's own agency's job or no job,
				// never another agency's; a pin, and a workflow with no agency,
				// read as above.
				ss, sa, sok := s.stepJobRow(context.WithValue(ctx, storedGraphKey{}, true), ref)
				wantOK := gok && (ref.UID != "" || agency == "" || ga == agency)
				if sok != wantOK || (sok && (ss != gs || sa != ga)) {
					t.Errorf("%v, agency %q, %+v, of a stored graph: got %v %q %v, want found %v (as saved: %v %q %v)",
						arr, agency, ref, ss, sa, sok, wantOK, gs, ga, gok)
				}
				// Anyone else's save (2.6.0, question 283): a step by name is
				// the workflow's own agency's job or unknown; a pin as before.
				// With no home it is read among the agencies the caller
				// composes on: here B alone, which holds at most one live row
				// of the name (DS-3), the one of the source the step states.
				cs, ca, cok := s.stepJobRow(auth.WithIdentity(home, ds5ComposerOfB), ref)
				switch {
				case ref.UID != "" || agency != "":
					want := gok && (ref.UID != "" || ga == agency)
					if cok != want || (cok && (cs != gs || ca != ga)) {
						t.Errorf("%v, agency %q, %+v, a composer's save: got %v %q %v, want found %v (a global administrator's: %v %q %v)",
							arr, agency, ref, cs, ca, cok, want, gs, ga, gok)
					}
				default:
					wantScope := ""
					for i, sl := range ds5ComposerSlots[:2] { // B's two places
						if (arr[i] == 1 || arr[i] == 2) && (ref.Source == "" || ref.Source == sl.source) {
							wantScope = "scope-" + sl.uid
						}
					}
					if cok != (wantScope != "") || (cok && (cs.String != wantScope || ca != "ag-b")) {
						t.Errorf("%v, no home, %+v, a composer of B's save: got %v %q %v, want scope %q of ag-b",
							arr, ref, cs, ca, cok, wantScope)
					}
				}
				// And a request with nobody behind it finds nothing by name.
				if _, _, nok := s.stepJobRow(home, ref); nok != (cok && (ref.UID != "" || agency != "")) {
					t.Errorf("%v, agency %q, %+v, with no identity: found %v", arr, agency, ref, nok)
				}
			}
		}
		if t.Failed() {
			return
		}
	}
	t.Logf("compared %d lookups over the legal arrangements (%d forbidden ones left out)", compared, illegal)
}

func TestDS5_AScheduleRefFindsItsScheduleAsBefore(t *testing.T) {
	pool := ds5ComposerSeedPool(t)
	states := func(int) []int { return []int{0, 1, 3} }
	compared, illegal := 0, 0
	for _, arr := range ds5ComposerArrangements(states) {
		if _, err := pool.Exec(`DELETE FROM schedules WHERE name = 'x'`); err != nil {
			t.Fatal(err)
		}
		// A schedule is one per agency across both sources, the index of
		// 1890: an arrangement it refuses is not a database there can be.
		ok := true
		for i, sl := range ds5ComposerSlots {
			if arr[i] == 0 {
				continue
			}
			deleted, repo := any(nil), any(nil)
			if arr[i] == 3 {
				deleted = "2026-01-01T00:00:00Z"
			}
			if sl.source == "git" {
				repo = sl.repo
			}
			if _, err := pool.Exec(`INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency, repo_id, deleted_at)
			                        VALUES (?, 'x', ?, ?, 'h', ?, ?, ?)`, sl.uid, sl.source, "0 0 * * * "+sl.uid, sl.owner, repo, deleted); err != nil {
				ok = false
				break
			}
		}
		if !ok {
			illegal++
			continue
		}
		for _, c := range []struct{ agency, home string }{{"ag-b", "repo-b"}, {"ag-c", "repo-c"}, {"global", repoid.Global}} {
			read := func(q string) string {
				var uid sql.NullString
				var cron, env, a, b, iv, sk, on sql.NullString
				if err := pool.QueryRow(q, "x", c.home, repoid.Global, c.agency).Scan(&uid, &cron, &env, &a, &b, &iv, &sk, &on); err != nil {
					return "none"
				}
				return uid.String
			}
			compared++
			if got, want := read(scheduleRefQuery), read(scheduleRef259Query); got != want {
				t.Errorf("%v, agency %s: got %s, want %s", arr, c.agency, got, want)
			}
		}
	}
	if illegal == 0 {
		t.Error("no arrangement was refused by the index: the grid does not reach the forbidden pair")
	}
	t.Logf("compared %d lookups (%d arrangements the index refuses left out)", compared, illegal)
}

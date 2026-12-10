package runner

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/runref"
)

// TestClaimResolvesKeysAsTheResolverDoes is RK2's property test (the plan's
// review item 8). The claim resolves a key's LABEL to a row in SQL
// (execspec.AssignmentRuleSQL), three times over, where delivery resolves it in
// Go (runref.lookupKeyID, pickOwned) and then asks execspec.RunnerMayHoldKey.
// Over every arrangement of up to three keys sharing one label — each owned by
// alpha, beta, the built-in agency or an agency that no longer exists, shared
// or not into alpha, unrestricted, restricted, or restricted and assigned to
// the runner — for a run of alpha and a run of alpha and beta, and for each of
// the three ways a run names a key, the claim must:
//
//   - refuse exactly when the resolver picks one key the runner may not hold;
//   - pass when the resolver picks none or finds two (the manifest then fails
//     the run with the resolver's error: the claim may be looser, never
//     stricter).
//
// The 1220 migration test's method: enumerate rather than hand-pick.
func TestClaimResolvesKeysAsTheResolverDoes(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	insertAgencyRow(t, svc, "a1", "alpha")
	insertAgencyRow(t, svc, "a2", "beta")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := svc.db.Exec(q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	insertRunner(t, svc, "r1", "r1", "online", []string{"bash"})
	addRunnerAgency(t, svc, "r1", "a1")

	type keyState struct {
		owner                string // a1, a2, global, ag-gone
		sharedIntoAlpha      bool
		restricted, assigned bool
	}
	var states []keyState
	for _, owner := range []string{"a1", "a2", "global", "ag-gone"} {
		for _, shared := range []bool{false, true} {
			if shared && owner == "a1" {
				continue // its own agency already
			}
			for _, ra := range [][2]bool{{false, false}, {true, false}, {true, true}} {
				states = append(states, keyState{owner, shared, ra[0], ra[1]})
			}
		}
	}
	// Arrangements: up to three keys of ONE label, distinct owners (the store
	// is unique on label and owner).
	var arrangements [][]keyState
	var grow func(from int, cur []keyState)
	grow = func(from int, cur []keyState) {
		if len(cur) > 0 {
			arrangements = append(arrangements, append([]keyState(nil), cur...))
		}
		if len(cur) == 3 {
			return
		}
		for i := from; i < len(states); i++ {
			dup := false
			for _, k := range cur {
				dup = dup || k.owner == states[i].owner
			}
			if !dup {
				grow(i+1, append(cur, states[i]))
			}
		}
	}
	grow(0, nil)

	sources := map[string]func(){
		"connect-as": func() { exec(`UPDATE runs SET ssh_credential = 'deploy' WHERE id = 'run'`) },
		"declared": func() {
			exec(`INSERT INTO reference_bindings (owner_kind, owner_source, owner_name, owner_uid, ref_kind, ref_name, created_at)
			      VALUES ('job', 'cronomicon', 'twin', 'uid-j', 'key', 'deploy', 't')`)
		},
		"per-run": func() {
			exec(`UPDATE runs SET override_json = '{"references":[{"kind":"key","name":"deploy"}]}' WHERE id = 'run'`)
		},
	}
	rule := execspec.AssignmentRuleSQL("r", "'r1'")
	checked, refused, disagreements := 0, 0, 0
	for ai, arr := range arrangements {
		for _, runAgencies := range [][]string{{"alpha"}, {"alpha", "beta"}} {
			for srcName, src := range sources {
				for _, q := range []string{`DELETE FROM runs`, `DELETE FROM runner_keys`, `DELETE FROM reference_bindings`,
					`DELETE FROM ssh_credential_agencies`, `DELETE FROM ssh_credentials`} {
					exec(q)
				}
				for i, k := range arr {
					id := fmt.Sprintf("k%d", i)
					exec(`INSERT INTO ssh_credentials (id, label, source, created_at, owner_agency, runner_restricted) VALUES (?, 'deploy', 'stored', 't', ?, ?)`,
						id, k.owner, k.restricted)
					// Membership: its owner's (when it is a live agency), and alpha's
					// when shared. The built-in agency's key is born in it.
					if k.owner == "a1" || k.owner == "a2" {
						exec(`INSERT INTO ssh_credential_agencies (credential_id, agency_id) VALUES (?, ?)`, id, k.owner)
					}
					if k.sharedIntoAlpha {
						exec(`INSERT OR IGNORE INTO ssh_credential_agencies (credential_id, agency_id) VALUES (?, 'a1')`, id)
					}
					if k.assigned {
						exec(`INSERT INTO runner_keys (credential_id, runner_id, granted_at) VALUES (?, 'r1', 't')`, id)
					}
				}
				aj := `["` + runAgencies[0] + `"]`
				if len(runAgencies) == 2 {
					aj = `["alpha","beta"]`
				}
				exec(`INSERT INTO runs (id, job_name, job_source, job_uid, run_type, agencies_json, status, triggered_by, trigger_kind, executor, created_at)
				      VALUES ('run', 'twin', 'cronomicon', 'uid-j', 'bash', ?, 'queued', 'test', 'manual', 'runner', 't')`, aj)
				src()

				// The oracle: what delivery would do.
				id, found, err := runref.LookupEntityID(ctx, svc.db, runref.KindKey, "deploy", "", runAgencies)
				wantPass := true
				switch {
				case errors.Is(err, runref.ErrAmbiguousReference):
				case err != nil:
					t.Fatalf("LookupEntityID: %v", err)
				case found:
					may, merr := execspec.RunnerMayHoldKey(ctx, svc.db, "r1", id)
					if merr != nil {
						t.Fatal(merr)
					}
					wantPass = may
				}
				var gotPass bool
				if err := svc.db.QueryRow(`SELECT ` + rule + ` FROM runs r WHERE r.id = 'run'`).Scan(&gotPass); err != nil {
					t.Fatalf("claim fragment: %v", err)
				}
				checked++
				if !gotPass {
					refused++
				}
				if gotPass != wantPass {
					disagreements++
					if disagreements <= 10 {
						t.Errorf("arrangement %d %+v, run %v, %s: claim passes=%v, delivery would pass=%v (resolver found=%v id=%q err=%v)",
							ai, arr, runAgencies, srcName, gotPass, wantPass, found, id, err)
					}
				}
			}
		}
	}
	if refused == 0 || refused == checked {
		t.Fatalf("%d of %d refused: the enumeration does not exercise both answers", refused, checked)
	}
	t.Logf("%d arrangements, %d checks, %d refused, %d disagreements", len(arrangements), checked, refused, disagreements)
}

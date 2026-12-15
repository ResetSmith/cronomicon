package workflow

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/execspec"
)

// 2.6.0 DS-5: no reference changes what it resolves to. The order between the
// two sources is deleted within an agency (DS-4), and in a database where no
// agency holds a name in both sources (DS-3, which the start guard and every
// writer hold) the code finds exactly the definition the 2.5.9 walk found
// (ds5_oracle259_internal_test.go, kept verbatim).
//
// Every arrangement of one name over the places it can be held is tried: the
// home agency B's job built in the app and its repository's file, another
// agency C's of each, the built-in agency's in-app one (and, for workflows,
// its leftover repository's), each absent, live, disabled or in the recycle
// bin; against every kind of home (an in-app workflow of B, a Git workflow of
// B's repository, one of the built-in agency, none, a repository that is
// gone) and every shape of reference (a name; a name with each jobSource,
// question 276's statement; a pin to each slot's uid, and to none). An
// arrangement DS-3 forbids is not compared: where the home agency's own two
// places both hold the name the code must refuse, never choose.

type ds5Slot struct {
	uid, source, owner, repo string
}

// The slots, and the agency each counts as for DS-3 (NameConflicts).
var ds5JobSlots = []ds5Slot{
	{"u-ab", "cronomicon", "ag-b", ""},
	{"u-gb", "git", "ag-b", "repo-b"},
	{"u-ac", "cronomicon", "ag-c", ""},
	{"u-gc", "git", "ag-c", "repo-c"},
	{"u-ag", "cronomicon", "global", ""},
}

var ds5WorkflowSlots = append(append([]ds5Slot{}, ds5JobSlots...), ds5Slot{"u-gg", "git", "global", ""})

const (
	ds5Absent = iota
	ds5Live
	ds5Disabled
	ds5Binned
)

// ds5States: the home agency's slots take every state; the others absent,
// live or binned (disabled is binned's twin wherever another agency's row is
// read: both stop a search, and both count).
func ds5States(slot int) []int {
	if slot < 2 {
		return []int{ds5Absent, ds5Live, ds5Disabled, ds5Binned}
	}
	return []int{ds5Absent, ds5Live, ds5Binned}
}

func ds5Arrangements(n int) [][]int {
	out := [][]int{{}}
	for i := range n {
		var next [][]int
		for _, a := range out {
			for _, st := range ds5States(i) {
				next = append(next, append(append([]int{}, a...), st))
			}
		}
		out = next
	}
	return out
}

// ds5Legal is DS-3: no present in-app row conflicts with a present Git row.
func ds5Legal(slots []ds5Slot, arr []int) bool {
	for i, a := range slots {
		for j, g := range slots {
			if arr[i] == ds5Absent || arr[j] == ds5Absent || a.source != "cronomicon" || g.source != "git" {
				continue
			}
			if execspec.NameConflicts(a.source, a.owner, g.source, g.owner) {
				return false
			}
		}
	}
	return true
}

type ds5Home struct {
	name, home, wfSource string
	homeAgencyB          bool // the home agency is B: B's two places are the ones searched
}

var ds5Homes = []ds5Home{
	{"B's in-app workflow", AgencyHome("ag-b"), "cronomicon", true},
	{"B's Git workflow", "repo-b", "git", true},
	{"the built-in agency's in-app workflow", AgencyHome("global"), "cronomicon", false},
	{"no home, in-app", "", "cronomicon", false},
	{"no home, Git", "", "git", false},
	{"a repository that is gone", "repo-gone", "git", false},
}

func (f *homeFixture) ds5Seed(table string, slots []ds5Slot, arr []int) {
	f.t.Helper()
	f.exec(`DELETE FROM ` + table + ` WHERE name = 'x'`)
	for i, sl := range slots {
		if arr[i] == ds5Absent {
			continue
		}
		enabled, deleted := 1, any(nil)
		switch arr[i] {
		case ds5Disabled:
			enabled = 0
		case ds5Binned:
			deleted = "2026-01-01T00:00:00Z"
		}
		owner, repo := any(sl.owner), any(nil)
		if sl.source == "git" {
			if table == "jobs" {
				owner = nil // a Git job's agency is its repository's
			}
			if sl.repo != "" {
				repo = sl.repo
			}
		}
		if table == "jobs" {
			f.exec(`INSERT INTO jobs (uid, name, source, run_type, command, concurrency_policy, enabled, scope, synced_at,
			                          owner_agency, repo_id, deleted_at)
			        VALUES (?, 'x', ?, 'bash', 'true', 'Allow', ?, '', 't', ?, ?, ?)`,
				sl.uid, sl.source, enabled, owner, repo, deleted)
		} else {
			f.exec(`INSERT INTO workflows (uid, name, source, steps, enabled, synced_at, owner_agency, repo_id, deleted_at)
			        VALUES (?, 'x', ?, '[]', ?, 't', ?, ?, ?)`,
				sl.uid, sl.source, enabled, owner, repo, deleted)
		}
	}
}

func TestDS5_AStepsJobResolvesAsBefore(t *testing.T) {
	f := newHomeFixture(t)
	ctx := context.Background()
	refs := []StepRef{{Name: "x"}, {Name: "x", Source: "git"}, {Name: "x", Source: "cronomicon"}, {Name: "x", UID: "u-none"}}
	for _, sl := range ds5JobSlots {
		refs = append(refs, StepRef{Name: "x", UID: sl.uid})
	}
	compared, refused := 0, 0
	for _, arr := range ds5Arrangements(len(ds5JobSlots)) {
		f.ds5Seed("jobs", ds5JobSlots, arr)
		legal := ds5Legal(ds5JobSlots, arr)
		bothOfB := arr[0] != ds5Absent && arr[1] != ds5Absent
		for _, h := range ds5Homes {
			for _, ref := range refs {
				gotSrc, gotJD, gotOK := f.e.resolveJobDef(ctx, ref, h.wfSource, h.home)
				if !legal {
					if h.homeAgencyB && bothOfB && ref.UID == "" && ref.Source == "" {
						refused++
						if !gotOK || gotJD.unavailable == "" {
							t.Errorf("%v, %s, %+v: B holds the name in both places and the step was not refused: %q %+v %v",
								arr, h.name, ref, gotSrc, gotJD, gotOK)
						}
					}
					continue
				}
				wantSrc, wantJD, wantOK := f.e.resolveJobDef259(ctx, ref, h.wfSource, h.home)
				compared++
				if gotSrc != wantSrc || gotOK != wantOK || !reflect.DeepEqual(gotJD, wantJD) {
					t.Errorf("%v, %s, %+v:\n got  %q %v %+v\n want %q %v %+v",
						arr, h.name, ref, gotSrc, gotOK, gotJD, wantSrc, wantOK, wantJD)
				}
			}
		}
		if t.Failed() {
			return
		}
	}
	t.Logf("compared %d resolutions, %d refusals of a forbidden arrangement", compared, refused)
}

func TestDS5_ASubWorkflowStepResolvesAsBefore(t *testing.T) {
	f := newHomeFixture(t)
	ctx := context.Background()
	refs := []WorkflowRef{{Name: "x"}, {Name: "x", UID: "u-none"}}
	for _, sl := range ds5WorkflowSlots {
		refs = append(refs, WorkflowRef{Name: "x", UID: sl.uid})
	}
	homes := append(append([]ds5Home{}, ds5Homes...), ds5Home{"no home, no source", "", "", false})
	compared, refused := 0, 0
	for _, arr := range ds5Arrangements(len(ds5WorkflowSlots)) {
		f.ds5Seed("workflows", ds5WorkflowSlots, arr)
		legal := ds5Legal(ds5WorkflowSlots, arr)
		bothOfB := arr[0] != ds5Absent && arr[1] != ds5Absent
		for _, h := range homes {
			for _, ref := range refs {
				type res struct {
					src   string
					steps []Step
					id    int64
					home  string
					ok    bool
				}
				var got, want res
				got.src, got.steps, got.id, got.home, got.ok = f.e.loadChildWorkflow(ctx, ref, h.wfSource, h.home)
				if !legal {
					if h.homeAgencyB && bothOfB && ref.UID == "" {
						refused++
						if got.ok {
							t.Errorf("%v, %s, %+v: B holds the name in both places and a child was chosen: %+v", arr, h.name, ref, got)
						}
					}
					continue
				}
				want.src, want.steps, want.id, want.home, want.ok = f.e.loadChildWorkflow259(ctx, ref, h.wfSource, h.home)
				compared++
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%v, %s, %+v:\n got  %+v\n want %+v", arr, h.name, ref, got, want)
				}
			}
		}
		if t.Failed() {
			return
		}
	}
	t.Logf("compared %d resolutions, %d refusals of a forbidden arrangement", compared, refused)
}

// The grid is only as good as its arrangements: a legal one with B's file and
// C's in-app job of the name (the cross-agency case the order still decides
// where no agency is known), and the forbidden one, are both in it.
func TestDS5_TheGridHoldsTheCasesThatMatter(t *testing.T) {
	var crossAgency, forbidden bool
	for _, arr := range ds5Arrangements(len(ds5JobSlots)) {
		legal := ds5Legal(ds5JobSlots, arr)
		if legal && arr[1] == ds5Live && arr[2] == ds5Live {
			crossAgency = true
		}
		if !legal && arr[0] == ds5Live && arr[1] == ds5Live {
			forbidden = true
		}
	}
	if !crossAgency || !forbidden {
		t.Fatal(fmt.Sprintf("the grid lacks a case: cross-agency %v, forbidden %v", crossAgency, forbidden))
	}
}

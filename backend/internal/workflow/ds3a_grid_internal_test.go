package workflow

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/notices"
)

// 2.6.0 DS3a (DS-10): the check behind the notice workflow_spans_agencies and
// the save refusal crosses_agencies (notices.SpanningWorkflows) reads a step
// as the engine reads it, and a pin names the job the engine ran.
//
// The arrangements are DS-5's (ds5_order_internal_test.go): one name over the
// places it can be held, B's in the app and in its repository, C's of each,
// the built-in agency's, each absent, live, disabled or in the recycle bin;
// the forbidden ones included, where the engine refuses and the check must
// count nothing. Against every workflow built in the app that can name it: one
// of B, of C, of the built-in agency, with every shape of reference.
//
// The check is asked through SpanningWorkflows itself. So that it says which
// agencies it counted, every workflow also runs an ANCHOR, a job of an agency
// of its own (M) pinned by identity: the workflow is listed exactly when the
// step under test is counted, with the agency it was counted for.

type ds3aWorkflow struct {
	uid, owner, steps string
	rowid             int64
}

// ds3aNames reads the agencies' names: the check lists names.
func (f *homeFixture) ds3aNames() map[string]string {
	f.t.Helper()
	rows, err := f.e.db.Query(`SELECT id, name FROM agencies`)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			f.t.Fatal(err)
		}
		out[id] = name
	}
	return out
}

func (f *homeFixture) ds3aAnchor() {
	f.t.Helper()
	f.exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-m', 'M', 't')`)
	f.exec(`INSERT INTO jobs (uid, name, source, run_type, command, concurrency_policy, enabled, scope, synced_at, owner_agency)
	        VALUES ('u-anchor', 'anchor', 'cronomicon', 'bash', 'true', 'Allow', 1, '', 't', 'ag-m')`)
}

const ds3aAnchorStep = `{"type":"job","name":"anchor","jobUid":"u-anchor"}`

func (f *homeFixture) ds3aRoot(uid, owner, step string) ds3aWorkflow {
	f.t.Helper()
	w := ds3aWorkflow{uid: uid, owner: owner, steps: "[" + ds3aAnchorStep + "," + step + "]"}
	f.exec(`INSERT INTO workflows (uid, name, source, steps, enabled, synced_at, owner_agency)
	        VALUES (?, ?, 'cronomicon', ?, 1, 't', ?)`, uid, "root-"+uid, w.steps, owner)
	if err := f.e.db.QueryRow(`SELECT rowid FROM workflows WHERE uid = ?`, uid).Scan(&w.rowid); err != nil {
		f.t.Fatal(err)
	}
	return w
}

// ds3aSpanning is what the check lists: a workflow's uid to the agencies' names.
func (f *homeFixture) ds3aSpanning(ctx context.Context) map[string]string {
	f.t.Helper()
	spanning, err := notices.SpanningWorkflows(ctx, f.e.db)
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[string]string{}
	for _, w := range spanning {
		out[w.UID] = w.Agencies
	}
	return out
}

// ds3aEngineAgencies is the engine's reading of a workflow: the agencies of
// the jobs it finds for the graph's steps (resolveJobDef), sub-workflows
// followed as it follows them (loadChildWorkflow, to the depth it descends).
// A job in the recycle bin, a name that finds none or more than one, and a pin
// to nothing are no job.
func (f *homeFixture) ds3aEngineAgencies(ctx context.Context, w ds3aWorkflow, names map[string]string) string {
	f.t.Helper()
	set := map[string]bool{}
	var walk func(steps []Step, src, home string, depth int)
	walk = func(steps []Step, src, home string, depth int) {
		for _, ref := range collectStepRefs(steps) {
			_, jd, ok := f.e.resolveJobDef(ctx, ref, src, home)
			if !ok || jd.uid == "" || jd.unavailable == reasonJobBinned {
				continue
			}
			name := names[jd.agency]
			if name == "" {
				name = jd.agency
			}
			set[name] = true
		}
		if depth >= MaxWorkflowDepth {
			return
		}
		for _, ref := range collectWorkflowRefs(steps) {
			if csrc, csteps, _, chome, ok := f.e.loadChildWorkflow(ctx, ref, src, home); ok {
				walk(csteps, csrc, chome, depth+1)
			}
		}
	}
	steps, err := ParseSteps(w.steps)
	if err != nil {
		f.t.Fatal(err)
	}
	walk(steps, "cronomicon", f.e.Home(ctx, w.rowid), 0)
	if len(set) < 2 {
		return "" // one agency's, or none's: the check lists nothing
	}
	var out []string
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

func TestDS3a_TheCheckReadsAStepAsTheEngineDoes(t *testing.T) {
	f := newHomeFixture(t)
	ctx := context.Background()
	f.ds3aAnchor()
	names := f.ds3aNames()

	shapes := []string{`{"type":"job","name":"x"}`, `{"type":"job","name":"x","jobSource":"git"}`,
		`{"type":"job","name":"x","jobSource":"cronomicon"}`, `{"type":"job","name":"x","jobUid":"u-none"}`}
	byName := len(shapes) - 1 // the shapes before it carry no identity
	for _, sl := range ds5JobSlots {
		shapes = append(shapes, fmt.Sprintf(`{"type":"job","name":"x","jobUid":%q}`, sl.uid))
	}
	type root struct {
		ds3aWorkflow
		named bool
	}
	var roots []root
	for _, owner := range []string{"ag-b", "ag-c", "global"} {
		for i, step := range shapes {
			roots = append(roots, root{f.ds3aRoot(fmt.Sprintf("w-%s-%d", owner, i), owner, step), i < byName})
		}
	}

	compared, listed, pinned, left := 0, 0, 0, 0
	for _, arr := range ds5Arrangements(len(ds5JobSlots)) {
		f.ds5Seed("jobs", ds5JobSlots, arr)
		got := f.ds3aSpanning(ctx)
		for _, w := range roots {
			want := f.ds3aEngineAgencies(ctx, w.ds3aWorkflow, names)
			compared++
			if want != "" {
				listed++
			}
			if got[w.uid] != want {
				t.Errorf("%v, the workflow %s of %s, steps %s:\n the check counts %q\n the engine runs %q",
					arr, w.uid, w.owner, w.steps, got[w.uid], want)
			}
			if !w.named {
				continue
			}
			// The pin: the step by name is given the identity of the job the
			// engine finds for it, and so resolves after it as before it.
			home := f.e.Home(ctx, w.rowid)
			out, res, err := pinSteps([]byte(w.steps), func(ref StepRef) (string, string) { return pinTarget(ctx, f.e.db, ref, home) }, nil)
			if err != nil {
				t.Fatalf("%v, %s: pin: %v", arr, w.uid, err)
			}
			pinned += res.Pinned
			left += len(res.Left)
			if res.Pinned+len(res.Left) != 1 {
				t.Errorf("%v, %s: the one step by name was neither pinned nor left: %+v", arr, w.uid, res)
			}
			before, _ := ParseSteps(w.steps)
			after, perr := ParseSteps(string(out))
			if perr != nil || len(after) != len(before) {
				t.Fatalf("%v, %s: the pinned steps do not read: %v\n%s", arr, w.uid, perr, out)
			}
			for i := range before {
				bs, bj, bok := f.e.resolveJobDef(ctx, StepRefOf(before[i]), "cronomicon", home)
				as, aj, aok := f.e.resolveJobDef(ctx, StepRefOf(after[i]), "cronomicon", home)
				if bs != as || bok != aok || !reflect.DeepEqual(bj, aj) {
					t.Errorf("%v, %s, step %d: pinned, it resolves otherwise:\n before %q %v %+v\n after  %q %v %+v",
						arr, w.uid, i, bs, bok, bj, as, aok, aj)
				}
				if (after[i].JobUID != "") != (before[i].JobUID != "" || (res.Pinned == 1 && i == 1)) {
					t.Errorf("%v, %s, step %d: jobUid %q after a pin of %d", arr, w.uid, i, after[i].JobUID, res.Pinned)
				}
			}
		}
		if t.Failed() {
			return
		}
	}
	if listed == 0 || pinned == 0 || left == 0 {
		t.Errorf("the grid reaches too little: %d listed, %d pinned, %d left", listed, pinned, left)
	}
	t.Logf("compared %d readings (%d that span); %d steps pinned and resolved as before, %d left by name", compared, listed, pinned, left)
}

// A sub-workflow step: the child the check follows is the child the engine
// runs. Each child holds one job of an agency of its own, pinned, so the
// agencies listed say which child was followed.
func TestDS3a_TheCheckFindsASubWorkflowAsTheEngineDoes(t *testing.T) {
	f := newHomeFixture(t)
	ctx := context.Background()
	f.ds3aAnchor()
	for i := range ds5WorkflowSlots {
		f.exec(`INSERT INTO agencies (id, name, created_at) VALUES (?, ?, 't')`, fmt.Sprintf("ag-m%d", i), fmt.Sprintf("M%d", i))
		f.exec(`INSERT INTO jobs (uid, name, source, run_type, command, concurrency_policy, enabled, scope, synced_at, owner_agency)
		        VALUES (?, ?, 'cronomicon', 'bash', 'true', 'Allow', 1, '', 't', ?)`,
			fmt.Sprintf("u-m%d", i), fmt.Sprintf("m%d", i), fmt.Sprintf("ag-m%d", i))
	}
	names := f.ds3aNames()

	shapes := []string{`{"type":"workflow","name":"go","workflow":"x"}`, `{"type":"workflow","name":"go","workflow":"x","workflowUid":"u-none"}`}
	for _, sl := range ds5WorkflowSlots {
		shapes = append(shapes, fmt.Sprintf(`{"type":"workflow","name":"go","workflow":"x","workflowUid":%q}`, sl.uid))
	}
	var roots []ds3aWorkflow
	for _, owner := range []string{"ag-b", "ag-c", "global"} {
		for i, step := range shapes {
			roots = append(roots, f.ds3aRoot(fmt.Sprintf("w-%s-%d", owner, i), owner, step))
		}
	}

	seed := func(arr []int) {
		f.exec(`DELETE FROM workflows WHERE name = 'x'`)
		for i, sl := range ds5WorkflowSlots {
			if arr[i] == ds5Absent {
				continue
			}
			enabled, deleted, repo := 1, any(nil), any(nil)
			switch arr[i] {
			case ds5Disabled:
				enabled = 0
			case ds5Binned:
				deleted = "2026-01-01T00:00:00Z"
			}
			if sl.repo != "" {
				repo = sl.repo
			}
			f.exec(`INSERT INTO workflows (uid, name, source, steps, enabled, synced_at, owner_agency, repo_id, deleted_at)
			        VALUES (?, 'x', ?, ?, ?, 't', ?, ?, ?)`,
				sl.uid, sl.source, fmt.Sprintf(`[{"type":"job","name":"m%d","jobUid":"u-m%d"}]`, i, i), enabled, sl.owner, repo, deleted)
		}
	}

	compared, listed, pinned := 0, 0, 0
	for _, arr := range ds5Arrangements(len(ds5WorkflowSlots)) {
		seed(arr)
		got := f.ds3aSpanning(ctx)
		for ri, w := range roots {
			want := f.ds3aEngineAgencies(ctx, w, names)
			compared++
			if want != "" {
				listed++
			}
			if got[w.uid] != want {
				t.Errorf("%v, the workflow %s of %s, steps %s:\n the check counts %q\n the engine runs %q",
					arr, w.uid, w.owner, w.steps, got[w.uid], want)
			}
			if ri%len(shapes) != 0 {
				continue
			}
			// The first start's pin of the step by name: the child the engine
			// found, which it finds again by its identity.
			home := f.e.Home(ctx, w.rowid)
			out, res, err := pinSteps([]byte(w.steps),
				func(ref StepRef) (string, string) { return pinTarget(ctx, f.e.db, ref, home) },
				func(ref WorkflowRef) (string, string) { return f.e.childPinTarget(ctx, ref, home) })
			if err != nil {
				t.Fatalf("%v, %s: pin: %v", arr, w.uid, err)
			}
			pinned += res.Pinned
			before, _ := ParseSteps(w.steps)
			after, perr := ParseSteps(string(out))
			if perr != nil || len(after) != 2 {
				t.Fatalf("%v, %s: the pinned steps do not read: %v\n%s", arr, w.uid, perr, out)
			}
			_, _, bid, bhome, bok := f.e.loadChildWorkflow(ctx, WorkflowRef{Name: before[1].Workflow, UID: before[1].WorkflowUID}, "cronomicon", home)
			_, _, aid, ahome, aok := f.e.loadChildWorkflow(ctx, WorkflowRef{Name: after[1].Workflow, UID: after[1].WorkflowUID}, "cronomicon", home)
			if bid != aid || bhome != ahome || bok != aok || (after[1].WorkflowUID != "") != bok {
				t.Errorf("%v, %s: pinned (%q), the step finds another child: before %d %q %v, after %d %q %v",
					arr, w.uid, after[1].WorkflowUID, bid, bhome, bok, aid, ahome, aok)
			}
		}
		if t.Failed() {
			return
		}
	}
	if listed == 0 || pinned == 0 {
		t.Errorf("the grid reaches too little: %d listed, %d pinned", listed, pinned)
	}
	t.Logf("compared %d readings (%d that span); %d sub-workflow steps pinned and found as before", compared, listed, pinned)
}

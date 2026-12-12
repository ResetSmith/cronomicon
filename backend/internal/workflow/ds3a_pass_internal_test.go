package workflow

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// 2.6.0 DS3a (DS-10): the first start's pass over the stored workflows
// (PinStoredSteps). What it pins and what it leaves, in every container a step
// can sit in; that it keeps what it does not understand; that it is done once,
// and only marked done when every write went through.

func (f *homeFixture) ds3aSteps(uid string) string {
	f.t.Helper()
	var steps string
	if err := f.e.db.QueryRow(`SELECT COALESCE(steps, '') FROM workflows WHERE uid = ?`, uid).Scan(&steps); err != nil {
		f.t.Fatalf("%s: %v", uid, err)
	}
	return steps
}

func TestDS3a_TheFirstStartPinsTheStoredSteps(t *testing.T) {
	f := newHomeFixture(t)
	ctx := context.Background()
	job := func(uid, name, source string, owner, repo any, enabled int, deleted any) {
		f.exec(`INSERT INTO jobs (uid, name, source, run_type, command, concurrency_policy, enabled, scope, synced_at, owner_agency, repo_id, deleted_at)
		        VALUES (?, ?, ?, 'bash', 'true', 'Allow', ?, '', 't', ?, ?, ?)`, uid, name, source, enabled, owner, repo, deleted)
	}
	job("j-a", "fin-a", "cronomicon", "ag-b", nil, 1, nil)
	job("j-g", "fin-git", "git", nil, "repo-b", 1, nil)
	job("j-off", "off", "cronomicon", "ag-b", nil, 0, nil)
	job("j-bin", "binned", "cronomicon", "ag-b", nil, 1, "2026-01-01T00:00:00Z")
	job("j-t1", "twin", "cronomicon", "ag-b", nil, 1, nil)
	job("j-t2", "twin", "cronomicon", "ag-b", nil, 1, nil)
	job("j-c", "c-only", "cronomicon", "ag-c", nil, 1, nil)
	wf := func(uid, source, steps string, owner, repo, deleted any) {
		f.exec(`INSERT INTO workflows (uid, name, source, steps, enabled, synced_at, owner_agency, repo_id, deleted_at)
		        VALUES (?, ?, ?, ?, 1, 't', ?, ?, ?)`, uid, "wf-"+uid, source, steps, owner, repo, deleted)
	}
	f.exec(`INSERT INTO workflows (uid, name, source, steps, enabled, synced_at, owner_agency) VALUES ('w-kid', 'kid', 'cronomicon', '[]', 1, 't', 'ag-b')`)
	// Every container, and fields the engine does not know: a number too large
	// for a float, and text an HTML-escaping encoder would rewrite.
	const nested = `[{"type":"job","name":"fin-a","editorX":12345678901234567890,"note":"a<b>&c"},
	  {"type":"parallel","jobs":[{"type":"job","name":"fin-git"},{"type":"sequence","steps":[{"name":"off"}]}]},
	  {"type":"branch","condition":{"type":"job_status","jobRef":"fin-a"},
	   "pass":{"steps":[{"type":"job","name":"c-only"}]},
	   "fail":{"steps":[{"type":"job","name":"binned"},{"type":"job","name":"twin"},{"type":"job","name":"ghost"}]}},
	  {"type":"workflow","name":"go","workflow":"kid"},
	  {"type":"workflow","name":"gone","workflow":"no-such"}]`
	wf("nested", "cronomicon", nested, "ag-b", nil, nil)
	wf("in-bin", "cronomicon", `[{"name":"fin-a"}]`, "ag-b", nil, "2026-01-01T00:00:00Z")
	// Two steps by one name are one reference, the last jobSource winning: both
	// are pinned (the last says git, where the job is) or neither (the last
	// says the app, which holds none).
	wf("twice-git", "cronomicon", `[{"type":"job","name":"fin-git","jobSource":"cronomicon"},{"type":"job","name":"fin-git","jobSource":"git"}]`, "ag-b", nil, nil)
	wf("twice-app", "cronomicon", `[{"type":"job","name":"fin-git","jobSource":"git"},{"type":"job","name":"fin-git","jobSource":"cronomicon"}]`, "ag-b", nil, nil)
	const gitSteps, pinnedSteps, unreadable = `[{"type":"job","name":"fin-git"},{"type":"job","name":"fin-a"}]`, `[{"type":"job","name":"c-only","jobUid":"j-c"}]`, `not steps`
	wf("from-git", "git", gitSteps, "ag-b", "repo-b", nil)
	wf("pinned", "cronomicon", pinnedSteps, "ag-c", nil, nil)
	wf("unreadable", "cronomicon", unreadable, "ag-b", nil, nil)
	wf("refused", "cronomicon", `[{"name":"fin-a"}]`, "ag-b", nil, nil)

	// The plan, which preflight prints, writes nothing.
	plan, unread, err := PlanStoredPins(ctx, f.e.db, discardLog())
	if err != nil {
		t.Fatal(err)
	}
	planned := map[string]StoredPin{}
	for _, p := range plan {
		planned[p.UID] = p
	}
	if len(plan) != 5 || unread != 1 || planned["nested"].Pinned != 4 || len(planned["nested"].Left) != 5 ||
		!planned["in-bin"].Binned || planned["twice-git"].Pinned != 2 || len(planned["twice-app"].Left) != 1 || planned["twice-app"].Pinned != 0 {
		t.Fatalf("the plan: %d unreadable, %+v", unread, plan)
	}
	why := map[string]string{}
	for _, l := range planned["nested"].Left {
		why[l.Kind+" "+l.Names] = l.Why
	}
	for ref, want := range map[string]string{
		"job c-only": "no job of the name", "job binned": "recycle bin", "job twin": "more than one",
		"job ghost": "no job of the name", "workflow no-such": "no workflow of the name",
	} {
		if !strings.Contains(why[ref], want) {
			t.Errorf("the %s is left because %q, want it to say %q", ref, why[ref], want)
		}
	}
	if f.ds3aSteps("nested") != nested {
		t.Fatal("the plan wrote the steps")
	}

	// A write that fails: the others are pinned, and the pass is not marked done.
	f.exec(`CREATE TRIGGER refuse_one BEFORE UPDATE OF steps ON workflows WHEN OLD.uid = 'refused'
	        BEGIN SELECT RAISE(ABORT, 'refused for the test'); END`)
	rep, err := PinStoredSteps(ctx, f.e.db, discardLog())
	if err != nil || rep.Complete || rep.Failed != 1 || rep.Workflows != 3 || rep.Pinned != 7 || rep.Left != 6 || rep.Unreadable != 1 {
		t.Fatalf("the pass with a failing write: %+v, %v", rep, err)
	}
	var marker int
	_ = f.e.db.QueryRow(`SELECT COUNT(*) FROM settings WHERE key = ?`, pinStepsMarker).Scan(&marker)
	if marker != 0 {
		t.Fatal("the pass is marked done though a write failed")
	}

	// What it wrote.
	var got []any
	dec := json.NewDecoder(strings.NewReader(f.ds3aSteps("nested")))
	dec.UseNumber()
	if err := dec.Decode(&got); err != nil {
		t.Fatal(err)
	}
	cur := func(path ...any) map[string]any {
		var c any = got
		for _, p := range path {
			switch k := p.(type) {
			case int:
				c = c.([]any)[k]
			case string:
				c = c.(map[string]any)[k]
			}
		}
		return c.(map[string]any)
	}
	for _, c := range []struct {
		step map[string]any
		key  string
		want any
	}{
		{cur(0), "jobUid", "j-a"},
		{cur(1, "jobs", 0), "jobUid", "j-g"},
		{cur(1, "jobs", 1, "steps", 0), "jobUid", "j-off"}, // disabled: it is the job the step names
		{cur(2, "pass", "steps", 0), "jobUid", nil},        // another agency's: not this workflow's to run
		{cur(2, "fail", "steps", 0), "jobUid", nil},        // in the recycle bin
		{cur(2, "fail", "steps", 1), "jobUid", nil},        // two of the name
		{cur(2, "fail", "steps", 2), "jobUid", nil},        // none
		{cur(3), "workflowUid", "w-kid"},
		{cur(4), "workflowUid", nil},
	} {
		if c.step[c.key] != c.want {
			t.Errorf("the step %v: %s = %v, want %v", c.step["name"], c.key, c.step[c.key], c.want)
		}
	}
	stored := f.ds3aSteps("nested")
	for _, kept := range []string{`"editorX":12345678901234567890`, `"note":"a<b>&c"`, `"condition":{"jobRef":"fin-a","type":"job_status"}`} {
		if !strings.Contains(stored, kept) {
			t.Errorf("the pass did not keep %s:\n%s", kept, stored)
		}
	}
	if s := f.ds3aSteps("in-bin"); !strings.Contains(s, `"jobUid":"j-a"`) {
		t.Errorf("the workflow in the recycle bin was not pinned: %s", s)
	}
	if s := f.ds3aSteps("twice-git"); strings.Count(s, `"jobUid":"j-g"`) != 2 {
		t.Errorf("two steps of one name, the last stating git: %s", s)
	}
	for uid, want := range map[string]string{
		"twice-app":  `[{"type":"job","name":"fin-git","jobSource":"git"},{"type":"job","name":"fin-git","jobSource":"cronomicon"}]`,
		"from-git":   gitSteps,
		"pinned":     pinnedSteps,
		"unreadable": unreadable,
		"refused":    `[{"name":"fin-a"}]`,
	} {
		if s := f.ds3aSteps(uid); s != want {
			t.Errorf("the workflow %s was rewritten: %s", uid, s)
		}
	}
	// One change-log row for each workflow changed, under its agency; no revision.
	var logged, revisions int
	_ = f.e.db.QueryRow(`SELECT COUNT(*) FROM change_log WHERE actor = 'system' AND category = 'Workflows' AND agency_id = 'ag-b'
	                      AND target IN ('wf-nested', 'wf-in-bin', 'wf-twice-git')`).Scan(&logged)
	_ = f.e.db.QueryRow(`SELECT COUNT(*) FROM definition_revisions`).Scan(&revisions)
	if logged != 3 || revisions != 0 {
		t.Errorf("%d change-log rows (want 3), %d revisions (want none)", logged, revisions)
	}

	// The next start tries again: only what was left to do, and now it is done.
	f.exec(`DROP TRIGGER refuse_one`)
	rep, err = PinStoredSteps(ctx, f.e.db, discardLog())
	if err != nil || !rep.Complete || rep.Failed != 0 || rep.Workflows != 1 || rep.Pinned != 1 || rep.Left != 6 {
		t.Fatalf("the second start: %+v, %v", rep, err)
	}
	if rep, err = PinStoredSteps(ctx, f.e.db, discardLog()); err != nil || !rep.AlreadyDone || rep.Workflows != 0 {
		t.Fatalf("a later start read the workflows again: %+v, %v", rep, err)
	}
	// And it is idempotent without its marker: nothing is left to pin.
	f.exec(`DELETE FROM settings WHERE key = ?`, pinStepsMarker)
	before := f.ds3aSteps("nested")
	if rep, err = PinStoredSteps(ctx, f.e.db, discardLog()); err != nil || !rep.Complete || rep.Workflows != 0 || rep.Pinned != 0 || rep.Left != 6 {
		t.Fatalf("the pass run again: %+v, %v", rep, err)
	}
	if f.ds3aSteps("nested") != before {
		t.Error("the pass run again rewrote a workflow")
	}
}

// An installation with nothing to pin is marked done at its first start.
func TestDS3a_AnInstallationWithNothingToPinIsMarkedDone(t *testing.T) {
	f := newHomeFixture(t)
	rep, err := PinStoredSteps(context.Background(), f.e.db, discardLog())
	if err != nil || !rep.Complete || rep.AlreadyDone || rep.Workflows != 0 {
		t.Fatalf("%+v, %v", rep, err)
	}
	if rep, err = PinStoredSteps(context.Background(), f.e.db, discardLog()); err != nil || !rep.AlreadyDone {
		t.Fatalf("%+v, %v", rep, err)
	}
}

// The review of DS3a, finding 2: the engine reads a key in any letter case,
// the pin's walk reads it as spelled. Where the two would disagree about which
// steps are by name, nothing is pinned: a graph pinned in part, or given a
// second jobUid beside the one it carries, would run another job than before.
func TestDS3a_AGraphThePinCannotRewriteSafelyIsLeftAsItIs(t *testing.T) {
	job := func(ref StepRef) (string, string) {
		if ref.Name == "x" {
			return "U-NEW", ""
		}
		return "", "none"
	}
	child := func(ref WorkflowRef) (string, string) {
		if ref.Name == "kid" {
			return "W-NEW", ""
		}
		return "", "none"
	}
	for _, c := range []struct{ what, raw string }{
		// The pass arm's sequence is one to the engine and no step to the walk:
		// only the fail arm would be pinned, and the two steps of one name,
		// one reference before, would be two.
		{"a container's type in another case", `[{"type":"branch","pass":{"steps":[{"Type":"sequence","steps":[{"name":"x","jobSource":"git"}]}]},"fail":{"steps":[{"name":"x","jobSource":"cronomicon"}]}}]`},
		// The first step is pinned already, to the engine: a jobUid written
		// beside its JobUid would win, and re-point it.
		{"an identity spelled otherwise", `[{"name":"x","JobUid":"U-TWIN"},{"name":"x"}]`},
		{"a sub-workflow's identity spelled otherwise", `[{"type":"workflow","name":"go","workflow":"kid","WorkflowUid":"W-TWIN"},{"type":"workflow","name":"go2","workflow":"kid"}]`},
		{"a name spelled otherwise", `[{"Name":"x"},{"name":"x"}]`},
	} {
		out, res, err := pinSteps([]byte(c.raw), job, child)
		if err != nil || string(out) != c.raw || res.Pinned != 0 || len(res.Left) == 0 {
			t.Errorf("%s: pinned %d, left %+v, %v:\n%s", c.what, res.Pinned, res.Left, err, out)
			continue
		}
		if !strings.Contains(res.Left[0].Why, "letter case") {
			t.Errorf("%s: left because %q", c.what, res.Left[0].Why)
		}
	}
	// The same graphs spelled as the editors spell them are pinned.
	out, res, err := pinSteps([]byte(`[{"type":"branch","pass":{"steps":[{"type":"sequence","steps":[{"name":"x","jobSource":"git"}]}]},"fail":{"steps":[{"name":"x","jobSource":"cronomicon"}]}},{"type":"workflow","name":"go","workflow":"kid"}]`), job, child)
	if err != nil || res.Pinned != 3 || strings.Count(string(out), `"jobUid":"U-NEW"`) != 2 || !strings.Contains(string(out), `"workflowUid":"W-NEW"`) {
		t.Errorf("the canonical graph: pinned %d, %v:\n%s", res.Pinned, err, out)
	}
	// Odd JSON is returned as it came.
	for _, raw := range []string{``, `  `, `[]`, `null`, `[null]`, `[1,"a"]`, `[{"name":"x","jobUid":"U-OLD"}]`} {
		out, res, err := pinSteps([]byte(raw), job, child)
		if string(out) != raw || res.Pinned != 0 {
			t.Errorf("%q: %q, pinned %d, %v", raw, out, res.Pinned, err)
		}
	}
}

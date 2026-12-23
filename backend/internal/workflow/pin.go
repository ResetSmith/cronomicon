package workflow

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/timetext"
)

// 2.6.0 DS3a (DS-10, question 282): a step of a workflow built in the app
// names its job, and its sub-workflow, by identity. The editors have written
// a job's uid beside its name since R2F-2, and a save has pinned a
// sub-workflow step since 2.4.0; a job step written through the API by name,
// or saved before the editors pinned, carried a name alone. Such a step is
// read by name, and the one reader that read the name differently from the
// engine (notices.SpanningWorkflows, across every agency) refused saves in
// one agency over another agency's workflow.
//
// So the server pins: a save gives a name-only job step the uid of the job the
// engine would run for it (PinJobSteps), and the first start does it once for
// what is already stored, sub-workflow steps included (PinStoredSteps). The
// lookup is the engine's own (resolveJobDefOn, loadChildWorkflow), so no step
// runs another definition after it is pinned than before.
//
// What cannot be pinned stays by name: a name that finds no job in the
// workflow's agency, more than one, or one in the recycle bin. It is read by
// name as before, in the workflow's own agency, by the engine and by the
// check alike. A Git workflow is never pinned: a file carries no uid, and its
// names are its own repository's and agency's.
//
// One thing changes for a step that is pinned: it no longer follows a job that
// is deleted and made again under its name. That is what a pin means (R2F-2:
// a new identity is a new job on purpose), and how every step picked in the
// editors has behaved.

// PinResult is what a pin did to one graph.
type PinResult struct {
	// Pinned is the number of steps given an identity.
	Pinned int
	// Left are the references that stay by name, one per name and kind.
	Left []LeftStep
}

// LeftStep is a reference that could not be pinned: the definition it names,
// its kind ("job" or "workflow"), and why.
type LeftStep struct {
	Names string
	Kind  string
	Why   string
}

// PinJobSteps gives every name-only job step of raw, the steps of a workflow
// built in the app at home in home (AgencyHome of its owner), the uid of the
// job the engine would run for it, read on q: the transaction of the save
// that writes the graph, so the pin and the write are one moment.
//
// The steps are rewritten as JSON maps, so every other field of a step, the
// editor's included, is kept as it was sent. A graph with nothing to pin is
// returned as it came.
func PinJobSteps(ctx context.Context, q rowQuerier, raw json.RawMessage, home string) (json.RawMessage, PinResult, error) {
	out, res, err := pinSteps(raw, func(ref StepRef) (string, string) { return pinTarget(ctx, q, ref, home) }, nil)
	return out, res, err
}

// pinTarget is the job a name-only reference is pinned to, or why it is not:
// the one job the engine finds for the name in the workflow's agency
// (resolveJobDefOn), unless it is in the recycle bin. A disabled job is pinned:
// it is the job the step names, and the step fails either way.
func pinTarget(ctx context.Context, q rowQuerier, ref StepRef, home string) (uid, why string) {
	_, jd, ok := resolveJobDefOn(ctx, q, StepRef{Name: ref.Name, Source: ref.Source}, "cronomicon", home)
	switch {
	case !ok:
		if ref.Source != "" {
			return "", "its agency has no job of the name in the source the step states (" + ref.Source + ")"
		}
		return "", "its agency has no job of the name"
	case jd.uid == "":
		return "", "its agency has more than one job of the name"
	case jd.unavailable == reasonJobBinned:
		return "", "the job of the name is in the recycle bin"
	}
	return jd.uid, ""
}

// childPinTarget is the workflow a name-only sub-workflow step is pinned to,
// or why it is not: the child the engine finds for the name (loadChildWorkflow
// with the parent's home), which is one that can run.
func (e *Engine) childPinTarget(ctx context.Context, ref WorkflowRef, home string) (uid, why string) {
	_, _, rowid, _, ok := e.loadChildWorkflow(ctx, WorkflowRef{Name: ref.Name}, "cronomicon", home)
	if !ok {
		return "", "its agency has no workflow of the name that can run (none, one that is off, or more than one)"
	}
	if err := e.db.QueryRowContext(ctx, `SELECT COALESCE(uid, '') FROM workflows WHERE rowid = ?`, rowid).Scan(&uid); err != nil || uid == "" {
		return "", "the workflow of the name could not be read"
	}
	return uid, ""
}

// pinSteps is the rewrite: jobUID (and childUID, when given) say what each
// name-only reference is pinned to.
//
// A reference, not a step, is what is resolved (collectStepRefs): two
// name-only steps of one graph that name the same job are ONE reference, the
// last one's jobSource winning for both (kept since R2F-2). They are given
// the same uid, or neither: pinning one would make them two references and
// change what the graph runs.
//
// The JSON walk reaches the steps the engine's walk reaches (stepKind): a
// parallel's arms, a sequence's steps, a branch's two arms.
//
// The two readings of the JSON are not the same reading: the engine's
// (ParseSteps) takes a key in any letter case, the last of several winning,
// and the walk here takes the keys as spelled. A graph sent through the API
// with a key spelled otherwise ("Type", "JobUid") could so be pinned in part,
// or have a second jobUid written beside the one it carries, and run another
// job than before (the review of DS3a). So the result is read back as the
// engine reads it and must be the graph that was read, with exactly the
// references that were resolved now pinned (pinnedAsMeant); if it is not,
// nothing is pinned and every reference stays by name.
func pinSteps(raw []byte, jobUID func(StepRef) (uid, why string), childUID func(WorkflowRef) (uid, why string)) ([]byte, PinResult, error) {
	var res PinResult
	typed, err := ParseSteps(string(bytes.TrimSpace(raw)))
	if err != nil {
		return raw, res, err
	}
	jobs := map[string]string{}
	for _, ref := range collectStepRefs(typed) {
		if ref.UID != "" || ref.Name == "" {
			continue
		}
		uid, why := jobUID(ref)
		jobs[ref.Name] = uid
		if uid == "" {
			res.Left = append(res.Left, LeftStep{Names: ref.Name, Kind: "job", Why: why})
		}
	}
	children := map[string]string{}
	if childUID != nil {
		for _, ref := range collectWorkflowRefs(typed) {
			if ref.UID != "" || ref.Name == "" {
				continue
			}
			uid, why := childUID(ref)
			children[ref.Name] = uid
			if uid == "" {
				res.Left = append(res.Left, LeftStep{Names: ref.Name, Kind: "workflow", Why: why})
			}
		}
	}
	pinnable := false
	for _, uid := range jobs {
		pinnable = pinnable || uid != ""
	}
	for _, uid := range children {
		pinnable = pinnable || uid != ""
	}
	if !pinnable {
		return raw, res, nil
	}

	// Numbers are kept as written (UseNumber): a float64 would rewrite a large
	// integer of the editor's.
	var steps []any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&steps); err != nil {
		return raw, PinResult{Left: res.Left}, fmt.Errorf("parse workflow steps: %w", err)
	}
	str := func(m map[string]any, key string) string {
		v, _ := m[key].(string)
		return v
	}
	list := func(v any) []any {
		l, _ := v.([]any)
		return l
	}
	var walk func([]any)
	walk = func(ss []any) {
		for _, x := range ss {
			m, ok := x.(map[string]any)
			if !ok {
				continue
			}
			kind := str(m, "type")
			if kind == "" {
				kind = "job"
			}
			switch kind {
			case "job":
				if name := str(m, "name"); name != "" && str(m, "jobUid") == "" {
					if uid := jobs[name]; uid != "" {
						m["jobUid"] = uid
						res.Pinned++
					}
				}
			case "parallel":
				walk(list(m["jobs"]))
			case "sequence":
				walk(list(m["steps"]))
			case "branch":
				for _, key := range []string{"pass", "fail"} {
					if arm, ok := m[key].(map[string]any); ok {
						walk(list(arm["steps"]))
					}
				}
			case stepKindWorkflow:
				if name := str(m, "workflow"); name != "" && str(m, "workflowUid") == "" {
					if uid := children[name]; uid != "" {
						m["workflowUid"] = uid
						res.Pinned++
					}
				}
			}
		}
	}
	walk(steps)
	if res.Pinned == 0 {
		return raw, res, nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(steps); err != nil {
		return raw, PinResult{Left: res.Left}, err
	}
	out := bytes.TrimRight(buf.Bytes(), "\n")
	if after, err := ParseSteps(string(out)); err != nil || !pinnedAsMeant(typed, after, jobs, children) {
		// Not pinned at all: left by name, where it runs as it did.
		left := PinResult{}
		const why = "its workflow's steps spell a key in another letter case than the pin writes; pick the step again in the editor"
		for name := range jobs {
			left.Left = append(left.Left, LeftStep{Names: name, Kind: "job", Why: why})
		}
		for name := range children {
			left.Left = append(left.Left, LeftStep{Names: name, Kind: "workflow", Why: why})
		}
		sort.Slice(left.Left, func(i, j int) bool {
			a, b := left.Left[i], left.Left[j]
			return a.Kind < b.Kind || (a.Kind == b.Kind && a.Names < b.Names)
		})
		return raw, left, nil
	}
	return out, res, nil
}

// pinnedAsMeant reports whether after is before with the resolved references
// pinned and nothing else different, as the engine reads both: step for step,
// in the engine's walk, a job step by name whose name was resolved now carries
// that uid, a sub-workflow step likewise, and every other step names what it
// named.
func pinnedAsMeant(before, after []Step, jobs, children map[string]string) bool {
	flat := func(steps []Step, pin bool) []string {
		var out []string
		var walk func([]Step)
		walk = func(ss []Step) {
			for _, s := range ss {
				switch stepKind(s) {
				case "job":
					uid := s.JobUID
					if pin && uid == "" && s.Name != "" {
						uid = jobs[s.Name]
					}
					out = append(out, "job\x00"+s.Name+"\x00"+s.Source+"\x00"+uid)
				case "parallel":
					out = append(out, "parallel")
					walk(s.Jobs)
				case "sequence":
					out = append(out, "sequence")
					walk(s.Steps)
				case "branch":
					out = append(out, "branch")
					if s.Pass != nil {
						out = append(out, "pass")
						walk(s.Pass.Steps)
					}
					if s.Fail != nil {
						out = append(out, "fail")
						walk(s.Fail.Steps)
					}
				case stepKindWorkflow:
					uid := s.WorkflowUID
					if pin && uid == "" && s.Workflow != "" {
						uid = children[s.Workflow]
					}
					out = append(out, "workflow\x00"+s.Name+"\x00"+s.Workflow+"\x00"+uid)
				default:
					out = append(out, "other\x00"+s.Type+"\x00"+s.Name)
				}
			}
		}
		walk(steps)
		return out
	}
	return slices.Equal(flat(before, true), flat(after, false))
}

// pinStepsMarker is the settings row that says the first start's pass ran to
// its end (PinStoredSteps).
const pinStepsMarker = "upgrade.2.6.0.pinSteps"

// StoredPin is what the pass does, or would do, to one stored workflow that
// has steps by name.
type StoredPin struct {
	UID, Name string
	// Agency is the workflow's owner (an id; the built-in agency's for none).
	Agency string
	// Binned: the workflow is in the recycle bin (it is pinned all the same:
	// it can be restored).
	Binned bool
	PinResult

	rowid   int64
	before  string
	after   []byte
	changed bool
}

// PinPassReport is what PinStoredSteps did.
type PinPassReport struct {
	// AlreadyDone: the marker was there, and nothing was read.
	AlreadyDone bool
	// Workflows changed, the steps Pinned in them, and the references Left by
	// name across every workflow.
	Workflows, Pinned, Left int
	// Unreadable workflows: their stored steps do not parse (they do not run
	// either), and are left as they are.
	Unreadable int
	// Failed writes. The marker is written only when there are none, and the
	// next start tries again.
	Failed   int
	Complete bool
}

// PlanStoredPins is the pass without its writes: every workflow built in the
// app that has a step by name, with what the first start will pin and what
// it will leave. `cronomicon preflight` prints it. It reads only what the
// schema before 2.6.0 holds.
func PlanStoredPins(ctx context.Context, database *sql.DB, log *slog.Logger) ([]StoredPin, int, error) {
	return storedPins(ctx, New(database, log))
}

// storedPins reads every workflow built in the app, the recycle bin's
// included, and resolves each one's name-only steps as the engine does: a job
// step by resolveJobDef, a sub-workflow step by loadChildWorkflow, both with
// the workflow's own home (Engine.Home).
func storedPins(ctx context.Context, e *Engine) (out []StoredPin, unreadable int, err error) {
	rows, err := e.db.QueryContext(ctx, `
		SELECT rowid, COALESCE(uid, ''), name, COALESCE(steps, ''), `+agencyid.Owner("owner_agency")+`, deleted_at IS NOT NULL
		  FROM workflows WHERE source = 'cronomicon' ORDER BY rowid`)
	if err != nil {
		return nil, 0, err
	}
	var all []StoredPin
	for rows.Next() {
		var p StoredPin
		if err := rows.Scan(&p.rowid, &p.UID, &p.Name, &p.before, &p.Agency, &p.Binned); err != nil {
			rows.Close()
			return nil, 0, err
		}
		all = append(all, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	// Resolved after the cursor is closed: each lookup is a query of its own.
	for _, p := range all {
		// The workflow's home as Engine.Home reads it, from the row already
		// read: Home answers "" when its own read fails, and with no home a
		// name is looked up across every agency (the review of DS3a).
		home := AgencyHome(p.Agency)
		after, res, perr := pinSteps([]byte(p.before),
			func(ref StepRef) (string, string) { return pinTarget(ctx, e.db, ref, home) },
			func(ref WorkflowRef) (string, string) { return e.childPinTarget(ctx, ref, home) })
		if perr != nil {
			unreadable++
			continue
		}
		if res.Pinned == 0 && len(res.Left) == 0 {
			continue
		}
		p.PinResult, p.after, p.changed = res, after, res.Pinned > 0
		out = append(out, p)
	}
	return out, unreadable, nil
}

// PinStoredSteps pins the name-only steps of every workflow built in the app
// that is already stored (DS-10), once: at the first start on 2.6.0, after the
// migrations and before anything runs a workflow. A save pins from then on.
//
// Each workflow is written only when a step of it was pinned, and guarded on
// the steps that were read, so a save that got there first wins (it has
// pinned its own). No revision is written (a revision is a person's save, and
// an older one restored is pinned again by the save that restores it); the
// change log gets one row per workflow changed, under the workflow's agency.
//
// When it has run to its end without a failed write it leaves a marker, and
// later starts read nothing. A failure leaves the steps by name, which run as
// they did, and the next start tries again.
func PinStoredSteps(ctx context.Context, database *sql.DB, log *slog.Logger) (PinPassReport, error) {
	var rep PinPassReport
	var done sql.NullString
	err := database.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, pinStepsMarker).Scan(&done)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return rep, fmt.Errorf("read %s: %w", pinStepsMarker, err)
	}
	if done.Valid {
		rep.AlreadyDone, rep.Complete = true, true
		return rep, nil
	}
	pins, unreadable, err := storedPins(ctx, New(database, log))
	if err != nil {
		return rep, err
	}
	rep.Unreadable = unreadable
	for _, p := range pins {
		rep.Left += len(p.Left)
		if !p.changed {
			continue
		}
		got, uerr := database.ExecContext(ctx,
			`UPDATE workflows SET steps = ? WHERE rowid = ? AND COALESCE(steps, '') = ?`, string(p.after), p.rowid, p.before)
		if uerr != nil {
			log.Error("could not pin a workflow's steps; they stay by name and the next start tries again", "workflow", p.Name, "uid", p.UID, "err", uerr)
			rep.Failed++
			continue
		}
		if n, _ := got.RowsAffected(); n == 0 {
			continue // saved since it was read: that save pinned its own
		}
		rep.Workflows++
		rep.Pinned += p.Pinned
		if lerr := InsertChangeLog(ctx, database, p.Agency, "system", "Workflows", "Updated", p.Name,
			fmt.Sprintf("2.6.0 upgrade: %d step(s) that named a job or a workflow by name now name it by identity too; what they run did not change", p.Pinned)); lerr != nil {
			log.Error("could not record a pinned workflow in the change log", "workflow", p.Name, "uid", p.UID, "err", lerr)
		}
	}
	if rep.Failed > 0 {
		return rep, nil
	}
	if _, err := database.ExecContext(ctx, `
		INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES (?, ?, 'system (2.6.0 upgrade)', ?)
		ON CONFLICT(key) DO NOTHING`, pinStepsMarker, "pinned", timetext.Now()); err != nil {
		return rep, fmt.Errorf("write %s: %w", pinStepsMarker, err)
	}
	rep.Complete = true
	return rep, nil
}

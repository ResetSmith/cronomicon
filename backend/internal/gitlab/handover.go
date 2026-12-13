package gitlab

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/auditlog"
	"github.com/ResetSmith/cronomicon/internal/db"
	"gopkg.in/yaml.v3"
)

// The handover (2.6.1, HO-1 to HO-5): a job, a workflow or a schedule built in
// the app becomes one managed in Git, and stays itself.
//
// Both sides agree to it (HO-2). The app's side is a MARK a composer puts on
// the definition (definition_moves, direction 'handover'); the repository's
// side is its file, added to the agency's repository. The sync that finds a
// file whose name a marked definition of its agency holds TAKES THE ROW OVER
// where it would skip the file as held by the app: it sets the row's source,
// repository and path, and the ordinary upsert then finds the row and writes
// the file's fields. So the uid, and everything keyed on it (runs, tags,
// annotations, bindings, pause, the entity code, steps pinned to it, the
// reactions that watch it), is the same after the move as before (HO-1).
//
// A file finds its row by its name and the mark, and carries no stamp
// (question 284). From that sync the file is the truth: what it says replaces
// what the row held, its reactions and schedule entries included (question
// 286), and the state the app held is kept as a final revision (HO-11).
//
// A takeover happens only for a file the upsert will accept (HO-3): every
// refusal sync has falls before its transaction, so the files that reach the
// held-name check are accepted ones, and the change of source and the upsert
// are one transaction. A marked definition whose file is refused stays built
// in the app and stays marked; the refusal is the file's problem.

// handoverMarks are the definitions of this repository's agency marked to be
// handed over, by kind and name: built in the app and not in the recycle bin
// (HO-11: a binned definition is not taken over; its name holds the file off,
// as before).
type handoverMarks map[string]map[string]string // kind → name → uid

func (m handoverMarks) uid(kind, name string) (string, bool) {
	uid, ok := m[kind][name]
	return uid, ok
}

func (s *Service) handoverMarks(ctx context.Context, q RenderQuerier) (handoverMarks, error) {
	out := handoverMarks{"job": {}, "workflow": {}, "schedule": {}}
	ofAgency, args := s.inAppOfThisAgency("job")
	for _, k := range []struct{ kind, table, agency string }{
		{"job", "jobs", ofAgency},
		{"workflow", "workflows", ` AND owner_agency = ?`},
		{"schedule", "schedules", ` AND owner_agency = ?`},
	} {
		a := args
		if k.kind != "job" {
			a = []any{s.agency()}
		}
		//nolint:gosec // the table is one of three literals
		rows, err := q.QueryContext(ctx, `
			SELECT name, uid FROM `+k.table+`
			 WHERE source = 'cronomicon' AND deleted_at IS NULL
			   AND uid IN (SELECT uid FROM definition_moves WHERE kind = '`+k.kind+`' AND direction = 'handover')`+k.agency, a...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var name, uid string
			if err := rows.Scan(&name, &uid); err != nil {
				rows.Close()
				return nil, err
			}
			out[k.kind][name] = uid
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// takenOver is one definition a sync took over, for the record written once
// the sync has committed.
type takenOver struct {
	kind, name, uid, path string

	// The app's last state as its file, rendered before the takeover, or why
	// it could not be; and the fields of the file that say otherwise, found by
	// compareTakeovers.
	before    []byte
	beforeErr error
	changed   []string
}

// takeOver makes a marked definition built in the app this repository's file,
// in the sync's transaction, before the upsert. It returns nil when the row
// is no longer a marked, live definition built in the app (it was binned,
// unmarked or moved since the sync read the marks), and the caller then treats
// the file as it would have without a mark.
//
// Before it changes anything it renders the row as the app holds it, for
// compareTakeovers: the file may have been downloaded before an edit in the
// app, and the file is the truth from this sync (question 286), so what it
// overwrites is named.
//
// It carries every copy of the source that a live reference reads (HO-4; the
// enumerating test TestHO4_EveryCopyOfASourceIsCarriedOrHistory holds the
// list to the schema): the reactions that watch it, its pause, its reference
// bindings, its deferred and parked runs, its entity code, and the steps of
// the agency's workflows built in the app that state its source. Its own
// reactions and schedule entries are the file's from this sync (the upsert
// replaces them by its uid). History (runs, the change log, revisions) stays
// as it was written.
func (s *Service) takeOver(ctx context.Context, tx *sql.Tx, kind, uid, name, sourcePath, now string) (*takenOver, error) {
	table := map[string]string{"job": "jobs", "workflow": "workflows", "schedule": "schedules"}[kind]
	if table == "" {
		return nil, fmt.Errorf("take over: unknown kind %q", kind)
	}
	t := &takenOver{kind: kind, name: name, uid: uid, path: sourcePath}
	t.before, t.beforeErr = renderAsStored(ctx, tx, kind, uid)
	// The row's agency must be this repository's, asked here as well as in
	// handoverMarks: the takeover is the step that moves a definition, so it
	// does not rely on its caller to have confined it (the review of HO2).
	agencyOf := `COALESCE(NULLIF(owner_agency, ''), 'global')`
	if kind == "job" {
		agencyOf = `COALESCE(NULLIF(` + jobsAgencySQL + `, ''), 'global')`
	}
	//nolint:gosec // the table is one of three literals
	res, err := tx.ExecContext(ctx, `
		UPDATE `+table+` SET source = 'git', repo_id = ?, source_path = ?, synced_at = ?
		 WHERE uid = ? AND source = 'cronomicon' AND deleted_at IS NULL AND `+agencyOf+` = ?
		   AND EXISTS (SELECT 1 FROM definition_moves m WHERE m.kind = ? AND m.uid = ? AND m.direction = 'handover')`,
		s.repo(), sourcePath, now, uid, s.agency(), kind, uid)
	if err != nil {
		return nil, fmt.Errorf("take over the %s %s: %w", kind, name, err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, nil
	}
	steps := []struct {
		what, query string
		args        []any
	}{
		{"its pause", `UPDATE paused_jobs SET source = 'git' WHERE owner_kind = ? AND owner_uid = ?`, []any{kind, uid}},
		{"the reactions that watch it", `UPDATE reactions SET on_source = 'git' WHERE on_kind = ? AND on_uid = ?`, []any{kind, uid}},
		// One that watches it by name with no identity (written before a
		// reaction recorded its upstream's uid, or when two definitions held
		// the name): of its agency, it means this definition (2.6.0 DS-3: a
		// name is one definition per agency), and it is given the identity
		// with the new source.
		{"the reactions that watch it by name", `UPDATE reactions SET on_source = 'git', on_uid = ?
		   WHERE on_kind = ? AND on_name = ? AND on_source = 'cronomicon' AND COALESCE(on_uid, '') = ''
		     AND COALESCE(NULLIF(` + agencyid.DefinitionOf("reactions.owner_uid", "reactions.owner_kind") + `, ''), 'global') = ?`,
			[]any{uid, kind, name, s.agency()}},
		{"its reference bindings", `UPDATE reference_bindings SET owner_source = 'git' WHERE owner_kind = ? AND owner_uid = ?`, []any{kind, uid}},
		{"its deferred and parked runs", `UPDATE pending_runs SET source = 'git',
		     params_json = CASE WHEN params_json IS NOT NULL AND json_valid(params_json)
		                        THEN json_set(params_json, '$.JobSource', 'git') ELSE params_json END
		   WHERE kind = ? AND owner_uid = ?`, []any{kind, uid}},
		// The log folder of a Git definition of this name that the repository
		// once held and pruned: a prune keeps its code live so that the file,
		// put back, finds its folder again (LU-6). The definition handed over
		// is another one, with its own code and its runs' logs under it, so
		// the old code is retired here, or the re-pointing in entityCodeFor
		// would give both live codes this uid and fail the sync (the review of
		// HO2, blocker 1).
		{"the code of a definition of its name the repository once held", `UPDATE entity_codes SET deleted_at = ?
		   WHERE kind = ? AND source = 'git' AND name = ? AND COALESCE(repo_id, 'global') = ? AND deleted_at IS NULL
		     AND COALESCE(uid, '') <> ?`, []any{now, kind, name, s.repo(), uid}},
		{"its entity code", `UPDATE entity_codes SET source = 'git', repo_id = ? WHERE kind = ? AND uid = ? AND deleted_at IS NULL`,
			[]any{s.repo(), kind, uid}},
		// The state the app held, as a final revision (HO-11): the last state
		// a save wrote (every save writes one), numbered after the last
		// revision. A delete's and a recycle-bin restore's revisions are
		// markers, not states ({deletedAt}, {restoredFrom}), and are passed
		// over (the review of HO2, finding 2).
		{"its final revision", `INSERT INTO definition_revisions
		       (id, kind, source, name, revision_no, action, actor, created_at, snapshot_json, snapshot_digest, uid)
		     SELECT ?, s.kind, s.source, s.name,
		            (SELECT MAX(revision_no) FROM definition_revisions m WHERE m.kind = s.kind AND m.uid = s.uid) + 1,
		            'handed_over', ?, ?, s.snapshot_json, s.snapshot_digest, s.uid
		       FROM definition_revisions s
		      WHERE s.kind = ? AND s.uid = ?
		        AND (s.action IN ('created', 'updated')
		             OR (s.action = 'restored' AND json_valid(s.snapshot_json) AND json_extract(s.snapshot_json, '$.restoredFrom') IS NULL))
		      ORDER BY s.revision_no DESC LIMIT 1`, []any{db.NewID(), "git-sync", now, kind, uid}},
		{"its mark", `DELETE FROM definition_moves WHERE kind = ? AND uid = ?`, []any{kind, uid}},
		// What it had to check from an earlier return (HO5) is its file's
		// business now.
		{"what it had to check", `DELETE FROM definition_return_checks WHERE kind = ? AND uid = ?`, []any{kind, uid}},
	}
	for _, st := range steps {
		if _, err := tx.ExecContext(ctx, st.query, st.args...); err != nil {
			return nil, fmt.Errorf("take over the %s %s: %s: %w", kind, name, st.what, err)
		}
	}
	if kind == "job" {
		if err := s.unstateStepSource(ctx, tx, uid, name, "cronomicon"); err != nil {
			return nil, fmt.Errorf("take over the job %s: the steps that state its source: %w", name, err)
		}
	}
	return t, nil
}

// renderAsStored renders a definition's row as its file, whatever its source.
func renderAsStored(ctx context.Context, q RenderQuerier, kind, uid string) ([]byte, error) {
	var r *Rendered
	var err error
	switch kind {
	case "job":
		r, err = renderJob(ctx, q, uid, true)
	case "workflow":
		r, err = renderWorkflow(ctx, q, uid, true)
	case "schedule":
		r, err = renderSchedule(ctx, q, uid, true)
	default:
		return nil, fmt.Errorf("render: unknown kind %q", kind)
	}
	if err != nil {
		return nil, err
	}
	return r.Content, nil
}

// compareTakeovers names, for each definition this sync took over, the fields
// of its file that say otherwise than the app's last state did, in the
// repository's problems as a warning and in the change log's record of the
// handover. A file downloaded and then left while someone went on editing in
// the app replaces those edits (question 286: the file is the truth), and
// nothing else would say so.
//
// Both sides are renderings of the row, before the takeover and after the
// upsert, in the sync's transaction: the same writer on both sides, so a field
// is named only where the stored definition changed, never for the form a
// person gave a value in. It is advisory: a rendering that fails is said, and
// fails nothing. What the app held is kept as the final revision (HO-11).
func (s *Service) compareTakeovers(ctx context.Context, q RenderQuerier, taken []takenOver) {
	for i := range taken {
		t := &taken[i]
		before, beforeErr := t.before, t.beforeErr
		var after []byte
		if beforeErr == nil {
			after, beforeErr = renderAsStored(ctx, q, t.kind, t.uid)
		}
		if beforeErr != nil {
			s.logWarn("git sync: handed over from the app: what the app held could not be compared with the file ("+
				beforeErr.Error()+"); the file is in force, and what the app held is kept as the "+t.kind+"'s final revision",
				t.kind, t.name, "file", t.path)
			continue
		}
		changed, err := specFieldsDiffer(before, after)
		if err != nil {
			s.logWarn("git sync: handed over from the app: what the app held could not be compared with the file ("+
				err.Error()+"); the file is in force, and what the app held is kept as the "+t.kind+"'s final revision",
				t.kind, t.name, "file", t.path)
			continue
		}
		t.changed = changed
		if len(changed) == 0 {
			continue
		}
		s.logWarn("git sync: handed over from the app: the file differs from what the app held in "+strings.Join(changed, ", ")+
			": the file is in force (an edit made in the app after the file was downloaded is replaced); "+
			"what the app held is kept as the "+t.kind+"'s final revision",
			t.kind, t.name, "file", t.path)
	}
}

// specFieldsDiffer names the fields of two renderings' spec that differ, as a
// file says them (spec.timeoutSeconds), in order.
func specFieldsDiffer(before, after []byte) ([]string, error) {
	var a, b struct {
		Spec map[string]any `yaml:"spec"`
	}
	if err := yaml.Unmarshal(before, &a); err != nil {
		return nil, err
	}
	if err := yaml.Unmarshal(after, &b); err != nil {
		return nil, err
	}
	keys := map[string]bool{}
	for k := range a.Spec {
		keys[k] = true
	}
	for k := range b.Spec {
		keys[k] = true
	}
	var out []string
	for k := range keys {
		if !reflect.DeepEqual(a.Spec[k], b.Spec[k]) {
			out = append(out, "spec."+k)
		}
	}
	sort.Strings(out)
	return out, nil
}

// unstateStepSource takes the job's old source (`jobSource: cronomicon` at a
// handover, `jobSource: git` at a return) off the steps of the agency's
// workflows built in the app that run the job: a step pinned to it, or one
// that names it and states that source. A source a step states is a statement
// that must hold (2.6.0, question 276), and a move makes this one false; with
// none, the step is one lookup in the agency, which finds the same job. (A
// pinned step ignores the statement already; it is taken off so that what is
// stored is true.)
func (s *Service) unstateStepSource(ctx context.Context, tx *sql.Tx, uid, name, stated string) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT uid, steps FROM workflows
		 WHERE source = 'cronomicon' AND owner_agency = ? AND steps LIKE '%jobSource%'`, s.agency())
	if err != nil {
		return err
	}
	type wf struct{ uid, steps string }
	var all []wf
	for rows.Next() {
		var w wf
		if err := rows.Scan(&w.uid, &w.steps); err != nil {
			rows.Close()
			return err
		}
		all = append(all, w)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var walk func(steps []any) bool
	walk = func(steps []any) bool {
		changed := false
		for _, raw := range steps {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			pinned, _ := m["jobUid"].(string)
			stepName, _ := m["name"].(string)
			source, _ := m["jobSource"].(string)
			if source != "" && (pinned == uid || (pinned == "" && strings.TrimSpace(stepName) == name && source == stated)) {
				delete(m, "jobSource")
				changed = true
			}
			for _, key := range []string{"jobs", "steps"} {
				if nested, ok := m[key].([]any); ok && walk(nested) {
					changed = true
				}
			}
			for _, key := range []string{"pass", "fail"} {
				if arm, ok := m[key].(map[string]any); ok {
					if nested, ok := arm["steps"].([]any); ok && walk(nested) {
						changed = true
					}
				}
			}
		}
		return changed
	}
	for _, w := range all {
		var steps []any
		if json.Unmarshal([]byte(w.steps), &steps) != nil {
			continue // a graph that does not read is the editor's to report
		}
		if !walk(steps) {
			continue
		}
		out, err := json.Marshal(steps)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE workflows SET steps = ? WHERE uid = ?`, string(out), w.uid); err != nil {
			return err
		}
	}
	return nil
}

// warnHandoverState puts what the marks are waiting for in the repository's
// problems (HO-10): a marked definition whose file this sync did not take over
// is "waiting for its file" (the file is missing, or refused, and then its own
// problem says why); and a step of this repository's workflows that says its
// job was built in the app, of a job this sync took over, will fail when the
// workflow runs.
func (s *Service) warnHandoverState(marks handoverMarks, taken []takenOver, wfs []WorkflowYAML) {
	took := map[string]bool{}
	for _, t := range taken {
		took[t.kind+"/"+t.name] = true
	}
	for _, kind := range []string{"job", "workflow", "schedule"} {
		for name := range marks[kind] {
			if took[kind+"/"+name] {
				continue
			}
			s.logWarn("git sync: built in the app and marked to be handed over to this repository: waiting for its file "+
				"(Download files gives it; until it is committed and synced, the "+kind+" stays built in the app)", kind, name)
		}
	}
	for _, wf := range wfs {
		walkStepRefs(wf.Spec.Steps, func(st stepRef) {
			if st.source == "cronomicon" && took["job/"+st.name] {
				s.logWarn("git sync: a step says jobSource: cronomicon of a job this sync took over from the app: the step fails "+
					"when the workflow runs; take the line out (the job is this repository's now)",
					"workflow", wf.Metadata.Name, "step", st.name, "file", wf.SourcePath)
			}
		}, func(string) {})
	}
}

// recordTakeovers writes each takeover to the change log and the activity
// stream, under the definition's agency, by the repository's sync (HO-10).
// After the sync has committed, as its own activity row is.
func (s *Service) recordTakeovers(ctx context.Context, taken []takenOver, sha string) {
	category := map[string]string{"job": "Jobs", "workflow": "Workflows", "schedule": "Schedules"}
	repoPath := repoDisplayPath(s.repoURL)
	for _, t := range taken {
		detail := fmt.Sprintf("Handed over from the app to the repository %s: its file %s, at commit %.12s. "+
			"It is managed in Git from now; its identity, history, tags, notes and bindings are kept.", repoPath, t.path, sha)
		if len(t.changed) > 0 {
			detail += " The file differs from what the app held in " + strings.Join(t.changed, ", ") +
				"; what the app held is kept as its final revision."
		}
		_ = auditlog.WriteChangeLog(ctx, s.db, s.agency(), "git-sync", category[t.kind], "Handed over", t.name, detail)
		p := auditlog.ActivityParams{
			Kind: "config", Outcome: "success", Actor: "git-sync", Category: category[t.kind], Action: "handed over",
			Target: t.name, Summary: fmt.Sprintf("The %s %s is managed in Git from now (%s)", t.kind, t.name, t.path),
			CommitSha: sha, Repository: repoPath, AgencyID: s.agency(),
		}
		switch t.kind {
		case "job":
			p.JobName, p.JobUID = t.name, t.uid
		case "workflow":
			p.WorkflowName, p.WorkflowUID = t.name, t.uid
		}
		_ = auditlog.WriteActivity(ctx, s.db, p)
	}
}

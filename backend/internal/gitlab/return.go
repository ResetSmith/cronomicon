package gitlab

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/auditlog"
	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/workflow"
)

// The return (2.6.1 HO-9, question 288): a job, a workflow or a schedule
// managed in Git becomes one built in the app, and stays itself.
//
// A composer marks it "keep in the app when its file is removed" (direction
// 'return'); the mark is refused when the app's editor would not accept the
// definition as its file says it (question 295, api/moves_mount.go), and keeps
// a digest of what was judged. While the file is there nothing changes. The
// sync that finds the file gone, where it would delete the row, KEEPS it: it
// clears the Git columns, sets the row's source to the app's, carries every
// copy of the source (the mirror of takeOver), pins a workflow's steps as a
// save does, records the definition as its editor's input as its revision
// `returned`, and spends the mark. Nothing is deleted.
//
// The file can change after the mark, and say what the editor would refuse.
// The definition is kept in the app all the same (the owner, 2026-12-13:
// "move anyways with a warning"), and what was not judged is said: when its
// row no longer gives the digest the mark was judged on (its file or its
// script's run type changed), or the commit that removes its file removes
// the script or a schedule it names, the repository's problems carry a
// warning and the change log's record of the return says it too, so that its
// people open it in the editor. Only a definition the app has no form for at
// all is HELD: a job whose file came to give its own body with no script, or
// one that cannot be read. It is neither kept nor deleted (its row is counted
// as seen by this sync, so the prune passes it), and the repository's
// problems say why, until its file is put back or the mark withdrawn.
//
// The return happens where the prune would delete the row, and only where
// that prune runs: when its kind of file parsed and resolved cleanly
// (jobsOK, wfsOK, schedsOK). A file that is refused is not a file removed.

// returnMark is a definition of this repository marked to be kept in the app.
type returnMark struct{ uid, digest string }

// returnMarks are this repository's definitions managed in Git that are
// marked to be kept in the app when their file is removed, by kind and name.
type returnMarks map[string]map[string]returnMark

func (s *Service) returnMarks(ctx context.Context, q RenderQuerier) (returnMarks, error) {
	out := returnMarks{"job": {}, "workflow": {}, "schedule": {}}
	for kind, table := range map[string]string{"job": "jobs", "workflow": "workflows", "schedule": "schedules"} {
		//nolint:gosec // the table is one of three literals
		rows, err := q.QueryContext(ctx, `
			SELECT d.name, d.uid, COALESCE(m.judged_digest, '') FROM `+table+` d
			  JOIN definition_moves m ON m.kind = ? AND m.uid = d.uid AND m.direction = 'return'
			 WHERE d.source = 'git' AND d.repo_id = ? AND d.deleted_at IS NULL`, kind, s.repo())
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var name string
			var m returnMark
			if err := rows.Scan(&name, &m.uid, &m.digest); err != nil {
				rows.Close()
				return nil, err
			}
			out[kind][name] = m
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// returnPlan is what this sync will do with the marked definitions whose file
// is gone: keep each in the app (going), or hold it as it is, with the reason.
type returnPlan struct {
	going map[string]map[string]string // kind → name → uid
	held  map[string]map[string]heldReturn
	// notes: what was not judged of a definition kept in the app, said in
	// the repository's problems and the change log (kind → name → sentences).
	notes map[string]map[string][]string
}

type heldReturn struct{ uid, why string }

func (p returnPlan) isGoing(kind, name string) bool {
	_, ok := p.going[kind][name]
	return ok
}

// planReturns judges, before the transaction and on the pool, each marked
// definition whose file this sync did not read: its row is not written by
// this sync (no file), so what the pool reads is what the transaction would.
// read is every name of each kind this sync read a file for (a refused file
// included: a refused file is not a file removed); parsed is whether that
// kind's files were all read, without which nothing of the kind is judged.
//
// What the mark was judged on is asked as it will be after this sync, from
// this sync's files where it depends on them: the run type of a job's script
// (scriptType: the script as this sync's files say it, or absent when the
// commit removes it), and each schedule a job or a workflow names (schedule:
// whether one of that name answers after this sync). What differs is a note
// (the review of HO3, findings 3 and 4).
func (s *Service) planReturns(ctx context.Context, marks returnMarks, read map[string]map[string]bool, parsed map[string]bool,
	scriptType func(name string) (string, bool), schedule func(name string) bool) returnPlan {
	p := returnPlan{
		going: map[string]map[string]string{"job": {}, "workflow": {}, "schedule": {}},
		held:  map[string]map[string]heldReturn{"job": {}, "workflow": {}, "schedule": {}},
		notes: map[string]map[string][]string{"job": {}, "workflow": {}, "schedule": {}},
	}
	// Schedules first: a job or a workflow kept in the app may name one.
	for _, kind := range []string{"schedule", "workflow", "job"} {
		if !parsed[kind] {
			continue
		}
		for name, m := range marks[kind] {
			if read[kind][name] {
				continue // its file is there: nothing changes while it is
			}
			held, notes := s.judgeReturn(ctx, kind, m, scriptType, func(ref string) bool {
				return schedule(ref) || p.isGoing("schedule", ref)
			})
			if held != "" {
				p.held[kind][name] = heldReturn{m.uid, held}
				continue
			}
			p.going[kind][name] = m.uid
			if len(notes) > 0 {
				p.notes[kind][name] = notes
			}
		}
	}
	return p
}

// judgeReturn is why a marked definition whose file is gone cannot be kept in
// the app at this sync (held), or what of it was not judged (notes).
func (s *Service) judgeReturn(ctx context.Context, kind string, m returnMark,
	scriptType func(string) (string, bool), schedule func(string) bool) (held string, notes []string) {
	in, why, err := ComposeInputOf(ctx, s.db, kind, m.uid)
	if err != nil {
		return "it could not be read (" + err.Error() + ")", nil
	}
	if why != "" {
		return why + " (its file changed after it was marked)", nil
	}
	var runType string
	if kind == "job" {
		ref, _ := in["scriptRef"].(string)
		rt, ok := scriptType(ref)
		if ok {
			runType = rt
		} else {
			notes = append(notes, fmt.Sprintf("the script it names (%s) is removed from the repository by the same commit: "+
				"it does not run until the script is back or it is given another in the editor", ref))
		}
	}
	if refs, _ := in["scheduleRefs"].([]string); len(refs) > 0 {
		for _, ref := range refs {
			if !schedule(ref) {
				notes = append(notes, fmt.Sprintf("the schedule it names (%s) is removed from the repository by the same commit, "+
					"and the agency builds none of that name in the app: its entry keeps the last timing; choose a schedule in the editor", ref))
			}
		}
	}
	if digest, derr := ReturnDigest(in, runType); derr != nil || m.digest == "" || digest != m.digest {
		notes = append(notes, "its file, or its script's run type, changed after it was marked, so the app's editor was not asked "+
			"about what it says now: open it in the editor and save it to see whether the editor accepts it")
	}
	return "", notes
}

// returnedDef is one definition a sync kept in the app, for the record
// written once the sync has committed.
type returnedDef struct {
	kind, name, uid, path string
	notes                 []string // what was not judged (returnPlan.notes)
}

// returnDef keeps a marked definition managed in Git in the app, in the
// sync's transaction, before the prune. It returns nil when the row is no
// longer this repository's marked Git definition (the mark was withdrawn
// since the sync read it): the prune then treats it as any file removed.
//
// It carries every copy of the source that a live reference reads, the
// mirror of takeOver (TestHO4_EveryCopyOfASourceIsCarriedOrHistory holds the
// list): its pause, its own reactions and schedule entries (which were its
// file's and are the app's from now), the reactions that watch it (by
// identity, and by name with none), its reference bindings, its deferred and
// parked runs, its entity code, and the steps of the agency's workflows
// built in the app that state its source. A workflow's own steps are pinned
// by identity, as a save pins them (2.6.0 DS-10). The runner pins retired
// from its file are dropped: their key is a file's. History stays as written.
func (s *Service) returnDef(ctx context.Context, tx *sql.Tx, kind, uid, name, now string) (*returnedDef, error) {
	table := map[string]string{"job": "jobs", "workflow": "workflows", "schedule": "schedules"}[kind]
	if table == "" {
		return nil, fmt.Errorf("keep in the app: unknown kind %q", kind)
	}
	var path string
	//nolint:gosec // the table is one of three literals
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(source_path, '') FROM `+table+` WHERE uid = ?`, uid).Scan(&path); err != nil {
		return nil, fmt.Errorf("keep the %s %s in the app: %w", kind, name, err)
	}
	// Its agency is its repository's (a Git row's agency is read from its
	// repository, not from owner_agency, which sync writes once: HO0), and
	// it stays that agency's (HO-1). The mark is asked here, before the
	// owner's trigger would drop it.
	//nolint:gosec // the table is one of three literals
	res, err := tx.ExecContext(ctx, `
		UPDATE `+table+` SET source = 'cronomicon', repo_id = NULL, source_path = NULL, synced_at = NULL,
		       owner_agency = ?, created_by = COALESCE(created_by, 'git-sync'), created_at = COALESCE(created_at, ?),
		       last_modified_by = 'git-sync', last_modified_at = ?
		 WHERE uid = ? AND source = 'git' AND repo_id = ? AND deleted_at IS NULL
		   AND EXISTS (SELECT 1 FROM definition_moves m WHERE m.kind = ? AND m.uid = ? AND m.direction = 'return')`,
		s.agency(), now, now, uid, s.repo(), kind, uid)
	if err != nil {
		return nil, fmt.Errorf("keep the %s %s in the app: %w", kind, name, err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, nil
	}
	steps := []struct {
		what, query string
		args        []any
	}{
		{"its pause", `UPDATE paused_jobs SET source = 'cronomicon' WHERE owner_kind = ? AND owner_uid = ?`, []any{kind, uid}},
		{"its own reactions", `UPDATE reactions SET owner_source = 'cronomicon' WHERE owner_kind = ? AND owner_uid = ?`, []any{kind, uid}},
		{"its schedule entries", `UPDATE definition_schedules SET owner_source = 'cronomicon' WHERE owner_kind = ? AND owner_uid = ?`, []any{kind, uid}},
		{"the reactions that watch it", `UPDATE reactions SET on_source = 'cronomicon' WHERE on_kind = ? AND on_uid = ?`, []any{kind, uid}},
		// One that watches it by name with no identity, of its agency: a
		// reaction written while it was a file of this repository that the
		// upstream pass has not yet given an identity, or one of this sync's
		// files that says onSource: cronomicon of it (the upstream pass ran
		// while the row was still Git). It means this definition (DS-3).
		{"the reactions that watch it by name", `UPDATE reactions SET on_source = 'cronomicon', on_uid = ?
		   WHERE on_kind = ? AND on_name = ? AND COALESCE(on_uid, '') = ''
		     AND COALESCE(NULLIF(` + agencyid.DefinitionOf("reactions.owner_uid", "reactions.owner_kind") + `, ''), 'global') = ?`,
			[]any{uid, kind, name, s.agency()}},
		{"its reference bindings", `UPDATE reference_bindings SET owner_source = 'cronomicon' WHERE owner_kind = ? AND owner_uid = ?`, []any{kind, uid}},
		{"its deferred and parked runs", `UPDATE pending_runs SET source = 'cronomicon',
		     params_json = CASE WHEN params_json IS NOT NULL AND json_valid(params_json)
		                        THEN json_set(params_json, '$.JobSource', 'cronomicon') ELSE params_json END
		   WHERE kind = ? AND owner_uid = ?`, []any{kind, uid}},
		{"its entity code", `UPDATE entity_codes SET source = 'cronomicon', repo_id = NULL WHERE kind = ? AND uid = ? AND deleted_at IS NULL`,
			[]any{kind, uid}},
	}
	if kind == "job" {
		steps = append(steps, struct {
			what, query string
			args        []any
		}{"the runner pins retired from its file", `DELETE FROM retired_runner_pins WHERE job_uid = ?`, []any{uid}})
	}
	for _, st := range steps {
		if _, err := tx.ExecContext(ctx, st.query, st.args...); err != nil {
			return nil, fmt.Errorf("keep the %s %s in the app: %s: %w", kind, name, st.what, err)
		}
	}
	switch kind {
	case "job":
		if err := s.unstateStepSource(ctx, tx, uid, name, "git"); err != nil {
			return nil, fmt.Errorf("keep the job %s in the app: the steps that state its source: %w", name, err)
		}
	case "workflow":
		var raw string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(steps, '[]') FROM workflows WHERE uid = ?`, uid).Scan(&raw); err != nil {
			return nil, fmt.Errorf("keep the workflow %s in the app: its steps: %w", name, err)
		}
		pinned, _, err := workflow.PinJobSteps(ctx, tx, json.RawMessage(raw), workflow.AgencyHome(s.agency()))
		if err != nil {
			return nil, fmt.Errorf("keep the workflow %s in the app: pin its steps: %w", name, err)
		}
		if len(pinned) > 0 && string(pinned) != raw {
			if _, err := tx.ExecContext(ctx, `UPDATE workflows SET steps = ? WHERE uid = ?`, string(pinned), uid); err != nil {
				return nil, fmt.Errorf("keep the workflow %s in the app: pin its steps: %w", name, err)
			}
		}
	}
	// Its last file, as the editor's input: its first revision in the app, or
	// the next after those it had before a handover (HO-11), restorable.
	in, why, err := ComposeInputOf(ctx, tx, kind, uid)
	if err == nil && why != "" {
		err = fmt.Errorf("%s", why)
	}
	if err != nil {
		return nil, fmt.Errorf("keep the %s %s in the app: its revision: %w", kind, name, err)
	}
	blob, err := json.Marshal(in)
	if err != nil {
		return nil, fmt.Errorf("keep the %s %s in the app: its revision: %w", kind, name, err)
	}
	sum := sha256.Sum256(blob)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO definition_revisions
		       (id, kind, source, name, revision_no, action, actor, created_at, snapshot_json, snapshot_digest, uid)
		VALUES (?, ?, 'cronomicon', ?,
		        COALESCE((SELECT MAX(revision_no) FROM definition_revisions WHERE kind = ? AND uid = ?), 0) + 1,
		        'returned', 'git-sync', ?, ?, ?, ?)`,
		db.NewID(), kind, name, kind, uid, now, string(blob), hex.EncodeToString(sum[:]), uid); err != nil {
		return nil, fmt.Errorf("keep the %s %s in the app: its revision: %w", kind, name, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM definition_moves WHERE kind = ? AND uid = ?`, kind, uid); err != nil {
		return nil, fmt.Errorf("keep the %s %s in the app: its mark: %w", kind, name, err)
	}
	return &returnedDef{kind: kind, name: name, uid: uid, path: path}, nil
}

// noteReturnCheck keeps what was not judged of a definition kept in the app
// (definition_return_checks, 2.6.1 HO5) until someone saves it in the editor,
// for the notice and for its panel and editor; a definition kept with nothing
// to check has none (and any from an earlier return is cleared).
func (s *Service) noteReturnCheck(ctx context.Context, tx *sql.Tx, kind, uid string, notes []string, now string) error {
	if len(notes) == 0 {
		_, err := tx.ExecContext(ctx, `DELETE FROM definition_return_checks WHERE kind = ? AND uid = ?`, kind, uid)
		return err
	}
	b, err := json.Marshal(notes)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO definition_return_checks (kind, uid, notes, returned_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (kind, uid) DO UPDATE SET notes = excluded.notes, returned_at = excluded.returned_at`, kind, uid, string(b), now)
	if err != nil {
		return fmt.Errorf("keep what the %s kept in the app has to check: %w", kind, err)
	}
	return nil
}

// holdReturns keeps each held definition as it is, by counting it as seen by
// this sync (the prune deletes only what this sync did not stamp), and says
// why in the repository's problems.
func (s *Service) holdReturns(ctx context.Context, tx *sql.Tx, p returnPlan, now string) error {
	for kind, byName := range p.held {
		table := map[string]string{"job": "jobs", "workflow": "workflows", "schedule": "schedules"}[kind]
		for name, h := range byName {
			//nolint:gosec // the table is one of three literals
			if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET synced_at = ? WHERE uid = ? AND source = 'git' AND repo_id = ?`,
				now, h.uid, s.repo()); err != nil {
				return fmt.Errorf("hold the %s %s: %w", kind, name, err)
			}
			s.logWarn("git sync: its file is removed and it is marked to be kept in the app, but it is held as it is, neither kept "+
				"in the app nor deleted, because the app has no form for it: "+h.why+"; put its file back (and change what it "+
				"says), or withdraw the mark to let the next sync delete it", kind, name)
		}
	}
	return nil
}

// warnReturnNotes says, in the repository's problems, what was not judged of
// each definition this sync kept in the app.
func (s *Service) warnReturnNotes(returned []returnedDef) {
	for _, r := range returned {
		for _, n := range r.notes {
			s.logWarn("git sync: kept in the app (its file is removed, and it was marked to be kept), with something to "+
				"check: "+n, r.kind, r.name)
		}
	}
}

// warnReturnState says what the files of this repository still state of a
// definition this sync kept in the app: a step of its workflows that says
// jobSource: git of a job kept in the app fails when the workflow runs.
func (s *Service) warnReturnState(returned []returnedDef, wfs []WorkflowYAML) {
	kept := map[string]bool{}
	for _, r := range returned {
		if r.kind == "job" {
			kept[r.name] = true
		}
	}
	if len(kept) == 0 {
		return
	}
	for _, wf := range wfs {
		walkStepRefs(wf.Spec.Steps, func(st stepRef) {
			if st.source == "git" && kept[st.name] {
				s.logWarn("git sync: a step says jobSource: git of a job this sync kept in the app (its file was removed): "+
					"the step fails when the workflow runs; take the line out (the job is built in the app now)",
					"workflow", wf.Metadata.Name, "step", st.name, "file", wf.SourcePath)
			}
		}, func(string) {})
	}
}

// recordReturns writes each definition kept in the app to the change log and
// the activity stream, under its agency, by the repository's sync (HO-10).
// After the sync has committed.
func (s *Service) recordReturns(ctx context.Context, returned []returnedDef, sha string) {
	category := map[string]string{"job": "Jobs", "workflow": "Workflows", "schedule": "Schedules"}
	repoPath := repoDisplayPath(s.repoURL)
	for _, r := range returned {
		detail := fmt.Sprintf("Kept in the app: its file %s was removed from the repository %s (commit %.12s), and it was marked to be kept. "+
			"It is built in the app from now; its identity, history, tags, notes and bindings are kept, and its last file is its latest revision.",
			r.path, repoPath, sha)
		outcome := "success"
		if len(r.notes) > 0 {
			detail += " To check: " + strings.Join(r.notes, "; ") + "."
			outcome = "warning"
		}
		_ = auditlog.WriteChangeLog(ctx, s.db, s.agency(), "git-sync", category[r.kind], "Returned to the app", r.name, detail)
		p := auditlog.ActivityParams{
			Kind: "config", Outcome: outcome, Actor: "git-sync", Category: category[r.kind], Action: "returned to the app",
			Target: r.name, Summary: fmt.Sprintf("The %s %s is built in the app from now (its file %s was removed)", r.kind, r.name, r.path),
			CommitSha: sha, Repository: repoPath, AgencyID: s.agency(),
		}
		switch r.kind {
		case "job":
			p.JobName, p.JobUID = r.name, r.uid
		case "workflow":
			p.WorkflowName, p.WorkflowUID = r.name, r.uid
		}
		_ = auditlog.WriteActivity(ctx, s.db, p)
	}
}

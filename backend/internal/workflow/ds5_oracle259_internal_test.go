package workflow

// The 2.5.9 walks, kept VERBATIM as DS-5's oracle (2.6.0 DS3): only renamed
// (resolveJobDef259, loadChildWorkflow259, stepSourceOrder259). Do not edit
// them to follow the code: they are what a reference resolved to before the
// order between the two sources was deleted, and TestDS5_* holds the code
// equal to them wherever no agency holds a name in both sources.

import (
	"context"
	"database/sql"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/repoid"
)

var _ = strings.TrimSpace

func (e *Engine) resolveJobDef259(ctx context.Context, ref StepRef, wfSource, home string) (string, jobDef, bool) {
	name := ref.Name
	// scan runs the def query with an arbitrary WHERE and returns the row's own
	// source, so the identity arm reports where the job actually lives rather
	// than where the step guessed it would.
	scan := func(where string, args ...any) (string, jobDef, bool) {
		var rt, sc, th, su, scr, rowSrc string
		var to, retries, backoff int
		var continueOnErr bool
		var ck sql.NullString
		var disabled, binned int
		var uid, agency string
		err := e.db.QueryRowContext(ctx,
			`SELECT run_type, COALESCE(scope,''), COALESCE(target_host,''), COALESCE(timeout_seconds,0), concurrency_key,
			        COALESCE(retries,0), COALESCE(backoff_seconds,0), COALESCE(continue_on_error,0),
			        COALESCE(ssh_user,''), COALESCE(ssh_credential,''),
			        enabled = 0, deleted_at IS NOT NULL, COALESCE(uid,''), source, COALESCE(`+agencyid.JobSQL("jobs")+`, '`+agencyid.Global+`')
			 FROM jobs WHERE `+where,
			args...).Scan(&rt, &sc, &th, &to, &ck, &retries, &backoff, &continueOnErr, &su, &scr, &disabled, &binned, &uid, &rowSrc, &agency)
		if err != nil {
			return "", jobDef{}, false
		}
		// CA-10 — the identity fold is gated to identity-capable run types here
		// (RP-7), at the single read point, so neither INSERT below can freeze it
		// onto a run the dispatch path would 409/ignore.
		if !execspec.IdentityCapableRunType(rt) {
			su, scr = "", ""
		}
		jd := jobDef{runType: rt, scope: sc, targetHost: th, sshUser: su, sshCred: scr, timeout: to, uid: uid, agency: agency, concurrencyKey: ck.String, retries: retries, backoffSeconds: backoff, continueOnError: continueOnErr}
		// FX-A1 — the row EXISTS, so A11 precedence has already chosen this source;
		// whether it may RUN is a separate question, answered here.
		//
		// This distinction is the whole fix. Filtering `enabled = 1 AND deleted_at
		// IS NULL` in the WHERE instead turns the precedence loop from "the first
		// source where the name exists" into "the first source where it is
		// runnable" — so binning a job would not refuse it, it would silently
		// substitute the SAME-NAMED job at the other source: a different script, run
		// type, scope and agency snapshot, reported as success. A11 (see
		// lookupJobDefs) resolves on existence, and the barred row still holds its
		// name here, so the search must stop at it.
		//
		// Every other field is carried through even for a barred job: the terminal
		// child run stays honest, JobScopes still authorizes against the real scope,
		// and continue_on_error still decides whether the WALK halts — a job the
		// operator marked best-effort must not become workflow-fatal by being binned.
		switch {
		case binned == 1:
			jd.unavailable = "Refused: the referenced job is in the recycle bin"
		case disabled == 1:
			jd.unavailable = "Refused: the referenced job is disabled"
		}
		return rowSrc, jd, true
	}

	// R2F-2 — an explicit identity is the whole resolution: one indexed lookup,
	// no source-precedence walk. A pinned step says WHICH job, so there is no
	// fallback to make, and a uid that no longer resolves must REFUSE rather than
	// drop back to a same-named job — the RX purge-recreate semantics, where a
	// new identity is a new job on purpose. This is also what makes a twin pair
	// buildable: the ambiguity refusal below is unreachable from a pinned step.
	if ref.UID != "" {
		if src, jd, ok := scan(`uid = ?`, ref.UID); ok {
			return src, jd, true
		}
		// Dangling. Report at the step's own effective source so the terminal
		// child run still carries a legal source value.
		return stepSourceOrder259(ref.Source, wfSource)[0], jobDef{runType: "bash",
			unavailable: "Refused: the job this step points to no longer exists"}, true
	}

	for _, src := range stepSourceOrder259(ref.Source, wfSource) {
		// GR-16 — a Git name, for a workflow whose home is known: its own
		// repository's job (and, until §0a, then Global's). A repository holds
		// a name once, so there is nothing ambiguous to refuse; and a job of
		// that name in ANOTHER repository is not found at all, however many
		// there are. (The existence rule of FX-A1 holds: a binned or disabled
		// job of the home repository is the one found.)
		if src == "git" && home != "" {
			cond, arg := homeRepoSQL(home)
			if _, jd, ok := scan(`name = ? AND source = 'git' AND `+cond, name, arg); ok {
				return src, jd, true
			}
			continue
		}
		// And among the jobs built in the app, for a workflow of an AGENCY's
		// repository: that agency's, and no other's (see agencyOfHome).
		if agency := e.agencyOfHome(ctx, home); src == "cronomicon" && agency != "" {
			var nMatches int
			_ = e.db.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM jobs WHERE name = ? AND source = 'cronomicon'`+jobOfAgencySQL, name, agency).Scan(&nMatches)
			if nMatches > 1 {
				return src, jobDef{runType: "bash", source: src,
					unavailable: "Refused: this name matches more than one job; qualify the step by identity"}, true
			}
			if _, jd, ok := scan(`name = ? AND source = 'cronomicon'`+jobOfAgencySQL, name, agency); ok {
				return src, jd, true
			}
			continue
		}
		// R2-5 — a name may match two jobs within one source pool now. COUNT
		// first: an ambiguous reference REFUSES (fail closed, RA-17) rather than
		// running whichever row SQLite returns — a step that silently picks a
		// department's job is the substitution hazard the FX-A1 comment above
		// describes, made worse. R2F-2 gives the operator the way out: re-pick
		// the job in the editor and the step carries its identity instead.
		var nMatches int
		_ = e.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM jobs WHERE name = ? AND source = ?`, name, src).Scan(&nMatches)
		if nMatches > 1 {
			return src, jobDef{runType: "bash", source: src,
				unavailable: "Refused: this name matches more than one job; qualify the step by identity"}, true
		}
		if _, jd, ok := scan(`name = ? AND source = ?`, name, src); ok {
			return src, jd, true
		}
	}
	return "", jobDef{}, false
}

func (e *Engine) loadChildWorkflow259(ctx context.Context, ref WorkflowRef, parentSource, home string) (source string, steps []Step, wfID int64, childHome string, ok bool) {
	name := ref.Name
	if ref.UID != "" {
		var raw, src, owner string
		var rowid int64
		var repo sql.NullString
		var off bool
		if err := e.db.QueryRowContext(ctx, `
			SELECT rowid, steps, source, repo_id, enabled = 0 OR deleted_at IS NOT NULL,
			       COALESCE(NULLIF(owner_agency, ''), ?) FROM workflows WHERE uid = ?`,
			agencyid.Global, ref.UID).Scan(&rowid, &raw, &src, &repo, &off, &owner); err != nil || off {
			return "", nil, 0, "", false
		}
		parsed, perr := ParseSteps(raw)
		if perr != nil {
			e.log.Error("workflow: sub-workflow has unparseable steps", "child", name, "uid", ref.UID, "err", perr)
			return "", nil, 0, "", false
		}
		if src == "git" {
			childHome = repoid.Global
			if repo.Valid && repo.String != "" {
				childHome = repo.String
			}
		} else {
			childHome = AgencyHome(owner) // C11, defect 79 (Home)
		}
		return src, parsed, rowid, childHome, true
	}
	order := []string{parentSource, "git"}
	if parentSource == "git" {
		order = []string{"git", "cronomicon"}
	}
	for _, src := range order {
		var raw string
		var rowid int64
		var repo sql.NullString
		err := sql.ErrNoRows
		switch agency := e.agencyOfHome(ctx, home); {
		case src == "git" && home != "":
			// The repository's own workflow of the name, and no other's (§0a,
			// IN-8; until then Global's next). One that may not run fails the
			// step, as a step whose job is disabled does.
			var off bool
			cond, arg := homeRepoSQL(home)
			err = e.db.QueryRowContext(ctx, `
				SELECT rowid, steps, repo_id, enabled = 0 OR deleted_at IS NOT NULL FROM workflows
				 WHERE name = ? AND source = 'git' AND `+cond,
				name, arg).Scan(&rowid, &raw, &repo, &off)
			if err == nil && off {
				return "", nil, 0, "", false
			}
		case src == "cronomicon" && agency != "":
			// A workflow built in the app, for a parent of a repository:
			// that agency's, and no other's (see agencyOfHome).
			err = e.db.QueryRowContext(ctx, `
				SELECT rowid, steps, repo_id FROM workflows
				 WHERE name = ? AND source = 'cronomicon' AND enabled = 1 AND deleted_at IS NULL
				   AND owner_agency = ?
				 ORDER BY rowid LIMIT 1`,
				name, agency).Scan(&rowid, &raw, &repo)
		case src == "cronomicon":
			// Unpinned, among the workflows built in the app: the one that
			// holds the name, in any state. Several (two agencies' of one
			// name) is ambiguous and fails the step, as a step's job does; one
			// that is binned or disabled fails it too, and is not replaced.
			var n int
			var off bool
			if qerr := e.db.QueryRowContext(ctx, `
				SELECT COUNT(*), COALESCE(MAX(enabled = 0 OR deleted_at IS NOT NULL), 0), COALESCE(MIN(rowid), 0)
				  FROM workflows WHERE name = ? AND source = 'cronomicon'`, name).Scan(&n, &off, &rowid); qerr != nil {
				err = qerr
				break
			}
			if n > 1 || (n == 1 && off) {
				return "", nil, 0, "", false
			}
			if n == 1 {
				err = e.db.QueryRowContext(ctx, `SELECT steps, repo_id FROM workflows WHERE rowid = ?`, rowid).Scan(&raw, &repo)
			}
		default:
			// Unpinned, among the Git workflows, for a parent with no home: Global's
			// repository's, the only one such a parent can have meant; and as
			// above, one that is off fails the step rather than being replaced.
			var off bool
			err = e.db.QueryRowContext(ctx, `
				SELECT rowid, steps, repo_id, enabled = 0 OR deleted_at IS NOT NULL FROM workflows
				 WHERE name = ? AND source = 'git' AND COALESCE(repo_id, ?) = ?`,
				name, repoid.Global, repoid.Global).Scan(&rowid, &raw, &repo, &off)
			if err == nil && off {
				return "", nil, 0, "", false
			}
		}
		if err != nil {
			continue
		}
		parsed, perr := ParseSteps(raw)
		if perr != nil {
			e.log.Error("workflow: sub-workflow has unparseable steps", "child", name, "source", src, "err", perr)
			continue
		}
		if src == "git" {
			childHome = repoid.Global
			if repo.Valid && repo.String != "" {
				childHome = repo.String
			}
		} else {
			// A child built in the app is at home in its owner agency (Home;
			// C11, defect 79).
			owner := agencyid.Global
			_ = e.db.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(owner_agency, ''), ?) FROM workflows WHERE rowid = ?`,
				agencyid.Global, rowid).Scan(&owner)
			childHome = AgencyHome(owner)
		}
		return src, parsed, rowid, childHome, true
	}
	return "", nil, 0, "", false
}

func stepSourceOrder259(override, wfSource string) []string {
	if override != "" {
		return []string{override}
	}
	other := "cronomicon"
	if wfSource == "cronomicon" {
		other = "git"
	}
	return []string{wfSource, other}
}

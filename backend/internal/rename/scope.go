package rename

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ResetSmith/cronomicon/internal/secrets"
	"regexp"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
)

// 2.7.1 SR: renaming a scope built in the app. A scope is found by NAME in
// its agency (agencyid.ScopeIn): by the agency's jobs, its variables and
// secrets scoped to it, and its waiting runs. ApplyScope renames the scope and
// moves every one of those that is the app's to move, in the caller's
// transaction, and reports what it cannot change (files of the agency's
// repository, runners on their own inventory) and what already names the new
// name. A dry run is the same call rolled back.

// The scope refusals ApplyScope returns besides ErrNotFound and ErrSameName.
var (
	ErrScopeInGit     = errors.New("a scope managed in Git is renamed in its repository")
	ErrScopeBadName   = errors.New("a scope's name is letters, digits, - and _ (as when it is created)")
	ErrScopeNameInUse = errors.New("the agency has a scope of that name")
)

// scopeNameRE is a scope's name as the API's LocalScopeInput states it and
// the create form checks it.
var scopeNameRE = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// ScopeBusy is a refusal: a run is running on the scope (SR-Q2). A running
// run's certificate renewal and its setup handover find the scope by name.
type ScopeBusy struct{ Running int }

func (e *ScopeBusy) Error() string {
	if e.Running == 1 {
		return "a run is running on this scope; rename it when it has finished (waiting runs move with it)"
	}
	return fmt.Sprintf("%d runs are running on this scope; rename it when they have finished (waiting runs move with it)", e.Running)
}

// RowRef names a variable or a secret.
type RowRef struct {
	Kind   string `json:"kind"` // "secret" | "var"
	Key    string `json:"key"`
	Agency string `json:"agencyId"`
}

// RowClash is a refusal: the agency has a variable or a secret of the same
// key on the old name and on the new one, so moving its own rows would make
// two (the code of a move that would clash, owner_conflict).
type RowClash struct{ Rows []RowRef }

func (e *RowClash) Error() string {
	var names []string
	for _, r := range e.Rows {
		names = append(names, r.Kind+" "+r.Key)
	}
	return "the agency already has " + strings.Join(names, ", ") + " on the new name: delete or rename one of each pair first"
}

// ScopeRowsShared is a refusal: the scope is the built-in agency's, and its
// variables or secrets on the scope's name are every agency's to use, so
// another agency's scope of the same name reads them too. Moving them with
// the rename would take them from that scope's runs; leaving them would take
// them from this scope's (the review of 2.7.1). Scopes counts the other
// scopes of the name, Rows the built-in agency's rows on it.
type ScopeRowsShared struct{ Scopes, Rows int }

func (e *ScopeRowsShared) Error() string {
	scopes := "another agency's scope of the same name reads them too"
	if e.Scopes > 1 {
		scopes = fmt.Sprintf("%d other scopes of the same name read them too", e.Scopes)
	}
	return fmt.Sprintf("this scope's %d variables and secrets belong to the built-in agency and %s: renaming would take them from those scopes' runs. Give the other scopes their own copies first, or move these to an agency", e.Rows, scopes)
}

// ScopeRequest is one scope rename.
type ScopeRequest struct {
	ScopeID string
	NewName string
	Actor   string
	At      string // RFC3339 UTC
}

// ScopeReport is what a scope rename did, or would do.
type ScopeReport struct {
	Kind    string `json:"kind"` // "scope"
	ID      string `json:"id"`
	OldName string `json:"oldName"`
	NewName string `json:"newName"`
	Agency  string `json:"agencyId"`

	// Moved with it.
	Jobs         []Ref    `json:"jobs"`         // the agency's app jobs on it (binned ones too)
	Rows         []RowRef `json:"rows"`         // the agency's own variables and secrets on it
	WaitingRuns  int      `json:"waitingRuns"`  // queued runs on it
	DeferredRuns int      `json:"deferredRuns"` // runs deferred to a time, not started
	Revisions    int      `json:"revisions"`    // saved versions of its app jobs naming it

	// Will stop finding it.
	GitJobs        []Ref    `json:"gitJobs"`        // files of the agency's repository naming it: the tick (SR-Q5)
	LocalInventory []Ref    `json:"localInventory"` // runners on their own inventory that may serve it
	StopReaching   []RowRef `json:"stopReaching"`   // shared rows on the old name the agency's runs used to receive

	// Already name the new name: they find this scope after the rename.
	AlreadyJobs []Ref    `json:"alreadyJobs"`
	AlreadyRows []RowRef `json:"alreadyRows"`
	AlreadyRuns int      `json:"alreadyRuns"`
}

// NeedsAck says whether the rename needs the word that the files will be
// changed (gitFilesChanged).
func (r *ScopeReport) NeedsAck() bool { return len(r.GitJobs) > 0 }

// runOfScopeSQL is "the run `runs` is on the scope named ?1 of agency ?2":
// the claim's own reading of a waiting run's scope (agencyid.ScopeIn under
// RunScopeOwnerSQL), and for a started run its stamped owner too.
func runOfScopeSQL() string {
	return `runs.scope = ?1 AND (` + agencyid.RunScopeOwnerSQL("runs.agencies_json") + ` = ?2 OR runs.owner_agency = ?2)`
}

// ApplyScope renames the scope in tx and returns what it did. A refusal is
// one of the errors above or *ScopeBusy / *RowClash; anything else is a
// failure. The caller checks NeedsAck, commits or rolls back, and writes the
// audit row after the commit.
func ApplyScope(ctx context.Context, tx *sql.Tx, req ScopeRequest) (*ScopeReport, error) {
	var name, source, owner string
	err := tx.QueryRowContext(ctx, `SELECT name, source, `+agencyid.Owner("owner_agency")+` FROM scopes WHERE id = ?`, req.ScopeID).
		Scan(&name, &source, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	switch {
	case source != "cronomicon":
		return nil, ErrScopeInGit
	case !scopeNameRE.MatchString(req.NewName):
		return nil, ErrScopeBadName
	case req.NewName == name:
		return nil, ErrSameName
	}
	var taken int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM scopes WHERE `+agencyid.Owner("owner_agency")+` = ? AND name = ? AND id <> ?`,
		owner, req.NewName, req.ScopeID).Scan(&taken); err != nil {
		return nil, err
	}
	if taken > 0 {
		return nil, ErrScopeNameInUse
	}

	rep := &ScopeReport{Kind: "scope", ID: req.ScopeID, OldName: name, NewName: req.NewName, Agency: owner,
		Jobs: []Ref{}, Rows: []RowRef{}, GitJobs: []Ref{}, LocalInventory: []Ref{}, StopReaching: []RowRef{},
		AlreadyJobs: []Ref{}, AlreadyRows: []RowRef{}}

	// A clash first: the agency's own row of a key on both names.
	clash, err := rowRefs(ctx, tx, `
		SELECT 'secret', o.key, ?3 FROM secrets o
		 WHERE `+agencyid.Owner("o.owner_agency")+` = ?3 AND o.scope = ?1
		   AND EXISTS (SELECT 1 FROM secrets n WHERE `+agencyid.Owner("n.owner_agency")+` = ?3 AND n.scope = ?2 AND n.key = o.key)
		UNION ALL
		SELECT 'var', o.key, ?3 FROM env_vars o
		 WHERE `+agencyid.Owner("o.owner_agency")+` = ?3 AND o.scope = ?1
		   AND EXISTS (SELECT 1 FROM env_vars n WHERE `+agencyid.Owner("n.owner_agency")+` = ?3 AND n.scope = ?2 AND n.key = o.key)
		ORDER BY 1, 2`, name, req.NewName, owner)
	if err != nil {
		return nil, err
	}
	if len(clash) > 0 {
		return nil, &RowClash{Rows: clash}
	}
	// The built-in agency's rows on the name are read by every agency's scope
	// of it: move them only when no other scope has the name.
	if owner == agencyid.Global {
		var others, shared int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM scopes WHERE name = ? AND id <> ?`, name, req.ScopeID).Scan(&others); err != nil {
			return nil, err
		}
		if others > 0 {
			if err := tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM secrets WHERE scope = ?1 AND `+agencyid.Owner("owner_agency")+` = ?2)
				 + (SELECT COUNT(*) FROM env_vars WHERE scope = ?1 AND `+agencyid.Owner("owner_agency")+` = ?2)`, name, owner).Scan(&shared); err != nil {
				return nil, err
			}
			if shared > 0 {
				return nil, &ScopeRowsShared{Scopes: others, Rows: shared}
			}
		}
	}

	if err := findScopeOutside(ctx, tx, req, name, owner, rep); err != nil {
		return nil, err
	}

	// The writes.
	if _, err := tx.ExecContext(ctx, `UPDATE scopes SET name = ?, last_modified_by = ?, last_modified_at = ? WHERE id = ?`,
		req.NewName, req.Actor, req.At, req.ScopeID); err != nil {
		return nil, fmt.Errorf("rename the scope: %w", err)
	}
	jobOwner := agencyid.JobOwnerSQL("d")
	if rep.Jobs, err = refs(ctx, tx, `UPDATE jobs SET scope = ?1
		 WHERE uid IN (SELECT d.uid FROM jobs d WHERE d.source = 'cronomicon' AND d.scope = ?2 AND `+jobOwner+` = ?3)
		RETURNING uid, name, ?3, '', deleted_at IS NOT NULL`, req.NewName, name, owner); err != nil {
		return nil, fmt.Errorf("move the scope's jobs: %w", err)
	}
	if rep.Rows, err = rowRefs(ctx, tx, `UPDATE secrets SET scope = ?1, last_modified_by = ?4, last_modified_at = ?5
		 WHERE `+agencyid.Owner("owner_agency")+` = ?3 AND scope = ?2
		RETURNING 'secret', key, ?3`, req.NewName, name, owner, req.Actor, req.At); err != nil {
		return nil, fmt.Errorf("move the scope's secrets: %w", err)
	}
	vars, err := rowRefs(ctx, tx, `UPDATE env_vars SET scope = ?1, last_modified_by = ?4, last_modified_at = ?5
		 WHERE `+agencyid.Owner("owner_agency")+` = ?3 AND scope = ?2
		RETURNING 'var', key, ?3`, req.NewName, name, owner, req.Actor, req.At)
	if err != nil {
		return nil, fmt.Errorf("move the scope's variables: %w", err)
	}
	rep.Rows = append(rep.Rows, vars...)
	res, err := tx.ExecContext(ctx, `UPDATE runs SET scope = ?3,
		     override_json = CASE WHEN json_valid(override_json) AND json_extract(override_json, '$.scope') = ?1
		                          THEN json_set(override_json, '$.scope', ?3) ELSE override_json END
		 WHERE status = 'queued' AND `+runOfScopeSQL(), name, owner, req.NewName)
	if err != nil {
		return nil, fmt.Errorf("move the scope's waiting runs: %w", err)
	}
	n, _ := res.RowsAffected()
	rep.WaitingRuns = int(n)
	// A deferred run keeps its parameters frozen as JSON (scheduler.EnqueueParams):
	// its Scope, and the override envelope as a STRING inside it ('' || keeps
	// json_set's result text, or it would be stored as an object).
	if rep.DeferredRuns, err = rewritePending(ctx, tx, `scope = ?
		   AND (SELECT `+jobOwner+` FROM jobs d WHERE d.uid = pending_runs.owner_uid) = ?`, []any{name, owner},
		`scope = ?`, []any{req.NewName}, func(p, env map[string]any) bool {
			changed := false
			if p["Scope"] == name {
				p["Scope"], changed = req.NewName, true
			}
			if env != nil && env["scope"] == name {
				env["scope"], changed = req.NewName, true
			}
			return changed
		}); err != nil {
		return nil, fmt.Errorf("move the scope's deferred runs: %w", err)
	}
	if rep.Revisions, err = rewriteRevisions(ctx, tx, "$.scope", name, req.NewName, `SELECT d.uid FROM jobs d
		 WHERE d.source = 'cronomicon' AND `+jobOwner+` = ?`, owner); err != nil {
		return nil, err
	}
	// A host-key review not yet decided, and a scan not yet answered, carry the
	// scope's id and its name as a label for the review screen: the label
	// follows (by id, so another agency's scope of the name is untouched).
	if _, err := tx.ExecContext(ctx, `UPDATE pending_host_keys SET scope_name = ?
		 WHERE scope_id = ? AND approved_at IS NULL AND rejected_at IS NULL`, req.NewName, req.ScopeID); err != nil {
		return nil, fmt.Errorf("relabel the scope's pending host keys: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE host_key_scan_targets SET scope_name = ? WHERE scope_id = ?`, req.NewName, req.ScopeID); err != nil {
		return nil, fmt.Errorf("relabel the scope's pending scans: %w", err)
	}

	// The masking dictionary names a value by its secret's or key's name
	// (2.7.0): it is built again (lazily; the caller's commit lands first in
	// practice, and the TTL bounds the rest).
	secrets.RedactionSourceChanged()

	// SR-Q2, judged after the writes and inside the transaction: a run the
	// claim took before the UPDATE kept the old name and is running now.
	var running int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM runs WHERE status = 'running' AND `+runOfScopeSQL(), name, owner).Scan(&running); err != nil {
		return nil, err
	}
	if running > 0 {
		return nil, &ScopeBusy{Running: running}
	}
	return rep, nil
}

// findScopeOutside reads, before the writes, what the rename cannot change
// and what already names the new name.
func findScopeOutside(ctx context.Context, tx *sql.Tx, req ScopeRequest, name, owner string, rep *ScopeReport) error {
	jobOwner := agencyid.JobOwnerSQL("d")
	var err error
	if rep.GitJobs, err = refs(ctx, tx, `SELECT d.uid, d.name, ?2, COALESCE(d.source_path, ''), 0 FROM jobs d
		 WHERE d.source = 'git' AND d.deleted_at IS NULL AND d.scope = ?1 AND `+jobOwner+` = ?2 ORDER BY d.name`, name, owner); err != nil {
		return err
	}
	// Runners on their own inventory name scopes in a file of their own. A
	// scope bound to runners is served by those alone.
	if rep.LocalInventory, err = refs(ctx, tx, `SELECT r.id, r.name, ?2, '', 0 FROM runners r
		 WHERE r.inventory = 'local'
		   AND EXISTS (SELECT 1 FROM runner_agencies ra WHERE ra.runner_id = r.id AND ra.agency_id = ?2)
		   AND (NOT EXISTS (SELECT 1 FROM scope_runners sr WHERE sr.scope_id = ?1)
		        OR EXISTS (SELECT 1 FROM scope_runners sr WHERE sr.scope_id = ?1 AND sr.runner_id = r.id))
		 ORDER BY r.name`, req.ScopeID, owner); err != nil {
		return err
	}
	shared := func(scope string) (string, []any) {
		return `SELECT 'secret', s.key, ` + agencyid.Owner("s.owner_agency") + ` FROM secrets s
			 WHERE s.scope = ?1 AND ` + agencyid.Owner("s.owner_agency") + ` <> ?2
			   AND EXISTS (SELECT 1 FROM secret_agencies m WHERE m.secret_id = s.id AND m.agency_id = ?2)
			UNION ALL
			SELECT 'var', v.key, ` + agencyid.Owner("v.owner_agency") + ` FROM env_vars v
			 WHERE v.scope = ?1 AND ` + agencyid.Owner("v.owner_agency") + ` <> ?2
			   AND EXISTS (SELECT 1 FROM env_var_agencies m WHERE m.env_var_id = v.id AND m.agency_id = ?2)
			ORDER BY 1, 2`, []any{scope, owner}
	}
	q, args := shared(name)
	if rep.StopReaching, err = rowRefs(ctx, tx, q, args...); err != nil {
		return err
	}
	if rep.AlreadyJobs, err = refs(ctx, tx, `SELECT d.uid, d.name, ?2, CASE WHEN d.source = 'git' THEN COALESCE(d.source_path, '') ELSE '' END, d.deleted_at IS NOT NULL
		  FROM jobs d WHERE d.scope = ?1 AND `+jobOwner+` = ?2 ORDER BY d.name`, req.NewName, owner); err != nil {
		return err
	}
	q, args = shared(req.NewName)
	if rep.AlreadyRows, err = rowRefs(ctx, tx, q, args...); err != nil {
		return err
	}
	own, err := rowRefs(ctx, tx, `SELECT 'secret', key, ?2 FROM secrets WHERE scope = ?1 AND `+agencyid.Owner("owner_agency")+` = ?2
		UNION ALL SELECT 'var', key, ?2 FROM env_vars WHERE scope = ?1 AND `+agencyid.Owner("owner_agency")+` = ?2 ORDER BY 1, 2`, req.NewName, owner)
	if err != nil {
		return err
	}
	rep.AlreadyRows = append(own, rep.AlreadyRows...)
	return tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM runs WHERE status IN ('queued', 'running') AND `+runOfScopeSQL(), req.NewName, owner).Scan(&rep.AlreadyRuns)
}

// rewriteRevisions sets field (a JSON path) of the saved versions of the jobs
// ownersQ selects from old to new, and the digest with it. A version is the
// state a restore writes back; the scope or key it names is this one, under
// its name now.
func rewriteRevisions(ctx context.Context, tx *sql.Tx, field, old, new, ownersQ string, args ...any) (int, error) {
	rows, err := tx.QueryContext(ctx, `UPDATE definition_revisions SET snapshot_json = json_set(snapshot_json, '`+field+`', ?)
		 WHERE kind = 'job' AND json_valid(snapshot_json) AND json_extract(snapshot_json, '`+field+`') = ?
		   AND uid IN (`+ownersQ+`)
		RETURNING id, snapshot_json`, append([]any{new, old}, args...)...)
	if err != nil {
		return 0, fmt.Errorf("rewrite saved versions: %w", err)
	}
	type rev struct{ id, blob string }
	var all []rev
	for rows.Next() {
		var r rev
		if err := rows.Scan(&r.id, &r.blob); err != nil {
			rows.Close()
			return 0, err
		}
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, r := range all {
		if _, err := tx.ExecContext(ctx, `UPDATE definition_revisions SET snapshot_digest = ? WHERE id = ?`, Digest(r.blob), r.id); err != nil {
			return 0, err
		}
	}
	return len(all), nil
}

// refs reads rows of (uid, name, agency, path, binned) as Refs.
func refs(ctx context.Context, tx *sql.Tx, q string, args ...any) ([]Ref, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Ref{}
	for rows.Next() {
		var r Ref
		if err := rows.Scan(&r.UID, &r.Name, &r.Agency, &r.Path, &r.Binned); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// rowRefs reads rows of (kind, key, agency) as RowRefs.
func rowRefs(ctx context.Context, tx *sql.Tx, q string, args ...any) ([]RowRef, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RowRef{}
	for rows.Next() {
		var r RowRef
		if err := rows.Scan(&r.Kind, &r.Key, &r.Agency); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// rewritePending moves deferred runs: for each pending row `where` selects,
// change edits its frozen parameters (scheduler.EnqueueParams as JSON, the
// override envelope a JSON string inside it) and says whether it changed
// them; set is applied to the row's own columns with setArgs. Returns how
// many rows it changed.
func rewritePending(ctx context.Context, tx *sql.Tx, where string, args []any, set string, setArgs []any,
	change func(params, envelope map[string]any) bool) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(params_json, '') FROM pending_runs WHERE status = 'pending' AND `+where, args...)
	if err != nil {
		return 0, err
	}
	type row struct{ id, params string }
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.params); err != nil {
			rows.Close()
			return 0, err
		}
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, r := range all {
		params := r.params
		if params != "" {
			var p map[string]any
			if json.Unmarshal([]byte(params), &p) == nil {
				var env map[string]any
				envStr, _ := p["OverrideJSON"].(string)
				if envStr != "" && json.Unmarshal([]byte(envStr), &env) != nil {
					env = nil
				}
				if change(p, env) {
					if env != nil {
						b, err := json.Marshal(env)
						if err != nil {
							return 0, err
						}
						p["OverrideJSON"] = string(b)
					}
					b, err := json.Marshal(p)
					if err != nil {
						return 0, err
					}
					params = string(b)
				}
			}
		}
		var paramsArg any
		if params != "" {
			paramsArg = params
		}
		if _, err := tx.ExecContext(ctx, `UPDATE pending_runs SET `+set+`, params_json = ? WHERE id = ?`,
			append(append([]any{}, setArgs...), paramsArg, r.id)...); err != nil {
			return 0, err
		}
	}
	return len(all), nil
}

// Digest is a saved version's digest: what snapshotRevision computes.
func Digest(blob string) string {
	sum := sha256.Sum256([]byte(blob))
	return hex.EncodeToString(sum[:])
}

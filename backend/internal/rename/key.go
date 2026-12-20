package rename

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ResetSmith/cronomicon/internal/secrets"
	"sort"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/envref"
	"github.com/ResetSmith/cronomicon/internal/runref"
)

// 2.7.1 SR: renaming (relabelling) an SSH key. A key is found by LABEL, for a
// run's agencies (runref.LookupKeyIDIn): by job and script key-file bindings,
// a job's login key, a waiting run's own key, and a host record made by hand.
// Which of those refer to THIS key is the resolver's answer for each of them,
// not the key's owner column: a key of the built-in agency, or a legacy shared
// one, is used by other agencies' jobs, and a label one agency holds may be
// another agency's key for another job.
//
// A moved key-file binding keeps the name the script reads: its alias is set
// to the old label where it had none (SR-Q4), so CRONOMICON_KEY_<old> still
// arrives.

// The key refusals ApplyKey returns besides ErrNotFound and ErrSameName.
var (
	ErrKeyNameInUse = errors.New("the agency has a key of that label")
)

// KeyBadName is a refusal: the label is not one a key may have.
type KeyBadName struct{ Reason string }

func (e *KeyBadName) Error() string { return e.Reason }

// KeyBusy is a refusal: a run that uses the key is running (SR-Q3). The local
// runner loads a key by label host by host during a run.
type KeyBusy struct{ Running int }

func (e *KeyBusy) Error() string {
	if e.Running == 1 {
		return "a run using this key is running; rename it when it has finished (waiting runs move with it)"
	}
	return fmt.Sprintf("%d runs using this key are running; rename it when they have finished (waiting runs move with it)", e.Running)
}

// BindingRef names a key-file binding: whose it is and the name its script
// reads the key under (CRONOMICON_KEY_<As>).
type BindingRef struct {
	OwnerKind string `json:"ownerKind"` // "job" | "script"
	OwnerName string `json:"ownerName"`
	OwnerUID  string `json:"ownerUid,omitempty"`
	Agency    string `json:"agencyId"`
	As        string `json:"as"`
}

// BindingClash is a refusal: an owner already has the binding the rename would
// write (the table's key is the owner, the label and the alias).
type BindingClash struct{ Owners []BindingRef }

func (e *BindingClash) Error() string {
	var names []string
	for _, o := range e.Owners {
		names = append(names, o.OwnerKind+" "+o.OwnerName)
	}
	return "already bound to the new label under the same name: " + strings.Join(names, ", ") + "; remove that binding first"
}

// KeyRequest is one key rename.
type KeyRequest struct {
	KeyID   string
	NewName string
	Actor   string
	At      string // RFC3339 UTC
}

// KeyReport is what a key rename did, or would do.
type KeyReport struct {
	Kind    string `json:"kind"` // "key"
	ID      string `json:"id"`
	OldName string `json:"oldName"`
	NewName string `json:"newName"`
	Agency  string `json:"agencyId"`

	// Moved with it.
	Bindings     []BindingRef `json:"bindings"`     // key files of jobs and scripts (any source: bindings are the app's)
	LoginJobs    []Ref        `json:"loginJobs"`    // app jobs that log in with it
	WaitingRuns  int          `json:"waitingRuns"`  // queued runs naming it
	DeferredRuns int          `json:"deferredRuns"` // deferred runs naming it
	HostRecords  []Ref        `json:"hostRecords"`  // host records made by hand naming it
	Revisions    int          `json:"revisions"`    // saved versions of app jobs logging in with it

	// Will stop finding it.
	GitJobs     []Ref `json:"gitJobs"`     // Git job files logging in with it: the tick (SR-Q5)
	Inventories []Ref `json:"inventories"` // scopes whose inventory text names it

	// Already name the new label: they find this key after the rename.
	AlreadyBindings []BindingRef `json:"alreadyBindings"`
	AlreadyJobs     []Ref        `json:"alreadyJobs"`
	AlreadyRuns     int          `json:"alreadyRuns"`
}

// NeedsAck says whether the rename needs the word that the files will be
// changed (gitFilesChanged).
func (r *KeyReport) NeedsAck() bool { return len(r.GitJobs) > 0 }

// keyResolver answers "does this label, for these agencies, resolve to the
// key?" through the transaction, cached by the agency set.
type keyResolver struct {
	ctx   context.Context
	tx    *sql.Tx
	keyID string
	names map[string]string // agency id -> name
	cache map[string]bool
}

func (k *keyResolver) agencyName(id string) (string, error) {
	if n, ok := k.names[id]; ok {
		return n, nil
	}
	var n string
	err := k.tx.QueryRowContext(k.ctx, `SELECT name FROM agencies WHERE id = ?`, id).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		n, err = "", nil
	}
	if err != nil {
		return "", err
	}
	k.names[id] = n
	return n, nil
}

// here says whether label resolves to the key for a run of the agency ids.
func (k *keyResolver) here(label string, agencyIDs ...string) (bool, error) {
	var names []string
	for _, id := range agencyIDs {
		if id == "" {
			id = agencyid.Global
		}
		n, err := k.agencyName(id)
		if err != nil {
			return false, err
		}
		if n != "" {
			names = append(names, n)
		}
	}
	return k.hereNames(label, names)
}

// hereNames is here for a run's agency NAMES (a run's own snapshot).
func (k *keyResolver) hereNames(label string, names []string) (bool, error) {
	sorted := append([]string{}, names...)
	sort.Strings(sorted)
	key := label + "\x00" + strings.Join(sorted, "\x00")
	if v, ok := k.cache[key]; ok {
		return v, nil
	}
	id, found, err := runref.LookupKeyIDIn(k.ctx, k.tx, label, names)
	if errors.Is(err, runref.ErrAmbiguousReference) {
		// Ambiguous today: the reference fails at every run, and is not this
		// key's to move.
		found, err = false, nil
	}
	if err != nil {
		return false, err
	}
	v := found && id == k.keyID
	k.cache[key] = v
	return v, nil
}

// ApplyKey renames the key in tx and returns what it did. A refusal is one of
// the errors above or *KeyBadName / *KeyBusy / *BindingClash; anything else is
// a failure. The caller checks NeedsAck, commits or rolls back, and writes
// the audit row after the commit.
func ApplyKey(ctx context.Context, tx *sql.Tx, req KeyRequest) (*KeyReport, error) {
	var label, owner string
	err := tx.QueryRowContext(ctx, `SELECT label, `+agencyid.Owner("owner_agency")+` FROM ssh_credentials WHERE id = ?`, req.KeyID).
		Scan(&label, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if verr := envref.ValidateRowName(req.NewName); verr != nil {
		return nil, &KeyBadName{Reason: verr.Error()}
	}
	if req.NewName == label {
		return nil, ErrSameName
	}
	var taken int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM ssh_credentials WHERE `+agencyid.Owner("owner_agency")+` = ? AND label = ? AND id <> ?`,
		owner, req.NewName, req.KeyID).Scan(&taken); err != nil {
		return nil, err
	}
	if taken > 0 {
		return nil, ErrKeyNameInUse
	}
	kr := &keyResolver{ctx: ctx, tx: tx, keyID: req.KeyID, names: map[string]string{}, cache: map[string]bool{}}
	rep := &KeyReport{Kind: "key", ID: req.KeyID, OldName: label, NewName: req.NewName, Agency: owner,
		Bindings: []BindingRef{}, LoginJobs: []Ref{}, HostRecords: []Ref{}, GitJobs: []Ref{}, Inventories: []Ref{},
		AlreadyBindings: []BindingRef{}, AlreadyJobs: []Ref{}}

	// Everything is read and judged BEFORE the first write, against the labels
	// as they are, so the resolver's answers are the ones runs get today.
	binds, err := keyBindings(ctx, tx, label)
	if err != nil {
		return nil, err
	}
	var moving []keyBinding
	var clash []BindingRef
	for _, b := range binds {
		ok, err := kr.here(label, b.agency)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		as := b.alias
		if as == "" {
			as = label
		}
		// The same owner already binding the new label under the same name.
		// A job's bindings are its uid's (names are per agency): matching by
		// name would refuse on another agency's job of the name.
		var dup int
		var derr error
		if b.ownerUID != "" {
			derr = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM reference_bindings
				 WHERE owner_kind = ? AND owner_uid = ? AND ref_kind = 'key' AND ref_name = ? AND alias = ?`,
				b.ownerKind, b.ownerUID, req.NewName, as).Scan(&dup)
		} else {
			derr = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM reference_bindings
				 WHERE owner_kind = ? AND owner_source = ? AND owner_name = ? AND COALESCE(owner_uid, '') = ''
				   AND ref_kind = 'key' AND ref_name = ? AND alias = ?`,
				b.ownerKind, b.ownerSource, b.ownerName, req.NewName, as).Scan(&dup)
		}
		if derr != nil {
			return nil, derr
		}
		ref := BindingRef{OwnerKind: b.ownerKind, OwnerName: b.ownerName, OwnerUID: b.ownerUID, Agency: b.agency, As: as}
		if dup > 0 {
			clash = append(clash, ref)
			continue
		}
		b.ref = ref
		moving = append(moving, b)
	}
	if len(clash) > 0 {
		return nil, &BindingClash{Owners: clash}
	}

	type job struct {
		ref    Ref
		source string
	}
	var jobs []job
	{
		rows, err := tx.QueryContext(ctx, `SELECT d.uid, d.name, `+agencyid.JobOwnerSQL("d")+`, COALESCE(d.source_path, ''), d.deleted_at IS NOT NULL, d.source
			  FROM jobs d WHERE d.ssh_credential = ? ORDER BY d.name`, label)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var j job
			if err := rows.Scan(&j.ref.UID, &j.ref.Name, &j.ref.Agency, &j.ref.Path, &j.ref.Binned, &j.source); err != nil {
				rows.Close()
				return nil, err
			}
			jobs = append(jobs, j)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	var loginApp []string
	for _, j := range jobs {
		ok, err := kr.here(label, j.ref.Agency)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if j.source == "cronomicon" {
			j.ref.Path = ""
			rep.LoginJobs = append(rep.LoginJobs, j.ref)
			loginApp = append(loginApp, j.ref.UID)
		} else if !j.ref.Binned {
			rep.GitJobs = append(rep.GitJobs, j.ref)
		}
	}

	// Saved versions of the agency's app jobs that logged in with the label
	// when they were saved: every one whose job's agency finds this key by it,
	// so restoring an older version does not bring the old label back.
	var revJobs []string
	{
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT d.uid, `+agencyid.JobSQL("d")+`
			 FROM definition_revisions r JOIN jobs d ON d.uid = r.uid
			WHERE r.kind = 'job' AND d.source = 'cronomicon' AND json_valid(r.snapshot_json)
			  AND json_extract(r.snapshot_json, '$.sshCredential') = ?`, label)
		if err != nil {
			return nil, fmt.Errorf("read saved versions: %w", err)
		}
		type cand struct{ uid, agency string }
		var cands []cand
		for rows.Next() {
			var c cand
			if err := rows.Scan(&c.uid, &c.agency); err != nil {
				rows.Close()
				return nil, err
			}
			cands = append(cands, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		for _, c := range cands {
			ok, err := kr.here(label, c.agency)
			if err != nil {
				return nil, err
			}
			if ok {
				revJobs = append(revJobs, c.uid)
			}
		}
	}

	waiting, err := keyRuns(ctx, tx, kr, "queued", label)
	if err != nil {
		return nil, err
	}
	pending, err := keyPending(ctx, tx, kr, label)
	if err != nil {
		return nil, err
	}
	// Running runs that name the key themselves are judged here, while the
	// resolver still knows the old label; the ones that use it through a
	// binding or a login key that moves are judged after the writes.
	runningOwn, err := keyRuns(ctx, tx, kr, "running", label)
	if err != nil {
		return nil, err
	}

	// Host records made by hand that name the key by its reference; one
	// imported from an inventory is the inventory's (listed below).
	{
		rows, err := tx.QueryContext(ctx, `SELECT id, hostname, `+agencyid.Owner("owner_agency")+`, scope_id IS NOT NULL
			  FROM ssh_hosts WHERE auth_key_env_var = ? AND COALESCE(auth_credential_id, '') = '' ORDER BY hostname`, envref.KeyReference(label))
		if err != nil {
			return nil, err
		}
		type host struct {
			ref      Ref
			imported bool
		}
		var hosts []host
		for rows.Next() {
			var h host
			if err := rows.Scan(&h.ref.UID, &h.ref.Name, &h.ref.Agency, &h.imported); err != nil {
				rows.Close()
				return nil, err
			}
			hosts = append(hosts, h)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		for _, h := range hosts {
			if h.imported {
				continue
			}
			ok, err := kr.here(label, h.ref.Agency)
			if err != nil {
				return nil, err
			}
			if ok {
				rep.HostRecords = append(rep.HostRecords, h.ref)
			}
		}
	}

	// Inventories that name the label (a host var, or a host record imported
	// from one): text the app does not rewrite.
	if rep.Inventories, err = refs(ctx, tx, `SELECT s.id, s.name, `+agencyid.Owner("s.owner_agency")+`, COALESCE(s.source_path, ''), 0 FROM scopes s
		 WHERE (instr(COALESCE(s.raw_inventory, ''), ?1) > 0
		        OR EXISTS (SELECT 1 FROM ssh_hosts h WHERE h.scope_id = s.id AND h.auth_key_env_var = ?2))
		   AND EXISTS (SELECT 1 FROM ssh_credential_agencies m WHERE m.credential_id = ?3
		               AND m.agency_id = `+agencyid.Owner("s.owner_agency")+`)
		 ORDER BY s.name`, label, envref.KeyReference(label), req.KeyID); err != nil {
		return nil, err
	}

	if err := findKeyAlready(ctx, tx, req, rep); err != nil {
		return nil, err
	}

	// The writes.
	if _, err := tx.ExecContext(ctx, `UPDATE ssh_credentials SET label = ?, last_modified_by = ?, last_modified_at = ? WHERE id = ?`,
		req.NewName, req.Actor, req.At, req.KeyID); err != nil {
		return nil, fmt.Errorf("rename the key: %w", err)
	}
	for _, b := range moving {
		if _, err := tx.ExecContext(ctx, `UPDATE reference_bindings SET ref_name = ?, alias = ? WHERE rowid = ?`,
			req.NewName, b.ref.As, b.rowid); err != nil {
			return nil, fmt.Errorf("move a key-file binding: %w", err)
		}
		rep.Bindings = append(rep.Bindings, b.ref)
	}
	for _, uid := range loginApp {
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET ssh_credential = ? WHERE uid = ?`, req.NewName, uid); err != nil {
			return nil, fmt.Errorf("move a job's login key: %w", err)
		}
	}
	for _, h := range rep.HostRecords {
		if _, err := tx.ExecContext(ctx, `UPDATE ssh_hosts SET auth_key_env_var = ? WHERE id = ?`, envref.KeyReference(req.NewName), h.UID); err != nil {
			return nil, fmt.Errorf("move a host record's key: %w", err)
		}
	}
	for _, r := range waiting {
		env := moveEnvelopeKey(r.envelope, label, req.NewName)
		cred := r.cred
		if cred == label {
			cred = req.NewName
		}
		if _, err := tx.ExecContext(ctx, `UPDATE runs SET ssh_credential = NULLIF(?, ''), override_json = NULLIF(?, '') WHERE id = ? AND status = 'queued'`,
			cred, env, r.id); err != nil {
			return nil, fmt.Errorf("move a waiting run's key: %w", err)
		}
	}
	rep.WaitingRuns = len(waiting)
	if len(pending) > 0 {
		ids := make([]any, len(pending))
		marks := make([]string, len(pending))
		for i, id := range pending {
			ids[i], marks[i] = id, "?"
		}
		if rep.DeferredRuns, err = rewritePending(ctx, tx, `id IN (`+strings.Join(marks, ",")+`)`, ids, `status = status`, nil,
			func(p, env map[string]any) bool {
				changed := false
				if p["SSHCredential"] == label {
					p["SSHCredential"], changed = req.NewName, true
				}
				if env != nil && moveEnvelopeMap(env, label, req.NewName) {
					changed = true
				}
				return changed
			}); err != nil {
			return nil, fmt.Errorf("move the key's deferred runs: %w", err)
		}
	}
	if len(revJobs) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(revJobs)), ",")
		args := make([]any, len(revJobs))
		for i, u := range revJobs {
			args[i] = u
		}
		if rep.Revisions, err = rewriteRevisions(ctx, tx, "$.sshCredential", label, req.NewName,
			`SELECT uid FROM jobs WHERE uid IN (`+marks+`)`, args...); err != nil {
			return nil, err
		}
	}

	// The masking dictionary names a value by its secret's or key's name
	// (2.7.0): it is built again (lazily; the caller's commit lands first in
	// practice, and the TTL bounds the rest).
	secrets.RedactionSourceChanged()

	// SR-Q3, after the writes and inside the transaction.
	running, err := keyRunning(ctx, tx, runningOwn, rep, loginApp)
	if err != nil {
		return nil, err
	}
	if running > 0 {
		return nil, &KeyBusy{Running: running}
	}
	return rep, nil
}

type keyBinding struct {
	rowid                                       int64
	ownerKind, ownerSource, ownerName, ownerUID string
	alias, agency                               string
	ref                                         BindingRef
}

// keyBindings reads every key-file binding naming label, with the agency its
// owner's runs are in: a job's own agency, a script's repository's.
func keyBindings(ctx context.Context, tx *sql.Tx, label string) ([]keyBinding, error) {
	rows, err := tx.QueryContext(ctx, `SELECT b.rowid, b.owner_kind, b.owner_source, b.owner_name, COALESCE(b.owner_uid, ''), b.alias,
		       CASE b.owner_kind
		         WHEN 'job' THEN COALESCE((SELECT `+agencyid.JobOwnerSQL("d")+` FROM jobs d WHERE d.uid = b.owner_uid),
		                                  (SELECT `+agencyid.JobOwnerSQL("d")+` FROM jobs d WHERE d.name = b.owner_name AND d.source = b.owner_source AND COALESCE(b.owner_uid, '') = '' LIMIT 1),
		                                  '`+agencyid.Global+`')
		         ELSE COALESCE((SELECT g.agency_id FROM scripts sc JOIN git_repos g ON g.id = sc.repo_id
		                         WHERE sc.uid = b.owner_uid OR (COALESCE(b.owner_uid, '') = '' AND sc.name = b.owner_name) LIMIT 1),
		                       '`+agencyid.Global+`')
		       END
		  FROM reference_bindings b
		 WHERE b.ref_kind = 'key' AND b.ref_name = ?
		 ORDER BY b.owner_kind, b.owner_name`, label)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []keyBinding
	for rows.Next() {
		var b keyBinding
		if err := rows.Scan(&b.rowid, &b.ownerKind, &b.ownerSource, &b.ownerName, &b.ownerUID, &b.alias, &b.agency); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

type keyRun struct {
	id, cred, envelope string
}

// keyRuns reads the runs of a status that name label themselves (their login
// key, or a key added for the run) and resolve it to the key for their own
// agency snapshot.
func keyRuns(ctx context.Context, tx *sql.Tx, kr *keyResolver, status, label string) ([]keyRun, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(ssh_credential, ''), COALESCE(override_json, ''), COALESCE(agencies_json, '[]')
		  FROM runs WHERE status = ? AND (ssh_credential = ? OR instr(COALESCE(override_json, ''), ?) > 0)`, status, label, `"`+label+`"`)
	if err != nil {
		return nil, err
	}
	type cand struct {
		keyRun
		agencies string
	}
	var all []cand
	for rows.Next() {
		var c cand
		if err := rows.Scan(&c.id, &c.cred, &c.envelope, &c.agencies); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []keyRun
	for _, c := range all {
		if c.cred != label && !envelopeNamesKey(c.envelope, label) {
			continue
		}
		var names []string
		_ = json.Unmarshal([]byte(c.agencies), &names)
		ok, err := kr.hereNames(label, names)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, c.keyRun)
		}
	}
	return out, nil
}

// keyPending reads the deferred runs that name label (frozen login key, or a
// key added for the run) and resolve it to the key for their job's agency.
func keyPending(ctx context.Context, tx *sql.Tx, kr *keyResolver, label string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT p.id, COALESCE(p.params_json, ''),
		       COALESCE((SELECT `+agencyid.JobOwnerSQL("d")+` FROM jobs d WHERE d.uid = p.owner_uid), '`+agencyid.Global+`')
		  FROM pending_runs p WHERE p.status = 'pending' AND instr(COALESCE(p.params_json, ''), ?) > 0`, label)
	if err != nil {
		return nil, err
	}
	type cand struct{ id, params, agency string }
	var all []cand
	for rows.Next() {
		var c cand
		if err := rows.Scan(&c.id, &c.params, &c.agency); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []string
	for _, c := range all {
		var p struct {
			SSHCredential string
			OverrideJSON  string
		}
		if json.Unmarshal([]byte(c.params), &p) != nil {
			continue
		}
		if p.SSHCredential != label && !envelopeNamesKey(p.OverrideJSON, label) {
			continue
		}
		ok, err := kr.here(label, c.agency)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, c.id)
		}
	}
	return out, nil
}

// keyRunning counts the running runs that use the key: by their own login key
// or added key, by a binding of their job or script that moved, or by their
// job's login key that moved.
func keyRunning(ctx context.Context, tx *sql.Tx, own []keyRun, rep *KeyReport, loginApp []string) (int, error) {
	seen := map[string]bool{}
	for _, r := range own {
		seen[r.id] = true
	}
	owners := map[string]bool{}
	for _, b := range rep.Bindings {
		if b.OwnerUID != "" {
			owners[b.OwnerUID] = true
		}
	}
	for _, u := range loginApp {
		owners[u] = true
	}
	// A hand-made host record that names the key is read host by host while a
	// run goes through its targets (the local runner loads each key by label
	// as it dials): a running run of the record's agency that can reach the
	// host (its target host, or a host of its scope) is using the key.
	for _, h := range rep.HostRecords {
		owner := agencyid.Owner("r.owner_agency")
		rows, err := tx.QueryContext(ctx, `SELECT r.id FROM runs r
			 WHERE r.status = 'running' AND `+owner+` = ?1
			   AND (r.target_host = ?2 OR EXISTS (SELECT 1 FROM scope_hosts sh JOIN scopes sc ON sc.id = sh.scope_id
			         WHERE sc.name = r.scope AND sc.owner_agency = `+owner+` AND sh.host = ?2))`, h.Agency, h.Name)
		if err != nil {
			return 0, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return 0, err
			}
			seen[id] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
	}
	if len(owners) > 0 {
		rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(job_uid, ''), COALESCE(script_uid, '') FROM runs WHERE status = 'running'`)
		if err != nil {
			return 0, err
		}
		for rows.Next() {
			var id, job, script string
			if err := rows.Scan(&id, &job, &script); err != nil {
				rows.Close()
				return 0, err
			}
			if owners[job] || owners[script] {
				seen[id] = true
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
	}
	return len(seen), nil
}

// findKeyAlready lists what already names the new label among the agencies
// that may use the key.
func findKeyAlready(ctx context.Context, tx *sql.Tx, req KeyRequest, rep *KeyReport) error {
	usable := `EXISTS (SELECT 1 FROM ssh_credential_agencies m WHERE m.credential_id = ?2 AND m.agency_id = %s)`
	rows, err := tx.QueryContext(ctx, `SELECT b.owner_kind, b.owner_name, COALESCE(b.owner_uid, ''), `+agencyid.JobOwnerSQL("d")+`,
		       CASE WHEN b.alias = '' THEN b.ref_name ELSE b.alias END
		  FROM reference_bindings b JOIN jobs d ON d.uid = b.owner_uid
		 WHERE b.ref_kind = 'key' AND b.ref_name = ?1 AND `+fmt.Sprintf(usable, agencyid.JobOwnerSQL("d"))+`
		 ORDER BY b.owner_name`, req.NewName, req.KeyID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var b BindingRef
		if err := rows.Scan(&b.OwnerKind, &b.OwnerName, &b.OwnerUID, &b.Agency, &b.As); err != nil {
			rows.Close()
			return err
		}
		rep.AlreadyBindings = append(rep.AlreadyBindings, b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if rep.AlreadyJobs, err = refs(ctx, tx, `SELECT d.uid, d.name, `+agencyid.JobOwnerSQL("d")+`,
		       CASE WHEN d.source = 'git' THEN COALESCE(d.source_path, '') ELSE '' END, d.deleted_at IS NOT NULL
		  FROM jobs d WHERE d.ssh_credential = ?1 AND `+fmt.Sprintf(usable, agencyid.JobOwnerSQL("d"))+` ORDER BY d.name`,
		req.NewName, req.KeyID); err != nil {
		return err
	}
	return tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM runs WHERE status IN ('queued', 'running') AND ssh_credential = ?1
		   AND `+fmt.Sprintf(usable, agencyid.Owner("runs.owner_agency")), req.NewName, req.KeyID).Scan(&rep.AlreadyRuns)
}

// envelopeNamesKey says whether a run's override envelope names label as its
// login key or as a key added for the run.
func envelopeNamesKey(envelope, label string) bool {
	if envelope == "" {
		return false
	}
	var env map[string]any
	if json.Unmarshal([]byte(envelope), &env) != nil {
		return false
	}
	return moveEnvelopeMap(env, label, label)
}

// moveEnvelopeKey returns the envelope with label moved to newLabel (see
// moveEnvelopeMap); an envelope it cannot read is returned as it was.
func moveEnvelopeKey(envelope, label, newLabel string) string {
	if envelope == "" {
		return envelope
	}
	var env map[string]any
	if json.Unmarshal([]byte(envelope), &env) != nil {
		return envelope
	}
	if !moveEnvelopeMap(env, label, newLabel) {
		return envelope
	}
	b, err := json.Marshal(env)
	if err != nil {
		return envelope
	}
	return string(b)
}

// moveEnvelopeMap moves label to newLabel in an envelope: its login key
// (sshCredential) and each key added for the run, keeping the name the script
// reads ("as" set to the old label where it had none). It reports whether the
// envelope named label.
func moveEnvelopeMap(env map[string]any, label, newLabel string) bool {
	named := false
	if env["sshCredential"] == label {
		env["sshCredential"], named = newLabel, true
	}
	if refsAny, ok := env["references"].([]any); ok {
		for _, r := range refsAny {
			m, ok := r.(map[string]any)
			if !ok || m["kind"] != string(runref.KindKey) || m["name"] != label {
				continue
			}
			named = true
			if as, _ := m["as"].(string); as == "" && newLabel != label {
				m["as"] = label
			}
			m["name"] = newLabel
		}
	}
	return named
}

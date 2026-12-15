package gitlab

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
)

// Download files (2.6.0, question 278).
//
// The files of a Git-owned job or workflow WITH what it needs, for a person to
// hand to another agency, which commits them to its own repository and syncs
// it as it would any other file: the definition, its script (and the script's
// body file or project directory), the reusable schedules it names and, for a
// workflow, every job and sub-workflow its steps reach, with theirs. Laid out
// as the repository holds them, with a README naming what the files do not
// carry.
//
// It replaces assignment by commit (2.5.0 C10), which wrote the same files
// into the other agency's repository itself and followed them afterwards.
// Nothing is written here, to a repository or to the database: nothing is
// stamped, recorded or followed, and Cronomicon never pushes.
//
// A download is a read. Every file is read from the repository's objects at
// the commit it last synced, never from the working tree, so a link in an
// agency's checkout reaches nothing; a symbolic link or submodule in a
// project directory is left out and named. A job the caller may not read (a
// workflow's step's, on a scope they do not read) is left out and named too.
//
// 2.6.1 (HO-7): a definition built in the app has files too. Until 2.6.1 the
// button was a Git definition's alone, because nothing wrote an app definition
// as a file; the renderer does (render.go), and a download is now the same
// zip whoever owns what is in it: a Git definition's file is the repository's
// bytes at the synced commit, a definition built in the app is rendered from
// its row, and each is found by its name in the agency (one name is one
// definition, 2.6.0 DS-3), so a workflow built in the app brings its Git jobs'
// files and a Git workflow brings the rendering of a job built in the app
// that its step runs. Scripts are code and are always the repository's. A
// rendered file is in no repository: the README says which they are. A copy
// carries no identity (question 284), so committing one anywhere makes an
// ordinary new definition there.
//
// The rows are read in ONE read transaction, so a sync that commits while a
// download is being gathered does not pair new rows with old ones. (The files
// are still read at the commit the transaction saw, and a sync that fetched a
// newer one in between has not removed its objects.)

// DownloadRequest is one download.
type DownloadRequest struct {
	Kind string // "job", "workflow" or "schedule"
	UID  string
	// MayReadJob says whether the caller may read a job of the definition's
	// agency on the scope: asked for every job a workflow's download would
	// add. nil reads every job.
	MayReadJob func(ownerAgency, scope string) bool
	// Handover asks for the files a handover commits (2.6.1, after HO5): the
	// definition, built in the app and marked to be handed over, and every
	// definition built in the app it uses that is marked too, each rendered.
	// Nothing of the repository's is in it (its scripts and the Git
	// definitions it uses are there already), and a definition it uses that
	// is not marked stays built in the app: it is left out and named in the
	// README. So the zip is what the next sync takes over, as the marks say
	// it, whatever a dialog showed.
	Handover bool
}

// DownloadedFile is one file of a download and what it is.
type DownloadedFile struct {
	CommitFile
	Role string // "job", "workflow", "script", "schedule"
}

// DownloadResult is a download: the files, in path order, and the README.
// Commit is the repository's commit the files that are the repository's were
// read at: empty when none was (every file was rendered, or the agency has no
// repository).
type DownloadResult struct {
	Kind, Name string
	Commit     string
	Files      []DownloadedFile
	Readme     string
}

// DownloadError is a refused download, with the HTTP answer it maps to.
type DownloadError struct {
	Status  int
	Code    string
	Message string
}

func (e *DownloadError) Error() string { return e.Message }

func noDownload(status int, code, format string, a ...any) *DownloadError {
	return &DownloadError{Status: status, Code: code, Message: fmt.Sprintf(format, a...)}
}

// MaxDownloadBytes bounds what one download reads (a script's project
// directory is copied whole).
const MaxDownloadBytes = 64 << 20

// defRow is a job, workflow or schedule row. owner is its agency: its
// repository's when it is managed in Git, its owner's when it was built in
// the app.
type defRow struct{ uid, name, source, owner, repo, path, scope string }

// defAgencySQL is the agency of a row of the table, aliased d.
func defAgencySQL(table string) string {
	switch table {
	case "jobs":
		return agencyid.Owner(agencyid.JobSQL("d"))
	default:
		// A workflow's and a schedule's: the repository's agency for a Git
		// one, the owner for one built in the app.
		return agencyid.Owner(`CASE WHEN d.source = 'git' THEN (SELECT g.agency_id FROM git_repos g WHERE g.id = COALESCE(d.repo_id, '` +
			agencyid.Global + `')) ELSE d.owner_agency END`)
	}
}

// defRowWhere reads one job, workflow or schedule row, not in the recycle bin.
func defRowWhere(ctx context.Context, q RenderQuerier, table, where string, args ...any) (defRow, error) {
	var d defRow
	scope := `''`
	if table == "jobs" {
		scope = `COALESCE(d.scope, '')`
	}
	err := q.QueryRowContext(ctx, `
		SELECT d.uid, d.name, d.source, `+defAgencySQL(table)+`, COALESCE(d.repo_id, ''), COALESCE(d.source_path, ''), `+scope+`
		  FROM `+table+` d WHERE `+where+` AND d.deleted_at IS NULL`, args...).
		Scan(&d.uid, &d.name, &d.source, &d.owner, &d.repo, &d.path, &d.scope)
	return d, err
}

// defByName is the agency's definition of a name: the one in its repository,
// or the one built in the app. One lookup, as a file's reference is read
// (2.6.0 DS-3: within an agency a name is one definition per kind).
func (st *downloadState) defByName(table, name string) (defRow, error) {
	return defRowWhere(st.ctx, st.q, table,
		`d.name = ? AND ((d.source = 'git' AND d.repo_id = ? AND ? <> '') OR (d.source = 'cronomicon' AND `+defAgencySQL(table)+` = ?))`,
		name, st.repo, st.repo, st.agency)
}

// downloadState is one download being gathered.
type downloadState struct {
	ctx context.Context
	r   *Registry
	q   RenderQuerier // the download's one read transaction
	req DownloadRequest

	// agency is the definition's agency, and repo its repository ("" when it
	// has none), read at the commit sha ("" when it has not been synced).
	agency              string
	repo, sha, cloneDir string

	files map[string]DownloadedFile
	size  int

	jobsSeen, wfsSeen, scriptsSeen, schedulesSeen map[string]bool

	jobScopes     [][2]string // a job's file, the scope it names
	bindingOwners []string
	secrets, keys []string
	hosts         [][2]string // target host, the job
	calendars     map[string]bool
	reactions     []string
	notInRepo     []string // what a file refers to that the agency does not hold
	rendered      []string // files written from definitions built in the app
	unrendered    []string // definitions built in the app that have no file form, with why
	statedSource  []string // steps that say jobSource: cronomicon of a job that is a file here
	unreadable    []string // jobs left out: the caller may not read them
	links         []string // symbolic links and submodules left out
	unsafe        []string // files left out: their path is not a clean one inside the repository
	leftInApp     []string // a handover's: definitions built in the app it uses that are not marked
}

// Download gathers the files of a job, a workflow or a schedule.
func (r *Registry) Download(ctx context.Context, req DownloadRequest) (*DownloadResult, error) {
	table := map[string]string{"job": "jobs", "workflow": "workflows", "schedule": "schedules"}[req.Kind]
	if table == "" {
		return nil, noDownload(http.StatusUnprocessableEntity, "validation_failed", `kind must be "job", "workflow" or "schedule"`)
	}
	// One read transaction for every row the download reads (see the note at
	// the top of this file), on a connection of its own. NOT BeginTx: the pool
	// opens every transaction with BEGIN IMMEDIATE (db.Open's _txlock), which
	// takes the write lock, and this one is held across git object reads of
	// up to 64 MiB; every writer (a claim, a log upload, a sync) would wait
	// on it, and fail after the busy timeout (the review of HO1, finding 1).
	// A DEFERRED transaction under WAL is a snapshot that takes no write lock
	// and blocks no writer. It writes nothing and is rolled back.
	conn, err := r.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN DEFERRED`); err != nil {
		return nil, err
	}
	defer func() { _, _ = conn.ExecContext(context.WithoutCancel(ctx), `ROLLBACK`) }()
	tx := conn

	top, err := defRowWhere(ctx, tx, table, `d.uid = ?`, req.UID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, noDownload(http.StatusNotFound, "not_found", "%s not found", req.Kind)
	}
	if err != nil {
		return nil, err
	}
	if r.afterDownloadBegins != nil {
		r.afterDownloadBegins()
	}
	st := &downloadState{ctx: ctx, r: r, q: tx, req: req, agency: top.owner,
		files: map[string]DownloadedFile{}, jobsSeen: map[string]bool{}, wfsSeen: map[string]bool{},
		scriptsSeen: map[string]bool{}, schedulesSeen: map[string]bool{}, calendars: map[string]bool{}}
	if req.Handover {
		// A handover's files are those of a definition built in the app that is
		// marked to go: anything else has nothing to commit.
		if top.source != "cronomicon" {
			return nil, noDownload(http.StatusUnprocessableEntity, "not_built_in_app",
				"the %s %s is managed in Git already: its file is in its repository", req.Kind, top.name)
		}
		marked, err := markedForHandover(ctx, tx, req.Kind, top.uid)
		if err != nil {
			return nil, err
		}
		if !marked {
			return nil, noDownload(http.StatusConflict, "not_marked",
				"the %s %s is not marked to be handed over: mark it first, then download its files", req.Kind, top.name)
		}
	}
	if top.source == "git" {
		if top.repo == "" || top.path == "" {
			return nil, noDownload(http.StatusUnprocessableEntity, "unreadable",
				"the %s %s records no file of a repository", req.Kind, top.name)
		}
		st.repo = top.repo
	} else if err := tx.QueryRowContext(ctx, `SELECT id FROM git_repos WHERE agency_id = ? AND id <> ? ORDER BY id LIMIT 1`,
		top.owner, agencyid.Global).Scan(&st.repo); err != nil && !errors.Is(err, sql.ErrNoRows) {
		// A definition built in the app: its agency's repository, where its
		// script is. An agency with none has no script to bring, and what
		// names one says so in the README.
		return nil, err
	}
	if st.repo != "" {
		// The repository's clone on this server, wherever its sync service is: a
		// download reads objects that are already there, and starts nothing. (The
		// built-in agency's leftover repository from before 2.5.3, which no longer
		// syncs, is read at the commit it last synced, like any other.)
		st.cloneDir = r.cloneDir(st.repo)
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(last_sha, '') FROM git_repos WHERE id = ?`, st.repo).Scan(&st.sha); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		// A Git definition is its repository's file: with no synced commit
		// there is none to read. One built in the app is refused only when
		// something of the repository's is wanted (its script; a Git
		// definition it names), at that read: a schedule built in the app
		// needs nothing of it.
		if st.sha == "" && top.source == "git" {
			return nil, noDownload(http.StatusConflict, "unsynced", "the %s's repository has not been synced", req.Kind)
		}
	}
	switch req.Kind {
	case "job":
		err = st.addJob(top, true)
	case "workflow":
		err = st.addWorkflow(top, true)
	default:
		err = st.addSchedule(top, true)
	}
	if err != nil {
		return nil, err
	}
	res := &DownloadResult{Kind: req.Kind, Name: top.name}
	for _, f := range st.files {
		res.Files = append(res.Files, f)
	}
	sort.Slice(res.Files, func(i, j int) bool { return res.Files[i].Path < res.Files[j].Path })
	// The commit is said only when a file of the repository was read at it.
	if len(st.rendered) < len(res.Files) {
		res.Commit = st.sha
	}
	var agency string
	_ = tx.QueryRowContext(ctx, `SELECT name FROM agencies WHERE id = ?`, top.owner).Scan(&agency)
	if req.Handover {
		res.Readme = st.handoverReadme(res, agency)
		return res, nil
	}
	if res.Readme, err = st.readme(res, agency, top.source); err != nil {
		return nil, err
	}
	return res, nil
}

// repoHas reports whether the repository holds a path at the synced commit
// (false when the agency has no repository or it has not been synced).
func (st *downloadState) repoHas(p string) (bool, error) {
	if st.repo == "" || st.sha == "" || validateCommitPath(p) != nil {
		return false, nil
	}
	held, err := CommitHasPath(st.cloneDir, st.sha, p)
	if err != nil {
		return false, noDownload(http.StatusUnprocessableEntity, "unreadable", "%v", err)
	}
	return held, nil
}

// markedForHandover reports whether a definition is marked to be handed over.
func markedForHandover(ctx context.Context, q RenderQuerier, kind, uid string) (bool, error) {
	var one int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM definition_moves WHERE kind = ? AND uid = ? AND direction = 'handover'`, kind, uid).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// tooLarge is the refusal of a download over the bound.
func tooLarge() *DownloadError {
	return noDownload(http.StatusUnprocessableEntity, "too_large",
		"the files are more than %d MiB together (a script's project directory is copied whole): take them from the repository itself", MaxDownloadBytes>>20)
}

// read reads a path of the repository at its synced commit: ONE file, unless
// dir says a directory's files are wanted (a script's project directory, and
// nothing else). A job's `scriptPath` that names a directory would otherwise
// bring the whole directory, `jobs` itself included, past the question of
// which jobs the caller may read. What is left of the bound is held against
// the files' sizes before any of them is read.
func (st *downloadState) read(p string, dir bool) ([]CommitFile, error) {
	if st.repo == "" {
		return nil, noDownload(http.StatusUnprocessableEntity, "unreadable", "%s: the agency has no repository to read it from", p)
	}
	if st.sha == "" {
		return nil, noDownload(http.StatusConflict, "unsynced", "%s: the agency's repository has not been synced", p)
	}
	left := int64(MaxDownloadBytes - st.size)
	if left < 1 {
		left = 1
	}
	files, links, err := ReadCommitTree(st.cloneDir, st.sha, p, TreeRead{Budget: left, FileOnly: !dir})
	if errors.Is(err, ErrTreeTooLarge) {
		return nil, tooLarge()
	}
	if err != nil {
		return nil, noDownload(http.StatusUnprocessableEntity, "unreadable", "%v", err)
	}
	st.links = append(st.links, links...)
	return files, nil
}

// add takes a file into the download, once. A path that is not a clean path
// inside the repository is left out and named: a tree's entries are the
// repository's to name (git refuses ".." and a backslash when it checks a
// tree out; an object store need not), the zip is unpacked by another
// agency's people, and an entry named ".." would write outside where they
// unpack it, as one under a nested .git would plant a hook there.
func (st *downloadState) add(f CommitFile, role string) error {
	if _, have := st.files[f.Path]; have {
		return nil
	}
	if validateCommitPath(f.Path) != nil {
		st.unsafe = append(st.unsafe, fmt.Sprintf("%q", f.Path))
		return nil
	}
	if st.size += len(f.Content); st.size > MaxDownloadBytes {
		return tooLarge()
	}
	st.files[f.Path] = DownloadedFile{CommitFile: f, Role: role}
	return nil
}

// renderedNameRe is what a rendered file's name keeps of its definition's.
var renderedNameRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// renderedPath is where a rendered definition goes in the zip: the path a
// repository would most plainly hold it at, and never one that a file of the
// agency's repository, or of this download, already has. (The file's name is
// not its definition's name: sync reads metadata.name.)
func (st *downloadState) renderedPath(dir, table, name string) (string, error) {
	base := strings.Trim(renderedNameRe.ReplaceAllString(name, "-"), "-.")
	if base == "" {
		base = "definition"
	}
	for n := 1; n < 1000; n++ {
		p := dir + "/" + base + ".yaml"
		if n > 1 {
			p = fmt.Sprintf("%s/%s-%d.yaml", dir, base, n)
		}
		if _, have := st.files[p]; have {
			continue
		}
		if st.repo != "" && st.sha != "" {
			// The repository's tree at the commit, not its synced rows: a
			// file sync skipped (held by the app, refused) or that is not a
			// definition is still a file the unpacked zip would overwrite
			// (the review of HO1, finding 4).
			held, err := CommitHasPath(st.cloneDir, st.sha, p)
			if err != nil {
				return "", noDownload(http.StatusUnprocessableEntity, "unreadable", "%v", err)
			}
			if held {
				continue
			}
		}
		return p, nil
	}
	return "", noDownload(http.StatusUnprocessableEntity, "unreadable", "no free path for the %s %s", strings.TrimSuffix(table, "s"), name)
}

// definitionFile is a definition's file: the repository's bytes for one
// managed in Git, the rendering for one built in the app. ok is false for a
// definition built in the app that has no file form and is not the one asked
// for: it is left out and named in the README, as a job the caller may not
// read is. The one asked for is refused with its reason.
func (st *downloadState) definitionFile(row defRow, kind, table string, top bool) (f CommitFile, ok bool, err error) {
	if row.source == "git" {
		files, err := st.read(row.path, false)
		if err != nil {
			return f, false, err
		}
		if len(files) != 1 {
			return f, false, noDownload(http.StatusUnprocessableEntity, "unreadable", "%s is not a file", row.path)
		}
		if st.req.Handover {
			// In the repository already: read for what it names, not taken.
			return files[0], true, nil
		}
		return files[0], true, st.add(files[0], kind)
	}
	if st.req.Handover && !top {
		marked, err := markedForHandover(st.ctx, st.q, kind, row.uid)
		if err != nil {
			return f, false, err
		}
		if !marked {
			st.leftInApp = append(st.leftInApp, kind+" "+row.name)
			return f, false, nil
		}
	}
	render := map[string]func(context.Context, RenderQuerier, string) (*Rendered, error){
		"job": RenderJob, "workflow": RenderWorkflow, "schedule": RenderSchedule}[kind]
	r, err := render(st.ctx, st.q, row.uid)
	var refused *RenderError
	switch {
	case errors.As(err, &refused) && top:
		return f, false, noDownload(http.StatusUnprocessableEntity, "no_file_form", "%s", refused.Message)
	case errors.As(err, &refused):
		st.unrendered = append(st.unrendered, refused.Message)
		return f, false, nil
	case err != nil:
		return f, false, err
	}
	p, err := st.renderedPath(kind+"s", table, row.name)
	if err != nil {
		return f, false, err
	}
	f = CommitFile{Path: p, Content: r.Content}
	st.rendered = append(st.rendered, p)
	return f, true, st.add(f, kind)
}

// addJob takes a job's file, its script and its schedules.
func (st *downloadState) addJob(row defRow, top bool) error {
	st.jobsSeen[row.name] = true
	file, ok, err := st.definitionFile(row, "job", "jobs", top)
	if err != nil || !ok {
		return err
	}
	var spec JobYAML
	if err := yaml.Unmarshal(file.Content, &spec); err != nil {
		return noDownload(http.StatusUnprocessableEntity, "unreadable", "%s: %v", file.Path, err)
	}
	st.jobScopes = append(st.jobScopes, [2]string{file.Path, strings.TrimSpace(spec.Spec.Scope)})
	st.bindingOwners = append(st.bindingOwners, row.uid)
	if n := strings.TrimSpace(spec.Spec.BecomePasswordSecret); n != "" {
		st.secrets = append(st.secrets, n)
	}
	if vps, _ := NormalizeVaultPasswords(spec.Spec.VaultPasswordSecret, spec.Spec.VaultPasswords); len(vps) > 0 {
		st.secrets = append(st.secrets, VaultPasswordSecrets(vps)...)
	}
	if n := strings.TrimSpace(spec.Spec.SSHCredential); n != "" {
		st.keys = append(st.keys, n)
	}
	if h := strings.TrimSpace(spec.Spec.TargetHost); h != "" {
		st.hosts = append(st.hosts, [2]string{h, row.name})
	}
	st.addReactions(spec.Spec.Reactions)
	st.addCalendars(spec.Spec.ForbidCalendars, spec.Spec.AllowCalendars)
	if ref := strings.TrimSpace(spec.Spec.ScriptRef); ref != "" {
		if err := st.addScript(ref, row.name); err != nil {
			return err
		}
	} else if p := strings.TrimSpace(spec.Spec.ScriptPath); p != "" && st.req.Handover {
		// A handover takes nothing of the repository's; a body file it lacks
		// is named, as a missing script is.
		if has, err := st.repoHas(p); err != nil {
			return err
		} else if !has {
			st.notInRepo = append(st.notInRepo, fmt.Sprintf("the file %s, which the job %s runs", p, row.name))
		}
	} else if p != "" {
		if st.repo == "" {
			st.notInRepo = append(st.notInRepo, fmt.Sprintf("the file %s, which the job %s runs (its agency has no repository)", p, row.name))
		} else {
			body, err := st.read(p, false)
			if err != nil {
				return err
			}
			for _, f := range body {
				if err := st.add(f, "script"); err != nil {
					return err
				}
			}
		}
	}
	return st.addSchedules("job "+row.name, spec.Spec.ScheduleRefs, spec.Spec.Schedules)
}

// addScript takes a script by name in the repository: its document or file,
// and its body file or project directory. A script is code and is always the
// repository's, whoever owns the job that names it.
func (st *downloadState) addScript(ref, job string) error {
	if st.scriptsSeen[ref] {
		return nil
	}
	st.scriptsSeen[ref] = true
	var uid, src, body, project string
	if err := st.q.QueryRowContext(st.ctx, `
		SELECT uid, COALESCE(source_path, ''), COALESCE(script_path, ''), COALESCE(project_root, '')
		  FROM scripts WHERE repo_id = ? AND name = ?`, st.repo, ref).Scan(&uid, &src, &body, &project); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			st.notInRepo = append(st.notInRepo, fmt.Sprintf("the script %s, which the job %s names", ref, job))
			return nil
		}
		return err
	}
	if st.req.Handover {
		// A handover's scripts are its repository's already: none is taken.
		// One it lacks is named above (the review of HO6, finding 7): the next
		// sync would refuse the job's file for it.
		return nil
	}
	st.bindingOwners = append(st.bindingOwners, uid)
	// The script's document or file, then its project directory (the one
	// place a directory's files are wanted) or its body file.
	type want struct {
		path string
		dir  bool
	}
	paths := []want{{src, false}}
	switch {
	case project != "":
		paths = append(paths, want{project, true})
	case body != "" && body != src:
		paths = append(paths, want{body, false})
	}
	for _, w := range paths {
		if w.path == "" {
			continue
		}
		files, err := st.read(w.path, w.dir)
		if err != nil {
			return err
		}
		for _, f := range files {
			if err := st.add(f, "script"); err != nil {
				return err
			}
		}
	}
	return nil
}

func (st *downloadState) addCalendars(lists ...[]string) {
	for _, l := range lists {
		for _, c := range l {
			if c = strings.TrimSpace(c); c != "" {
				st.calendars[c] = true
			}
		}
	}
}

func (st *downloadState) addReactions(rs []ReactionEntry) {
	for _, re := range rs {
		if name := strings.TrimSpace(re.OnName); name != "" {
			kind := re.OnKind
			if kind == "" {
				kind = "job"
			}
			st.reactions = append(st.reactions, kind+" "+name)
		}
	}
}

// addSchedule takes a reusable schedule's file, and notes the calendars it
// names.
func (st *downloadState) addSchedule(row defRow, top bool) error {
	st.schedulesSeen[row.name] = true
	file, ok, err := st.definitionFile(row, "schedule", "schedules", top)
	if err != nil || !ok {
		return err
	}
	var sy ScheduleYAML
	if yaml.Unmarshal(file.Content, &sy) == nil {
		st.addCalendars(sy.Spec.SkipCalendars, sy.Spec.OnlyCalendars)
	}
	return nil
}

// addSchedules takes the reusable schedules a definition names, and notes the
// calendars its own entries and those schedules name.
func (st *downloadState) addSchedules(by string, refs []string, entries []ScheduleEntry) error {
	for _, e := range entries {
		st.addCalendars(e.SkipCalendars, e.OnlyCalendars)
	}
	for _, ref := range refs {
		if ref = strings.TrimSpace(ref); ref == "" || st.schedulesSeen[ref] {
			continue
		}
		row, err := st.defByName("schedules", ref)
		if errors.Is(err, sql.ErrNoRows) {
			st.schedulesSeen[ref] = true
			st.notInRepo = append(st.notInRepo, fmt.Sprintf("the schedule %s, which the %s names", ref, by))
			continue
		}
		if err != nil {
			return err
		}
		if err := st.addSchedule(row, false); err != nil {
			return err
		}
	}
	return nil
}

// addWorkflow takes a workflow's file, its schedules, and every job and
// sub-workflow its steps run.
func (st *downloadState) addWorkflow(row defRow, top bool) error {
	st.wfsSeen[row.name] = true
	file, ok, err := st.definitionFile(row, "workflow", "workflows", top)
	if err != nil || !ok {
		return err
	}
	var spec WorkflowYAML
	if err := yaml.Unmarshal(file.Content, &spec); err != nil {
		return noDownload(http.StatusUnprocessableEntity, "unreadable", "%s: %v", file.Path, err)
	}
	st.addReactions(spec.Spec.Reactions)
	st.addCalendars(spec.Spec.ForbidCalendars, spec.Spec.AllowCalendars)
	if err := st.addSchedules("workflow "+row.name, spec.Spec.ScheduleRefs, spec.Spec.Schedules); err != nil {
		return err
	}
	var jobs []stepRef
	var wfs []string
	walkStepRefs(spec.Spec.Steps, func(s stepRef) { jobs = append(jobs, s) }, func(w string) { wfs = append(wfs, w) })
	for _, j := range jobs {
		if err := st.depJob(row.name, j); err != nil {
			return err
		}
	}
	for _, w := range wfs {
		if err := st.depWorkflow(row.name, w); err != nil {
			return err
		}
	}
	return nil
}

// depJob takes a job a workflow's step runs: the agency's job of that name,
// when the caller may read it.
func (st *downloadState) depJob(wf string, s stepRef) error {
	if st.jobsSeen[s.name] {
		return nil
	}
	st.jobsSeen[s.name] = true
	row, err := st.defByName("jobs", s.name)
	if errors.Is(err, sql.ErrNoRows) {
		st.notInRepo = append(st.notInRepo, fmt.Sprintf("the job %s, which a step of the workflow %s runs", s.name, wf))
		return nil
	}
	if err != nil {
		return err
	}
	if st.req.MayReadJob != nil && !st.req.MayReadJob(row.owner, row.scope) {
		st.unreadable = append(st.unreadable, fmt.Sprintf("the job %s, which a step of the workflow %s runs", s.name, wf))
		return nil
	}
	// A step that states its job's source states something these files make
	// untrue wherever they are committed: every definition here arrives as a
	// file. (A file the renderer wrote states none.)
	if s.source == "cronomicon" {
		st.statedSource = append(st.statedSource, fmt.Sprintf(
			"the step that runs the job %s in the workflow %s says jobSource: cronomicon", s.name, wf))
	}
	return st.addJob(row, false)
}

// depWorkflow takes a sub-workflow, as depJob a job.
func (st *downloadState) depWorkflow(wf, name string) error {
	if st.wfsSeen[name] {
		return nil // taken already, or the workflow itself (a cycle)
	}
	st.wfsSeen[name] = true
	row, err := st.defByName("workflows", name)
	if errors.Is(err, sql.ErrNoRows) {
		st.notInRepo = append(st.notInRepo, fmt.Sprintf("the workflow %s, which a step of the workflow %s runs", name, wf))
		return nil
	}
	if err != nil {
		return err
	}
	return st.addWorkflow(row, false)
}

// stepRef is a job a workflow step runs.
type stepRef struct{ name, source string }

// walkStepRefs visits every job and sub-workflow a raw step graph runs, in
// every container the engine walks (a parallel's jobs, a sequence's steps, a
// branch's pass and fail steps).
func walkStepRefs(steps []any, job func(stepRef), wf func(string)) {
	str := func(m map[string]any, k string) string {
		s, _ := m[k].(string)
		return strings.TrimSpace(s)
	}
	for _, raw := range steps {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		switch t := str(m, "type"); t {
		case "workflow":
			if w := str(m, "workflow"); w != "" {
				wf(w)
			}
		case "job", "":
			_, nests := m["jobs"]
			_, seq := m["steps"]
			if n := str(m, "name"); n != "" && (t == "job" || !nests && !seq && m["pass"] == nil && m["fail"] == nil) {
				job(stepRef{name: n, source: str(m, "jobSource")})
			}
		}
		for _, key := range []string{"jobs", "steps"} {
			if nested, ok := m[key].([]any); ok {
				walkStepRefs(nested, job, wf)
			}
		}
		for _, key := range []string{"pass", "fail"} {
			if arm, ok := m[key].(map[string]any); ok {
				if nested, ok := arm["steps"].([]any); ok {
					walkStepRefs(nested, job, wf)
				}
			}
		}
	}
}

// handoverReadme is a handover's README: the files to commit, where, and what
// is left built in the app.
func (st *downloadState) handoverReadme(res *DownloadResult, agency string) string {
	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	repo := "its agency's repository"
	if agency != "" {
		repo = agency + "'s repository"
	}
	line("Cronomicon: the files that hand the %s %s over to %s", res.Kind, res.Name, repo)
	line("")
	line("FILES")
	for _, f := range res.Files {
		line("  %-10s %s", f.Role, f.Path)
	}
	line("")
	line("  Each is a definition built in the app and marked to be handed over,")
	line("  written as the file a repository would hold for it. Its name in")
	line("  Cronomicon is its metadata.name, not the file's.")
	line("")
	line("TO HAND THEM OVER")
	line("  1. Copy the files into %s, at these paths.", repo)
	line("  2. Commit, and sync the repository in Cronomicon.")
	line("  At that sync each becomes managed in Git and keeps its identity: its")
	line("  runs, tags, notes, bindings and pause. From then the file is the truth:")
	line("  an edit made in the app after this download is replaced by the file,")
	line("  so download again after any edit, and commit that one.")
	sec := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		out := append([]string{}, items...)
		sort.Strings(out)
		out = slices.Compact(out)
		line("")
		line("%s", title)
		for _, it := range out {
			line("  %s", it)
		}
	}
	sec("NOT HERE: USED, BUILT IN THE APP, AND NOT MARKED (it stays in the app; the files refer to it by name)", st.leftInApp)
	sec("NOT HERE: MARKED, AND WITH NO FILE FORM", st.unrendered)
	sec("NOT HERE: YOU MAY NOT READ THEM", st.unreadable)
	sec("REFERRED TO, AND NOT AMONG THE AGENCY'S DEFINITIONS AND SCRIPTS", st.notInRepo)
	line("")
	line("The repository's own files (the scripts, and the definitions already managed")
	line("in Git) are not here: they are in the repository already.")
	return b.String()
}

// readme is the download's README: the files, how another agency uses them,
// and what they do not carry.
func (st *downloadState) readme(res *DownloadResult, agency, topSource string) (string, error) {
	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	uniq := func(in []string) []string {
		out := append([]string{}, in...)
		sort.Strings(out)
		return slices.Compact(out)
	}
	from := "a repository"
	if agency != "" {
		from = agency + "'s repository"
	}
	rendered := map[string]bool{}
	for _, p := range st.rendered {
		rendered[p] = true
	}
	line("Cronomicon: the files of the %s %s", res.Kind, res.Name)
	if topSource != "git" {
		in := "in the app"
		if agency != "" {
			in = "in the app, in " + agency
		}
		line("Built %s.", in)
	}
	if res.Commit != "" {
		if len(rendered) > 0 {
			line("The repository's files are from %s, at commit %.12s.", from, res.Commit)
		} else {
			line("From %s, at commit %.12s.", from, res.Commit)
		}
	}
	line("")
	line("FILES")
	for _, f := range res.Files {
		mark := ""
		if rendered[f.Path] {
			mark = "   (written by Cronomicon)"
		}
		line("  %-10s %s%s", f.Role, f.Path, mark)
	}
	if len(rendered) > 0 {
		line("")
		line("  A file marked \"written by Cronomicon\" is a definition built in the app,")
		line("  written as the file a repository would hold for it. It is in no")
		line("  repository. Its name in Cronomicon is its metadata.name, not the file's.")
	}
	line("")
	line("TO USE THEM IN ANOTHER AGENCY")
	line("  1. Copy the files into that agency's repository, at the same paths.")
	line("  2. In each job's file, set spec.scope to a scope of that agency.")
	line("     As downloaded:")
	for _, js := range st.jobScopes {
		scope := js[1]
		if scope == "" {
			scope = "(none)"
		}
		line("       %s  scope: %s", js[0], scope)
	}
	line("  3. Commit, and sync the repository in Cronomicon.")
	line("  A name that agency already holds, in its repository or built in the app,")
	line("  is one definition: rename the file's metadata.name, or use theirs.")
	line("")
	line("WHAT THESE FILES DO NOT CARRY")
	line("  Cronomicon keeps these outside the repository. The agency that receives")
	line("  the files makes its own, under the same names, or changes the names.")
	nothing := true
	section := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		nothing = false
		line("")
		line("  %s", title)
		for _, it := range items {
			line("    %s", it)
		}
	}
	section("Secrets the jobs name (the become password, Ansible Vault passwords):", uniq(st.secrets))
	section("SSH keys the jobs name (spec.ssh_credential):", uniq(st.keys))
	var bindings []string
	for _, owner := range st.bindingOwners {
		rows, err := st.q.QueryContext(st.ctx, `
			SELECT ref_kind, ref_name, COALESCE(alias, ''), CASE delivery WHEN 'file' THEN 'file' ELSE '' END FROM reference_bindings
			 WHERE owner_uid = ? ORDER BY ref_kind, ref_name, alias`, owner)
		if err != nil {
			return "", err
		}
		for rows.Next() {
			var kind, name, as, delivery string
			if err := rows.Scan(&kind, &name, &as, &delivery); err != nil {
				rows.Close()
				return "", err
			}
			what := map[string]string{"secret": "secret", "var": "variable", "key": "SSH key"}[kind]
			if what == "" {
				what = kind
			}
			item := what + " " + name
			if as != "" {
				item += " (as " + as + ")"
			}
			if delivery != "" {
				item += ", delivered as a file"
			}
			bindings = append(bindings, item)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return "", err
		}
	}
	section("Variables, secrets and keys bound to the jobs and scripts in the app:", uniq(bindings))
	var hosts []string
	for _, h := range st.hosts {
		hosts = append(hosts, fmt.Sprintf("%s (the job %s): a host of the scope the job names", h[0], h[1]))
	}
	section("Target hosts:", uniq(hosts))
	var cals []string
	for c := range st.calendars {
		cals = append(cals, c)
	}
	section("Calendars the files name (a sync refuses a file naming one its agency lacks):", uniq(cals))
	section("Definitions the files react to:", uniq(st.reactions))
	section("Referred to, and not among the agency's definitions and scripts:", uniq(st.notInRepo))
	section("Steps that say their job was built in the app (it arrives here as a file: take the line out):", uniq(st.statedSource))
	section("Left out: built in the app, and with no file form:", uniq(st.unrendered))
	section("Left out, because you may not read them:", uniq(st.unreadable))
	section("Left out: symbolic links and submodules, which are not files:", uniq(st.links))
	section("Left out: files whose path is not a clean path inside the repository:", uniq(st.unsafe))
	if nothing {
		line("")
		line("  Nothing: these files name no secret, key, variable, target host or calendar.")
	}
	line("")
	line("The scopes' hosts, and the tags, notes and pause state kept in the app, are")
	line("not files either. Nothing records this download, and nobody is told when")
	line("the original changes.")
	return b.String(), nil
}

// Zip is the files at their repository paths and the README beside them. The
// entries carry the commit's files' bytes and executable bit and a fixed time,
// so one commit's download is the same bytes every time. Every entry is a
// regular file at a clean path inside the repository (add holds the files to
// that; Zip holds itself to it again, since the zip is unpacked by people who
// did not make it): no directory entry, link, absolute path or "..".
func (res *DownloadResult) Zip() ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	stamp := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	add := func(name string, content []byte, executable bool) error {
		if err := validateCommitPath(name); err != nil {
			return fmt.Errorf("a download's entry %q: %w", name, err)
		}
		h := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: stamp}
		mode := fs.FileMode(0o644)
		if executable {
			mode = 0o755
		}
		h.SetMode(mode)
		f, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		_, err = f.Write(content)
		return err
	}
	readme := "README.txt"
	taken := map[string]bool{}
	for _, f := range res.Files {
		taken[f.Path] = true
	}
	for n := 1; taken[readme]; n++ {
		readme = fmt.Sprintf("README-cronomicon-%d.txt", n)
		if n == 1 {
			readme = "README-cronomicon.txt"
		}
	}
	if err := add(readme, []byte(res.Readme), false); err != nil {
		return nil, err
	}
	for _, f := range res.Files {
		if err := add(f.Path, f.Content, f.Executable); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

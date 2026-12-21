package preflight

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/settings"
)

// The 2.6.1 section (HO-14): what 2.6.1 newly accepts of the files the
// agencies' repositories hold today. No definition changes owner at the
// upgrade (a move needs a composer's mark), but three kinds of file a 2.6.0
// sync refuses are accepted from 2.6.1, and each such file starts to sync at
// the first sync after the upgrade: its definition appears, its schedules
// begin to fire, and its repository's pruning of that kind, off while the
// file was refused, comes back on, so that a definition whose file was
// removed meanwhile is deleted then.
//
//   - question 296 (HO-15): a job's or workflow's scheduleRef that names a
//     schedule the repository does not hold, where the agency builds one of
//     that name in the app;
//   - question 297 (HO-16): a schedule file with no cron, which 2.6.1 takes
//     when it states an interval, or a start alone; and the files whose
//     scheduleRefs name such a schedule;
//   - question 287 (HO4): a reaction that states no onSource and names a
//     definition only the app holds.
//
// It reads no clone: the list is made from the problems each repository's
// last sync stored (git_sync_problems), in 2.6.0's words, and so it
// over-reports, saying so: a schedule file with neither a cron nor an
// interval stays refused, and a reaction that says onSource: git cannot be
// told from one that states nothing.

// MinSchema261 is the oldest schema the section reads: the stored problems
// (1340) and the owner of a job, a workflow and a schedule (1410, as 2.6.0's).
const MinSchema261 = 1410

// The messages 2.6.0 stored, as they end (a stored message carries its field
// in front: noteErrors). Pinned from 2.6.0's sync (451231d).
var (
	msgScheduleRef = regexp.MustCompile(`scheduleRef ("(?:[^"\\]|\\.)*") (?:does not resolve to any schedules/\*\.yaml|names a schedule file that was not synced)`)
	msgNoCron      = "a Schedule must define spec.cron"
	msgNoSuch      = regexp.MustCompile(`spec\.reactions\[[^\]]*\]\.onName: no such (job|workflow) ("(?:[^"\\]|\\.)*") \(source git\)`)
	// Refusals that never turned a repository's pruning off, on 2.6.0 or
	// since: a name the app holds (2.6.0 DS-3), a job confined to another
	// agency's scope or to none (GR-14, taken out after the prune's flag is
	// settled), and a name two files define (present defect 19). The review of
	// HO4, finding 1.
	notPruneBlocking = []string{
		"built in the app, so this file was not synced",
		"this job was not synced",
		"is defined in more than one file of this repository",
	}
)

// FileStart261 is one file of a repository that 2.6.1 newly accepts in part
// or in whole.
type FileStart261 struct {
	Agency, Repository, Path string
	// Accepted: what of it 2.6.1 accepts, as sentences. Refused: its other
	// errors, which still refuse it (empty: the file starts to sync).
	Accepted, Refused []string
}

// Report261 is the 2.6.1 section.
type Report261 struct {
	Files []FileStart261
	// PruneBack: per repository, the kinds of file whose every refusal 2.6.1
	// accepts, so that its pruning of that kind comes back on.
	PruneBack []string
	// GitHub: the repositories migration 1970 records as GitHub's (2.6.1
	// HO-17), as "agency: address" and the id. From 2.6.1 their deliveries are
	// taken only at /webhooks/github/{id}, signed; a hook or relay that posts
	// X-Gitlab-Token to /webhooks/gitlab/{id} for one of them is refused (the
	// review of HO6, finding 2).
	GitHub []GitHubRepo261
}

// GitHubRepo261 is one repository whose webhook moves route at the upgrade.
type GitHubRepo261 struct{ Agency, Address, ID string }

type problemRow struct {
	repo, agency, agencyName, url, path, kind, message string
}

// Build261 reads the section from the stored problems of every repository.
func Build261(ctx context.Context, pool *sql.DB) (Report261, error) {
	var rep Report261
	rows, err := pool.QueryContext(ctx, `
		SELECT p.repo_id, g.agency_id, COALESCE(a.name, g.agency_id), COALESCE(g.url, ''), p.path, p.kind, p.message
		  FROM git_sync_problems p
		  JOIN git_repos g ON g.id = p.repo_id
		  LEFT JOIN agencies a ON a.id = g.agency_id
		 WHERE p.severity = 'error' AND p.repo_id <> 'global'
		 ORDER BY p.repo_id, p.path, p.message`)
	if err != nil {
		return rep, fmt.Errorf("read the repositories' problems: %w", err)
	}
	var all []problemRow
	for rows.Next() {
		var r problemRow
		if err := rows.Scan(&r.repo, &r.agency, &r.agencyName, &r.url, &r.path, &r.kind, &r.message); err != nil {
			rows.Close()
			return rep, err
		}
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rep, err
	}

	// The schedule files each repository refused for having no cron, by the
	// name their path gives (schedules/<name>.yaml): a scheduleRef to one of
	// them is accepted when that schedule is.
	cronless := map[string]map[string]bool{}
	for _, r := range all {
		if strings.Contains(r.message, msgNoCron) {
			if cronless[r.repo] == nil {
				cronless[r.repo] = map[string]bool{}
			}
			base := r.path[strings.LastIndex(r.path, "/")+1:]
			cronless[r.repo][strings.TrimSuffix(strings.TrimSuffix(base, ".yaml"), ".yml")] = true
		}
	}

	// inApp: the agency builds one of that name in the app. A schedule in the
	// recycle bin answers no scheduleRef (appSchedule); a job or workflow in it
	// holds its name, and a reaction to it is accepted as sync accepts it (the
	// review of HO4, finding 2).
	inApp := func(table, agency, name string) (bool, error) {
		binned := ""
		if table == "schedules" {
			binned = " AND deleted_at IS NULL"
		}
		var one int
		// The owner rule is written out here, not agencyid.Owner (2.7.2 B6):
		// preflight reads the PREVIOUS release's schema, and a section keeps
		// the text it was checked against rather than follow a helper that
		// may change for the current one.
		//nolint:gosec // the table is one of three literals
		err := pool.QueryRowContext(ctx, `SELECT 1 FROM `+table+`
			 WHERE source = 'cronomicon' AND name = ?`+binned+`
			   AND COALESCE(NULLIF(owner_agency, ''), 'global') = ? LIMIT 1`, name, agency).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	}
	// accepted says what 2.6.1 accepts of one stored error, or "".
	accepted := func(r problemRow) (string, error) {
		if strings.Contains(r.message, msgNoCron) {
			return "a schedule file with no cron: 2.6.1 takes one that states an interval, or a start alone " +
				"(one with neither stays refused)", nil
		}
		if m := msgScheduleRef.FindStringSubmatch(r.message); m != nil {
			name, err := strconv.Unquote(m[1])
			if err != nil {
				return "", nil
			}
			ok, err := inApp("schedules", r.agency, name)
			if err != nil {
				return "", err
			}
			if ok {
				return fmt.Sprintf("its scheduleRef %s is the agency's schedule of that name built in the app", name), nil
			}
			if cronless[r.repo][name] {
				return fmt.Sprintf("its scheduleRef %s names a schedule file refused for having no cron, which 2.6.1 takes "+
					"if it states an interval or a start", name), nil
			}
			return "", nil
		}
		if m := msgNoSuch.FindStringSubmatch(r.message); m != nil {
			name, err := strconv.Unquote(m[2])
			if err != nil {
				return "", nil
			}
			table := map[string]string{"job": "jobs", "workflow": "workflows"}[m[1]]
			ok, err := inApp(table, r.agency, name)
			if err != nil {
				return "", err
			}
			if ok {
				return fmt.Sprintf("its reaction to the %s %s, which only the agency's app holds: if the reaction states no "+
					"onSource, 2.6.1 takes it as that one (one that says onSource: git stays refused)", m[1], name), nil
			}
		}
		return "", nil
	}

	type fileKey struct{ repo, path string }
	files := map[fileKey]*FileStart261{}
	var order []fileKey
	kindBlocked := map[string]map[string]bool{} // repo → kind → still refused
	kindSeen := map[string]map[string]bool{}
	repoOf := map[string]problemRow{}
	for _, r := range all {
		repoOf[r.repo] = r
		why, err := accepted(r)
		if err != nil {
			return rep, err
		}
		blocks := true
		for _, m := range notPruneBlocking {
			if strings.Contains(r.message, m) {
				blocks = false
			}
		}
		if r.kind != "" && blocks {
			if kindSeen[r.repo] == nil {
				kindSeen[r.repo], kindBlocked[r.repo] = map[string]bool{}, map[string]bool{}
			}
			kindSeen[r.repo][r.kind] = true
			if why == "" {
				kindBlocked[r.repo][r.kind] = true
			}
		}
		if r.path == "" {
			continue
		}
		k := fileKey{r.repo, r.path}
		f := files[k]
		if f == nil {
			f = &FileStart261{Agency: r.agencyName, Repository: repoLabel(r), Path: r.path}
			files[k] = f
			order = append(order, k)
		}
		if why != "" {
			f.Accepted = append(f.Accepted, why)
		} else {
			f.Refused = append(f.Refused, r.message)
		}
	}
	for _, k := range order {
		if f := files[k]; len(f.Accepted) > 0 {
			rep.Files = append(rep.Files, *f)
		}
	}
	for repo, kinds := range kindSeen {
		r := repoOf[repo]
		for kind := range kinds {
			if !kindBlocked[repo][kind] {
				rep.PruneBack = append(rep.PruneBack, fmt.Sprintf("%s: %s: %s", r.agencyName, repoLabel(r), kind))
			}
		}
	}
	sort.Strings(rep.PruneBack)

	// The repositories 1970 will record as GitHub's, by the rule it fills
	// them with (settings.RepoKindFromURL, held to 1970 by one table).
	grows, err := pool.QueryContext(ctx, `
		SELECT g.id, COALESCE(a.name, g.agency_id), COALESCE(g.url, '')
		  FROM git_repos g LEFT JOIN agencies a ON a.id = g.agency_id
		 WHERE g.id <> 'global' ORDER BY 2, 3`)
	if err != nil {
		return rep, fmt.Errorf("read the repositories: %w", err)
	}
	defer grows.Close()
	for grows.Next() {
		var g GitHubRepo261
		if err := grows.Scan(&g.ID, &g.Agency, &g.Address); err != nil {
			return rep, err
		}
		if settings.RepoKindFromURL(g.Address) == settings.RepoKindGitHub {
			rep.GitHub = append(rep.GitHub, g)
		}
	}
	return rep, grows.Err()
}

func repoLabel(r problemRow) string {
	if r.url != "" {
		return r.url
	}
	return r.repo
}

// Write prints the section.
func (r Report261) Write(w io.Writer) {
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format+"\n", a...) }
	p("Cronomicon 2.6.1 — files a sync refuses today and 2.6.1 accepts")
	p("")
	defer r.writeGitHub(p)
	if len(r.Files) == 0 {
		p("No repository's last sync refused a file for a reason 2.6.1 accepts: nothing starts to sync.")
		return
	}
	p("2.6.1 accepts three kinds of file that 2.6.0 refuses: a scheduleRef to a schedule the agency builds in the")
	p("app, a schedule that fires by interval or once (no cron), and a reaction that states no onSource of a")
	p("definition only the app holds. Each file below starts to sync at the first sync after the upgrade when")
	p("nothing else refuses it: its definition appears and its schedules begin to fire. This is read from what")
	p("each repository's last sync stored, not from the files, so it may list a file that stays refused: a")
	p("schedule with neither a cron nor an interval, a reaction that says onSource: git, and a file with a")
	p("fault its last sync did not reach (a sync stops at a file's first refusal).")
	for _, f := range r.Files {
		p("")
		p("  %s: %s: %s", f.Agency, f.Repository, f.Path)
		for _, a := range f.Accepted {
			p("    accepted: %s", a)
		}
		if len(f.Refused) == 0 {
			p("    → starts to sync, unless something its last sync did not reach refuses it")
		} else {
			p("    → still refused, for:")
			for _, m := range f.Refused {
				p("      %s", m)
			}
		}
	}
	if len(r.PruneBack) > 0 {
		p("")
		p("Pruning comes back on for these kinds of file, once the files above start to sync (every refusal of")
		p("the kind that turned it off is accepted above): a definition whose file was removed while it was off")
		p("is deleted at that sync.")
		for _, k := range r.PruneBack {
			p("    %s", k)
		}
	}
}

// writeGitHub is the section's second part: the repositories whose webhook
// moves route at the upgrade.
func (r Report261) writeGitHub(p func(format string, a ...any)) {
	p("")
	p("Cronomicon 2.6.1 — GitHub repositories' webhooks")
	p("")
	if len(r.GitHub) == 0 {
		p("No repository's address is on github.com: every webhook stays where it is.")
		return
	}
	p("2.6.1 records whose each repository is, and these addresses are on github.com, so they are recorded as GitHub's")
	p("(changed on Settings → Repositories, Host). From 2.6.1 a GitHub repository's deliveries are taken only at")
	p("/api/v1/webhooks/github/<id>, signed with its webhook secret (X-Hub-Signature-256): a hook or relay that posts")
	p("X-Gitlab-Token to /api/v1/webhooks/gitlab/<id> for one of these is refused (401), and it syncs on its timetable")
	p("alone until its hook is moved. Before 2.6.1 GitHub's own hooks were never taken.")
	for _, g := range r.GitHub {
		p("    %s: %s (%s)", g.Agency, g.Address, g.ID)
	}
}

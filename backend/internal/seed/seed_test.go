package seed

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/notices"
	"github.com/ResetSmith/cronomicon/internal/settings"
)

func TestSeedPopulatesEveryView(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "seed.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer pool.Close()
	if err := db.Migrate(pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()
	if err := Seed(ctx, pool, log); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// Every table a view reads from must be non-empty.
	for _, tbl := range []string{
		"scopes", "scope_hosts", "access_grants",
		"recent_logins", "jobs", "workflows", "runs", "workflow_runs",
		"activity", "change_log", "git_sync_events",
		"runners", "env_vars", "secrets", "ssh_hosts", "ssh_credentials",
		"alert_destinations", "alert_config", "settings",
	} {
		var n int
		if err := pool.QueryRow("SELECT COUNT(*) FROM " + tbl).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", tbl, err)
		}
		if n == 0 {
			t.Errorf("table %s is empty after seed", tbl)
		}
	}

	// 2.7.2 (item 16): no schedule pushes are seeded, so History offers no tab
	// for them on a demo installation either.
	var pushes int
	if err := pool.QueryRow("SELECT COUNT(*) FROM schedule_pushes").Scan(&pushes); err != nil || pushes != 0 {
		t.Errorf("schedule_pushes after seed = %d (%v), want 0", pushes, err)
	}

	// Singletons present.
	for _, tbl := range []string{"notification_config"} {
		var n int
		_ = pool.QueryRow("SELECT COUNT(*) FROM " + tbl + " WHERE id=1").Scan(&n)
		if n != 1 {
			t.Errorf("singleton %s missing", tbl)
		}
	}
	// A repository for Global (migration 1310) and one for each agency (§0a:
	// each agency's Git definitions are its own repository's), with NO URL:
	// the demo data is in no repository, and a URL would send the sync service
	// to clone it. An agency's has what the last sync saw; Central's has
	// nothing synced, which would be a leftover since 2.5.3 (CA-6).
	var repos int
	var repoURL, lastSHA, centralSHA string
	_ = pool.QueryRow(`SELECT COUNT(*), COALESCE(MAX(url),''),
	        (SELECT COALESCE(MAX(last_sha),'') FROM git_repos WHERE id <> 'global'),
	        (SELECT COALESCE(last_sha,'') FROM git_repos WHERE id = 'global') FROM git_repos`).Scan(&repos, &repoURL, &lastSHA, &centralSHA)
	if repos != 3 || repoURL != "" || lastSHA == "" || centralSHA != "" {
		t.Errorf("git_repos after the seed: %d rows, url %q, an agency's last_sha %q, Central's %q; want Central's and the two agencies', no URL, a last SHA on an agency's only",
			repos, repoURL, lastSHA, centralSHA)
	}
	var misplaced int
	_ = pool.QueryRow(`SELECT COUNT(*) FROM jobs j JOIN git_repos g ON g.id = j.repo_id
	                    WHERE j.source = 'git' AND g.agency_id <> COALESCE((SELECT sa.agency_id FROM scope_agencies sa JOIN scopes sc ON sc.id = sa.scope_id WHERE sc.name = j.scope), 'global')`).Scan(&misplaced)
	if misplaced != 0 {
		t.Errorf("%d seeded Git jobs are in another agency's repository than their scope's", misplaced)
	}

	// Every row belongs to an agency, and to the right one (migration 1220): a
	// query that returns a row names something the seed left in a state the
	// product does not create.
	for what, q := range map[string]string{
		"a scope, runner, secret, variable or key in no agency": `
			SELECT id FROM scopes WHERE id NOT IN (SELECT scope_id FROM scope_agencies)
			UNION ALL SELECT id FROM runners WHERE id NOT IN (SELECT runner_id FROM runner_agencies)
			UNION ALL SELECT id FROM secrets WHERE id NOT IN (SELECT secret_id FROM secret_agencies)
			UNION ALL SELECT id FROM env_vars WHERE id NOT IN (SELECT env_var_id FROM env_var_agencies)
			UNION ALL SELECT id FROM ssh_credentials WHERE id NOT IN (SELECT credential_id FROM ssh_credential_agencies)`,
		"a secret, variable or key whose owner is not its one agency": `
			SELECT s.id FROM secrets s JOIN secret_agencies m ON m.secret_id = s.id WHERE m.agency_id <> s.owner_agency
			UNION ALL SELECT v.id FROM env_vars v JOIN env_var_agencies m ON m.env_var_id = v.id WHERE m.agency_id <> v.owner_agency
			UNION ALL SELECT c.id FROM ssh_credentials c JOIN ssh_credential_agencies m ON m.credential_id = c.id WHERE m.agency_id <> c.owner_agency`,
		"a runner that does not serve exactly its owner (a legacy placement)": `
			SELECT rn.id FROM runners rn
			 WHERE (SELECT COUNT(*) FROM runner_agencies m WHERE m.runner_id = rn.id) <> 1
			    OR NOT EXISTS (SELECT 1 FROM runner_agencies m WHERE m.runner_id = rn.id AND m.agency_id = rn.owner_agency)`,
		"a run whose snapshot is not its scope's agencies (Global for none)": `
			SELECT r.id FROM runs r
			 WHERE r.agencies_json <> COALESCE((
			       SELECT json_group_array(a.name) FROM scopes s
			         JOIN scope_agencies sa ON sa.scope_id = s.id JOIN agencies a ON a.id = sa.agency_id
			        WHERE s.name = r.scope HAVING COUNT(*) > 0), '["Global"]')`,
		"a Git definition that names no repository, or one built in the app that names one (GR-3)": `
			SELECT name FROM jobs      WHERE (source = 'git') <> (repo_id IS NOT NULL)
			UNION ALL SELECT name FROM workflows WHERE (source = 'git') <> (repo_id IS NOT NULL)
			UNION ALL SELECT name FROM scopes    WHERE (source = 'git') <> (repo_id IS NOT NULL)`,
		"a waiting run that is not indexed for the claim": `
			SELECT r.id FROM runs r, json_each(r.agencies_json) je
			 WHERE r.status IN ('queued', 'running')
			   AND NOT EXISTS (SELECT 1 FROM run_agencies ra WHERE ra.run_id = r.id AND ra.agency = je.value)`,
	} {
		var id string
		if err := pool.QueryRow(q + ` LIMIT 1`).Scan(&id); err == nil {
			t.Errorf("the seed left %s: %s", what, id)
		}
	}
	// The demo fleet can take the demo work: every agency that owns a scope has
	// an online runner. (Until 2.3.0 every seeded runner was in no agency and
	// every seeded scope was in one.)
	var unserved int
	if err := pool.QueryRow(`
		SELECT COUNT(*) FROM (SELECT DISTINCT agency_id FROM scope_agencies) sa
		 WHERE NOT EXISTS (SELECT 1 FROM runner_agencies ra JOIN runners rn ON rn.id = ra.runner_id
		                    WHERE ra.agency_id = sa.agency_id AND rn.status = 'online')`).Scan(&unserved); err != nil || unserved != 0 {
		t.Errorf("%d agencies that own a scope have no online runner (%v)", unserved, err)
	}
	// And none serves the built-in agency, which runs nothing since 2.5.3
	// (CA-1; until then Global had a runner of its own, for jobs with no scope).
	var globalRunners int
	_ = pool.QueryRow(`SELECT COUNT(*) FROM runner_agencies WHERE agency_id = 'global'`).Scan(&globalRunners)
	if globalRunners != 0 {
		t.Errorf("%d seeded runners serve the built-in agency, which runs nothing", globalRunners)
	}

	// A fresh demo starts with an empty inbox: every notice is a condition an
	// upgrade can leave behind or that someone broke, and the seed must be in
	// neither state — a scope in two agencies, a job aimed outside its scope, a
	// record naming a key its owner may not use, a row in no agency.
	// As the server runs them (main.go): with the reader of Central's leftover
	// repository, which a sync recorded on Central's row would be (2.5.3 CA-6).
	notices.SetCentralLeftoverRepoCheck(settings.CentralLeftoverRepo)
	t.Cleanup(func() { notices.SetCentralLeftoverRepoCheck(nil) })
	if err := notices.RunChecks(ctx, pool); err != nil {
		t.Fatalf("notices checks on the seeded database: %v", err)
	}
	open, err := notices.ListOpen(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range open {
		// Except that its agencies have no repository connected (2.4.0
		// Phase I3): the demo has no Git server to connect, and the notice
		// says so truly. Whether a demo should seed one is the owner's to say.
		if n.Kind == notices.KindAgencyNoRepository {
			continue
		}
		t.Errorf("the seed raises a %s notice: %s", n.Kind, n.Detail)
	}

	// The demo shows a sub-workflow's run beside its parent's, and a retried
	// step (2.7.3), of which nothing on a demo installation said anything.
	var nested, retried int
	if err := pool.QueryRow(`SELECT
	        (SELECT COUNT(*) FROM workflow_runs c JOIN workflow_runs p ON p.id = c.parent_workflow_run_id AND p.agency_id = c.agency_id
	          WHERE instr(p.steps_snapshot, c.parent_node_id) > 0),
	        (SELECT COUNT(*) FROM runs r JOIN runs f ON f.id = r.step_node_id JOIN workflow_runs w ON w.id = r.workflow_run_id
	          WHERE r.id <> f.id AND instr(w.steps_snapshot, f.id) > 0)`).Scan(&nested, &retried); err != nil || nested != 1 || retried != 1 {
		t.Errorf("sub-workflow runs %d, retried steps %d (%v); want one of each", nested, retried, err)
	}

	// A workflow run is its workflow's agency's (2.7.2): the lists go by the
	// agency it records, and the demo agency's was empty.
	var astray int
	if err := pool.QueryRow(`SELECT COUNT(*) FROM workflow_runs wr JOIN workflows w ON w.uid = wr.workflow_uid
	                          WHERE wr.agency_id IS NOT w.owner_agency`).Scan(&astray); err != nil || astray != 0 {
		t.Errorf("%d workflow runs are not their workflow's agency's (%v)", astray, err)
	}

	// Re-seeding is a no-op (idempotent guard).
	if err := Seed(ctx, pool, log); err != nil {
		t.Fatalf("re-seed: %v", err)
	}
	var jobs int
	_ = pool.QueryRow("SELECT COUNT(*) FROM jobs").Scan(&jobs)
	if jobs != 13 {
		t.Errorf("re-seed changed job count: got %d, want 13", jobs)
	}
}

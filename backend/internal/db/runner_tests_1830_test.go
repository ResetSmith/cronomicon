package db

import (
	"path/filepath"
	"testing"
)

// Migration 1830 (2.5.8 SC-14) rebuilds runner_tests: every key test of 2.5.7
// survives it as a key test with a 60-second window, and survives the down
// (which drops the certificate tests, and their results, only).
func TestMigrate1830KeepsKeyTests(t *testing.T) {
	pool, err := Open(filepath.Join(t.TempDir(), "rt.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := MigrateTo(pool, 1820); err != nil {
		t.Fatal(err)
	}
	statuses := []string{"queued", "delivered", "handed", "refused", "connected", "host_key_untrusted", "auth_refused", "unreachable", "timed_out"}
	for i, st := range statuses {
		if _, err := pool.Exec(`INSERT INTO runner_tests (id, runner_id, runner_name, owner_agency, credential_id, credential_label,
		        scope, host, login_user, actor_relation, status, detail, requested_by, requested_at, delivered_at, handed_at, finished_at)
		        VALUES (?, 'r1', 'r1', 'global', 'k1', 'deploy_key', 'web', 'web01', 'deploy', 'member', ?, 'd', 't', ?, 't', 't', 't')`,
			"t"+st, st, i); err != nil {
			t.Fatalf("seed %s: %v", st, err)
		}
	}
	check := func(when string, wantAuth bool) {
		t.Helper()
		var n int
		q := `SELECT COUNT(*) FROM runner_tests WHERE credential_id = 'k1' AND credential_label = 'deploy_key' AND host = 'web01'
		        AND login_user = 'deploy' AND actor_relation = 'member' AND detail = 'd'`
		if wantAuth {
			q += ` AND auth = 'key' AND answer_window_seconds = 60 AND issuer_slot IS NULL`
		}
		if err := pool.QueryRow(q).Scan(&n); err != nil || n != len(statuses) {
			t.Errorf("%s: %d of %d key tests kept (%v)", when, n, len(statuses), err)
		}
	}
	if err := MigrateTo(pool, 1830); err != nil {
		t.Fatal(err)
	}
	check("after the up", true)
	if _, err := pool.Exec(`INSERT INTO runner_tests (id, runner_id, runner_name, owner_agency, auth, scope, issuer_slot, ca_fingerprint,
	        login_names, status, requested_by, requested_at) VALUES ('c1', 'r1', 'r1', 'global', 'certificate', 'web', 'active', 'fp', '[]', 'failed', 't', 't')`); err != nil {
		t.Fatalf("a certificate test: %v", err)
	}
	if _, err := pool.Exec(`INSERT INTO runner_test_hosts (test_id, host, login, runner_id, result, at) VALUES ('c1', 'web01', 'deploy', 'r1', 'refused', 't')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`UPDATE runner_tests SET status = 'failed' WHERE id = 'tconnected'`); err == nil {
		t.Error("a key test was stored as failed")
	}
	if err := MigrateTo(pool, 1820); err != nil {
		t.Fatalf("down: %v", err)
	}
	check("after the down", false)
	var n int
	_ = pool.QueryRow(`SELECT COUNT(*) FROM runner_tests`).Scan(&n)
	if n != len(statuses) {
		t.Errorf("after the down: %d rows, want the key tests only", n)
	}
}

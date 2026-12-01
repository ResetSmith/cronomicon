package runner

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/agent"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// manifestRaw asks for a run's manifest as the runner whose token is given and
// returns the status and body, whatever they are.
func manifestRaw(t *testing.T, svc *Service, as *auth.Service, traceID, token string) (int, string) {
	t.Helper()
	h := as.RequireRunner(http.HandlerFunc(svc.HandleGetManifest))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+traceID+"/manifest", nil)
	req.SetPathValue("traceId", traceID)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// TestManifestRefusesARestrictedKeyNotAssignedToTheRunner: 2.5.7 RK-5, at the
// manifest itself (the claim keeps such a run away from the runner since RK2;
// delivery is still the authoritative check). A run
// that would hand a restricted key to a runner it is not assigned to is
// refused at the manifest (409 key_not_assigned) BEFORE anything is recorded
// or sent: no injection audit, no secret_uses row, no material in the body.
// Every way a key reaches an agent's run is covered: a declared binding, a key
// added to the one run, and connect-as. Assigned, the same run is delivered.
func TestManifestRefusesARestrictedKeyNotAssignedToTheRunner(t *testing.T) {
	const keyMaterial = "PEM-RESTRICTED-KEY-MATERIAL"
	cases := []struct {
		name string
		seed func(t *testing.T, svc *Service, traceID string)
	}{
		{"declared binding", func(t *testing.T, svc *Service, _ string) {
			if _, err := svc.db.Exec(`INSERT INTO reference_bindings(owner_kind, owner_source, owner_name, ref_kind, ref_name, created_at)
				VALUES('job','cronomicon','jk','key','deploy_key',?)`, now()); err != nil {
				t.Fatal(err)
			}
		}},
		{"per-run reference", func(t *testing.T, svc *Service, traceID string) {
			if _, err := svc.db.Exec(`UPDATE runs SET override_json = ? WHERE id = ?`,
				`{"references":[{"kind":"key","name":"deploy_key"}]}`, traceID); err != nil {
				t.Fatal(err)
			}
		}},
		{"connect-as", func(t *testing.T, svc *Service, traceID string) {
			if _, err := svc.db.Exec(`UPDATE runs SET ssh_credential = 'deploy_key' WHERE id = ?`, traceID); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := newTestService(t)
			enableInjection(svc)
			as := authSvc(t, svc)
			runnerID, tok := "runner-key", "crn_run_key"
			insertRunner(t, svc, runnerID, "key", "online", []string{"bash"})
			bindRunnerToken(t, svc, tok, runnerID)
			if _, err := svc.db.Exec(`UPDATE runners SET protocol_version=?, allow_secret_injection=1 WHERE id=?`, runnerproto.ProtocolVersion, runnerID); err != nil {
				t.Fatal(err)
			}
			insertRunner(t, svc, "runner-other", "other", "online", []string{"bash"})

			seedKeyCredential(t, svc, "deploy_key", keyMaterial)
			var keyID string
			if err := svc.db.QueryRow(`SELECT id FROM ssh_credentials WHERE label = 'deploy_key'`).Scan(&keyID); err != nil {
				t.Fatal(err)
			}
			// Restricted, and assigned to ANOTHER runner only.
			if _, err := svc.db.Exec(`UPDATE ssh_credentials SET runner_restricted = 1 WHERE id = ?`, keyID); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.db.Exec(`INSERT INTO runner_keys (credential_id, runner_id, granted_at) VALUES (?, 'runner-other', ?)`, keyID, now()); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.db.Exec(`INSERT INTO jobs(name, source, run_type, command, concurrency_policy, synced_at)
				VALUES('jk','cronomicon','bash','echo hi','Allow',?)`, now()); err != nil {
				t.Fatal(err)
			}
			traceID := db.NewTraceID()
			if _, err := svc.db.Exec(`
				INSERT INTO runs(id, job_name, job_source, run_type, scope, status, runner_id, executor, triggered_by, trigger_kind, started_at, created_at)
				VALUES(?, 'jk', 'cronomicon', 'bash', 'prod', 'running', ?, 'runner', 'ops@x', 'manual', ?, ?)`,
				traceID, runnerID, now(), now()); err != nil {
				t.Fatal(err)
			}
			tc.seed(t, svc, traceID)

			code, body := manifestRaw(t, svc, as, traceID, tok)
			if code != http.StatusConflict || !strings.Contains(body, `"key_not_assigned"`) {
				t.Fatalf("manifest = %d %s, want 409 key_not_assigned", code, body)
			}
			if strings.Contains(body, keyMaterial) || !strings.Contains(body, "deploy_key") {
				t.Errorf("refusal must name the key and never carry its material: %s", body)
			}
			var audited, uses int
			_ = svc.db.QueryRow(`SELECT COUNT(*) FROM change_log WHERE category='Secrets' AND action='injected' AND target=?`, traceID).Scan(&audited)
			_ = svc.db.QueryRow(`SELECT COUNT(*) FROM secret_uses WHERE trace_id = ?`, traceID).Scan(&uses)
			if audited != 0 || uses != 0 {
				t.Errorf("a refused manifest recorded a delivery: %d injection audit rows, %d secret_uses rows", audited, uses)
			}

			// Assigned to this runner too, the same run is delivered.
			if _, err := svc.db.Exec(`INSERT INTO runner_keys (credential_id, runner_id, granted_at) VALUES (?, ?, ?)`, keyID, runnerID, now()); err != nil {
				t.Fatal(err)
			}
			code, body = manifestRaw(t, svc, as, traceID, tok)
			if code != http.StatusOK {
				t.Fatalf("assigned: manifest = %d %s, want 200", code, body)
			}
			var m runnerproto.ManifestResponse
			if err := json.Unmarshal([]byte(body), &m); err != nil {
				t.Fatal(err)
			}
			if len(m.Keys) != 1 || m.Keys[0].Material != keyMaterial {
				t.Fatalf("assigned: delivered keys %+v, want deploy_key's material", m.Keys)
			}
		})
	}
}

// TestRunnerAgentE2EARefusedManifestEndsTheRunWithItsReason: what an operator
// sees when a run is refused at delivery. Since RK2 the claim keeps a run that
// names an unassigned restricted key away from every runner (it waits, and
// UnclaimableReason names the key), so the one way such a run reaches an agent
// and is refused at its manifest is the case the claim leaves to delivery on
// purpose: a label two of the run's agencies hold. The real agent claims it, its
// manifest is refused, and the run ends in failure with the refusal's code as
// its status reason and the reason in its log.
func TestRunnerAgentE2EARefusedManifestEndsTheRunWithItsReason(t *testing.T) {
	h := newE2EHarness(t, "irrelevant")
	enableInjection(h.svc)
	traceID := h.seedRunnerRun(t, "keyed-job", "prod", "web01", "AGENT_KEY")

	// The run is Ops's and Other's (a scope shared before 2.3.0); each holds a
	// key labelled deploy_key, and the run names it.
	const other = "ag-other-e2e"
	for _, q := range []string{
		`INSERT INTO agencies (id, name, created_at) VALUES ('` + other + `', 'OtherE2E', 't')`,
		`UPDATE runs SET agencies_json = '["` + opsAgencyName + `","OtherE2E"]', override_json = '{"references":[{"kind":"key","name":"deploy_key"}]}' WHERE id = '` + traceID + `'`,
		`INSERT INTO run_agencies (run_id, agency) VALUES ('` + traceID + `', 'OtherE2E')`,
	} {
		if _, err := h.svc.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for i, owner := range []string{opsAgencyID, other} {
		seedKeyCredential(t, h.svc, "tmp_label", "PEM-E2E-AMBIGUOUS")
		for _, q := range []string{
			`UPDATE ssh_credentials SET label = 'deploy_key', owner_agency = '` + owner + `' WHERE label = 'tmp_label'`,
			`INSERT INTO ssh_credential_agencies (credential_id, agency_id) SELECT id, '` + owner + `' FROM ssh_credentials WHERE label = 'deploy_key' AND owner_agency = '` + owner + `'`,
		} {
			if _, err := h.svc.db.Exec(q); err != nil {
				t.Fatalf("key %d: %s: %v", i, q, err)
			}
		}
	}

	a, err := agent.New(h.agentConfig(t, "e2e-keys", "AGENT_KEY"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { _ = a.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	// Flag the agent for injection once it has registered (an operator's act).
	if !waitFor(t, 5*time.Second, func() bool {
		res, err := h.svc.db.Exec(`UPDATE runners SET allow_secret_injection = 1 WHERE name = 'e2e-keys'`)
		if err != nil {
			return false
		}
		n, _ := res.RowsAffected()
		return n == 1
	}) {
		t.Fatal("agent did not register")
	}
	if !waitFor(t, 10*time.Second, func() bool {
		st, _ := h.runStatus(t, traceID)
		return st == "failure"
	}) {
		st, rid := h.runStatus(t, traceID)
		why, _ := execspec.UnclaimableReason(context.Background(), h.svc.db, traceID)
		t.Fatalf("run did not end in failure: status=%q runner_id=%q (unclaimable: %q)", st, rid, why)
	}
	// The refusal's code is the run's status reason, not only a line of its log.
	var reason string
	_ = h.svc.db.QueryRow(`SELECT COALESCE(queued_reason, '') FROM runs WHERE id = ?`, traceID).Scan(&reason)
	if reason != "reference_injection_failed" {
		t.Errorf("run's status reason = %q, want reference_injection_failed", reason)
	}
	lines, err := linesTo(mustLogPath(t, h.svc, traceID))
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	logStr := strings.Join(lines, "\n")
	if !strings.Contains(logStr, "reference_injection_failed") {
		t.Errorf("the run's log must say why:\n%s", logStr)
	}
	if strings.Contains(logStr, "PEM-E2E-AMBIGUOUS") {
		t.Errorf("key material in the log:\n%s", logStr)
	}
}

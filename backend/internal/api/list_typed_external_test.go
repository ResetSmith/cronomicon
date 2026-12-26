package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"database/sql"

	"github.com/ResetSmith/cronomicon/internal/api"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/config"
	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/secrets"
	"github.com/ResetSmith/cronomicon/web"
)

// listTypedServer is injectionServer with the injection switch chosen.
func listTypedServer(t testing.TB, injection bool) (*httptest.Server, *sql.DB) {
	t.Helper()
	pool, err := db.Open(filepath.Join(t.TempDir(), "typed.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { api.ClosePool(t, pool) })
	if err := db.Migrate(pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	cfg := &config.Config{
		Addr:                    ":0",
		DevAuth:                 true,
		SecretsInjectionEnabled: injection,
		SecretKEKEnv:            "YTM0NTY3ODkwMTIzNDU2Nzg5MDEyMzQ1Njc4OTAxMjM=",
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	authSvc := auth.NewService(context.Background(), cfg, pool, log)
	srv := api.New(api.Options{Config: cfg, Logger: log, Auth: authSvc, DB: pool, WebFS: web.DistFS()})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, pool
}

const typedScope = "prod"

// seedTypedFixture makes a stored secret STORED_PASS (value storedVal), a
// secret held outside Cronomicon VAULT_PASS (a reference only; nothing reads
// a store here), and a job per case.
func seedTypedFixture(t testing.TB, pool *sql.DB) {
	t.Helper()
	sec := secrets.New(pool, &config.Config{SecretKEKEnv: "YTM0NTY3ODkwMTIzNDU2Nzg5MDEyMzQ1Njc4OTAxMjM="}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	sp := typedScope
	if _, err := sec.Create(context.Background(), secrets.CreateInput{Key: "STORED_PASS", Source: "stored", Scope: &sp, Value: storedVal}, "seed"); err != nil {
		t.Fatalf("create stored secret: %v", err)
	}
	if _, err := pool.Exec(`INSERT INTO secrets(id, key, scope, source, vault_ref, created_at, owner_agency)
		VALUES('sec-vault-1', 'VAULT_PASS', ?, 'vault', 'kv/data/app#pass', '2026-01-01T00:00:00Z', 'global')`, typedScope); err != nil {
		t.Fatalf("seed vault secret: %v", err)
	}
	for _, j := range []struct{ name, become string }{
		{"j-vault", ""}, {"j-stored", ""}, {"j-none", ""}, {"j-gone", ""}, {"j-become", "VAULT_PASS"},
	} {
		if _, err := pool.Exec(`INSERT INTO jobs(name, source, run_type, command, concurrency_policy, synced_at, become_password_secret)
			VALUES(?, 'cronomicon', 'bash', 'echo hi', 'Allow', '2026-01-01T00:00:00Z', NULLIF(?, ''))`, j.name, j.become); err != nil {
			t.Fatalf("seed job %s: %v", j.name, err)
		}
	}
	bind := func(job, secret string) {
		t.Helper()
		if _, err := pool.Exec(`INSERT INTO reference_bindings(owner_kind, owner_source, owner_name, ref_kind, ref_name, created_at)
			VALUES('job', 'cronomicon', ?, 'secret', ?, '2026-01-01T00:00:00Z')`, job, secret); err != nil {
			t.Fatalf("bind %s: %v", job, err)
		}
	}
	bind("j-vault", "VAULT_PASS")
	bind("j-stored", "STORED_PASS")
	bind("j-gone", "NO_SUCH_SECRET")
}

const storedVal = "stored-secret-value-7c1e"

func seedTypedRun(t testing.TB, pool *sql.DB, id, job, override, agencies string) {
	t.Helper()
	if _, err := pool.Exec(`INSERT INTO runs(id, job_name, job_source, run_type, status, scope, triggered_by, trigger_kind, created_at, override_json, agencies_json)
		VALUES(?, ?, 'cronomicon', 'bash', 'success', ?, 't@x', 'manual', '2026-01-01T00:00:00Z', ?, COALESCE(NULLIF(?, ''), '[]'))`,
		id, job, typedScope, override, agencies); err != nil {
		t.Fatalf("seed run %s: %v", id, err)
	}
}

// typedValue is the override envelope with a plain value and a stored
// secret's value typed by hand.
func typedValue() string {
	return fmt.Sprintf(`{"env":{"REGION":"eu-1","PASTED":%q}}`, storedVal)
}

func listOverrides(t *testing.T, client *http.Client, ts *httptest.Server) map[string]map[string]any {
	t.Helper()
	resp, err := client.Get(ts.URL + "/api/v1/runs?pageSize=100")
	if err != nil {
		t.Fatalf("list runs: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("list runs = %d: %s", resp.StatusCode, b)
	}
	var page struct {
		Items []struct {
			TraceID   string         `json:"traceId"`
			Overrides map[string]any `json:"overrides"`
		} `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	out := map[string]map[string]any{}
	for _, it := range page.Items {
		env, _ := it.Overrides["env"].(map[string]any)
		out[it.TraceID] = env
	}
	return out
}

// 2.7.0 (item 10): on the runs LIST, a run that binds a secret held outside
// Cronomicon has every typed value masked, names kept; a run that binds only
// stored secrets, or none, is masked value by value as before.
func TestRunsListMasksEveryTypedValueOfARunBindingAnExternalSecret(t *testing.T) {
	ts, pool := listTypedServer(t, true)
	client := devLoginClient(t, ts)
	seedTypedFixture(t, pool)

	seedTypedRun(t, pool, "run-typed-vault", "j-vault", typedValue(), "")
	seedTypedRun(t, pool, "run-typed-stored", "j-stored", typedValue(), "")
	seedTypedRun(t, pool, "run-typed-none", "j-none", typedValue(), "")
	seedTypedRun(t, pool, "run-typed-become", "j-become", typedValue(), "")
	// A run of the stored-only job that added the external secret for itself.
	seedTypedRun(t, pool, "run-typed-added", "j-stored",
		fmt.Sprintf(`{"env":{"REGION":"eu-1","PASTED":%q},"references":[{"kind":"secret","name":"VAULT_PASS"}]}`, storedVal), "")
	// A run of the external job with nothing typed: nothing to mask.
	seedTypedRun(t, pool, "run-typed-empty", "j-vault", `{"targetHosts":["web-01"]}`, "")

	got := listOverrides(t, client, ts)
	allMasked := func(id string) {
		t.Helper()
		env := got[id]
		if env["REGION"] != "[REDACTED]" || env["PASTED"] != "[REDACTED]" {
			t.Errorf("%s: env = %v, want every typed value [REDACTED]", id, env)
		}
	}
	asBefore := func(id string) {
		t.Helper()
		env := got[id]
		if env["REGION"] != "eu-1" || env["PASTED"] != "[REDACTED:STORED_PASS]" {
			t.Errorf("%s: env = %v, want REGION=eu-1 and PASTED masked by name", id, env)
		}
	}
	allMasked("run-typed-vault")
	allMasked("run-typed-become")
	allMasked("run-typed-added")
	asBefore("run-typed-stored")
	asBefore("run-typed-none")
	if env := got["run-typed-empty"]; env != nil {
		t.Errorf("run-typed-empty: env = %v, want none", env)
	}
}

// Item 10's fail-closed arm: a bound secret no longer found masks every typed
// value on the list. (An agency snapshot that is not JSON fails closed too,
// but the database's own triggers refuse to store one, so it is not seeded.)
func TestRunsListMasksEveryTypedValueWhenItCannotTell(t *testing.T) {
	ts, pool := listTypedServer(t, true)
	client := devLoginClient(t, ts)
	seedTypedFixture(t, pool)

	seedTypedRun(t, pool, "run-typed-gone", "j-gone", typedValue(), "")

	got := listOverrides(t, client, ts)
	for _, id := range []string{"run-typed-gone"} {
		env := got[id]
		if env["REGION"] != "[REDACTED]" || env["PASTED"] != "[REDACTED]" {
			t.Errorf("%s: env = %v, want every typed value [REDACTED]", id, env)
		}
	}
}

// Item 10: with injection switched off nothing was handed to the run, so the
// list masks value by value as before, even for a run binding an external
// secret.
func TestRunsListWithInjectionOffMasksValueByValue(t *testing.T) {
	ts, pool := listTypedServer(t, false)
	client := devLoginClient(t, ts)
	seedTypedFixture(t, pool)
	seedTypedRun(t, pool, "run-typed-vault", "j-vault", typedValue(), "")

	env := listOverrides(t, client, ts)["run-typed-vault"]
	if env["REGION"] != "eu-1" || env["PASTED"] != "[REDACTED:STORED_PASS]" {
		t.Errorf("env = %v, want REGION=eu-1 and PASTED masked by name", env)
	}
}

// Item 10 changes the LIST only: a run's detail still masks value by value.
// Its store cannot be read here, so the detail of the external job fails
// closed as it always has; the stored job's detail is the comparison.
func TestRunDetailStillMasksTypedValuesOneByOne(t *testing.T) {
	ts, pool := listTypedServer(t, true)
	client := devLoginClient(t, ts)
	seedTypedFixture(t, pool)
	seedTypedRun(t, pool, "run-typed-stored", "j-stored", typedValue(), "")

	resp, err := client.Get(ts.URL + "/api/v1/runs/run-typed-stored")
	if err != nil {
		t.Fatalf("get run: %v", err)
	}
	defer resp.Body.Close()
	var run struct {
		Overrides map[string]any `json:"overrides"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&run); err != nil {
		t.Fatalf("decode: %v", err)
	}
	env, _ := run.Overrides["env"].(map[string]any)
	if env["REGION"] != "eu-1" || env["PASTED"] != "[REDACTED:STORED_PASS]" {
		t.Errorf("detail env = %v, want REGION=eu-1 and PASTED masked by name", env)
	}
}

// The owner's choice (2026-12-18): the list counts a job's become and Ansible
// Vault passwords, the detail does not resolve them. Here the become password
// is held outside Cronomicon and its store cannot be read: were the detail to
// resolve it, every typed value would come back [REDACTED]; it masks value by
// value instead, as before 2.7.0.
func TestRunDetailDoesNotResolveTheBecomePassword(t *testing.T) {
	ts, pool := listTypedServer(t, true)
	client := devLoginClient(t, ts)
	seedTypedFixture(t, pool)
	seedTypedRun(t, pool, "run-typed-become", "j-become", typedValue(), "")

	resp, err := client.Get(ts.URL + "/api/v1/runs/run-typed-become")
	if err != nil {
		t.Fatalf("get run: %v", err)
	}
	defer resp.Body.Close()
	var run struct {
		Overrides map[string]any `json:"overrides"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&run); err != nil {
		t.Fatalf("decode: %v", err)
	}
	env, _ := run.Overrides["env"].(map[string]any)
	if env["REGION"] != "eu-1" || env["PASTED"] != "[REDACTED:STORED_PASS]" {
		t.Errorf("detail env = %v, want REGION=eu-1 and PASTED masked by name", env)
	}
}

// BenchmarkRunsListTypedValues puts a number on item 10's cost: a 200-row
// list page whose runs carry no typed values, then one whose every run does
// (half of them of a job binding an external secret, half of five jobs
// binding stored ones, so the per-request cache is exercised as a page of
// several jobs would). Run with -bench RunsListTypedValues.
//
// Measured 2026-12-18 (30 iterations, three runs): the typed page takes about
// 11.0 ms with the rule and 9.8 ms without it, so the rule costs about 1 ms on
// a 200-row page of three jobs; the untyped page (about 8.9 ms) pays nothing.
func BenchmarkRunsListTypedValues(b *testing.B) {
	for _, typed := range []bool{false, true} {
		b.Run(fmt.Sprintf("typed=%v", typed), func(b *testing.B) {
			ts, pool := listTypedServer(b, true)
			seedTypedFixture(b, pool)
			for i := range 200 {
				job := "j-vault"
				if i%2 == 1 {
					job = []string{"j-stored", "j-none", "j-stored", "j-none", "j-stored"}[i%5]
				}
				override := `{"targetHosts":["web-01"]}`
				if typed {
					override = typedValue()
				}
				seedTypedRun(b, pool, fmt.Sprintf("run-bench-%04d", i), job, override, "")
			}
			client := benchLoginClient(b, ts)
			b.ResetTimer()
			for b.Loop() {
				resp, err := client.Get(ts.URL + "/api/v1/runs?pageSize=200")
				if err != nil {
					b.Fatal(err)
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					b.Fatalf("list = %d", resp.StatusCode)
				}
			}
		})
	}
}

func benchLoginClient(b *testing.B, ts *httptest.Server) *http.Client {
	b.Helper()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(ts.URL + "/api/v1/auth/dev-login")
	if err != nil {
		b.Fatalf("dev-login: %v", err)
	}
	resp.Body.Close()
	return client
}

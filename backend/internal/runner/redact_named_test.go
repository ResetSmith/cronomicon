package runner

import (
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/config"
	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/secrets"
)

// 2.6.3: a run's log says WHICH secret a masked value is. Every secret whose
// value the run's dictionary holds is named, whether or not the run was given
// it and whether it is the run's agency's or the built-in agency's (the
// owner's decision); another agency's secret is not in the dictionary, so it
// is neither masked nor named.
func TestRunRedactorNamesTheSecretsItRecognises(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "named.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := db.Migrate(pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	ctx := context.Background()
	cfg := &config.Config{SecretKEKEnv: base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))), SecretKEKVersion: 1}
	if _, err := pool.Exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin','Finance','now'), ('ag-tax','Tax','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`UPDATE agencies SET name = 'Administration' WHERE id = 'global'`); err != nil {
		t.Fatal(err)
	}
	sec := secrets.New(pool, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	seed := func(key, owner, value string) {
		t.Helper()
		created, err := sec.Create(ctx, secrets.CreateInput{Key: key, Source: "stored", Value: value}, "seed")
		if err != nil {
			t.Fatalf("create %s: %v", key, err)
		}
		if owner != "global" {
			if _, err := pool.Exec(`UPDATE secrets SET owner_agency = ? WHERE id = ?`, owner, created.ID); err != nil {
				t.Fatalf("own %s: %v", key, err)
			}
		}
	}
	seed("DB_PASSWORD", "ag-fin", "fin-db-password-1")
	seed("UNBOUND_TOKEN", "ag-fin", "fin-unbound-token-2")
	seed("RELAY_PASSWORD", "global", "admin-relay-password-3")
	seed("TAX_ONLY", "ag-tax", "tax-only-secret-4")
	seed("SHARED_FIN", "ag-fin", "one-value-two-owners-5")
	seed("SHARED_ADMIN", "global", "one-value-two-owners-5")
	// An installation setting: masked, and never named.
	tok, err := secrets.EncryptString(cfg, "relay-smtp-setting-6")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`INSERT INTO notification_config (id, smtp_password_enc) VALUES (1, ?)
		ON CONFLICT(id) DO UPDATE SET smtp_password_enc = excluded.smtp_password_enc`, tok); err != nil {
		t.Fatalf("seed setting: %v", err)
	}

	r, err := NewRedactor(ctx, pool, cfg, "prod", []string{"ag-fin"})
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}
	for in, want := range map[string]string{
		"pw=fin-db-password-1":     "pw=[REDACTED:DB_PASSWORD]",
		"tok=fin-unbound-token-2":  "tok=[REDACTED:UNBOUND_TOKEN]",
		"r=admin-relay-password-3": "r=[REDACTED:RELAY_PASSWORD]",
		"t=tax-only-secret-4":      "t=tax-only-secret-4",
		"s=one-value-two-owners-5": "s=[REDACTED:SHARED_ADMIN (Administration), SHARED_FIN (Finance)]",
		"m=relay-smtp-setting-6":   "m=[REDACTED]",
	} {
		if got := string(r.Redact([]byte(in))); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}

	// What the run was handed and no stored dictionary holds (a secret read
	// from an external store) is named by the resolver's own record.
	named := r.WithNames([]secrets.NamedValue{
		{Value: "fetched-from-the-store-7", Kind: secrets.NamedSecret, Name: "STORE_TOKEN", Owner: "ag-fin"},
		{Value: "fin-db-password-1", Kind: secrets.NamedSecret, Name: "DB_PASSWORD", Owner: "ag-fin"},
	})
	if got, want := string(named.Redact([]byte("a fetched-from-the-store-7 b fin-db-password-1"))), "a [REDACTED:STORE_TOKEN] b [REDACTED:DB_PASSWORD]"; got != want {
		t.Errorf("with names: got %q, want %q", got, want)
	}
	// The redactor it was made from is not changed: it may be cached.
	if got := string(r.Redact([]byte("fetched-from-the-store-7"))); got != "fetched-from-the-store-7" {
		t.Errorf("WithNames changed its receiver: %q", got)
	}
	if got := (*Redactor)(nil).WithNames(nil); got != nil {
		t.Errorf("a nil redactor stays nil")
	}

	// A caller that cannot say whose the run is (RunAgencyIDs could not read
	// it) gets every agency's values, and names none of them: a name could be
	// another agency's. What the run was handed is still named.
	all, err := NewRedactor(ctx, pool, cfg, "prod", nil)
	if err != nil {
		t.Fatalf("NewRedactor(nil): %v", err)
	}
	for in, want := range map[string]string{
		"t=tax-only-secret-4":      "t=[REDACTED]",
		"pw=fin-db-password-1":     "pw=[REDACTED]",
		"s=one-value-two-owners-5": "s=[REDACTED]",
		"m=relay-smtp-setting-6":   "m=[REDACTED]",
	} {
		if got := string(all.Redact([]byte(in))); got != want {
			t.Errorf("unknown agency, %q: got %q, want %q", in, got, want)
		}
	}
	handed := all.WithNames([]secrets.NamedValue{{Value: "fin-db-password-1", Kind: secrets.NamedSecret, Name: "DB_PASSWORD", Owner: "ag-fin"}})
	if got, want := string(handed.Redact([]byte("pw=fin-db-password-1"))), "pw=[REDACTED:DB_PASSWORD]"; got != want {
		t.Errorf("unknown agency, handed: got %q, want %q", got, want)
	}
}

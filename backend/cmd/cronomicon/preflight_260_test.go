package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
)

// 2.6.0 DS1: `cronomicon preflight` against a 2.5.9 database (schema 1870)
// prints the 2.6.0 section, naming the bastion the upgrade deletes and the
// host record it will dial directly; against a database already past 1880 it
// says so instead.
func TestPreflightPrintsThe260Section(t *testing.T) {
	run := func(path string) string {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout := os.Stdout
		os.Stdout = w
		done := make(chan string)
		go func() { b, _ := io.ReadAll(r); done <- string(b) }()
		runPreflight([]string{"-db", path})
		os.Stdout = stdout
		w.Close()
		return <-done
	}

	path := filepath.Join(t.TempDir(), "v259.db")
	pool, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.MigrateTo(pool, 1870); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'Finance', 't');
		INSERT INTO bastions (id, hostname, name, address, port, created_at, owner_agency) VALUES ('b1', 'jump', 'fin-jump', '10.9.0.1', 22, 't', 'ag-fin');
		INSERT INTO ssh_hosts (id, hostname, address, port, via, created_at, owner_agency) VALUES ('h1', 'db1', '10.0.0.1', 22, 'fin-jump', 't', 'ag-fin')`); err != nil {
		t.Fatal(err)
	}
	pool.Close()
	out := run(path)
	for _, want := range []string{"Cronomicon 2.6.0 — bastions removed", "Finance: fin-jump", "Finance: db1 (through fin-jump)"} {
		if !strings.Contains(out, want) {
			t.Errorf("the report does not say %q:\n%s", want, out)
		}
	}

	now := filepath.Join(t.TempDir(), "v260.db")
	pool, err = db.Open(now)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(pool); err != nil {
		t.Fatal(err)
	}
	pool.Close()
	if out := run(now); !strings.Contains(out, "already past the 2.6.0 upgrade") {
		t.Errorf("on a 2.6.0 database:\n%s", out)
	}
}

// DS-6: a database 2.6.0 will refuse (a name held in both sources) makes
// preflight exit 4, as 2.5.8's refusal does.
func TestPreflightExitsFourWhen260WillRefuse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "names.db")
	pool, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.MigrateTo(pool, 1870); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'Finance', 't');
		INSERT INTO schedules (uid, name, source, cron, content_hash, owner_agency) VALUES
		  ('sa', 'nightly', 'cronomicon', '0 2 * * *', 'h', 'ag-fin'), ('sg', 'nightly', 'git', '0 3 * * *', 'h', 'ag-fin')`); err != nil {
		t.Fatal(err)
	}
	pool.Close()
	stdout := os.Stdout
	devnull, _ := os.Open(os.DevNull)
	os.Stdout = devnull
	got := runPreflight([]string{"-db", path})
	os.Stdout = stdout
	devnull.Close()
	if got != 4 {
		t.Errorf("preflight exited %d, want 4", got)
	}
}

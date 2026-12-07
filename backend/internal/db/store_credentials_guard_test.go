package db_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/preflight"
)

// 2.5.8 SC2: migration 1790 drops an agency connection's AppRole columns. A
// database whose connections 2.5.5's start-up pass has not converted would
// lose them, so Migrate refuses it before anything runs and leaves it as it
// was (the review of 2026-11-25, item 1). Each case is a database at the
// schema an older release left, opened afresh as a start would.
func TestSC2_TheUpgradeGuardsUnconvertedConnections(t *testing.T) {
	type tc struct {
		schema uint
		seed   string
		refuse bool
	}
	const agency = `INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'Finance', 't');`
	for name, c := range map[string]tc{
		// 2.5.4 (schema 1710): before 1720, every row's credential is in the
		// old columns, and no 2.5.5 pass has run on it.
		"2.5.4 with a connection": {1710, agency + `INSERT INTO agency_vaults (agency_id, addr, namespace, role_id_enc, secret_id_enc, ca_pem,
			created_by, created_at, last_modified_by, last_modified_at) VALUES ('ag-fin', 'https://v', '', 'tok-role', 'tok-secret', '', 't', 't', 't', 't')`, true},
		"2.5.4 with no connection": {1710, agency, false},
		// 2.5.7 (schema 1770): the pass converted the row and emptied the tokens.
		"2.5.7, converted": {1770, agency + `INSERT INTO agency_vaults (agency_id, addr, namespace, role_id_enc, secret_id_enc, ca_pem, provider, credential_enc, settings_json,
			created_by, created_at, last_modified_by, last_modified_at) VALUES ('ag-fin', 'https://v', '', '', '', '', 'hashicorp', 'tok-cred', '{"addr":"https://v"}', 't', 't', 't', 't')`, false},
		// 2.5.7 where the pass failed for the row: its tokens are still the old ones.
		"2.5.7, the pass failed for it": {1770, agency + `INSERT INTO agency_vaults (agency_id, addr, namespace, role_id_enc, secret_id_enc, ca_pem,
			created_by, created_at, last_modified_by, last_modified_at) VALUES ('ag-fin', 'https://v', '', 'tok-role', 'tok-secret', '', 't', 't', 't', 't')`, true},
		// A row with neither tokens nor a credential (the review of
		// 2026-12-07, finding 12): its address would go with the columns.
		"2.5.7, a row with no credential at all": {1770, agency + `INSERT INTO agency_vaults (agency_id, addr, namespace, role_id_enc, secret_id_enc, ca_pem,
			created_by, created_at, last_modified_by, last_modified_at) VALUES ('ag-fin', 'https://v', '', '', '', '', 't', 't', 't', 't')`, true},
		// Below 1630 there is no agency_vaults at all.
		"2.4.4, no table": {1510, agency, false},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "old.db")
			pool, err := db.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.MigrateTo(pool, c.schema); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(c.seed); err != nil {
				t.Fatalf("seed: %v", err)
			}
			pool.Close()
			before, _ := os.ReadFile(path)

			pool, err = db.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			rep, err := preflight.Build258(context.Background(), pool)
			if err != nil {
				t.Fatal(err)
			}
			// As the server's start does: Status, then Migrate.
			if _, _, err := db.Status(pool); err != nil {
				t.Fatal(err)
			}
			err = db.Migrate(pool)
			pool.Close()
			after, _ := os.ReadFile(path)
			if !c.refuse {
				if err != nil || len(rep.Unconverted) != 0 {
					t.Fatalf("refused: %v (preflight %v)", err, rep.Unconverted)
				}
				return
			}
			if !errors.Is(err, db.ErrUnconvertedStoreCredentials) || !strings.Contains(err.Error(), "Finance (ag-fin)") ||
				!strings.Contains(err.Error(), "2.5.6 or 2.5.7") {
				t.Fatalf("migrate: %v, want the refusal naming Finance", err)
			}
			if len(before) == 0 || !bytes.Equal(before, after) {
				t.Error("a refused start changed the database")
			}
			if len(rep.Unconverted) != 1 || rep.Unconverted[0].AgencyID != "ag-fin" {
				t.Errorf("preflight lists %v", rep.Unconverted)
			}
			var out strings.Builder
			rep.Write(&out)
			if !strings.Contains(out.String(), "REFUSE TO START") || !strings.Contains(out.String(), "Finance (ag-fin)") {
				t.Errorf("preflight says:\n%s", out.String())
			}
		})
	}
}

// 1790 drops the columns; its down brings the address, namespace and CA
// bundle back from settings_json.
func TestSC2_Migration1790DropsAndRestores(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(pool); err != nil {
		t.Fatal(err)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := pool.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	cols := func() string {
		rows, err := pool.Query(`SELECT name FROM pragma_table_info('agency_vaults') ORDER BY name`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var n string
			_ = rows.Scan(&n)
			out = append(out, n)
		}
		return strings.Join(out, ",")
	}
	for _, gone := range []string{"addr", "namespace", "role_id_enc", "secret_id_enc", "ca_pem"} {
		if strings.Contains(","+cols()+",", ","+gone+",") {
			t.Errorf("%s is still a column", gone)
		}
	}
	exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'Finance', 't')`)
	exec(`INSERT INTO agency_vaults (agency_id, provider, credential_enc, settings_json, created_by, created_at, last_modified_by, last_modified_at)
		VALUES ('ag-fin', 'hashicorp', 'tok', '{"addr":"https://v","namespace":"ns","caPem":"PEM"}', 't', 't', 't', 't')`)
	if err := db.MigrateTo(pool, 1780); err != nil {
		t.Fatal(err)
	}
	var addr, ns, ca, role string
	if err := pool.QueryRow(`SELECT addr, namespace, ca_pem, role_id_enc FROM agency_vaults WHERE agency_id = 'ag-fin'`).Scan(&addr, &ns, &ca, &role); err != nil {
		t.Fatal(err)
	}
	if addr != "https://v" || ns != "ns" || ca != "PEM" || role != "" {
		t.Errorf("after the down: %q %q %q %q", addr, ns, ca, role)
	}
	// A converted row migrates up again.
	if err := db.Migrate(pool); err != nil {
		t.Fatal(err)
	}
}

// The review of SC3b, finding 4: the new-installation mark is in the file's
// header, written before the migrations and kept through them, so a start
// that dies part-way finds it at the next start; cleared, it is not owed.
func TestTheNewDatabaseMark(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new.db")
	pool, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if pending, _ := db.NewDatabasePending(pool); pending {
		t.Fatal("pending before any mark")
	}
	if err := db.MarkNewDatabase(pool); err != nil {
		t.Fatal(err)
	}
	if err := db.MigrateTo(pool, 1500); err != nil { // a start that dies part-way
		t.Fatal(err)
	}
	pool.Close()
	pool, err = db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if pending, _ := db.NewDatabasePending(pool); !pending {
		t.Fatal("the mark did not survive the migrations and a restart")
	}
	if err := db.Migrate(pool); err != nil {
		t.Fatal(err)
	}
	if pending, _ := db.NewDatabasePending(pool); !pending {
		t.Fatal("the mark did not survive the rest of the migrations")
	}
	if err := db.FinishNewDatabase(pool); err != nil {
		t.Fatal(err)
	}
	if pending, _ := db.NewDatabasePending(pool); pending {
		t.Error("still pending after finishing")
	}
}

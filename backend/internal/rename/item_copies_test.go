package rename_test

import (
	"path/filepath"
	"regexp"
	"sort"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/rename"
)

// itemLike is what a column that may hold a scope's name, a key's label, or
// JSON carrying either, is called.
var itemLike = regexp.MustCompile(`(^|_)scope$|^scope_name$|(^|_)label$|ssh_credential$|^ref_name$|^auth_key_env_var$|_json$`)

// TestEveryScopeAndKeyColumnIsClassified is TestEveryNameColumnIsClassified
// for the scope and key renames (2.7.1 SR).
func TestEveryScopeAndKeyColumnIsClassified(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "items.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(pool); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(`SELECT m.name, p.name FROM sqlite_master m, pragma_table_info(m.name) p
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%' AND m.name <> 'schema_migrations'`)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	var missing []string
	for rows.Next() {
		var table, col string
		if err := rows.Scan(&table, &col); err != nil {
			t.Fatal(err)
		}
		key := table + "." + col
		seen[key] = true
		if itemLike.MatchString(col) {
			if _, ok := rename.ItemCopies[key]; !ok {
				missing = append(missing, key)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	sort.Strings(missing)
	for _, k := range missing {
		t.Errorf("%s may hold a scope's name or a key's label and rename.ItemCopies does not say what a rename does with it", k)
	}
	var gone []string
	for k, c := range rename.ItemCopies {
		if !seen[k] {
			gone = append(gone, k)
		}
		if c.Scope == 0 || c.Key == 0 {
			t.Errorf("%s: both renames must be decided", k)
		}
	}
	sort.Strings(gone)
	for _, k := range gone {
		t.Errorf("rename.ItemCopies lists %s, which the schema does not have", k)
	}
}

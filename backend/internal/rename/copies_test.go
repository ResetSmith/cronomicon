package rename_test

import (
	"path/filepath"
	"regexp"
	"sort"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/db"
	"github.com/ResetSmith/cronomicon/internal/rename"
)

// nameLike is what a column that may hold a definition's name is called.
var nameLike = regexp.MustCompile(`(^|_)name$|_names$|_ref$|^subject$|^steps$|^params_json$|^target$`)

// TestEveryNameColumnIsClassified walks the schema the migrations make and
// fails on a column that may hold a definition's name and that Copies does
// not decide on, and on an entry of Copies the schema no longer has.
func TestEveryNameColumnIsClassified(t *testing.T) {
	pool, err := db.Open(filepath.Join(t.TempDir(), "rename.db"))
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
		if !nameLike.MatchString(col) {
			continue
		}
		if _, ok := rename.Copies[key]; !ok {
			missing = append(missing, key)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	sort.Strings(missing)
	for _, k := range missing {
		t.Errorf("%s may hold a definition's name and rename.Copies does not say what a rename does with it", k)
	}
	var gone []string
	for k := range rename.Copies {
		if !seen[k] {
			gone = append(gone, k)
		}
	}
	sort.Strings(gone)
	for _, k := range gone {
		t.Errorf("rename.Copies lists %s, which the schema does not have", k)
	}
}

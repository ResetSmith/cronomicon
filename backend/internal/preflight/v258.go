package preflight

import (
	"context"
	"database/sql"
	"fmt"
	"io"

	"github.com/ResetSmith/cronomicon/internal/db"
)

// The 2.5.8 section (SC2): the columns an agency connection kept from before
// 2.5.5 are dropped. A connection whose AppRole credential is still only in
// them (2.5.5's start-up pass never ran on it, or failed for it) would lose
// it, so 2.5.8 refuses to start on such a database and changes nothing. This
// says so before the upgrade.

// Report258 is the 2.5.8 section.
type Report258 struct {
	Unconverted []db.UnconvertedConnection
}

// Build258 reads the section (db.UnconvertedStoreCredentials, the start's own
// question).
func Build258(ctx context.Context, pool *sql.DB) (Report258, error) {
	found, err := db.UnconvertedStoreCredentials(ctx, pool)
	return Report258{Unconverted: found}, err
}

// Write prints the section.
func (r Report258) Write(w io.Writer) {
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format+"\n", a...) }
	p("Cronomicon 2.5.8 — agencies' secret store connections")
	p("")
	if len(r.Unconverted) == 0 {
		p("Every agency's secret store connection is in the form 2.5.5 introduced: nothing to do.")
		return
	}
	p("!! 2.5.8 will REFUSE TO START on this database, and change nothing, because these agencies'")
	p("   connections still hold their AppRole credential only in the columns 2.5.8 removes (%d):", len(r.Unconverted))
	for _, c := range r.Unconverted {
		p("     %s (%s)", c.AgencyName, c.AgencyID)
	}
	p("   Start 2.5.6 or 2.5.7 on this database once first: its start converts them, and its log names")
	p("   any connection it could not convert, and why. Then run `cronomicon preflight` again.")
}

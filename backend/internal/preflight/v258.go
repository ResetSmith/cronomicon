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
	// Bastions and HostsBehindBastions count what still uses a bastion
	// (SC-22): 2.5.8 announces their removal in 2.6.0, and a scope with a host
	// behind one cannot switch to SSH certificates.
	Bastions, HostsBehindBastions int
}

// Build258 reads the section (db.UnconvertedStoreCredentials, the start's own
// question).
func Build258(ctx context.Context, pool *sql.DB) (Report258, error) {
	found, err := db.UnconvertedStoreCredentials(ctx, pool)
	if err != nil {
		return Report258{}, err
	}
	rep := Report258{Unconverted: found}
	if err := pool.QueryRowContext(ctx, `
		SELECT (SELECT COUNT(*) FROM bastions),
		       (SELECT COUNT(*) FROM ssh_hosts WHERE COALESCE(via, '') <> '' OR bastion_id IS NOT NULL)`).
		Scan(&rep.Bastions, &rep.HostsBehindBastions); err != nil {
		return rep, fmt.Errorf("count bastions: %w", err)
	}
	return rep, nil
}

// Write prints the section.
func (r Report258) Write(w io.Writer) {
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format+"\n", a...) }
	p("Cronomicon 2.5.8 — agencies' secret store connections, and bastions")
	p("")
	if r.Bastions+r.HostsBehindBastions > 0 {
		p("Bastions are removed in 2.6.0 (an agent placed inside the hosts' network replaces the hop): %d bastion", r.Bastions)
		p("record(s) and %d host record(s) behind one. 2.5.8 lists them under Notices (bastion_in_use), and a scope", r.HostsBehindBastions)
		p("with a host behind a bastion cannot switch to SSH certificates.")
		p("")
	}
	if len(r.Unconverted) == 0 {
		p("Every agency's secret store connection is in the form 2.5.5 introduced: nothing to do.")
		return
	}
	p("!! 2.5.8 will REFUSE TO START on this database, and change nothing, because these agencies'")
	p("   connections are still held only in the columns 2.5.8 removes (%d):", len(r.Unconverted))
	for _, c := range r.Unconverted {
		p("     %s (%s)", c.AgencyName, c.AgencyID)
	}
	p("   Start 2.5.6 or 2.5.7 on this database once first: its start converts them, and its log names")
	p("   any connection it could not convert, and why. Then run `cronomicon preflight` again.")
}

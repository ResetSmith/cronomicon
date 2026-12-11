package preflight

import (
	"context"
	"database/sql"
	"fmt"
	"io"
)

// The 2.6.0 section (DS1, question 280): bastions are removed. The upgrade
// drops the bastion records and each host record's bastion (`via`) and refuses
// nothing; a host record that named one is dialled directly afterwards, which
// fails as unreachable where the hop was needed. This lists, before the
// upgrade, what it drops, so each host can be given a runner inside its
// network first.

// MinSchema260 is the oldest schema the section reads: a bastion and a host
// record have an owner since 2.3.0 (1230_host_owner).
const MinSchema260 = 1230

// SchemaDropsBastions is the migration that removes them (1880).
const SchemaDropsBastions = 1880

// BastionUse is one record the upgrade drops or changes.
type BastionUse struct {
	Agency, What string
}

// Report260 is the 2.6.0 section.
type Report260 struct {
	// Bastions are the bastion records; Hosts the host records that name one.
	Bastions, Hosts []BastionUse
}

// Build260 reads the section. An imported host record is its scope's agency's.
func Build260(ctx context.Context, pool *sql.DB) (Report260, error) {
	var rep Report260
	read := func(query string, into *[]BastionUse) error {
		rows, err := pool.QueryContext(ctx, query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var u BastionUse
			if err := rows.Scan(&u.Agency, &u.What); err != nil {
				return err
			}
			*into = append(*into, u)
		}
		return rows.Err()
	}
	if err := read(`
		SELECT COALESCE(a.name, b.owner_agency), COALESCE(NULLIF(b.name, ''), b.hostname)
		  FROM bastions b LEFT JOIN agencies a ON a.id = b.owner_agency
		 ORDER BY 1, 2`, &rep.Bastions); err != nil {
		return rep, fmt.Errorf("read bastions: %w", err)
	}
	if err := read(`
		SELECT COALESCE(a.name, COALESCE(sc.owner_agency, h.owner_agency)), h.hostname || ' (through ' || h.via || ')'
		  FROM ssh_hosts h
		  LEFT JOIN scopes sc ON sc.id = h.scope_id
		  LEFT JOIN agencies a ON a.id = COALESCE(sc.owner_agency, h.owner_agency)
		 WHERE COALESCE(h.via, '') <> ''
		 ORDER BY 1, 2`, &rep.Hosts); err != nil {
		return rep, fmt.Errorf("read host records behind a bastion: %w", err)
	}
	return rep, nil
}

// Write prints the section.
func (r Report260) Write(w io.Writer) {
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format+"\n", a...) }
	p("Cronomicon 2.6.0 — bastions removed")
	p("")
	if len(r.Bastions)+len(r.Hosts) == 0 {
		p("No bastion record, and no host record that names one: nothing to do.")
		return
	}
	p("2.6.0 removes bastions and refuses nothing: it deletes the bastion records and each host record's")
	p("bastion, and dials those hosts directly afterwards, which fails as unreachable where the hop was")
	p("needed. Give each host a runner inside its network (bind its scope to it) before upgrading.")
	if len(r.Bastions) > 0 {
		p("  Bastion records deleted (%d):", len(r.Bastions))
		for _, u := range r.Bastions {
			p("    %s: %s", u.Agency, u.What)
		}
	}
	if len(r.Hosts) > 0 {
		p("  Host records dialled directly from now on (%d):", len(r.Hosts))
		for _, u := range r.Hosts {
			p("    %s: %s", u.Agency, u.What)
		}
	}
}

package preflight

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"strings"
)

// The 2.6.0 section (DS1, question 280): bastions are removed. The upgrade
// drops the bastion records and each host record's bastion (`via`) and refuses
// nothing; a host record that named one is dialled directly afterwards, which
// fails as unreachable where the hop was needed. This lists, before the
// upgrade, what it drops, so each host can be given a runner inside its
// network first.

// MinSchema260 is the oldest schema the section reads: a host record imported
// for a scope is the scope's agency's, read from scopes.owner_agency, since
// 1410 (the review of DS1, finding 2: at 1230 the query failed). The local
// runner's ledger (1200, 1260) is older.
const MinSchema260 = 1410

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
	// SharedAddress are the host records that name a bastion and whose own
	// address is also a bastion's, or a record's dialled directly: dialled
	// directly after the upgrade, such a record reaches THAT machine rather
	// than failing as unreachable (the review of DS1, finding 1).
	SharedAddress []BastionUse
	// TrustedBastions are the bastions whose address the local runner holds
	// an approved key for. Nothing dials a bastion after the upgrade, and the
	// key would vouch for whatever a record dialled at that address reaches.
	TrustedBastions []BastionUse
}

// dialPattern is the known_hosts host a record is verified under, as
// hostkeys.Pattern(hostkeys.Target) builds it: the address (else the name),
// bracketed with its port when that is not 22.
func dialPattern(address, name string, port int) string {
	addr := address
	if addr == "" {
		addr = name
	}
	if port == 0 || port == 22 {
		return addr
	}
	return fmt.Sprintf("[%s]:%d", addr, port)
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

	// Where each kind of record is dialled.
	type rec struct {
		id, agency, what, pattern string
		via                       bool
	}
	var bastions, hosts []rec
	readRecs := func(query string, into *[]rec) error {
		rows, err := pool.QueryContext(ctx, query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r rec
			var address, name string
			var port int
			if err := rows.Scan(&r.id, &r.agency, &r.what, &address, &name, &port, &r.via); err != nil {
				return err
			}
			r.pattern = dialPattern(address, name, port)
			*into = append(*into, r)
		}
		return rows.Err()
	}
	if err := readRecs(`
		SELECT b.id, COALESCE(a.name, b.owner_agency), COALESCE(NULLIF(b.name, ''), b.hostname),
		       COALESCE(b.address, ''), b.hostname, COALESCE(b.port, 22), 0
		  FROM bastions b LEFT JOIN agencies a ON a.id = b.owner_agency ORDER BY 2, 3`, &bastions); err != nil {
		return rep, fmt.Errorf("read bastions' addresses: %w", err)
	}
	if err := readRecs(`
		SELECT h.id, COALESCE(a.name, COALESCE(sc.owner_agency, h.owner_agency)), h.hostname,
		       COALESCE(h.address, ''), h.hostname, COALESCE(h.port, 22), COALESCE(h.via, '') <> ''
		  FROM ssh_hosts h
		  LEFT JOIN scopes sc ON sc.id = h.scope_id
		  LEFT JOIN agencies a ON a.id = COALESCE(sc.owner_agency, h.owner_agency)
		 ORDER BY 2, 3`, &hosts); err != nil {
		return rep, fmt.Errorf("read host records' addresses: %w", err)
	}
	for _, h := range hosts {
		if !h.via {
			continue
		}
		// Another record of the SAME host name is the same host (a scope's
		// inventory imports it without the bastion, as it could not name one;
		// found on the dev stack's real 2.5.9 database): not another machine.
		var with []string
		seen := map[string]bool{}
		add := func(s string) {
			if !seen[s] {
				seen[s] = true
				with = append(with, s)
			}
		}
		for _, b := range bastions {
			if b.pattern == h.pattern {
				add("the bastion " + b.what)
			}
		}
		for _, o := range hosts {
			if o.id != h.id && !o.via && o.pattern == h.pattern && o.what != h.what {
				add("the host record " + o.what)
			}
		}
		if len(with) > 0 {
			rep.SharedAddress = append(rep.SharedAddress, BastionUse{Agency: h.agency,
				What: fmt.Sprintf("%s (%s, also %s)", h.what, h.pattern, strings.Join(with, ", "))})
		}
	}
	for _, b := range bastions {
		var n int
		if err := pool.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM host_key_ledger l JOIN runners rn ON rn.id = l.runner_id AND rn.kind = 'server'
			 WHERE l.host = ? AND l.decision = 'approved' AND l.superseded_at IS NULL`, b.pattern).Scan(&n); err != nil {
			return rep, fmt.Errorf("read the local runner's keys for bastions: %w", err)
		}
		if n > 0 {
			rep.TrustedBastions = append(rep.TrustedBastions, BastionUse{Agency: b.agency, What: b.what + " (" + b.pattern + ")"})
		}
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
	if len(r.SharedAddress) > 0 {
		p("!! Host records whose own address another record also uses (%d). Dialled directly, each reaches", len(r.SharedAddress))
		p("   THAT machine rather than failing; it connects if the runner trusts that machine's key and the")
		p("   login is accepted there. Give each host a runner inside its network, or change its address:")
		for _, u := range r.SharedAddress {
			p("    %s: %s", u.Agency, u.What)
		}
	}
	if len(r.TrustedBastions) > 0 {
		p("  The local runner trusts a key for these bastions' addresses (%d). Nothing dials a bastion after", len(r.TrustedBastions))
		p("  the upgrade: remove each key under Runners → Local runner → Host keys unless a host record is")
		p("  dialled there. An agent's own known_hosts may hold them too: remove them there as well.")
		for _, u := range r.TrustedBastions {
			p("    %s: %s", u.Agency, u.What)
		}
	}
}

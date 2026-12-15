package preflight

import (
	"context"
	"database/sql"
	"fmt"
	"io"
)

// The 2.5.9 section (FO-12): freezes become the eighth permission's, Manage
// freezes, which the upgrade gives to the built-in admin role only. Before it,
// compose on an agency wrote that agency's freeze calendars (and compose on
// every agency the catalogue's freezes), and configureApp on every agency the
// installation freeze. Every grant of another role loses those, and is listed
// here, with the agencies that have freeze calendars.
//
// Worked out from compose, configure_app and the role's name only: the column
// 2.5.9 adds does not exist on the schema this reads before the upgrade, and
// the first start's log (cmd/cronomicon) reads it after the migration, where
// only admin holds it.

// MinSchema259 is the oldest schema the section reads: calendars belong to an
// agency since 2.4.0 (1390_calendar_owner).
const MinSchema259 = 1390

// FreezeLoss is one grant that loses freeze abilities in 2.5.9.
type FreezeLoss struct {
	ADGroup, Role, Agency string
	Loses                 []string
}

// Report259 is the 2.5.9 section.
type Report259 struct {
	Losses []FreezeLoss
	// FreezeAgencies are the agencies (by name) that have a freeze calendar;
	// CatalogueFreezes counts the administration's catalogue freezes.
	FreezeAgencies   []string
	CatalogueFreezes int
}

// Build259 reads the section.
func Build259(ctx context.Context, pool *sql.DB) (Report259, error) {
	roles, err := loadRoles(ctx, pool)
	if err != nil {
		return Report259{}, fmt.Errorf("read roles: %w", err)
	}
	grants, err := loadGrants(ctx, pool)
	if err != nil {
		return Report259{}, fmt.Errorf("read grants: %w", err)
	}
	var rep Report259
	for _, g := range grants {
		if g.role == "admin" {
			continue // given Manage freezes by the upgrade
		}
		p := roles[g.role]
		var loses []string
		where := g.agencyName
		if g.all {
			where = "every agency"
		}
		if p.compose {
			loses = append(loses, "setting and lifting the freeze calendars of "+where)
			if g.all {
				loses = append(loses, "the administration's catalogue freezes")
			}
		}
		if p.configureApp && g.all {
			loses = append(loses, "setting and lifting the installation freeze")
		}
		if len(loses) > 0 {
			rep.Losses = append(rep.Losses, FreezeLoss{ADGroup: g.group, Role: g.role, Agency: where, Loses: loses})
		}
	}
	rows, err := pool.QueryContext(ctx, `
		SELECT DISTINCT COALESCE(a.name, c.owner_agency) FROM calendars c LEFT JOIN agencies a ON a.id = c.owner_agency
		 WHERE c.global = 1 AND COALESCE(c.owner_agency, 'global') <> 'global' ORDER BY 1`)
	if err != nil {
		return rep, fmt.Errorf("read freeze calendars: %w", err)
	}
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil {
			rep.FreezeAgencies = append(rep.FreezeAgencies, n)
		}
	}
	rows.Close()
	if err := pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM calendars WHERE global = 1 AND COALESCE(owner_agency, 'global') = 'global'`).
		Scan(&rep.CatalogueFreezes); err != nil {
		return rep, fmt.Errorf("count catalogue freezes: %w", err)
	}
	return rep, nil
}

// Quiet259 reports that no grant loses anything.
func (r Report259) Quiet259() bool { return len(r.Losses) == 0 }

// Write prints the section.
func (r Report259) Write(w io.Writer) {
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format+"\n", a...) }
	p("Cronomicon 2.5.9 — freezes are the new permission Manage freezes")
	p("")
	p("2.5.9 gives Manage freezes to the built-in admin role only. It sets, schedules and lifts freezes and")
	p("starts one run through a freeze in force (recorded, and announced by the alert freeze-overridden).")
	if len(r.FreezeAgencies) > 0 || r.CatalogueFreezes > 0 {
		p("Agencies with freeze calendars: %d (%s); the administration's catalogue freezes: %d.",
			len(r.FreezeAgencies), joinOrNone(r.FreezeAgencies), r.CatalogueFreezes)
	}
	if len(r.Losses) == 0 {
		p("No grant of another role loses anything: nothing to do.")
		return
	}
	p("These grants lose what they could do with freezes until a role carrying Manage freezes is given (%d):", len(r.Losses))
	for _, l := range r.Losses {
		p("  %s (role %s, %s): %s", l.ADGroup, l.Role, l.Agency, joinOrNone(l.Loses))
	}
	p("Give Manage freezes to the roles that should keep them (Settings → Users & Access → Roles).")
}

func joinOrNone(s []string) string {
	if len(s) == 0 {
		return "none"
	}
	out := s[0]
	for _, x := range s[1:] {
		out += "; " + x
	}
	return out
}

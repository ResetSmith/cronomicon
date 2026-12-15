package preflight

import (
	"context"
	"database/sql"
	"io"
	"sort"
	"strings"
)

// The 2.6.0 section's part on DS4 (questions 277, 278 and 281): Cronomicon
// stops writing to a repository. The publish route and its permission go, and
// with the permission the built-in role `approver`, which differed from
// `operator` only by it; assignment by commit becomes Download files, and its
// record goes.
//
// What becomes of `approver` is decided by migration 1900, in SQL. This file
// says the same thing before the upgrade, and a test holds the two to one
// outcome for every case (TestThe260SectionSaysWhatTheMigrationDoesWithApprover):
// change one, change both.

// Approver states: what the upgrade does with the role.
const (
	ApproverAbsent  = "absent"  // there is no such role
	ApproverRemoved = "removed" // as operator is, and nothing names it
	ApproverMoved   = "moved"   // as operator is: what names it is moved to operator
	ApproverKept    = "kept"    // not as operator is: kept, as an ordinary role
)

// ApproverGrant is a grant that names the role approver.
type ApproverGrant struct {
	ADGroup, Where string
	// HoldsOperator: the group holds operator there already, so the approver
	// grant beside it is deleted, not moved (one grant per group, role and place).
	HoldsOperator bool
}

// ApproverOutcome is what the upgrade does with the built-in role approver.
type ApproverOutcome struct {
	State           string
	Grants          []ApproverGrant
	ServiceAccounts []string
	// Differs names the permissions on which approver and operator differ
	// (ApproverKept); "there is no role operator" when that is why.
	Differs []string
}

// roleSpace is the white space login trims from a role's name (Go's
// TrimSpace), as SQL's trim() takes it: migration 1900 names the same.
const roleSpace = "char(9, 10, 11, 12, 13, 32, 133, 160, 5760, 8192, 8193, 8194, 8195, 8196, 8197, 8198, 8199, 8200, 8201, 8202, 8232, 8233, 8239, 8287, 12288)"

// approverPermissions are the permissions that stay, by column and by the
// name the Roles card shows. The comparison is over those the schema read
// has (compose since 990, manage_freezes since 1870: a migration on the way
// to 1900 gives a new one to `admin` alone, so the two stay alike on it).
var approverPermissions = [][2]string{
	{"trigger_jobs", "Run jobs"}, {"kill_jobs", "Stop jobs"}, {"manage_env_vars", "Manage variables and secrets"},
	{"configure_app", "Configure the application"}, {"manage_roles", "Manage access"},
	{"compose", "Create jobs and workflows"}, {"manage_freezes", "Manage freezes"},
}

// addReadOnly reads the DS4 part. It is silent on a database past 1900 (no
// publish_schedule column left to read).
func (rep *Report260) addReadOnly(ctx context.Context, pool *sql.DB) error {
	cols := map[string]bool{}
	rows, err := pool.QueryContext(ctx, `SELECT name FROM pragma_table_info('roles')`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			rows.Close()
			return err
		}
		cols[c] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if !cols["publish_schedule"] {
		return nil
	}
	rep.ReadOnly = true

	// The roles other than the two built-in ones that publish.
	names, err := pool.QueryContext(ctx, `SELECT name FROM roles WHERE publish_schedule = 1 AND lower(name) NOT IN ('admin', 'approver') ORDER BY name`)
	if err != nil {
		return err
	}
	for names.Next() {
		var n string
		if err := names.Scan(&n); err != nil {
			names.Close()
			return err
		}
		rep.PublishRoles = append(rep.PublishRoles, n)
	}
	names.Close()
	if err := names.Err(); err != nil {
		return err
	}

	// approver against operator, as migration 1900 judges it.
	read := func(role string) (map[string]bool, bool, error) {
		var have int
		if err := pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM roles WHERE name = ?`, role).Scan(&have); err != nil || have == 0 {
			return nil, false, err
		}
		out := map[string]bool{}
		for _, p := range approverPermissions {
			if !cols[p[0]] {
				continue
			}
			var v bool
			if err := pool.QueryRowContext(ctx, `SELECT `+p[0]+` FROM roles WHERE name = ?`, role).Scan(&v); err != nil {
				return nil, false, err
			}
			out[p[0]] = v
		}
		return out, true, nil
	}
	approver, haveApprover, err := read("approver")
	if err != nil {
		return err
	}
	if !haveApprover {
		rep.Approver.State = ApproverAbsent
	} else {
		operator, haveOperator, err := read("operator")
		if err != nil {
			return err
		}
		if !haveOperator {
			rep.Approver.Differs = []string{"there is no role operator"}
		} else {
			for _, p := range approverPermissions {
				if cols[p[0]] && approver[p[0]] != operator[p[0]] {
					rep.Approver.Differs = append(rep.Approver.Differs, p[1])
				}
			}
		}
	}
	grants, err := pool.QueryContext(ctx, `
		SELECT g.ad_group, COALESCE((SELECT a.name FROM agencies a WHERE a.id = g.agency_id), g.agency_id, ''), g.all_scopes,
		       EXISTS (SELECT 1 FROM access_grants o
		                WHERE o.role = 'operator' AND o.ad_group = g.ad_group
		                  AND COALESCE(o.agency_id, '') = COALESCE(g.agency_id, '') AND o.all_scopes = g.all_scopes)
		  FROM access_grants g WHERE lower(trim(g.role, `+roleSpace+`)) = 'approver' ORDER BY g.ad_group, 2`)
	if err != nil {
		return err
	}
	for grants.Next() {
		var g ApproverGrant
		var all bool
		if err := grants.Scan(&g.ADGroup, &g.Where, &all, &g.HoldsOperator); err != nil {
			grants.Close()
			return err
		}
		if all {
			g.Where = "every agency"
		}
		rep.Approver.Grants = append(rep.Approver.Grants, g)
	}
	grants.Close()
	if err := grants.Err(); err != nil {
		return err
	}
	accounts, err := pool.QueryContext(ctx, `SELECT name FROM service_accounts WHERE lower(trim(role, `+roleSpace+`)) = 'approver' ORDER BY name`)
	if err != nil {
		return err
	}
	for accounts.Next() {
		var n string
		if err := accounts.Scan(&n); err != nil {
			accounts.Close()
			return err
		}
		rep.Approver.ServiceAccounts = append(rep.Approver.ServiceAccounts, n)
	}
	accounts.Close()
	if err := accounts.Err(); err != nil {
		return err
	}
	switch named := len(rep.Approver.Grants)+len(rep.Approver.ServiceAccounts) > 0; {
	case !haveApprover:
	case len(rep.Approver.Differs) > 0:
		rep.Approver.State = ApproverKept
	case named:
		rep.Approver.State = ApproverMoved
	default:
		rep.Approver.State = ApproverRemoved
	}

	// The record of past assignments (1580), which goes.
	var table int
	if err := pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'assignments'`).Scan(&table); err != nil {
		return err
	}
	if table > 0 {
		if err := pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM assignments`).Scan(&rep.Assignments); err != nil {
			return err
		}
	}
	return nil
}

// writeReadOnly prints the DS4 part.
func (r Report260) writeReadOnly(w io.Writer, p func(format string, a ...any)) {
	if !r.ReadOnly {
		return
	}
	p("")
	p("Cronomicon 2.6.0 — Cronomicon no longer writes to a repository")
	p("")
	p("2.6.0 removes Publish (its screen, its route and its permission) and replaces \"Give to an agency…\" with")
	p("Download files: the files of a job or workflow, for the other agency to commit to its own repository.")
	p("Cronomicon then reads an agency's repository and never pushes to one, so a repository's token needs")
	p("read access only. A token that can do more keeps working; you may replace it with a read-only one.")
	if len(r.PublishRoles) > 0 {
		sort.Strings(r.PublishRoles)
		p("")
		p("The permission to publish gated nothing else, so nothing else changes for the roles that hold it:")
		p("    %s", strings.Join(r.PublishRoles, ", "))
	}
	a := r.Approver
	named := func() {
		for _, g := range a.Grants {
			note := ""
			if g.HoldsOperator && a.State == ApproverMoved {
				note = " (the group holds operator there already: that grant stays, this one is deleted)"
			}
			p("    the group %s, on %s%s", g.ADGroup, g.Where, note)
		}
		for _, s := range a.ServiceAccounts {
			p("    the service account %s", s)
		}
	}
	p("")
	switch a.State {
	case ApproverAbsent:
		p("There is no role named approver: nothing to do.")
	case ApproverRemoved:
		p("The built-in role approver differed from operator only by the permission to publish. It grants what")
		p("operator grants and nothing names it: the upgrade removes it.")
	case ApproverMoved:
		p("The built-in role approver differed from operator only by the permission to publish. It grants what")
		p("operator grants, so the upgrade moves what names it to operator and removes it. Nobody's access changes:")
		named()
	case ApproverKept:
		p("The built-in role approver differed from operator only by the permission to publish, but here the two")
		p("differ in more (%s), so the upgrade keeps approver, as an ordinary role", strings.Join(a.Differs, "; "))
		p("that can be deleted. It grants what it granted, but for publishing.")
		if len(a.Grants)+len(a.ServiceAccounts) > 0 {
			p("It is named by:")
			named()
		}
	}
	if r.Assignments > 0 {
		p("")
		p("%d assignment(s) were made with \"Give to an agency…\". The files they committed stay in the agencies'", r.Assignments)
		p("repositories and go on syncing. The record of them goes, and with it the notice that the original has")
		p("changed: nobody is told of that from now on.")
	}
}

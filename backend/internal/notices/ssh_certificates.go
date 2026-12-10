package notices

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// KindBastionInUse — an agency still uses a bastion (2.5.8 SC-22): it owns a
// bastion record, or a host record that names one (`via`; the legacy
// bastion_id column is read by nothing, the review of SC3c, finding 3).
// 2.6.0 removes bastions; an agent placed inside the network replaces the
// hop. One per agency (subject: the agency's id), naming them. A record is
// filed under the agency that owns it (an imported host record is its
// scope's agency's); a record the built-in agency owns is a global
// administrator's to change and is filed there (LR-85). It clears when none
// is left.
const KindBastionInUse = "bastion_in_use"

func checkBastionInUse(ctx context.Context, database *sql.DB) error {
	rows, err := database.QueryContext(ctx, `
		SELECT agency, COALESCE(a.name, agency), what FROM (
		    SELECT b.owner_agency AS agency, 'bastion ' || COALESCE(NULLIF(b.name, ''), b.hostname) AS what
		      FROM bastions b
		    UNION ALL
		    SELECT COALESCE(sc.owner_agency, h.owner_agency) AS agency,
		           'host ' || h.hostname || ' (through ' || COALESCE(NULLIF(h.via, ''), 'a bastion') || ')' AS what
		      FROM ssh_hosts h LEFT JOIN scopes sc ON sc.id = h.scope_id
		     WHERE COALESCE(h.via, '') <> ''
		) LEFT JOIN agencies a ON a.id = agency
		 ORDER BY agency, what`)
	if err != nil {
		return err
	}
	type agencyUse struct {
		name  string
		items []string
	}
	by := map[string]*agencyUse{}
	var order []string
	for rows.Next() {
		var agency, name, what string
		if err := rows.Scan(&agency, &name, &what); err != nil {
			rows.Close()
			return err
		}
		if by[agency] == nil {
			by[agency] = &agencyUse{name: name}
			order = append(order, agency)
		}
		by[agency].items = append(by[agency].items, what)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	var found []Finding
	for _, agency := range order {
		u := by[agency]
		found = append(found, Finding{
			AgencyID: agency,
			Subject:  agency,
			Detail: fmt.Sprintf("%s still uses a bastion: %s. Bastions are removed in 2.6.0; an agent placed inside the "+
				"hosts' network replaces the hop. A scope whose host resolves to a record that names a bastion cannot switch to SSH "+
				"certificates.",
				u.name, listed(u.items)),
		})
	}
	return Reconcile(ctx, database, KindBastionInUse, found)
}

// KindKeyBindingUnused — jobs or scripts on a scope that logs in with
// certificates still bind an SSH key, or connect as one (2.5.8 SC-23): the key is not delivered
// for their runs, which log in with the certificate. One per agency (subject:
// the agency's id), naming them; filed under the agency. It clears as the
// bindings are removed or the scope switches back to keys.
const KindKeyBindingUnused = "key_binding_unused"

func checkKeyBindingUnused(ctx context.Context, database *sql.DB) error {
	rows, err := database.QueryContext(ctx, `
		SELECT j.owner_agency, COALESCE(a.name, j.owner_agency), j.name, sc.name
		  FROM jobs j
		  JOIN scopes sc ON sc.name = j.scope AND sc.owner_agency = j.owner_agency AND sc.ssh_auth = 'certificate'
		  LEFT JOIN agencies a ON a.id = j.owner_agency
		 WHERE j.deleted_at IS NULL
		   AND (COALESCE(j.ssh_credential, '') <> ''
		        OR EXISTS (SELECT 1 FROM reference_bindings rb
		                 WHERE rb.ref_kind = 'key' AND rb.owner_kind = 'job' AND rb.owner_uid = j.uid)
		        OR EXISTS (SELECT 1 FROM reference_bindings rb
		                    WHERE rb.ref_kind = 'key' AND rb.owner_kind = 'script'
		                      AND COALESCE(j.script_uid, '') <> '' AND rb.owner_uid = j.script_uid))
		 ORDER BY j.owner_agency, j.name`)
	if err != nil {
		return err
	}
	type agencyJobs struct {
		name string
		jobs []string
	}
	by := map[string]*agencyJobs{}
	var order []string
	for rows.Next() {
		var agency, name, job, scope string
		if err := rows.Scan(&agency, &name, &job, &scope); err != nil {
			rows.Close()
			return err
		}
		if by[agency] == nil {
			by[agency] = &agencyJobs{name: name}
			order = append(order, agency)
		}
		by[agency].jobs = append(by[agency].jobs, job+" (scope "+scope+")")
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	var found []Finding
	for _, agency := range order {
		u := by[agency]
		found = append(found, Finding{
			AgencyID: agency,
			Subject:  agency,
			Detail: fmt.Sprintf("%s's jobs %s run on scopes that log in with SSH certificates and still bind an SSH key, "+
				"by themselves, through their script, or to connect as. The key is not delivered for their runs, which "+
				"log in with the certificate; remove the binding.", u.name, listed(u.jobs)),
		})
	}
	return Reconcile(ctx, database, KindKeyBindingUnused, found)
}

// listed names the first ten, and how many more.
func listed(items []string) string {
	if len(items) <= 10 {
		return strings.Join(items, ", ")
	}
	return strings.Join(items[:10], ", ") + fmt.Sprintf(" and %d more", len(items)-10)
}

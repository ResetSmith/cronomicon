package notices

import (
	"context"
	"database/sql"
	"fmt"
)

// KindVaultPasswordUnnamed — an agency's Ansible jobs use Ansible Vault (they
// require `vault`) and name no Cronomicon secret for its password (2.5.6
// VP-4). In 2.5.6 nothing changes for them: the runner's own
// -vault-password-file still decrypts. 2.5.7 removes that file (RK-21) and
// delivers only a named password, so from that upgrade such a job fails
// until it names one. This lists them while there is time.
//
// One finding per agency, naming its jobs (the first ten, and how many more),
// from Git and from the app alike. Subject: the agency's id. Filed under the
// agency, whose people edit the jobs (in its repository, or with compose on
// it). A job in the recycle bin is not listed. It clears when the agency has
// none.
const KindVaultPasswordUnnamed = "vault_password_unnamed"

// unnamedVaultJobSQL is an Ansible job, not binned, that requires `vault`
// and names no password; `j` is the jobs table's alias.
const unnamedVaultJobSQL = `j.run_type = 'ansible' AND j.deleted_at IS NULL
	AND COALESCE(j.vault_passwords_json, '[]') = '[]'
	AND EXISTS (SELECT 1 FROM json_each(CASE WHEN json_valid(j.requires_json) THEN j.requires_json ELSE '[]' END) need
	             WHERE need.value = 'vault')`

func checkVaultPasswordUnnamed(ctx context.Context, database *sql.DB) error {
	rows, err := database.QueryContext(ctx, `
		SELECT j.owner_agency, COALESCE(a.name, j.owner_agency), COUNT(*),
		       (SELECT group_concat(name, ', ') FROM (
		            SELECT j.name AS name FROM jobs j
		             WHERE j.owner_agency = o.owner_agency AND `+unnamedVaultJobSQL+`
		             ORDER BY j.name LIMIT 10))
		  FROM jobs j
		  JOIN (SELECT DISTINCT owner_agency FROM jobs) o ON o.owner_agency = j.owner_agency
		  LEFT JOIN agencies a ON a.id = j.owner_agency
		 WHERE `+unnamedVaultJobSQL+`
		   AND COALESCE(j.owner_agency, '') NOT IN ('', 'global')
		 GROUP BY j.owner_agency, a.name
		 ORDER BY j.owner_agency`)
	if err != nil {
		return err
	}
	var found []Finding
	for rows.Next() {
		var agency, name string
		var n int
		var jobs sql.NullString
		if err := rows.Scan(&agency, &name, &n, &jobs); err != nil {
			rows.Close()
			return err
		}
		list := jobs.String
		if n > 10 {
			list += fmt.Sprintf(", and %d more", n-10)
		}
		whose := fmt.Sprintf("%d of %s's Ansible jobs use Ansible Vault and name no password", n, name)
		if n == 1 {
			whose = fmt.Sprintf("One of %s's Ansible jobs uses Ansible Vault and names no password", name)
		}
		found = append(found, Finding{
			AgencyID: agency,
			Subject:  agency,
			Detail: whose + ": " + list + ". Today the runner's own Vault password file decrypts them. From 2.5.7 a runner " +
				"keeps no Vault password of its own: a job names the Cronomicon secret that holds it, and one that names none " +
				"fails. Store the password as a secret of " + name + " and name it on each job: in its YAML " +
				"(spec.vault_password_secret, or spec.vault_passwords for several vault ids), or in the composer. " +
				"Naming it changes nothing until 2.5.7.",
		})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	return Reconcile(ctx, database, KindVaultPasswordUnnamed, found)
}

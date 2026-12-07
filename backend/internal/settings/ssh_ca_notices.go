package settings

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/notices"
)

// KindSSHCAInPlainBackups — an agency holds a built-in SSH CA's private key
// while backups are written unencrypted (2.5.8 SC-3). The key is sealed under
// the KEK, so a backup alone does not open it; but a backup and the KEK
// together sign as the agency on every host that trusts its CA, and backups
// are kept longer and in more places than the database. One per agency
// (subject: the agency's id), filed under the administration: backups are a
// global administrator's setting. Resolved when backups are encrypted, or
// when the agency's built-in CAs are retired and their private keys wiped.
const KindSSHCAInPlainBackups = "ssh_ca_in_plain_backups"

// CheckSSHCAPlainBackups reconciles ssh_ca_in_plain_backups.
func CheckSSHCAPlainBackups(ctx context.Context, database *sql.DB) error {
	recipients, err := BackupRecipients(ctx, database)
	if err != nil {
		return err
	}
	var found []notices.Finding
	if len(recipients) == 0 {
		rows, err := database.QueryContext(ctx, `
			SELECT c.agency_id, COALESCE(a.name, c.agency_id), COUNT(*)
			  FROM agency_ssh_cas c LEFT JOIN agencies a ON a.id = c.agency_id
			 WHERE c.issuer = 'builtin' AND c.ciphertext IS NOT NULL
			 GROUP BY c.agency_id ORDER BY c.agency_id`)
		if err != nil {
			return err
		}
		type held struct {
			id, name string
			n        int
		}
		var all []held
		for rows.Next() {
			var h held
			if err := rows.Scan(&h.id, &h.name, &h.n); err != nil {
				rows.Close()
				return err
			}
			all = append(all, h)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, h := range all {
			keys := "a Cronomicon-managed SSH CA"
			if h.n > 1 {
				keys = fmt.Sprintf("%d Cronomicon-managed SSH CAs", h.n)
			}
			found = append(found, notices.Finding{
				AgencyID: agencyid.Global,
				Subject:  h.id,
				Detail: fmt.Sprintf("%s holds %s, and backups are written unencrypted. The CA's private key is sealed "+
					"under the KEK, so a backup alone does not open it; a backup and the KEK together sign as %s on every "+
					"host that trusts the CA. Encrypt backups in Settings → Backups, or move %s to its own Vault / OpenBao "+
					"as its issuer.", h.name, keys, h.name, h.name),
			})
		}
	}
	return notices.Reconcile(ctx, database, KindSSHCAInPlainBackups, found)
}

// KindCertSourceAddressUnset — an agency's runners that hold a certificate
// grant and have no source addresses (2.5.8 SC-25, question 237's "a notice
// recommends it"): their certificates are good from any address. One per
// agency (subject: the agency's id), filed under it; resolved as addresses
// are entered or the grants removed.
const KindCertSourceAddressUnset = "cert_source_address_unset"

// CheckCertSourceAddresses reconciles cert_source_address_unset.
func CheckCertSourceAddresses(ctx context.Context, database *sql.DB) error {
	rows, err := database.QueryContext(ctx, `
		SELECT rn.owner_agency, COALESCE(a.name, rn.owner_agency), rn.name
		  FROM runners rn LEFT JOIN agencies a ON a.id = rn.owner_agency
		 WHERE rn.cert_source_addresses IN ('', '[]')
		   AND EXISTS (SELECT 1 FROM runner_cert_grants g WHERE g.runner_id = rn.id)
		 ORDER BY rn.owner_agency, rn.name`)
	if err != nil {
		return err
	}
	type agencyRunners struct {
		name    string
		runners []string
	}
	by := map[string]*agencyRunners{}
	var order []string
	for rows.Next() {
		var agency, agencyName, runner string
		if err := rows.Scan(&agency, &agencyName, &runner); err != nil {
			rows.Close()
			return err
		}
		if by[agency] == nil {
			by[agency] = &agencyRunners{name: agencyName}
			order = append(order, agency)
		}
		by[agency].runners = append(by[agency].runners, runner)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	var found []notices.Finding
	for _, agency := range order {
		a := by[agency]
		found = append(found, notices.Finding{
			AgencyID: agency,
			Subject:  agency,
			Detail: fmt.Sprintf("%s's runners %s hold SSH certificate grants and have no source addresses, so their "+
				"certificates are good from any address. Enter the addresses each reaches its hosts from on its row "+
				"in Runners (as the hosts see them, through any NAT).", a.name, strings.Join(a.runners, ", ")),
		})
	}
	return notices.Reconcile(ctx, database, KindCertSourceAddressUnset, found)
}

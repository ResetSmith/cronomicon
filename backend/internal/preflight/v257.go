package preflight

import (
	"context"
	"database/sql"
	"fmt"
	"io"
)

// The 2.5.7 section (RK-21): a runner keeps no Ansible Vault password of its
// own any more. A job that uses Ansible Vault names the Cronomicon secret that
// holds its password (2.5.6 stores the name, VP), and each run of one that
// names none fails from its first run after the upgrade. It reads the schema
// of the release being upgraded from: jobs.vault_passwords_json is 2.5.6's
// (1730), so a database older than that can have named nothing.

// AgencyJob is one job, with its agency's name.
type AgencyJob struct{ Agency, Job string }

// AgencyRunner is one agent, with its owner agency's name.
type AgencyRunner struct{ Agency, Runner string }

// Report257 is the 2.5.7 section.
type Report257 struct {
	// NamesStored is false on a database older than 2.5.6, where no job can
	// have named its password yet.
	NamesStored bool
	// JobsWithoutPassword are the Ansible jobs that require `vault` and name no
	// password: exactly the ones that will fail.
	JobsWithoutPassword []AgencyJob
	// RunnersWithVaultFile are the agents still advertising `vault`: a
	// runner-local password file, which 2.5.7 ignores.
	RunnersWithVaultFile []AgencyRunner
}

// schemaVaultNames is 2.5.6's migration that stores the names.
const schemaVaultNames = 1730

// Build257 reads the section. schema is the database's version.
func Build257(ctx context.Context, db *sql.DB, schema int) (Report257, error) {
	rep := Report257{NamesStored: schema >= schemaVaultNames}
	unnamed := ""
	if rep.NamesStored {
		unnamed = ` AND COALESCE(j.vault_passwords_json, '[]') = '[]'`
	}
	rows, err := db.QueryContext(ctx, `
		SELECT COALESCE(a.name, j.owner_agency, ''), j.name FROM jobs j LEFT JOIN agencies a ON a.id = j.owner_agency
		 WHERE j.run_type = 'ansible' AND j.deleted_at IS NULL
		   AND EXISTS (SELECT 1 FROM json_each(CASE WHEN json_valid(j.requires_json) THEN j.requires_json ELSE '[]' END) r
		                WHERE r.value = 'vault')`+unnamed+`
		 ORDER BY 1, 2`)
	if err != nil {
		return rep, fmt.Errorf("read jobs: %w", err)
	}
	for rows.Next() {
		var j AgencyJob
		if err := rows.Scan(&j.Agency, &j.Job); err != nil {
			rows.Close()
			return rep, err
		}
		rep.JobsWithoutPassword = append(rep.JobsWithoutPassword, j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rep, err
	}
	rows, err = db.QueryContext(ctx, `
		SELECT COALESCE(a.name, r.owner_agency, ''), r.name FROM runners r LEFT JOIN agencies a ON a.id = r.owner_agency
		 WHERE r.kind <> 'server'
		   AND EXISTS (SELECT 1 FROM json_each(CASE WHEN json_valid(r.capabilities) THEN r.capabilities ELSE '[]' END) c
		                WHERE c.value = 'vault')
		 ORDER BY 1, 2`)
	if err != nil {
		return rep, fmt.Errorf("read runners: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r AgencyRunner
		if err := rows.Scan(&r.Agency, &r.Runner); err != nil {
			return rep, err
		}
		rep.RunnersWithVaultFile = append(rep.RunnersWithVaultFile, r)
	}
	return rep, rows.Err()
}

// Write prints the section.
func (r Report257) Write(w io.Writer) {
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format+"\n", a...) }
	p("Cronomicon 2.5.7 — the Ansible Vault password")
	p("")
	p("From 2.5.7 a runner keeps no Ansible Vault password of its own: its -vault-password-file is ignored.")
	p("A job that uses Ansible Vault names the Cronomicon secret that holds its password")
	p("(spec.vault_password_secret, or the composer), which is delivered for each run. Every agent must be")
	p("upgraded with the server (protocol 15).")
	p("")
	switch {
	case len(r.JobsWithoutPassword) == 0:
		p("No Ansible job uses Ansible Vault without naming its password.")
	default:
		p("!! These Ansible jobs use Ansible Vault and name no password (%d). Each FAILS from its first run", len(r.JobsWithoutPassword))
		p("   after the upgrade (vault_password_required) until it names one:")
		if !r.NamesStored {
			p("   (this database is older than 2.5.6, so none can have named one yet: upgrade to 2.5.6 first")
			p("   and name them there, while the runner's own file still decrypts)")
		}
		for _, j := range r.JobsWithoutPassword {
			p("     %s — %s", j.Agency, j.Job)
		}
	}
	p("")
	p("A password a job names is first tried at its first run after the upgrade (2.5.6 stored the name and")
	p("delivered nothing): run one play of each vaulted project after upgrading.")
	p("")
	if len(r.RunnersWithVaultFile) == 0 {
		p("No agent advertises a runner-local Vault password file.")
		return
	}
	p("Agents with a runner-local Vault password file, which 2.5.7 ignores (%d) — remove the setting and", len(r.RunnersWithVaultFile))
	p("delete the file from each host after the upgrade:")
	for _, a := range r.RunnersWithVaultFile {
		p("     %s — %s", a.Agency, a.Runner)
	}
}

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
	// password: each run fails. (Not the only ones: a job that names one also
	// needs the injection switch, a flagged agent and the secret; below.)
	JobsWithoutPassword []AgencyJob
	// RunnersWithVaultFile are the agents still advertising `vault`: a
	// runner-local password file, which 2.5.7 ignores.
	RunnersWithVaultFile []AgencyRunner
	// AgenciesWithNoFlaggedAgent are the agencies with Ansible Vault jobs and no
	// agent allowed to receive secrets (allow_secret_injection): the password is
	// delivered material from 2.5.7, and an agent that only ever used its own
	// file never needed the flag. Their Vault runs wait until one is flagged.
	AgenciesWithNoFlaggedAgent []string
	// MissingSecrets are named passwords no secret of the job's agency (or of
	// the built-in agency) holds: those runs fail at their manifest.
	MissingSecrets []AgencyJob // Job is "job: secret"
	// BecomeJobs name a become password (RK-22). From 2.5.7 a run of one is
	// refused while the installation hands no secret to any runner; until now
	// it started without the password. Reported when the switch is off.
	BecomeJobs []AgencyJob
}

// MinSchema257 is the oldest schema the section reads: jobs.owner_agency is
// 1400's (2.4.0).
const MinSchema257 = 1400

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
	// Jobs that use Ansible Vault at all: require `vault`, or name a password.
	vaultJob := `j.run_type = 'ansible' AND j.deleted_at IS NULL
		AND (EXISTS (SELECT 1 FROM json_each(CASE WHEN json_valid(j.requires_json) THEN j.requires_json ELSE '[]' END) r
		              WHERE r.value = 'vault')`
	if rep.NamesStored {
		vaultJob += ` OR COALESCE(j.vault_passwords_json, '[]') NOT IN ('', '[]')`
	}
	vaultJob += `)`
	if rep.AgenciesWithNoFlaggedAgent, err = names(ctx, db, `
		SELECT DISTINCT COALESCE(a.name, j.owner_agency) FROM jobs j LEFT JOIN agencies a ON a.id = j.owner_agency
		 WHERE `+vaultJob+`
		   AND NOT EXISTS (SELECT 1 FROM runners rn WHERE rn.kind <> 'server' AND rn.owner_agency = j.owner_agency
		                    AND rn.allow_secret_injection = 1)
		 ORDER BY 1`); err != nil {
		return rep, fmt.Errorf("read flagged agents: %w", err)
	}
	if rep.NamesStored {
		mrows, err := db.QueryContext(ctx, `
			SELECT COALESCE(a.name, j.owner_agency, ''), j.name || ': ' || json_extract(p.value, '$.secret')
			  FROM jobs j JOIN json_each(CASE WHEN json_valid(j.vault_passwords_json) THEN j.vault_passwords_json ELSE '[]' END) p
			  LEFT JOIN agencies a ON a.id = j.owner_agency
			 WHERE j.run_type = 'ansible' AND j.deleted_at IS NULL
			   AND NOT EXISTS (SELECT 1 FROM secrets sc WHERE sc.key = json_extract(p.value, '$.secret')
			                    AND COALESCE(sc.owner_agency, 'global') IN (j.owner_agency, 'global'))
			 ORDER BY 1, 2`)
		if err != nil {
			return rep, fmt.Errorf("read named secrets: %w", err)
		}
		for mrows.Next() {
			var j AgencyJob
			if err := mrows.Scan(&j.Agency, &j.Job); err != nil {
				mrows.Close()
				return rep, err
			}
			rep.MissingSecrets = append(rep.MissingSecrets, j)
		}
		mrows.Close()
	}

	brows, err := db.QueryContext(ctx, `
		SELECT COALESCE(a.name, j.owner_agency, ''), j.name FROM jobs j LEFT JOIN agencies a ON a.id = j.owner_agency
		 WHERE j.deleted_at IS NULL AND COALESCE(j.become_password_secret, '') <> ''
		 ORDER BY 1, 2`)
	if err != nil {
		return rep, fmt.Errorf("read become passwords: %w", err)
	}
	for brows.Next() {
		var j AgencyJob
		if err := brows.Scan(&j.Agency, &j.Job); err != nil {
			brows.Close()
			return rep, err
		}
		rep.BecomeJobs = append(rep.BecomeJobs, j)
	}
	brows.Close()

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

// Write prints the section. injectionOn is the server's
// CRONOMICON_SECRETS_INJECTION as configured, nil when the configuration
// could not be read.
func (r Report257) Write(w io.Writer, injectionOn *bool) {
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
	p("A job that names its password needs, from 2.5.7, what any run handed a secret needs:")
	switch {
	case injectionOn == nil:
		p("  - the installation must hand secrets to runners (CRONOMICON_SECRETS_INJECTION); the configuration")
		p("    could not be read here, so check it. With it off, every such run is refused.")
		r.writeBecome(p, " if CRONOMICON_SECRETS_INJECTION is off")
	case !*injectionOn:
		p("  !! CRONOMICON_SECRETS_INJECTION is off: every run of a job that names its Vault password is refused")
		p("     until it is turned on.")
		r.writeBecome(p, "")
	default:
		p("  - the installation hands secrets to runners (CRONOMICON_SECRETS_INJECTION is on).")
	}
	if len(r.AgenciesWithNoFlaggedAgent) == 0 {
		p("  - every agency with Ansible Vault jobs has an agent allowed to receive secrets.")
	} else {
		p("  !! These agencies have Ansible Vault jobs and no agent allowed to receive secrets (%d); their Vault runs", len(r.AgenciesWithNoFlaggedAgent))
		p("     wait until one is allowed (Runners → the runner's row). An agent that used its own password file")
		p("     never needed it:")
		for _, a := range r.AgenciesWithNoFlaggedAgent {
			p("       %s", a)
		}
	}
	if len(r.MissingSecrets) > 0 {
		p("  !! These jobs name a password that no secret of their agency holds (%d); their runs fail:", len(r.MissingSecrets))
		for _, m := range r.MissingSecrets {
			p("       %s — %s", m.Agency, m.Job)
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

// writeBecome lists the become-password jobs whose runs 2.5.7 refuses while
// the injection switch is off (RK-22).
func (r Report257) writeBecome(p func(string, ...any), when string) {
	if len(r.BecomeJobs) == 0 {
		return
	}
	p("  !! These jobs name a become password (%d). Until 2.5.7 their runs started without it while secret", len(r.BecomeJobs))
	p("     delivery was off; from 2.5.7 they are refused%s, until it is turned on or the job names none:", when)
	for _, j := range r.BecomeJobs {
		p("       %s — %s", j.Agency, j.Job)
	}
}

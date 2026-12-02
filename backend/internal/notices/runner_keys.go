package notices

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// Keys by runner (2.5.7 RK3): five conditions an agency's administrators can
// put right, each reconciled from what holds now.

// KindKeyUnrestricted — an agency has SSH keys that any of its runners may be
// handed (runner_restricted = 0: every key from before 2.5.7 until it is first
// assigned). One per agency, with a count, resolved at zero (the review of
// 2026-11-25, item 6: a notice per key would have been an inbox of hundreds on
// the day of the upgrade). A key still shared by several agencies since before
// 2.3.0 is restricted by a global administrator only (RK-4), so those are
// counted in one notice under the built-in agency rather than in an agency's
// that cannot act on them. The administration's own keys are handed to no run
// (2.5.3) and are not counted. Subject: the agency's id, or "shared".
const KindKeyUnrestricted = "key_unrestricted"

// KindKeyUnassignedInUse — a restricted key that no runner that exists is
// assigned, and that is in use: a queued run waits for it (RK-7: no runner can
// claim the run), or the agency's jobs bind it, or a host record or bastion
// logs in with it. A key's assignments are deleted when it moves to another
// agency and when a runner's owner changes, without a line of their own in the
// change log (RK1); this notice is where that shows. One per agency, naming the
// keys. Subject: the agency's id.
const KindKeyUnassignedInUse = "key_unassigned_in_use"

// KindKeyRunnerGone — a key is assigned to a runner that no longer exists
// (reaped, deregistered, re-enrolled under a new id). The row is kept on
// purpose (RK-1: the record outlives the runner, and the key stays closed to
// the new one), so the agency decides: assign the runner that took its place,
// or remove the old assignment. One per agency. Subject: the agency's id.
const KindKeyRunnerGone = "key_runner_gone"

// KindRunnerStorageOnDisk — an agent writes delivered keys and secret files to
// disk, or has not said where (RK-10: the claim reads that as disk). Only an
// agent at the current protocol: an older one is refused on every poll and is
// handed nothing, and its fix is the upgrade, not its storage. Under its owner,
// one per runner. Subject: the runner's id.
const KindRunnerStorageOnDisk = "runner_storage_on_disk"

// KindRunnerLocalKeys — an agent keeps SSH keys of its own (its key-map,
// key-dir or environment): unsealed, in no store, never revoked by Cronomicon
// (RK-11). Named with the stored keys of its agency each matches by
// fingerprint, and whether "Allow keys kept on this runner" is off. Under its
// owner, one per runner. Subject: the runner's id.
const KindRunnerLocalKeys = "runner_local_keys"

// listOf is "a, b, c" for the first ten and how many more.
func listOf(names []string) string {
	if len(names) <= 10 {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:10], ", ") + fmt.Sprintf(", and %d more", len(names)-10)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return fmt.Sprintf(many, n)
}

func checkKeyUnrestricted(ctx context.Context, database *sql.DB) error {
	rows, err := database.QueryContext(ctx, `
		SELECT c.owner_agency, COALESCE(a.name, c.owner_agency), c.label,
		       (SELECT COUNT(DISTINCT m.agency_id) FROM ssh_credential_agencies m WHERE m.credential_id = c.id) > 1
		  FROM ssh_credentials c JOIN agencies a ON a.id = c.owner_agency
		 WHERE c.runner_restricted = 0 AND c.owner_agency <> ?
		 ORDER BY c.owner_agency, c.label`, agencyid.Global)
	if err != nil {
		return err
	}
	type agencyKeys struct {
		name   string
		labels []string
	}
	byAgency := map[string]*agencyKeys{}
	var order []string
	var shared []string
	for rows.Next() {
		var agency, name, label string
		var isShared bool
		if err := rows.Scan(&agency, &name, &label, &isShared); err != nil {
			rows.Close()
			return err
		}
		if isShared {
			shared = append(shared, name+": "+label)
			continue
		}
		if byAgency[agency] == nil {
			byAgency[agency] = &agencyKeys{name: name}
			order = append(order, agency)
		}
		byAgency[agency].labels = append(byAgency[agency].labels, label)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	var found []Finding
	for _, agency := range order {
		k := byAgency[agency]
		n := len(k.labels)
		found = append(found, Finding{
			AgencyID: agency,
			Subject:  agency,
			Detail: plural(n, "One SSH key in "+k.name+" can", "%d SSH keys in "+k.name+" can") +
				" be handed to any of its runners: " + listOf(k.labels) + ". Assign each to the runners that need it " +
				"(Env Vars → SSH Keys): from then on it reaches those runners only. Assigning is one way; a key " +
				"is never made unrestricted again.",
		})
	}
	if len(shared) > 0 {
		found = append(found, Finding{
			AgencyID: agencyid.Global,
			Subject:  "shared",
			Detail: plural(len(shared), "One SSH key is", "%d SSH keys are") +
				" shared by several agencies since before 2.3.0 and can be handed to any runner of any of them: " +
				listOf(shared) + ". Restricting such a key takes it from every agency that shares it, so only a global " +
				"administrator assigns its runners.",
		})
	}
	return Reconcile(ctx, database, KindKeyUnrestricted, found)
}

func checkKeyUnassignedInUse(ctx context.Context, database *sql.DB) error {
	// Why each key is in use: queued runs that wait for it (the claim's own
	// resolution, execspec.RunNamesUnheldKeySQL), the agency's jobs that bind
	// its label (by uid, or by source and name for a binding from before the
	// uid), and the host records and bastions that log in with it. A script's
	// binding is not counted here: scripts are their repository's, and a run of
	// a job on the script shows as a waiting run.
	rows, err := database.QueryContext(ctx, `
		WITH unheld AS (
		  SELECT c.id, c.label, c.owner_agency FROM ssh_credentials c
		   WHERE c.runner_restricted = 1 AND c.owner_agency <> ?
		     AND NOT EXISTS (SELECT 1 FROM runner_keys rk JOIN runners hr ON hr.id = rk.runner_id WHERE rk.credential_id = c.id)
		)
		SELECT u.owner_agency, COALESCE(a.name, u.owner_agency), u.label,
		       (SELECT COUNT(*) FROM runs r JOIN ssh_credentials wc ON wc.id = u.id
		         WHERE r.status = 'queued' AND `+execspec.RunNamesUnheldKeySQL("wc", "r")+`),
		       EXISTS (SELECT 1 FROM reference_bindings b JOIN jobs j ON b.owner_kind = 'job'
		                      AND (b.owner_uid = j.uid
		                           OR (COALESCE(b.owner_uid, '') = '' AND b.owner_source = j.source AND b.owner_name = j.name))
		                WHERE b.ref_kind = 'key' AND b.ref_name = u.label
		                  AND j.owner_agency = u.owner_agency AND j.deleted_at IS NULL),
		       EXISTS (SELECT 1 FROM ssh_hosts h WHERE h.auth_credential_id = u.id)
		    OR EXISTS (SELECT 1 FROM bastions bs WHERE bs.auth_credential_id = u.id)
		  FROM unheld u JOIN agencies a ON a.id = u.owner_agency
		 ORDER BY u.owner_agency, u.label`, agencyid.Global)
	if err != nil {
		return err
	}
	type agencyKeys struct {
		name  string
		lines []string
	}
	byAgency := map[string]*agencyKeys{}
	var order []string
	for rows.Next() {
		var agency, name, label string
		var waiting int
		var bound, record bool
		if err := rows.Scan(&agency, &name, &label, &waiting, &bound, &record); err != nil {
			rows.Close()
			return err
		}
		var why []string
		if waiting > 0 {
			why = append(why, plural(waiting, "a run waits for it", "%d runs wait for it"))
		}
		if bound {
			why = append(why, "jobs bind it")
		}
		if record {
			why = append(why, "a host record logs in with it")
		}
		if len(why) == 0 {
			continue // restricted, held by nobody, and not in use: nothing waits on it
		}
		if byAgency[agency] == nil {
			byAgency[agency] = &agencyKeys{name: name}
			order = append(order, agency)
		}
		byAgency[agency].lines = append(byAgency[agency].lines, label+" ("+strings.Join(why, "; ")+")")
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	var found []Finding
	for _, agency := range order {
		k := byAgency[agency]
		found = append(found, Finding{
			AgencyID: agency,
			Subject:  agency,
			Detail: plural(len(k.lines), "One of "+k.name+"'s SSH keys is", "%d of "+k.name+"'s SSH keys are") +
				" assigned to no runner and in use: " + listOf(k.lines) + ". A restricted key reaches only the runners " +
				"it is assigned to, so no runner takes these runs. Assign each key to the runners that need it (Env Vars → " +
				"SSH Keys). A key's assignments are removed when it moves to another agency and when a runner changes " +
				"owner.",
		})
	}
	return Reconcile(ctx, database, KindKeyUnassignedInUse, found)
}

func checkKeyRunnerGone(ctx context.Context, database *sql.DB) error {
	rows, err := database.QueryContext(ctx, `
		SELECT c.owner_agency, COALESCE(a.name, c.owner_agency), c.label, COALESCE(NULLIF(rk.runner_name, ''), rk.runner_id)
		  FROM runner_keys rk JOIN ssh_credentials c ON c.id = rk.credential_id
		  JOIN agencies a ON a.id = c.owner_agency
		 WHERE NOT EXISTS (SELECT 1 FROM runners rn WHERE rn.id = rk.runner_id)
		 ORDER BY c.owner_agency, c.label, rk.runner_name`)
	if err != nil {
		return err
	}
	type agencyKeys struct {
		name  string
		lines []string
	}
	byAgency := map[string]*agencyKeys{}
	var order []string
	for rows.Next() {
		var agency, name, label, runner string
		if err := rows.Scan(&agency, &name, &label, &runner); err != nil {
			rows.Close()
			return err
		}
		if byAgency[agency] == nil {
			byAgency[agency] = &agencyKeys{name: name}
			order = append(order, agency)
		}
		byAgency[agency].lines = append(byAgency[agency].lines, label+" → "+runner)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	var found []Finding
	for _, agency := range order {
		k := byAgency[agency]
		found = append(found, Finding{
			AgencyID: agency,
			Subject:  agency,
			Detail: plural(len(k.lines), "An SSH key of "+k.name+" is", "SSH keys of "+k.name+" are") +
				" assigned to a runner that no longer exists: " + listOf(k.lines) + ". The assignment is kept, so the key " +
				"does not reach whichever runner took its place: assign that runner, and remove the old assignment " +
				"(Env Vars → SSH Keys).",
		})
	}
	return Reconcile(ctx, database, KindKeyRunnerGone, found)
}

func checkRunnerStorageOnDisk(ctx context.Context, database *sql.DB) error {
	rows, err := database.QueryContext(ctx, `
		SELECT rn.id, rn.name, rn.owner_agency, rn.secret_storage IS NULL,
		       COALESCE((SELECT value FROM settings WHERE key = ?), '') = 'true'
		    OR EXISTS (SELECT 1 FROM agencies a WHERE a.id = rn.owner_agency AND a.refuse_disk_storage = 1)
		  FROM runners rn
		 WHERE rn.kind <> 'server' AND COALESCE(rn.secret_storage, '') <> 'memory'
		   AND COALESCE(rn.owner_agency, '') <> '' AND rn.protocol_version >= ?
		 ORDER BY rn.id`, execspec.RefuseDiskStorageKey, runnerproto.MinProtocolVersion)
	if err != nil {
		return err
	}
	var found []Finding
	for rows.Next() {
		var id, name, owner string
		var unreported, refused bool
		if err := rows.Scan(&id, &name, &owner, &unreported, &refused); err != nil {
			rows.Close()
			return err
		}
		what := "Runner " + name + " writes the SSH keys and secret files it is delivered to disk, not to memory-backed storage"
		if unreported {
			what = "Runner " + name + " has not said where it writes the SSH keys and secret files it is delivered, so it is counted as writing them to disk"
		}
		then := ": they are removed when each run ends, but they are on disk while it runs. Give the agent a writable " +
			"tmpfs at /dev/shm (the installed unit does), or turn on \"Refuse runners without memory-backed storage\" for the agency."
		if refused {
			then = ". Its agency refuses such runners, so it is handed no run that delivers a key or a secret file. Give the " +
				"agent a writable tmpfs at /dev/shm (the installed unit does); it reports again within ten minutes."
		}
		found = append(found, Finding{AgencyID: owner, Subject: id, Detail: what + then})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	return Reconcile(ctx, database, KindRunnerStorageOnDisk, found)
}

func checkRunnerLocalKeys(ctx context.Context, database *sql.DB) error {
	type runner struct {
		id, name, owner string
		off             bool
		keys            []struct{ Name, Source, Fingerprint string }
	}
	rows, err := database.QueryContext(ctx, `
		SELECT id, name, owner_agency, COALESCE(json_extract(toolchains, '$.localKeys'), '[]'),
		       COALESCE(json_extract(managed_settings, '$.localKeys'), 1) = 0
		  FROM runners
		 WHERE kind <> 'server' AND COALESCE(owner_agency, '') <> ''
		   AND json_valid(toolchains) AND json_array_length(COALESCE(json_extract(toolchains, '$.localKeys'), '[]')) > 0
		 ORDER BY id`)
	if err != nil {
		return err
	}
	var runners []runner
	for rows.Next() {
		var rn runner
		var raw string
		if err := rows.Scan(&rn.id, &rn.name, &rn.owner, &raw, &rn.off); err != nil {
			rows.Close()
			return err
		}
		_ = json.Unmarshal([]byte(raw), &rn.keys)
		if len(rn.keys) > 0 {
			runners = append(runners, rn)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	var found []Finding
	for _, rn := range runners {
		// The stored keys of the runner's agency with the same public half.
		matches := map[string][]string{}
		mrows, err := database.QueryContext(ctx,
			`SELECT fingerprint, label FROM ssh_credentials WHERE owner_agency = ? AND COALESCE(fingerprint, '') <> ''`, rn.owner)
		if err != nil {
			return err
		}
		for mrows.Next() {
			var fp, label string
			if err := mrows.Scan(&fp, &label); err != nil {
				mrows.Close()
				return err
			}
			matches[fp] = append(matches[fp], label)
		}
		mrows.Close()

		var lines []string
		for _, k := range rn.keys {
			line := k.Name + " (" + k.Source
			if m := matches[k.Fingerprint]; len(m) > 0 {
				sort.Strings(m)
				line += ", the stored key " + strings.Join(m, ", ")
			}
			lines = append(lines, line+")")
		}
		detail := plural(len(lines), "Runner "+rn.name+" keeps an SSH key of its own", "Runner "+rn.name+" keeps %d SSH keys of its own") +
			": " + listOf(lines) + ". Cronomicon does not seal, record or revoke a key kept on a runner. Store it as an SSH " +
			"key of the agency and assign it to this runner, then remove it from the host; until then, \"Allow keys kept " +
			"on this runner\" in the runner's settings can switch them off."
		if rn.off {
			detail = plural(len(lines), "Runner "+rn.name+" still has an SSH key of its own on its host", "Runner "+rn.name+" still has %d SSH keys of its own on its host") +
				": " + listOf(lines) + ". \"Allow keys kept on this runner\" is off, so no run uses them; remove them from the host."
		}
		found = append(found, Finding{AgencyID: rn.owner, Subject: rn.id, Detail: detail})
	}
	return Reconcile(ctx, database, KindRunnerLocalKeys, found)
}

// KindRunnerVaultFileIgnored — an agent is still configured with a runner-local
// Ansible Vault password file (2.5.7 RK-21). The agent ignores it and says so at
// every start; the file is unused and still on the host's disk, unsealed, to be
// deleted. Under its owner, one per runner. Subject: the runner's id.
const KindRunnerVaultFileIgnored = "runner_vault_file_ignored"

func checkRunnerVaultFileIgnored(ctx context.Context, database *sql.DB) error {
	rows, err := database.QueryContext(ctx, `
		SELECT id, name, owner_agency FROM runners
		 WHERE kind <> 'server' AND COALESCE(owner_agency, '') <> '' AND json_valid(toolchains)
		   AND json_extract(toolchains, '$.legacyVaultFile') = 1
		 ORDER BY id`)
	if err != nil {
		return err
	}
	var found []Finding
	for rows.Next() {
		var id, name, owner string
		if err := rows.Scan(&id, &name, &owner); err != nil {
			rows.Close()
			return err
		}
		found = append(found, Finding{AgencyID: owner, Subject: id, Detail: "Runner " + name + " is still configured with an " +
			"Ansible Vault password file of its own (-vault-password-file, CRONOMICON_RUNNER_VAULT_PASSWORD_FILE or " +
			"vaultPasswordFile). Since 2.5.7 it is ignored: a job names the Cronomicon secret that holds its Vault " +
			"password, delivered for each run. The file is unused and still on the runner's disk: remove the setting " +
			"and delete the file."})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	return Reconcile(ctx, database, KindRunnerVaultFileIgnored, found)
}

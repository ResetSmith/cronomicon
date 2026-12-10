package settings

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/notices"
	"github.com/ResetSmith/cronomicon/internal/sshsetup"
)

// What a finished setup run found (2.5.8 SC-19 to SC-21), read from its log
// (sshsetup.ParseResults) and kept per host and key, the latest per host
// counting: the readiness table, the notice retired_key_present and Retire's
// precondition read it.

// RetiredKeyIn is a key a Retire run removed.
type RetiredKeyIn struct {
	Fingerprint     string
	PublicKey       string
	CredentialID    string
	CredentialLabel string
}

// RecordSetupFindings writes a setup run's per-host findings for its scope.
// A Retire run that succeeded adds the keys it removed to the scope's retired
// keys, which every later setup run re-checks.
func RecordSetupFindings(ctx context.Context, database *sql.DB, scopeID, runID, action string, succeeded bool,
	results map[string]sshsetup.Findings, retired []RetiredKeyIn, actor string) error {
	bg, _, err := ScopeBreakGlass(ctx, database, scopeID)
	if err != nil {
		return err
	}
	scopeRetired, err := ScopeRetiredKeys(ctx, database, scopeID)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	put := func(host, kind, subject, state, detail string) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO scope_host_readings (scope_id, host, kind, subject, state, detail, run_id, at)
			VALUES (?, ?, ?, ?, ?, NULLIF(?, ''), ?, ?)
			ON CONFLICT (scope_id, host, kind, subject) DO UPDATE SET state = excluded.state, detail = excluded.detail,
			       run_id = excluded.run_id, at = excluded.at`, scopeID, host, kind, subject, state, detail, runID, now)
		return err
	}
	hosts := make([]string, 0, len(results))
	for h := range results {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	for _, host := range hosts {
		f := results[host]
		if f.Error != "" {
			continue // the host's setup did not finish: no reading from it counts
		}
		// A run that reports for the host replaces an earlier run's "ended
		// before it reported" note, whatever its action (Retire included).
		if _, err := tx.ExecContext(ctx, `DELETE FROM scope_host_readings WHERE scope_id = ? AND host = ? AND kind = 'note' AND subject = ?`,
			scopeID, host, NoteSetupUnreported); err != nil {
			return err
		}
		fips := "off"
		if f.FIPS {
			fips = "on"
		}
		if err := put(host, "fips", "", fips, ""); err != nil {
			return err
		}
		// The break-glass key is present when it is in every login's files.
		if f.BreakGlass != nil && bg != nil && f.BreakGlass.Fingerprint == bg.Fingerprint {
			state, absent := "present", []string{}
			for login, st := range f.BreakGlass.Logins {
				if st != "present" {
					state = "absent"
					absent = append(absent, login+" ("+st+")")
				}
			}
			sort.Strings(absent)
			if len(f.BreakGlass.Logins) == 0 {
				state = "absent"
			}
			if err := put(host, "break_glass", bg.Fingerprint, state, strings.Join(absent, ", ")); err != nil {
				return err
			}
		}
		// The helper's notes (SC5g; the review of SC5e, finding 6), replaced by
		// every run that set the host up. A Retire run edits keys files only:
		// it replaces the refusals (what it would not edit) and leaves the rest.
		del := `DELETE FROM scope_host_readings WHERE scope_id = ? AND host = ? AND kind = 'note'`
		if action == sshsetup.ActionRetire {
			del += ` AND subject LIKE '` + NoteRefusedPrefix + `%'`
		}
		if _, err := tx.ExecContext(ctx, del, scopeID, host); err != nil {
			return err
		}
		for _, n := range setupNotes(f) {
			if action == sshsetup.ActionRetire && !strings.HasPrefix(n.Subject, NoteRefusedPrefix) {
				continue
			}
			if err := put(host, "note", n.Subject, n.State, n.Detail); err != nil {
				return err
			}
		}
		// Retire's read-back per key: present anywhere outranks not
		// confirmed, which outranks gone.
		if action == sshsetup.ActionRetire {
			per := map[string]string{}
			for _, r := range f.Retire {
				for fp, st := range r.Keys {
					if rank(st) > rank(per[fp]) {
						per[fp] = st
					}
				}
			}
			for fp, st := range per {
				if err := put(host, "retire", fp, st, ""); err != nil {
					return err
				}
			}
		}
		// The scope's retired keys, re-checked: back, or not.
		for _, k := range scopeRetired {
			state, detail := "absent", ""
			if logins := f.RetiredPresent[k.Fingerprint]; len(logins) > 0 {
				state, detail = "present_again", "in the files of "+strings.Join(logins, ", ")
			} else if logins := f.RetiredUnread[k.Fingerprint]; len(logins) > 0 {
				// A file the helper would not read may hold it: not "absent".
				state, detail = "not_confirmed", "a keys file of "+strings.Join(logins, ", ")+" was not read"
			}
			if err := put(host, "retired_key", k.Fingerprint, state, detail); err != nil {
				return err
			}
		}
	}
	if action == sshsetup.ActionRetire && succeeded {
		for _, k := range retired {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO scope_retired_keys (scope_id, fingerprint, public_key, credential_id, credential_label, retired_by, retired_at, run_id)
				VALUES (?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?, ?)
				ON CONFLICT (scope_id, fingerprint) DO UPDATE SET retired_by = excluded.retired_by, retired_at = excluded.retired_at, run_id = excluded.run_id`,
				scopeID, k.Fingerprint, k.PublicKey, k.CredentialID, k.CredentialLabel, actor, now, runID); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// SetupNote is one of a setup run's notes on a host, kept as a reading of
// kind 'note' (migration 1860).
type SetupNote struct {
	Subject string `json:"subject"`
	State   string `json:"state"`
	Detail  string `json:"detail,omitempty"`
}

// Note subjects. NoteRevokedKeysBinary matters most: the host's RevokedKeys
// is a binary KRL the setup leaves alone, so the agency's revocations do not
// apply there (the notice revoked_keys_not_applied).
const (
	NoteRevokedKeysBinary  = "revoked_keys_binary"
	NoteCAOrderBroken      = "ca_order_broken"
	NoteFIPSEd25519Skipped = "fips_ed25519_skipped"
	NoteSSHDOptionsSet     = "sshd_options_set"
	NotePrincipalsPrefix   = "principals:"
	// NoteCALines: the agency's CA lines a run left in the host's CA file, by
	// fingerprint (detail, comma-separated). A wiped CA named here is still
	// trusted by the host: the scope's panel offers "Remove retired CAs from
	// the hosts" (2.5.8 SC7e). Absent: no run of this release wrote the file.
	NoteCALines = "ca_lines"
	// NoteRefusedPrefix + a login: what the helper would not read or edit
	// for it, each with its path (the review of SC5g, finding 4).
	NoteRefusedPrefix = "refused:"
	// NoteSetupUnreported: a setup run was given the host and ended before it
	// reported for it (a Stop, its runner lost or deregistered, a drain that
	// timed out: the review of 2.5.8, item 11), so the host's files may have
	// been changed and its readings are not known to be current. Replaced
	// when a later setup run reports for the host; detail names the run.
	NoteSetupUnreported = "setup_unreported"
)

// RecordSetupRunUnreported notes on each host a setup run was given and did
// not report for that its readings may be out of date (NoteSetupUnreported).
func RecordSetupRunUnreported(ctx context.Context, database *sql.DB, scopeID, runID string, hosts []string) error {
	if len(hosts) == 0 {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, h := range hosts {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO scope_host_readings (scope_id, host, kind, subject, state, detail, run_id, at)
			VALUES (?, ?, 'note', ?, 'present', ?, ?, ?)
			ON CONFLICT (scope_id, host, kind, subject) DO UPDATE SET state = excluded.state, detail = excluded.detail,
			       run_id = excluded.run_id, at = excluded.at`,
			scopeID, h, NoteSetupUnreported, "run "+runID, runID, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// setupNotes is what the helper noted on a host, as readings.
func setupNotes(f sshsetup.Findings) []SetupNote {
	var out []SetupNote
	if f.RevokedKeysBinary != "" {
		detail := f.RevokedKeysBinary
		if len(f.RevokedKeysMissing) > 0 {
			detail += ", which does not revoke " + strings.Join(f.RevokedKeysMissing, ", ")
		} else {
			detail += ", which could not be asked what it revokes"
		}
		out = append(out, SetupNote{NoteRevokedKeysBinary, "present", detail})
	}
	if f.CAFile != "" {
		out = append(out, SetupNote{NoteCALines, "written", strings.Join(f.CAWritten, ",")})
	}
	if len(f.OrderBroken) > 0 {
		out = append(out, SetupNote{NoteCAOrderBroken, "present", strings.Join(f.OrderBroken, ", ")})
	}
	if len(f.FIPSEd25519Skipped) > 0 {
		out = append(out, SetupNote{NoteFIPSEd25519Skipped, "present", strings.Join(f.FIPSEd25519Skipped, ", ")})
	}
	if len(f.OptionsSet) > 0 {
		out = append(out, SetupNote{NoteSSHDOptionsSet, "set", strings.Join(f.OptionsSet, ", ")})
	}
	refusedLogins := make([]string, 0, len(f.Refused))
	for l := range f.Refused {
		refusedLogins = append(refusedLogins, l)
	}
	sort.Strings(refusedLogins)
	for _, l := range refusedLogins {
		seen, parts := map[string]bool{}, []string{}
		for _, r := range f.Refused[l] {
			if !seen[r] {
				seen[r] = true
				parts = append(parts, r)
			}
		}
		out = append(out, SetupNote{NoteRefusedPrefix + l, "refused", strings.Join(parts, "; ")})
	}
	logins := make([]string, 0, len(f.Principals))
	for l := range f.Principals {
		logins = append(logins, l)
	}
	sort.Strings(logins)
	for _, l := range logins {
		// "added", "present", "no_such_user", "unsafe_path", or a code and
		// its sentence ("shared_file: … not set").
		v := f.Principals[l]
		state, detail := v, ""
		if code, _, ok := strings.Cut(v, ":"); ok && !strings.Contains(code, " ") {
			state, detail = code, v
		} else if strings.Contains(v, " ") {
			state, detail = "not_set", v
		}
		out = append(out, SetupNote{NotePrincipalsPrefix + l, state, detail})
	}
	return out
}

func rank(state string) int {
	switch state {
	case "present":
		return 3
	case "not_confirmed":
		return 2
	case "gone":
		return 1
	}
	return 0
}

// KeyUsedByAnotherScope reports whether anything else still uses the key:
// a job of another scope of the agency, or any job of the key's owner or an
// agency it is still shared with from before 2.3.0 (the review of 2.5.8, item
// 5) (its connect-as key or a key binding, by label; a label another agency
// also gives its own key keeps this one, the safe side), or a host record or bastion that names it (by id, as
// sshkeys.Usage reads a key's use). Retire does not revoke such a key (SC-20,
// RK-14), and the scope's page says so. A host record of the retiring scope
// itself does not count; one written by hand (no scope) does, since any
// scope of its agency may resolve it.
func KeyUsedByAnotherScope(ctx context.Context, q rowQuerier, owner, scope, scopeID, credentialID, label string) (bool, error) {
	var n int
	// A job's own key (connect-as), a binding of the job by its uid or, from
	// before the uid, by its source and name, and a binding of its script
	// (the review of SC5: the name and script arms were missing); a host
	// record or bastion naming the key (the review of SC5e, finding 5).
	err := q.QueryRowContext(ctx, `
		SELECT (SELECT COUNT(*) FROM jobs j
		         WHERE (j.owner_agency = ?1
		                OR j.owner_agency IN (SELECT agency_id FROM ssh_credential_agencies WHERE credential_id = ?5)
		                OR j.owner_agency = (SELECT owner_agency FROM ssh_credentials WHERE id = ?5))
		           AND NOT (j.owner_agency = ?1 AND COALESCE(j.scope, '') = ?2) AND j.deleted_at IS NULL
		           AND (j.ssh_credential = ?3
		                OR EXISTS (SELECT 1 FROM reference_bindings b WHERE b.ref_kind = 'key' AND b.ref_name = ?4
		                            AND ((b.owner_kind = 'job' AND b.owner_uid = j.uid)
		                              OR (b.owner_kind = 'job' AND COALESCE(b.owner_uid, '') = '' AND b.owner_source = j.source AND b.owner_name = j.name)
		                              OR (b.owner_kind = 'script' AND COALESCE(j.script_uid, '') <> '' AND b.owner_uid = j.script_uid)))))
		     + (SELECT COUNT(*) FROM ssh_hosts h WHERE h.auth_credential_id = ?5 AND (h.scope_id IS NULL OR h.scope_id <> ?6))
		     + (SELECT COUNT(*) FROM bastions ba WHERE ba.auth_credential_id = ?5)`,
		owner, scope, label, label, credentialID, scopeID).Scan(&n)
	return n > 0, err
}

// KindRetiredKeyPresent — a static key a scope retired is back on a host, as
// a later setup run read it (2.5.8 SC-19: "retired key present again"). It
// does not count against ready: certificates still work; the key is a way in
// again. One per scope (subject: the scope's id), filed under its agency;
// resolved when a later run reads the line gone, or the scope switches back
// to keys.
const KindRetiredKeyPresent = "retired_key_present"

// CheckRetiredKeysPresent reconciles retired_key_present.
func CheckRetiredKeysPresent(ctx context.Context, database *sql.DB) error {
	rows, err := database.QueryContext(ctx, `
		SELECT sc.id, sc.name, sc.owner_agency, r.host, COALESCE(k.credential_label, r.subject)
		  FROM scope_host_readings r
		  JOIN scopes sc ON sc.id = r.scope_id
		  JOIN scope_retired_keys k ON k.scope_id = r.scope_id AND k.fingerprint = r.subject
		 WHERE r.kind = 'retired_key' AND r.state = 'present_again'
		 ORDER BY sc.id, r.host`)
	if err != nil {
		return err
	}
	type scopeHits struct {
		name, owner string
		hits        []string
	}
	by := map[string]*scopeHits{}
	var order []string
	type hit struct{ id, name, owner, host, key string }
	var all []hit
	for rows.Next() {
		var h hit
		if err := rows.Scan(&h.id, &h.name, &h.owner, &h.host, &h.key); err != nil {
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
	listed := scopeListsHost(ctx, database)
	for _, h := range all {
		ok, err := listed(h.owner, h.name, h.host)
		if err != nil {
			return err
		}
		if !ok {
			continue // a host that left the scope (the review of SC5g, finding 2)
		}
		if by[h.id] == nil {
			by[h.id] = &scopeHits{name: h.name, owner: h.owner}
			order = append(order, h.id)
		}
		by[h.id].hits = append(by[h.id].hits, h.key+" on "+h.host)
	}
	var found []notices.Finding
	for _, id := range order {
		s := by[id]
		found = append(found, notices.Finding{
			AgencyID: s.owner,
			Subject:  id,
			Detail: fmt.Sprintf("A static key the scope %s retired is back: %s. Certificates still work, and the key is a way in "+
				"again: find what put it back (configuration management, an image), then run Retire the static key again.",
				s.name, strings.Join(s.hits, "; ")),
		})
	}
	return notices.Reconcile(ctx, database, KindRetiredKeyPresent, found)
}

// KindRevokedKeysNotApplied — a host of a scope keeps its RevokedKeys as a
// binary KRL, which the setup leaves alone (text lines would make it
// unreadable, and sshd would then refuse every key login), so the agency's
// revoked keys are not in it and sshd there does not refuse them (2.5.8
// SC5g; the review of SC5e, finding 6). One per scope (subject: the scope's
// id), filed under its agency, counting only hosts the scope still lists;
// resolved when a later setup run finds the KRL revokes every one of the
// agency's revoked keys (ssh-keygen -Q) or reads the file as text, or the
// host leaves the scope, or the scope goes.
const KindRevokedKeysNotApplied = "revoked_keys_not_applied"

// CheckRevokedKeysNotApplied reconciles revoked_keys_not_applied.
func CheckRevokedKeysNotApplied(ctx context.Context, database *sql.DB) error {
	rows, err := database.QueryContext(ctx, `
		SELECT sc.id, sc.name, sc.owner_agency, r.host, COALESCE(r.detail, '')
		  FROM scope_host_readings r
		  JOIN scopes sc ON sc.id = r.scope_id
		 WHERE r.kind = 'note' AND r.subject = ?
		 ORDER BY sc.id, r.host`, NoteRevokedKeysBinary)
	if err != nil {
		return err
	}
	type scopeHits struct {
		name, owner string
		hits        []string
	}
	by := map[string]*scopeHits{}
	var order []string
	type hit struct{ id, name, owner, host, path string }
	var all []hit
	for rows.Next() {
		var h hit
		if err := rows.Scan(&h.id, &h.name, &h.owner, &h.host, &h.path); err != nil {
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
	listed := scopeListsHost(ctx, database)
	for _, h := range all {
		ok, err := listed(h.owner, h.name, h.host)
		if err != nil {
			return err
		}
		if !ok {
			continue // a host that left the scope (the review of SC5g, finding 2)
		}
		if by[h.id] == nil {
			by[h.id] = &scopeHits{name: h.name, owner: h.owner}
			order = append(order, h.id)
		}
		by[h.id].hits = append(by[h.id].hits, h.host+" ("+h.path+")")
	}
	var found []notices.Finding
	for _, id := range order {
		s := by[id]
		found = append(found, notices.Finding{
			AgencyID: s.owner,
			Subject:  id,
			Detail: fmt.Sprintf("On hosts of the scope %s, sshd's revoked-keys file is a binary KRL, which the setup leaves alone: %s. "+
				"The agency's revoked keys it does not revoke are not refused by sshd there. Add them to the KRL with "+
				"ssh-keygen -k -u -f <the KRL> <the agency's revoked keys file, from its SSH certificates page>, or replace the KRL "+
				"with a text file, then run Prepare hosts again: the setup asks the KRL (ssh-keygen -Q) and the notice clears.",
				s.name, strings.Join(s.hits, "; ")),
		})
	}
	return notices.Reconcile(ctx, database, KindRevokedKeysNotApplied, found)
}

// scopeListsHost answers whether a scope (by its agency and name) still lists
// a host, reading each scope's hosts once: a reading of a host that left the
// scope keeps no notice open (the review of SC5g, finding 2).
func scopeListsHost(ctx context.Context, database *sql.DB) func(owner, scope, host string) (bool, error) {
	cache := map[string]map[string]bool{}
	return func(owner, scope, host string) (bool, error) {
		key := owner + "\x00" + scope
		hosts, ok := cache[key]
		if !ok {
			list, err := execspec.ScopeHosts(ctx, database, owner, scope)
			if err != nil {
				return false, err
			}
			hosts = map[string]bool{}
			for _, h := range list {
				hosts[h] = true
			}
			cache[key] = hosts
		}
		return hosts[host], nil
	}
}

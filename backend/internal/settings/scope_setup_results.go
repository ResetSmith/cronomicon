package settings

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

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
		// every run that set the host up. A Retire run edits keys files only
		// and leaves them.
		if action != sshsetup.ActionRetire {
			if _, err := tx.ExecContext(ctx, `DELETE FROM scope_host_readings WHERE scope_id = ? AND host = ? AND kind = 'note'`, scopeID, host); err != nil {
				return err
			}
			for _, n := range setupNotes(f) {
				if err := put(host, "note", n.Subject, n.State, n.Detail); err != nil {
					return err
				}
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
)

// setupNotes is what the helper noted on a host, as readings.
func setupNotes(f sshsetup.Findings) []SetupNote {
	var out []SetupNote
	if f.RevokedKeysBinary != "" {
		out = append(out, SetupNote{NoteRevokedKeysBinary, "present", f.RevokedKeysBinary})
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
// a job of another scope of the agency (its connect-as key or a key binding,
// by label), or a host record or bastion that names it (by id, as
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
		         WHERE j.owner_agency = ? AND COALESCE(j.scope, '') <> ? AND j.deleted_at IS NULL
		           AND (j.ssh_credential = ?
		                OR EXISTS (SELECT 1 FROM reference_bindings b WHERE b.ref_kind = 'key' AND b.ref_name = ?
		                            AND ((b.owner_kind = 'job' AND b.owner_uid = j.uid)
		                              OR (b.owner_kind = 'job' AND COALESCE(b.owner_uid, '') = '' AND b.owner_source = j.source AND b.owner_name = j.name)
		                              OR (b.owner_kind = 'script' AND COALESCE(j.script_uid, '') <> '' AND b.owner_uid = j.script_uid)))))
		     + (SELECT COUNT(*) FROM ssh_hosts h WHERE h.auth_credential_id = ? AND (h.scope_id IS NULL OR h.scope_id <> ?))
		     + (SELECT COUNT(*) FROM bastions ba WHERE ba.auth_credential_id = ?)`,
		owner, scope, label, label, credentialID, scopeID, credentialID).Scan(&n)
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
	for rows.Next() {
		var id, name, owner, host, key string
		if err := rows.Scan(&id, &name, &owner, &host, &key); err != nil {
			rows.Close()
			return err
		}
		if by[id] == nil {
			by[id] = &scopeHits{name: name, owner: owner}
			order = append(order, id)
		}
		by[id].hits = append(by[id].hits, key+" on "+host)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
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
// id), filed under its agency; resolved when a later setup run reads the file
// as text, or the scope goes.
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
	for rows.Next() {
		var id, name, owner, host, path string
		if err := rows.Scan(&id, &name, &owner, &host, &path); err != nil {
			rows.Close()
			return err
		}
		if by[id] == nil {
			by[id] = &scopeHits{name: name, owner: owner}
			order = append(order, id)
		}
		by[id].hits = append(by[id].hits, host+" ("+path+")")
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	var found []notices.Finding
	for _, id := range order {
		s := by[id]
		found = append(found, notices.Finding{
			AgencyID: s.owner,
			Subject:  id,
			Detail: fmt.Sprintf("On hosts of the scope %s, sshd's revoked-keys file is a binary KRL, which the setup leaves alone: %s. "+
				"The agency's revoked certificates' keys are not in it, so sshd there does not refuse them. Add them with "+
				"ssh-keygen -k -u (the agency's revoked keys file, on its SSH certificates page), or replace the KRL with a text file, "+
				"then run Prepare hosts again.", s.name, strings.Join(s.hits, "; ")),
		})
	}
	return notices.Reconcile(ctx, database, KindRevokedKeysNotApplied, found)
}

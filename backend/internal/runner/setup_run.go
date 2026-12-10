package runner

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/ResetSmith/cronomicon/internal/auth"

	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/runnerproto"
	"github.com/ResetSmith/cronomicon/internal/runref"
	"github.com/ResetSmith/cronomicon/internal/settings"
	"github.com/ResetSmith/cronomicon/internal/sshsetup"
)

// setupRunTimeout bounds a setup run (2.5.8 SC-19), which has no job to say.
const setupRunTimeoutSeconds = int64(time.Hour / time.Second)

// SetupEnvelope is a setup run's own part of runs.override_json (key "setup"):
// what the run was asked, beside the hosts it is limited to ("hosts").
type SetupEnvelope struct {
	// ScopeID is the scope the route judged (the review of 2.5.8, item 12):
	// the run finds its scope by it, so a scope renamed, or deleted and made
	// again under the name, while the run waits is not mistaken for it.
	// Absent on a run written before 2.5.9, which finds it by name.
	ScopeID string `json:"scopeId,omitempty"`
	// Logins are the login users whose files the run edits (the break-glass
	// key, Retire); the run's own login (runs.ssh_user) when empty.
	Logins          []string           `json:"logins,omitempty"`
	PrincipalsFiles bool               `json:"principalsFiles,omitempty"`
	RetireKeys      []SetupRetiredKey  `json:"retireKeys,omitempty"`
	Skipped         []SetupSkippedHost `json:"skipped,omitempty"`
}

// SetupRetiredKey is a static key a Retire run removes.
type SetupRetiredKey struct {
	Line            string `json:"line"`
	Fingerprint     string `json:"fingerprint"`
	CredentialID    string `json:"credentialId,omitempty"`
	CredentialLabel string `json:"credentialLabel,omitempty"`
	// NotRevoked is why the run does not revoke the key when it is gone from
	// every host (the review of 2.5.8, item 5): the person who started the
	// run could not have revoked it (POST …/revoke's gate, canAssignKey), as
	// for a key shared with another agency from before 2.3.0. The line still
	// comes off the scope's hosts. Empty: revoked as SC-20 says.
	NotRevoked string `json:"notRevoked,omitempty"`
}

// SetupSkippedHost is a host Retire leaves alone, and why.
type SetupSkippedHost struct {
	Host   string `json:"host"`
	Reason string `json:"reason"`
}

// SetupEnvelopeOf reads a run's setup envelope from its override_json.
func SetupEnvelopeOf(overrideJSON string) SetupEnvelope {
	var o struct {
		Setup SetupEnvelope `json:"setup"`
	}
	_ = json.Unmarshal([]byte(overrideJSON), &o)
	return o.Setup
}

// setupPlaybookFor renders the setup playbook for a setup run: the agency's
// CA lines as they are now (in the published order), the wiped ones, its
// revoked keys, the scope's break-glass key (and those it replaced), the keys
// a Retire run removes, and the scope's retired keys to re-check (SC-19).
// Public keys only: no CA's private key is ever part of it.
func (s *Service) setupPlaybookFor(ctx context.Context, traceID, action, scope, login, overrideJSON string) (string, error) {
	env := SetupEnvelopeOf(overrideJSON)
	scopeID, _, owner, _, ok := s.setupRunScope(ctx, traceID, scope, env)
	if !ok {
		return "", fmt.Errorf("the run's scope %s is gone, or is not the one the run was started on", scope)
	}
	in := sshsetup.Input{Action: action, Agency: owner, PrincipalsFiles: env.PrincipalsFiles, Logins: env.Logins,
		CALines: []sshsetup.CALine{}, WipedFingerprints: []string{}, RevokedKeys: []string{}, BreakGlassPrevious: []string{},
		RetireKeys: []sshsetup.KeyLine{}, RetiredKeysCheck: []sshsetup.KeyLine{}}
	if len(in.Logins) == 0 && login != "" {
		in.Logins = []string{login}
	}
	trusted, wiped, err := settings.TrustedSSHCAs(ctx, s.db, owner)
	if err != nil {
		return "", err
	}
	for _, c := range trusted {
		in.CALines = append(in.CALines, sshsetup.CALine{Line: c.Line, Fingerprint: c.Fingerprint, Algorithm: c.Algorithm})
	}
	in.WipedFingerprints = append(in.WipedFingerprints, wiped...)
	revoked, err := settings.RevokedSSHKeysFile(ctx, s.db, owner)
	if err != nil {
		return "", err
	}
	for _, l := range strings.Split(revoked, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			in.RevokedKeys = append(in.RevokedKeys, l)
		}
	}
	bg, prev, err := settings.ScopeBreakGlass(ctx, s.db, scopeID)
	if err != nil {
		return "", err
	}
	if bg != nil {
		in.BreakGlass = &sshsetup.KeyLine{Line: bg.PublicKey, Fingerprint: bg.Fingerprint}
	}
	in.BreakGlassPrevious = append(in.BreakGlassPrevious, prev...)
	if action == sshsetup.ActionRetire {
		for _, k := range env.RetireKeys {
			in.RetireKeys = append(in.RetireKeys, sshsetup.KeyLine{Line: k.Line, Fingerprint: k.Fingerprint})
		}
	}
	retired, err := settings.ScopeRetiredKeys(ctx, s.db, scopeID)
	if err != nil {
		return "", err
	}
	for _, k := range retired {
		in.RetiredKeysCheck = append(in.RetiredKeysCheck, sshsetup.KeyLine{Line: k.PublicKey, Fingerprint: k.Fingerprint})
	}
	return sshsetup.Render(in)
}

// setupInventory is a setup run's Ansible inventory: one line per target the
// manifest resolved, by its name, with its address and port. A target whose
// name or address an INI line (or the findings' parser) would read as more
// than it is is left out, never connected to by another address (the review
// of SC5e, finding 11): it reports nothing, so nothing is read from it.
func setupInventory(targets []runnerproto.ManifestTarget) string {
	var b strings.Builder
	b.WriteString("[all]\n")
	for _, t := range targets {
		if t.ResolveErr != "" || strings.TrimSpace(t.Via) != "" || !safeInventoryToken(t.Name, "") {
			continue
		}
		if t.Address != "" && !safeInventoryToken(t.Address, ":") {
			continue
		}
		b.WriteString(t.Name)
		if t.Address != "" {
			b.WriteString(" ansible_host=" + t.Address)
		}
		if t.Port > 0 {
			fmt.Fprintf(&b, " ansible_port=%d", t.Port)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// safeInventoryToken: a host name (letters, digits, '.', '-', '_') or, with
// extra ":", an address, with nothing an INI line reads as more than one
// token or as a range.
func safeInventoryToken(v, extra string) bool {
	if v == "" {
		return false
	}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune(".-_"+extra, c)) {
			return false
		}
	}
	return true
}

// maxSetupLogRead bounds how much of a setup run's log is read for its
// findings.
const maxSetupLogRead = 32 << 20

// afterSetupRun records what a finished setup run found (2.5.8 SC-19 to
// SC-21): its per-host findings, read from its log; for a Retire run that
// succeeded, the keys it retired, each revoked (RK-14) unless a job of
// another scope of the agency still uses it; the notice retired_key_present;
// and, after a run that set hosts up, a certificate connection test per
// granted runner of the scope, which writes the readiness table. Best effort:
// the run's own outcome is already recorded, and a failure here is logged.
func (s *Service) afterSetupRun(ctx context.Context, traceID, status string) {
	s.recordSetupRun(ctx, traceID, status, false)
}

// SetupRunEndedUnreported is afterSetupRun for a setup run that ended other
// than by its agent's final upload (the review of 2.5.8, item 11): a person's
// Stop, its runner lost (runner_lost: the reaper, a restart, a deregister) or
// a drain that timed out. The final upload of such a run is refused by the
// ingest (the run is no longer running), so what its partial uploads put on
// disk is what is read: the hosts that printed a result get their findings,
// as for a run that did not succeed (no Retire revocation, no readiness test
// after), and every other host it was given a NoteSetupUnreported. A run no
// runner took touched no host and is left alone, as is any run that ended
// by its upload. Best effort, as afterSetupRun.
func (s *Service) SetupRunEndedUnreported(ctx context.Context, traceID string) {
	var otherwise bool
	if err := s.db.QueryRowContext(ctx, `
		SELECT setup_action IS NOT NULL AND started_at IS NOT NULL
		       AND (killed_by IS NOT NULL OR queued_reason IN ('runner_lost', 'drain_timeout'))
		  FROM runs WHERE id = ?`, traceID).Scan(&otherwise); err != nil || !otherwise {
		return
	}
	s.recordSetupRun(ctx, traceID, "", true)
}

// setupRunScope is the scope a setup run is of: the one the route recorded
// by id, else (a run from before 2.5.9) its name in the run's agency. ok is
// false when it is gone, renamed away or made again (the review of 2.5.8,
// item 12): its findings are another scope's to take no longer.
func (s *Service) setupRunScope(ctx context.Context, traceID, scopeName string, env SetupEnvelope) (id, name, owner, sshAuth string, ok bool) {
	if env.ScopeID != "" {
		err := s.db.QueryRowContext(ctx, `SELECT id, name, owner_agency, ssh_auth FROM scopes WHERE id = ?`, env.ScopeID).
			Scan(&id, &name, &owner, &sshAuth)
		return id, name, owner, sshAuth, err == nil
	}
	agencies, err := runref.RunAgencies(ctx, s.db, traceID)
	if err != nil {
		s.log.Error("setup run: its agencies", "trace_id", traceID, "error", err)
		return "", "", "", "", false
	}
	owner, err = execspec.RunScopeOwner(ctx, s.db, agencies)
	if err != nil {
		s.log.Error("setup run: its scope's agency", "trace_id", traceID, "error", err)
		return "", "", "", "", false
	}
	if err := s.db.QueryRowContext(ctx, `SELECT id, ssh_auth FROM scopes WHERE name = ? AND owner_agency = ?`, scopeName, owner).Scan(&id, &sshAuth); err != nil {
		return "", "", "", "", false
	}
	return id, scopeName, owner, sshAuth, true
}

func (s *Service) recordSetupRun(ctx context.Context, traceID, status string, unreported bool) {
	var action, scopeCol, override, triggeredBy, entity sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT setup_action, scope, override_json, triggered_by, entity_code FROM runs WHERE id = ?`, traceID).
		Scan(&action, &scopeCol, &override, &triggeredBy, &entity); err != nil || !action.Valid {
		return
	}
	env := SetupEnvelopeOf(override.String)
	scopeID, scopeName, owner, sshAuth, ok := s.setupRunScope(ctx, traceID, scopeCol.String, env)
	if !ok {
		return // the scope went, or is not the one the run was started on
	}
	// Retire's keys are recorded and revoked only while the scope still logs
	// in with certificates (the review of 2.5.8, item 1): on a scope switched
	// back to keys they are the keys its jobs use again, and the switch has
	// cleared its retired keys ("Answers" row 21).
	stillCertificate := sshAuth == settings.SSHAuthCertificate
	succeeded := status == "success" && !unreported
	// The hosts the run was given (always written by the route): findings for
	// any other host are not taken.
	var limited struct {
		Hosts []string `json:"hosts"`
	}
	_ = json.Unmarshal([]byte(override.String), &limited)
	if limited.Hosts == nil {
		limited.Hosts = []string{} // none written: no host's findings are taken (nil would be any host's)
	}
	results := map[string]sshsetup.Findings{}
	if path, err := s.logPath(entity.String, traceID); err == nil {
		if f, err := os.Open(path); err == nil {
			b, _ := io.ReadAll(io.LimitReader(f, maxSetupLogRead))
			f.Close()
			results = sshsetup.ParseResults(string(b), limited.Hosts)
		}
	}
	if succeeded {
		// A run that succeeded and left a host no result was most likely read
		// in a shape the parser does not know (an agent before 2.5.8 under an
		// ansible.cfg that changes Ansible's output): its readings stay as they
		// were, and Retire is refused until a run is read.
		for _, h := range limited.Hosts {
			if _, ok := results[h]; !ok {
				s.log.Error("setup run: no result read for a host", "trace_id", traceID, "host", h)
			}
		}
	}
	retired := make([]settings.RetiredKeyIn, 0, len(env.RetireKeys))
	for _, k := range env.RetireKeys {
		if !stillCertificate {
			break
		}
		retired = append(retired, settings.RetiredKeyIn{Fingerprint: k.Fingerprint, PublicKey: k.Line, CredentialID: k.CredentialID, CredentialLabel: k.CredentialLabel})
	}
	if err := settings.RecordSetupFindings(ctx, s.db, scopeID, traceID, action.String, succeeded, results, retired, triggeredBy.String); err != nil {
		s.log.Error("setup run: record its findings", "trace_id", traceID, "error", err)
	}
	if unreported {
		var silent []string
		for _, h := range limited.Hosts {
			if f, ok := results[h]; !ok || f.Error != "" {
				silent = append(silent, h)
			}
		}
		if err := settings.RecordSetupRunUnreported(ctx, s.db, scopeID, traceID, silent); err != nil {
			s.log.Error("setup run: note the hosts it did not report for", "trace_id", traceID, "error", err)
		}
	}
	if action.String == sshsetup.ActionRetire && succeeded && stillCertificate {
		for _, k := range env.RetireKeys {
			if k.CredentialID == "" || !goneEverywhere(results, limited.Hosts, k.Fingerprint) {
				continue // still on a host, or a host said nothing: not revoked
			}
			if k.NotRevoked != "" {
				continue // kept: its starter could not have revoked it (the review of 2.5.8, item 5)
			}
			used, err := settings.KeyUsedByAnotherScope(ctx, s.db, owner, scopeName, scopeID, k.CredentialID, k.CredentialLabel)
			if err != nil {
				s.log.Error("setup run: is a retired key used elsewhere", "trace_id", traceID, "key", k.CredentialLabel, "error", err)
				continue // kept: not known to be unused
			}
			if used {
				continue // kept: the scope's page lists it (SC-20)
			}
			if _, err := settings.RevokeKey(ctx, s.db, k.CredentialID, triggeredBy.String); err != nil {
				s.log.Error("setup run: revoke a retired key", "trace_id", traceID, "key", k.CredentialLabel, "error", err)
			}
		}
	}
	if err := settings.CheckRetiredKeysPresent(ctx, s.db); err != nil {
		s.log.Error("setup run: retired keys notice", "trace_id", traceID, "error", err)
	}
	if err := settings.CheckRevokedKeysNotApplied(ctx, s.db); err != nil {
		s.log.Error("setup run: revoked keys notice", "trace_id", traceID, "error", err)
	}
	if !succeeded || action.String == sshsetup.ActionRetire {
		return
	}
	slot := "active"
	if action.String == sshsetup.ActionPublishNext {
		slot = "next"
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT runner_id FROM runner_cert_grants WHERE agency_id = ? AND (scope_id = ? OR scope_id = '') ORDER BY runner_id`,
		owner, scopeID)
	if err != nil {
		return
	}
	var runners []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			runners = append(runners, id)
		}
	}
	rows.Close()
	for _, rid := range runners {
		if _, refusal := s.queueCertificateTest(ctx, auth.Identity{Email: triggeredBy.String}, rid,
			connectionTestRequest{Auth: runnerproto.TestAuthCertificate, Scope: scopeName, Slot: slot, afterSetupRun: true}); refusal != nil {
			s.log.Info("setup run: no readiness test from this runner", "trace_id", traceID, "runner_id", rid, "why", refusal.code)
		}
	}
}

// goneEverywhere: every host the run was given read the key gone, for every
// login (a host that reported nothing, or not_confirmed, is not "gone").
func goneEverywhere(results map[string]sshsetup.Findings, hosts []string, fp string) bool {
	if len(hosts) == 0 {
		return false
	}
	for _, h := range hosts {
		f, ok := results[h]
		if !ok || f.Error != "" || len(f.Retire) == 0 {
			return false
		}
		for _, r := range f.Retire {
			if r.Keys[fp] != "gone" {
				return false
			}
		}
	}
	return true
}

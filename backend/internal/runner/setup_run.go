package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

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
	agencies, err := runref.RunAgencies(ctx, s.db, traceID)
	if err != nil {
		return "", err
	}
	owner, err := execspec.RunScopeOwner(ctx, s.db, agencies)
	if err != nil {
		return "", err
	}
	var scopeID string
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM scopes WHERE name = ? AND owner_agency = ?`, scope, owner).Scan(&scopeID); err != nil {
		return "", fmt.Errorf("the run's scope: %w", err)
	}
	env := SetupEnvelopeOf(overrideJSON)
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
// manifest resolved, by its name, with its address and port.
func setupInventory(targets []runnerproto.ManifestTarget) string {
	var b strings.Builder
	b.WriteString("[all]\n")
	for _, t := range targets {
		if t.ResolveErr != "" || strings.TrimSpace(t.Via) != "" || !safeInventoryToken(t.Name) {
			continue
		}
		b.WriteString(t.Name)
		if t.Address != "" && safeInventoryToken(t.Address) {
			b.WriteString(" ansible_host=" + t.Address)
		}
		if t.Port > 0 {
			fmt.Fprintf(&b, " ansible_port=%d", t.Port)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// safeInventoryToken: a host name or address with nothing an INI line reads
// as more than one token.
func safeInventoryToken(v string) bool {
	if v == "" {
		return false
	}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune(".-_:[]", c)) {
			return false
		}
	}
	return true
}

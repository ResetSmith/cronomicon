// Package sshsetup is the setup playbook a scope's setup run runs (2.5.8
// SC-17, SC-19 to SC-21), the input Cronomicon renders into it, and the
// per-host findings it reads back from the run's log. The playbook is one
// file, embedded here and published unchanged with the manuals
// (/ssh-certificates-setup.yml) for an agency's own configuration management
// and images (routes B and C): what Cronomicon runs is what it publishes.
package sshsetup

import (
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
)

//go:embed ssh-certificates-setup.yml
var playbook string

// inputLine is the playbook's placeholder for its input.
const inputLine = `    cronomicon_input: ""  # CRONOMICON_INPUT`

// The actions a setup run takes (runs.setup_action).
const (
	ActionPrepare     = "prepare"
	ActionPrepareNew  = "prepare_new"
	ActionRetire      = "retire"
	ActionBreakGlass  = "break_glass"
	ActionPublishNext = "publish_next"
)

// Actions lists every action.
var Actions = []string{ActionPrepare, ActionPrepareNew, ActionRetire, ActionBreakGlass, ActionPublishNext}

// Playbook is the published playbook, its input empty.
func Playbook() string { return playbook }

// CALine is one line the hosts are to trust (settings.TrustedSSHCA).
type CALine struct {
	Line        string `json:"line"`
	Fingerprint string `json:"fingerprint"`
	Algorithm   string `json:"algorithm"`
}

// KeyLine is a public key the run installs, removes or looks for.
type KeyLine struct {
	Line        string `json:"line"`
	Fingerprint string `json:"fingerprint"`
}

// Input is the playbook's variable "cronomicon".
type Input struct {
	Action             string    `json:"action"`
	Agency             string    `json:"agency"`
	CALines            []CALine  `json:"ca_lines"`
	WipedFingerprints  []string  `json:"wiped_fingerprints"`
	RevokedKeys        []string  `json:"revoked_keys"`
	Logins             []string  `json:"logins"`
	PrincipalsFiles    bool      `json:"principals_files"`
	BreakGlass         *KeyLine  `json:"break_glass,omitempty"`
	BreakGlassPrevious []string  `json:"break_glass_previous"`
	RetireKeys         []KeyLine `json:"retire_keys"`
	RetiredKeysCheck   []KeyLine `json:"retired_keys_check"`
}

// Render is the playbook with in as its input: base64 JSON, which Ansible
// never templates (the review of SC5, finding 2: a key's comment holding
// "{{ … }}" was run on the agent as a template).
func Render(in Input) (string, error) {
	if !strings.Contains(playbook, inputLine) {
		return "", errors.New("the setup playbook has lost its input line")
	}
	b, err := json.Marshal(in)
	if err != nil {
		return "", err
	}
	return strings.Replace(playbook, inputLine, `    cronomicon_input: "`+base64.StdEncoding.EncodeToString(b)+`"`, 1), nil
}

// Findings is what the helper found on one host.
type Findings struct {
	Action      string   `json:"action"`
	FIPS        bool     `json:"fips"`
	CAFile      string   `json:"ca_file"`
	CAWritten   []string `json:"ca_fingerprints_written"`
	OrderBroken []string `json:"order_broken"`
	Notes       []string `json:"notes"`
	OptionsSet  []string `json:"sshd_options_set"`
	// RevokedKeysBinary is the host's RevokedKeys file when it is a binary
	// KRL, which the helper leaves alone: the agency's revoked keys are not in
	// it, so sshd there does not refuse them (SC5g).
	RevokedKeysBinary string `json:"revoked_keys_binary"`
	// RevokedKeysMissing are the fingerprints of the agency's revoked keys the
	// binary KRL does not revoke (ssh-keygen -Q); empty when that could not
	// be told.
	RevokedKeysMissing []string `json:"revoked_keys_missing"`
	// FIPSEd25519Skipped are the ed25519 CAs not written on a host in FIPS
	// mode.
	FIPSEd25519Skipped []string `json:"fips_ed25519_skipped"`
	Reloaded           string   `json:"reloaded"`
	Error              string   `json:"error"`
	BreakGlass         *struct {
		Fingerprint string            `json:"fingerprint"`
		Logins      map[string]string `json:"logins"`
	} `json:"break_glass"`
	Retire map[string]struct {
		State   string            `json:"state"`
		Keys    map[string]string `json:"keys"`
		Command bool              `json:"command"`
	} `json:"retire"`
	// RetiredPresent is, per retired key's fingerprint, the logins whose
	// files still hold it (SC-19's "retired key present again").
	RetiredPresent map[string][]string `json:"retired_present"`
	// RetiredUnread is, per retired key's fingerprint, the logins with a file
	// the helper would not read (not regular, through a symlink): the key may
	// be there, so it is not read as gone.
	RetiredUnread map[string][]string `json:"retired_unread"`
	// Refused is, per login, each file or directory the helper would not
	// read or edit and why ("unsafe_path: /opt/app/users"), so the screen can
	// say what to change (the review of SC5g, finding 4).
	Refused map[string][]string `json:"refused"`
	// Principals is, per login, what principals files were written.
	Principals map[string]string `json:"principals"`
}

// The Report task's output, as Ansible's default callback prints it: the
// host's own header line, then the message on the next line, whole. The
// helper's output is kept to base64 characters by the playbook, so no host
// can write another host's line (the review of SC5, finding 3).
var (
	resultHeaderRe = regexp.MustCompile(`^ok: \[([^\]]+)\] => \{$`)
	resultLineRe   = regexp.MustCompile(`^\s*"msg": "CRONOMICON_SETUP_RESULT:([^:"\s]+):([A-Za-z0-9+/=]*)"$`)
)

// ParseResults reads each host's findings from a setup run's log: a result
// line counts only right under its own host's header, the first one per host,
// and only for a host in hosts (nil: any). A line that does not decode gives
// the host no reading.
func ParseResults(log string, hosts []string) map[string]Findings {
	allowed := map[string]bool{}
	for _, h := range hosts {
		allowed[h] = true
	}
	out := map[string]Findings{}
	header := ""
	for _, line := range strings.Split(log, "\n") {
		line = strings.TrimRight(line, "\r")
		if m := resultHeaderRe.FindStringSubmatch(line); m != nil {
			header = m[1]
			continue
		}
		m := resultLineRe.FindStringSubmatch(line)
		h := header
		header = ""
		if m == nil || m[1] != h || (hosts != nil && !allowed[h]) {
			continue
		}
		if _, seen := out[h]; seen {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(m[2])
		if err != nil {
			continue
		}
		var f Findings
		if json.Unmarshal(raw, &f) != nil {
			continue
		}
		out[h] = f
	}
	return out
}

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
const inputLine = "    cronomicon: {}  # CRONOMICON_INPUT"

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

// Render is the playbook with in as its input.
func Render(in Input) (string, error) {
	if !strings.Contains(playbook, inputLine) {
		return "", errors.New("the setup playbook has lost its input line")
	}
	b, err := json.Marshal(in)
	if err != nil {
		return "", err
	}
	// JSON is YAML; one line, so the indentation holds.
	return strings.Replace(playbook, inputLine, "    cronomicon: "+string(b), 1), nil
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
	Reloaded    string   `json:"reloaded"`
	Error       string   `json:"error"`
	BreakGlass  *struct {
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
}

// resultRe finds a host's findings in a run's log: Ansible's debug output
// quotes the message, and base64 holds no quote, colon or blank.
var resultRe = regexp.MustCompile(`CRONOMICON_SETUP_RESULT:(\S+):([A-Za-z0-9+/=]+)`)

// ParseResults reads every host's findings from a setup run's log. A line
// that does not decode is skipped: the host then has no reading.
func ParseResults(log string) map[string]Findings {
	out := map[string]Findings{}
	for _, m := range resultRe.FindAllStringSubmatch(log, -1) {
		raw, err := base64.StdEncoding.DecodeString(m[2])
		if err != nil {
			continue
		}
		var f Findings
		if json.Unmarshal(raw, &f) != nil {
			continue
		}
		out[m[1]] = f
	}
	return out
}

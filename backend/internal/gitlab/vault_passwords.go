package gitlab

import (
	"encoding/json"
	"fmt"
	"strings"
)

// VaultPassword is one Ansible Vault password a job names (2.5.6 VP-1): the
// Cronomicon secret that holds it and, when a job names several, the vault id
// it is for (`--vault-id <id>@<file>`). A NAME, never a value, as the become
// password is.
//
// Stored and unused in 2.5.6: nothing reads it at dispatch, and the runner's
// own -vault-password-file still decrypts. 2.5.7 delivers it (RK-20) and
// removes the runner's file (RK-21); it is stored a release early so that
// every job can name its password before that upgrade.
type VaultPassword struct {
	ID     string `yaml:"id" json:"id"`
	Secret string `yaml:"secret" json:"secret"`
}

// NormalizeVaultPasswords reads a job's two keys into one list (question
// 250): `vault_password_secret: <secret>` is the one-entry form, with no id
// (Ansible's default vault id), and `vault_passwords: [{id, secret}]` names
// several, each with an id. Naming both is an error, as is an entry with no
// secret, an id missing from a list of more than one, an id that is not a
// plain label, or an id twice. Values are trimmed. Field names are the YAML
// keys; the composer maps them to its own.
func NormalizeVaultPasswords(single string, list []VaultPassword) ([]VaultPassword, []ValidationError) {
	single = strings.TrimSpace(single)
	if single != "" && len(list) > 0 {
		return nil, []ValidationError{{Field: "spec.vault_passwords",
			Message: "name the Ansible Vault password with vault_password_secret or vault_passwords, not both"}}
	}
	if single != "" {
		return []VaultPassword{{Secret: single}}, nil
	}
	out := make([]VaultPassword, 0, len(list))
	var errs []ValidationError
	seen := map[string]bool{}
	for i, p := range list {
		field := fmt.Sprintf("spec.vault_passwords[%d]", i)
		p.ID, p.Secret = strings.TrimSpace(p.ID), strings.TrimSpace(p.Secret)
		if p.Secret == "" {
			errs = append(errs, ValidationError{Field: field + ".secret", Message: "names no secret"})
		}
		switch {
		case p.ID == "" && len(list) > 1:
			errs = append(errs, ValidationError{Field: field + ".id",
				Message: "has no id: with several passwords, each says which vault id it is for"})
		case p.ID != "" && !validVaultID(p.ID):
			errs = append(errs, ValidationError{Field: field + ".id",
				Message: fmt.Sprintf("%q is not a vault id: letters, digits, '.', '-' and '_' only", p.ID)})
		case seen[p.ID]:
			errs = append(errs, ValidationError{Field: field + ".id",
				Message: fmt.Sprintf("the vault id %q is named twice", p.ID)})
		}
		seen[p.ID] = true
		out = append(out, p)
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return out, nil
}

// validVaultID is a vault id ansible-playbook takes in `--vault-id id@file`:
// nothing that would read as the `@` separator, a path or a list.
func validVaultID(id string) bool {
	if len(id) > 64 {
		return false
	}
	for _, r := range id {
		ok := r == '.' || r == '-' || r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		if !ok {
			return false
		}
	}
	return true
}

// MarshalVaultPasswords is the stored form, jobs.vault_passwords_json: a JSON
// list, "[]" for none.
func MarshalVaultPasswords(list []VaultPassword) string {
	if len(list) == 0 {
		return "[]"
	}
	b, err := json.Marshal(list)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// UnmarshalVaultPasswords reads the stored form; anything unreadable is none.
func UnmarshalVaultPasswords(raw string) []VaultPassword {
	var out []VaultPassword
	if json.Unmarshal([]byte(raw), &out) != nil {
		return nil
	}
	return out
}

// VaultPasswordSecrets lists the secrets a job's passwords name, once each.
func VaultPasswordSecrets(list []VaultPassword) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range list {
		if p.Secret != "" && !seen[p.Secret] {
			seen[p.Secret] = true
			out = append(out, p.Secret)
		}
	}
	return out
}

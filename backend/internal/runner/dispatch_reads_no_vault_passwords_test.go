package runner

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestNothingAtDispatchReadsTheVaultPasswordNames holds 2.5.6's promise (VP-2):
// a job's named Ansible Vault passwords are stored and used by nothing. A run
// of a job that names one is claimed, built and delivered exactly as one that
// names none, and the runner's own -vault-password-file is still what
// decrypts. It reads the production source of every package on the dispatch
// and run path, comments stripped, and fails on a mention of the column or of
// the Go names that carry it.
//
// 2.5.7 delivers the names (RK-20) and removes the runner's file (RK-21):
// that release deletes this test, deliberately, in the commit that reads them.
func TestNothingAtDispatchReadsTheVaultPasswordNames(t *testing.T) {
	dirs := []string{".", "../runref", "../execspec", "../agent", "../runnerproto", "../scheduler",
		"../sshexec", "../workflow", "../reaction", "../envmerge", "../ansiblereq"}
	lineComment := regexp.MustCompile(`(?m)//.*$`)
	sqlComment := regexp.MustCompile(`(?m)--.*$`)
	forbidden := regexp.MustCompile(`\b(vault_passwords(_json)?|vault_password_secret|VaultPasswords?|vaultPasswords?|VaultPasswordSecret|vaultPasswordSecret|VaultPasswordSecrets)\b`)
	for _, dir := range dirs {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		if len(files) == 0 {
			t.Fatalf("%s holds no Go files: the guard has lost its place", dir)
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatalf("read %s: %v", f, err)
			}
			src := sqlComment.ReplaceAllString(lineComment.ReplaceAllString(string(raw), ""), "")
			for i, line := range strings.Split(src, "\n") {
				if forbidden.MatchString(line) {
					t.Errorf("%s:%d reads a job's Ansible Vault password names, which 2.5.6 stores and uses for nothing: %s",
						f, i+1, strings.TrimSpace(line))
				}
			}
		}
	}
}

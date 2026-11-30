package gitlab

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 2.5.6 VP-1: the shape of a job's Ansible Vault password names.
func TestNormalizeVaultPasswords(t *testing.T) {
	for _, c := range []struct {
		what   string
		single string
		list   []VaultPassword
		want   string // the stored form, or "" when refused
		says   string
	}{
		{"none", "", nil, "[]", ""},
		{"one, trimmed", " vault-pass ", nil, `[{"id":"","secret":"vault-pass"}]`, ""},
		{"a list of one with no id", "", []VaultPassword{{Secret: "a"}}, `[{"id":"","secret":"a"}]`, ""},
		{"a list of two", "", []VaultPassword{{ID: "prod", Secret: "a"}, {ID: "shared_1.x", Secret: "b"}}, `[{"id":"prod","secret":"a"},{"id":"shared_1.x","secret":"b"}]`, ""},
		{"both forms", "a", []VaultPassword{{ID: "x", Secret: "b"}}, "", "not both"},
		{"no secret", "", []VaultPassword{{ID: "x"}}, "", "names no secret"},
		{"no id among several", "", []VaultPassword{{Secret: "a"}, {ID: "y", Secret: "b"}}, "", "has no id"},
		{"an id twice", "", []VaultPassword{{ID: "x", Secret: "a"}, {ID: "x", Secret: "b"}}, "", "named twice"},
		{"an id with an @", "", []VaultPassword{{ID: "a@b", Secret: "a"}}, "", "not a vault id"},
		{"an id with a path", "", []VaultPassword{{ID: "../x", Secret: "a"}}, "", "not a vault id"},
	} {
		got, errs := NormalizeVaultPasswords(c.single, c.list)
		if c.says != "" {
			if len(errs) == 0 || !strings.Contains(errs[0].Message, c.says) {
				t.Errorf("%s: %v, want refused saying %q", c.what, errs, c.says)
			}
			continue
		}
		if len(errs) > 0 || MarshalVaultPasswords(got) != c.want {
			t.Errorf("%s: %s %v, want %s", c.what, MarshalVaultPasswords(got), errs, c.want)
		}
	}
}

// `cronomicon validate` refuses a malformed list, so CI catches it; it is not
// a per-file error, which sync would answer by dropping the whole job.
func TestValidateRefusesAMalformedVaultPassword(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	head := "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: %s\nspec:\n  run_type: ansible\n  scope: hosts\n  command: site.yml\n"
	write("jobs/good.yaml", strings.Replace(head, "%s", "good", 1)+"  vault_passwords:\n    - id: prod\n      secret: vault-prod\n")
	write("jobs/bad.yaml", strings.Replace(head, "%s", "bad", 1)+"  vault_password_secret: a\n  vault_passwords:\n    - id: prod\n      secret: b\n")
	errs, _, err := ValidateRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	var bad, good int
	for _, e := range errs {
		if strings.Contains(e.Field, "vault_passwords") {
			if strings.HasSuffix(e.File, "bad.yaml") && strings.Contains(e.Message, "not both") {
				bad++
			} else {
				good++
			}
		}
	}
	if bad != 1 || good != 0 {
		t.Fatalf("validate's Vault password errors: %d on bad.yaml, %d elsewhere (%v); want 1 and 0", bad, good, errs)
	}
	// The per-file check sync drops a file on does not see it.
	data, _ := os.ReadFile(filepath.Join(dir, "jobs/bad.yaml"))
	if ve, _ := validateYAMLBytes("jobs/bad.yaml", data); len(ve) > 0 {
		t.Errorf("the per-file check refuses a malformed Vault password, so sync would drop the job: %v", ve)
	}
}

// Sync stores well-formed names, and a malformed list as none, with the job
// synced either way: a field that does nothing until 2.5.7 never takes a job
// out of sync.
func TestSyncStoresTheVaultPasswordNames(t *testing.T) {
	svc, repo, remote := newSyncFixture(t)
	ctx := context.Background()
	ansible := func(name, extra string) string {
		return "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: " + name +
			"\nspec:\n  run_type: ansible\n  command: site.yml\n  requires: [vault]\n" + extra
	}
	gitCommitFile(t, repo, remote, "jobs/vp-one.yaml", ansible("vp-one", "  vault_password_secret: vault-prod\n"), "one")
	gitCommitFile(t, repo, remote, "jobs/vp-two.yaml", ansible("vp-two",
		"  vault_passwords:\n    - id: prod\n      secret: vault-prod\n    - id: shared\n      secret: vault-shared\n"), "two")
	gitCommitFile(t, repo, remote, "jobs/vp-bad.yaml", ansible("vp-bad",
		"  vault_password_secret: a\n  vault_passwords:\n    - id: prod\n      secret: b\n"), "bad")
	if r := svc.SyncBlocking(ctx, "manual"); r.Status == "failed" {
		t.Fatalf("sync: %s", r.ErrorMessage)
	}
	stored := func(name string) string {
		t.Helper()
		var raw string
		if err := svc.db.QueryRow(`SELECT vault_passwords_json FROM jobs WHERE source='git' AND name=?`, name).Scan(&raw); err != nil {
			t.Fatalf("job %s: %v", name, err)
		}
		return raw
	}
	if got := stored("vp-one"); got != `[{"id":"","secret":"vault-prod"}]` {
		t.Errorf("vp-one stored %s", got)
	}
	if got := stored("vp-two"); got != `[{"id":"prod","secret":"vault-prod"},{"id":"shared","secret":"vault-shared"}]` {
		t.Errorf("vp-two stored %s", got)
	}
	if got := stored("vp-bad"); got != "[]" {
		t.Errorf("a malformed list stored %s, want none (and the job synced)", got)
	}
}

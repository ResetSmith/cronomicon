package settings

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/config"
)

// The table db.repoKindCases holds migration 1970 to. Change one, change both.
var repoKindCases = []struct{ url, kind string }{
	{"https://github.com/fin/defs.git", "github"},
	{"https://GitHub.com/fin/defs", "github"},
	{"http://github.com/fin/defs.git", "github"},
	{"https://github.com:443/fin/defs.git", "github"},
	{"https://github.com", "github"},
	{"  https://github.com/fin/defs.git  ", "github"},
	{"https://gitlab.example.org/fin/defs.git", "gitlab"},
	{"https://github.com.evil.example/fin/defs.git", "gitlab"},
	{"https://ghe.example.org/fin/defs.git", "gitlab"},
	{"https://gitlab.com/github.com/defs.git", "gitlab"},
	{"", "gitlab"},
	{"https://github.com:x@evil.example/fin/defs.git", "gitlab"},
}

// 2.6.1 HO-17 (question 298): the kind an address names, as the form
// pre-fills it, a first write takes it, and migration 1970 filled the rows.
func TestHO6_TheKindAnAddressNames(t *testing.T) {
	for _, c := range repoKindCases {
		if got := RepoKindFromURL(c.url); got != c.kind {
			t.Errorf("RepoKindFromURL(%q) = %q, want %q", c.url, got, c.kind)
		}
	}
	for _, c := range []struct{ kind, want string }{
		{RepoKindGitLab, "https://git.example.org/fin/defs/-/blob/main/scopes/web.yaml"},
		{RepoKindGitHub, "https://git.example.org/fin/defs/blob/main/scopes/web.yaml"},
		{"", "https://git.example.org/fin/defs/-/blob/main/scopes/web.yaml"},
	} {
		if got := RepoFileURL(c.kind, "https://git.example.org/fin/defs", "", "scopes/web.yaml"); got != c.want {
			t.Errorf("a %q repository's file link = %q, want %q", c.kind, got, c.want)
		}
	}
	if RepoFileURL(RepoKindGitHub, "", "main", "x.yaml") != "" {
		t.Errorf("a repository with no address has a file link")
	}
}

// A write keeps the stored kind when it says none, takes the address's on a
// first write, and refuses a kind that is neither; a GitHub repository's
// rotation never asks GitLab to update a hook, whatever it was told.
func TestHO6_AWriteKeepsTheKindAndAGitHubRotationAsksNoGitLab(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	kek := make([]byte, 32)
	_, _ = rand.Read(kek)
	cfg := &config.Config{SecretKEKEnv: base64.StdEncoding.EncodeToString(kek)}
	mustExecSQL := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	mustExecSQL(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'Finance', 't')`)
	mustExecSQL(`INSERT INTO git_repos (id, agency_id) VALUES ('repo-fin', 'ag-fin')`)
	kindOf := func() string {
		var k string
		if err := pool.QueryRow(`SELECT kind FROM git_repos WHERE id = 'repo-fin'`).Scan(&k); err != nil {
			t.Fatal(err)
		}
		return k
	}
	// The row's default is GitLab's; a write with no kind and a GitHub
	// address keeps what is stored (an edit is not a first connection).
	if _, err := UpdateGitlabConfig(ctx, pool, cfg, "repo-fin", GitlabConfig{RepoUrl: "https://github.com/fin/defs.git", WriteBranch: "main"}, "t"); err != nil {
		t.Fatal(err)
	}
	if k := kindOf(); k != RepoKindGitLab {
		t.Errorf("a write with no kind changed the stored one to %q", k)
	}
	if _, err := UpdateGitlabConfig(ctx, pool, cfg, "repo-fin", GitlabConfig{RepoUrl: "https://github.com/fin/defs.git", WriteBranch: "main", Kind: "bitbucket"}, "t"); err == nil {
		t.Errorf("a kind that is neither was taken")
	}
	got, err := UpdateGitlabConfig(ctx, pool, cfg, "repo-fin", GitlabConfig{RepoUrl: "https://github.com/fin/defs.git", WriteBranch: "main", Kind: RepoKindGitHub}, "t")
	if err != nil || got.Kind != RepoKindGitHub || kindOf() != RepoKindGitHub {
		t.Fatalf("the kind set to GitHub: %+v %v", got, err)
	}

	// A first connection takes the kind its address names.
	mustExecSQL(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-tax', 'Tax', 't')`)
	mustExecSQL(`INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES ('gitAllowedHostsEnforced', 'false', 't', 't')`)
	repo, created, err := PutAgencyRepo(ctx, pool, cfg, "ag-tax", GitlabConfig{RepoUrl: "https://github.com/tax/defs.git"}, "t")
	if err != nil || !created || repo.Kind != RepoKindGitHub {
		t.Fatalf("a first GitHub connection: %+v %v %v", repo, created, err)
	}

	// Rotating a GitHub repository's secret with updateGitlab: the address is
	// GitHub's, which has no GitLab API, and nothing is asked of it.
	secret, updated, _, err := RotateWebhookSecret(ctx, pool, cfg, "repo-fin", true, 5, "t")
	if err != nil || secret == "" || updated {
		t.Errorf("a GitHub repository's rotation = %q %v %v, want a secret, no hook updated and no error", secret, updated, err)
	}
}

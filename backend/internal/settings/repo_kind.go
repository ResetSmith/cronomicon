package settings

import (
	"net/url"
	"strings"
)

// Whose a repository is (2.6.1 HO-17, question 298): git_repos.kind.
const (
	RepoKindGitLab = "gitlab"
	RepoKindGitHub = "github"
)

// ValidRepoKind reports whether k is a kind a repository may record.
func ValidRepoKind(k string) bool { return k == RepoKindGitLab || k == RepoKindGitHub }

// RepoKindFromURL is the kind a repository's address names, as its form
// pre-fills it and migration 1970 filled the rows it found: github.com is
// GitHub's, every other host GitLab's. A GitHub Enterprise host reads as
// GitLab's, and its administrator says otherwise on the form.
func RepoKindFromURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return RepoKindGitLab
	}
	if strings.EqualFold(u.Hostname(), "github.com") {
		return RepoKindGitHub
	}
	return RepoKindGitLab
}

// RepoFileURL is the address of one file of a repository in its host's web
// interface: GitLab's /-/blob/ or GitHub's /blob/. base is the repository's
// URL with no trailing ".git"; "" when it has none.
func RepoFileURL(kind, base, branch, path string) string {
	if base == "" {
		return ""
	}
	if branch == "" {
		branch = "main"
	}
	if kind == RepoKindGitHub {
		return base + "/blob/" + branch + "/" + path
	}
	return base + "/-/blob/" + branch + "/" + path
}

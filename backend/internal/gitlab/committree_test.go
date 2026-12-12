package gitlab

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ReadCommitTree reads a commit's objects and never follows a link: what a
// download (2.6.0, question 278) reads of a repository.
func TestReadCommitTreeReadsFilesAndNeverFollowsALink(t *testing.T) {
	svc, bare, branch := bareFixture(t)
	work := t.TempDir()
	sysGit(t, work, "clone", "-q", "--branch", branch, bare, ".")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(work, "proj", "roles"), 0o755))
	must(os.WriteFile(filepath.Join(work, "proj", "site.yml"), []byte("- hosts: all\n"), 0o644))
	must(os.WriteFile(filepath.Join(work, "proj", "roles", "run.sh"), []byte("#!/bin/sh\n"), 0o755))
	must(os.MkdirAll(filepath.Join(work, "linked"), 0o755))
	must(os.WriteFile(filepath.Join(work, "linked", "a"), []byte("a"), 0o644))
	// A link to a file of the server, as an agency's checkout could hold one.
	must(os.Symlink("/etc/hostname", filepath.Join(work, "linked", "b")))
	must(os.Symlink("/etc", filepath.Join(work, "etc-link")))
	sysGit(t, work, "add", "-A")
	sysGit(t, work, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "tree")
	sysGit(t, work, "push", "-q", "origin", branch)
	sha := svc.SyncBlocking(context.Background(), "manual").SHA

	got, links, err := ReadCommitTree(svc.cloneDir, sha, "proj", TreeRead{})
	if err != nil || len(links) != 0 {
		t.Fatalf("ReadCommitTree: %v, links %v", err, links)
	}
	if len(got) != 2 || got[0].Path != "proj/roles/run.sh" || !got[0].Executable || got[1].Path != "proj/site.yml" || got[1].Executable {
		t.Errorf("read %+v", got)
	}
	one, _, err := ReadCommitTree(svc.cloneDir, sha, "proj/site.yml", TreeRead{})
	if err != nil || len(one) != 1 || string(one[0].Content) != "- hosts: all\n" {
		t.Errorf("one file: %+v, %v", one, err)
	}
	// A link inside a directory is left out and named, never read through.
	got, links, err = ReadCommitTree(svc.cloneDir, sha, "linked", TreeRead{})
	if err != nil || len(got) != 1 || got[0].Path != "linked/a" || len(links) != 1 || links[0] != "linked/b" {
		t.Errorf("a directory holding a link: files %+v, links %v, %v", got, links, err)
	}
	// A link asked for by its own path, or a path through one, is refused.
	for _, p := range []string{"linked/b", "etc-link", "etc-link/hostname"} {
		if got, _, err := ReadCommitTree(svc.cloneDir, sha, p, TreeRead{}); err == nil {
			t.Errorf("%s was read: %+v", p, got)
		}
	}
	if _, _, err := ReadCommitTree(svc.cloneDir, sha, "nowhere", TreeRead{}); err == nil {
		t.Error("a path not in the commit was read")
	}
	// One file is wanted: a directory is refused, not read.
	if got, _, err := ReadCommitTree(svc.cloneDir, sha, "proj", TreeRead{FileOnly: true}); err == nil {
		t.Errorf("a directory was read where a file was asked for: %+v", got)
	}
	// The budget is held against the sizes before anything is read: a
	// directory over it is refused whole, a file within it read.
	if _, _, err := ReadCommitTree(svc.cloneDir, sha, "proj", TreeRead{Budget: 12}); !errors.Is(err, ErrTreeTooLarge) {
		t.Errorf("a directory of 23 bytes read with a budget of 12: %v", err)
	}
	if got, _, err := ReadCommitTree(svc.cloneDir, sha, "proj", TreeRead{Budget: 23}); err != nil || len(got) != 2 {
		t.Errorf("a directory of 23 bytes with a budget of 23: %+v, %v", got, err)
	}
	for _, p := range []string{"../x", "/etc/x", ".git/config", "a/../b", "a\\b", "", "proj/.git/hooks/post-checkout", ".GIT/config", "proj/.Git/config", "proj/a\nb"} {
		if _, _, err := ReadCommitTree(svc.cloneDir, sha, p, TreeRead{}); err == nil || strings.Contains(err.Error(), "is not in commit") {
			t.Errorf("%q: %v, want the path refused before anything is read", p, err)
		}
	}
}

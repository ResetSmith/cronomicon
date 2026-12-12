package gitlab

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// validateCommitPath holds a repository-relative path read from a commit: a
// relative path that stays inside the repository and is not in .git. It may be
// in any directory: a script's body file and its project directory are
// wherever the repository keeps them.
func validateCommitPath(p string) error {
	if p == "" || strings.ContainsRune(p, '\\') || path.IsAbs(p) || filepath.IsAbs(p) {
		return fmt.Errorf("%q is not a repository-relative path", p)
	}
	clean := path.Clean(p)
	if clean != p || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("%q is not a clean path inside the repository", p)
	}
	if first, _, _ := strings.Cut(clean, "/"); first == ".git" {
		return fmt.Errorf("%q is inside .git", p)
	}
	return nil
}

// CommitFile is one regular file of a commit (ReadCommitTree).
type CommitFile struct {
	Path       string
	Content    []byte
	Executable bool
}

// ReadCommitTree reads rel as commit sha of the repository cloned at cloneDir
// holds it: the file, or every file under the directory, in path order. It
// reads the commit's objects and never the working tree, so nothing outside
// the repository can be reached through it: a symbolic link or a submodule is
// never followed. rel itself being one is an error naming it; one inside a
// directory is left out and named in links, for the caller to say so.
func ReadCommitTree(cloneDir, sha, rel string) (files []CommitFile, links []string, err error) {
	if err := validateCommitPath(rel); err != nil {
		return nil, nil, err
	}
	if !plumbing.IsHash(sha) {
		return nil, nil, fmt.Errorf("%q is not a commit", sha)
	}
	repo, err := gogit.PlainOpen(cloneDir)
	if err != nil {
		return nil, nil, errors.New("the repository has no clone on this server to read from")
	}
	commit, err := repo.CommitObject(plumbing.NewHash(sha))
	if err != nil {
		return nil, nil, fmt.Errorf("commit %s is not in the clone", sha)
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, nil, fmt.Errorf("commit %s has no readable tree", sha)
	}
	entry, err := tree.FindEntry(rel)
	if err != nil {
		return nil, nil, fmt.Errorf("%s is not in commit %.12s", rel, sha)
	}
	switch entry.Mode {
	case filemode.Regular, filemode.Executable, filemode.Deprecated:
		f, err := tree.File(rel)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", rel, err)
		}
		data, err := f.Contents()
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", rel, err)
		}
		return []CommitFile{{Path: rel, Content: []byte(data), Executable: entry.Mode == filemode.Executable}}, nil, nil
	case filemode.Dir:
	default:
		return nil, nil, fmt.Errorf("%s is a symbolic link or a submodule in the repository, not a file", rel)
	}
	sub, err := tree.Tree(rel)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", rel, err)
	}
	walker := object.NewTreeWalker(sub, true, nil)
	defer walker.Close()
	for {
		name, e, err := walker.Next()
		if err != nil {
			break
		}
		p := rel + "/" + name
		switch e.Mode {
		case filemode.Dir:
			continue
		case filemode.Regular, filemode.Executable, filemode.Deprecated:
			f, err := sub.File(name)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", p, err)
			}
			data, err := f.Contents()
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", p, err)
			}
			files = append(files, CommitFile{Path: p, Content: []byte(data), Executable: e.Mode == filemode.Executable})
		default:
			links = append(links, p)
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	sort.Strings(links)
	return files, links, nil
}

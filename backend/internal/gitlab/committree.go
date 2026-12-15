package gitlab

import (
	"errors"
	"fmt"
	"io"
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
// relative path that stays inside the repository, has no component named
// .git in any letter case (a nested one is as dangerous to whoever unpacks a
// download into a repository as the top one: its hooks run), and no control
// character. It may be in any directory: a script's body file and its project
// directory are wherever the repository keeps them.
func validateCommitPath(p string) error {
	if p == "" || strings.ContainsRune(p, '\\') || path.IsAbs(p) || filepath.IsAbs(p) {
		return fmt.Errorf("%q is not a repository-relative path", p)
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%q has a control character", p)
		}
	}
	clean := path.Clean(p)
	if clean != p || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("%q is not a clean path inside the repository", p)
	}
	for _, part := range strings.Split(clean, "/") {
		if strings.EqualFold(part, ".git") {
			return fmt.Errorf("%q is inside .git", p)
		}
	}
	return nil
}

// CommitFile is one regular file of a commit (ReadCommitTree).
type CommitFile struct {
	Path       string
	Content    []byte
	Executable bool
}

// ErrTreeTooLarge is ReadCommitTree's answer when what it was asked for is
// more bytes than its budget.
var ErrTreeTooLarge = errors.New("more than the bound on what one read may hold")

// TreeRead says how ReadCommitTree reads.
type TreeRead struct {
	// Budget is the most bytes of content it may read (0: no bound). It is
	// held against the blobs' recorded sizes BEFORE any content is read, so a
	// directory of large files costs nothing to refuse.
	Budget int64
	// FileOnly: rel must be a file. A directory is an error, not its files.
	FileOnly bool
}

// CommitHasPath reports whether commit sha of the repository cloned at
// cloneDir holds anything at rel: a file, a directory, a link or a submodule.
func CommitHasPath(cloneDir, sha, rel string) (bool, error) {
	if err := validateCommitPath(rel); err != nil {
		return false, err
	}
	if !plumbing.IsHash(sha) {
		return false, fmt.Errorf("%q is not a commit", sha)
	}
	repo, err := gogit.PlainOpen(cloneDir)
	if err != nil {
		return false, errors.New("the repository has no clone on this server to read from")
	}
	commit, err := repo.CommitObject(plumbing.NewHash(sha))
	if err != nil {
		return false, fmt.Errorf("commit %s is not in the clone", sha)
	}
	tree, err := commit.Tree()
	if err != nil {
		return false, fmt.Errorf("commit %s has no readable tree", sha)
	}
	if _, err := tree.FindEntry(rel); err != nil {
		if errors.Is(err, object.ErrEntryNotFound) || errors.Is(err, object.ErrDirectoryNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// ReadCommitTree reads rel as commit sha of the repository cloned at cloneDir
// holds it: the file, or every file under the directory, in path order. It
// reads the commit's objects and never the working tree, so nothing outside
// the repository can be reached through it: a symbolic link or a submodule is
// never followed. rel itself being one is an error naming it; one inside a
// directory is left out and named in links, for the caller to say so.
func ReadCommitTree(cloneDir, sha, rel string, opt TreeRead) (files []CommitFile, links []string, err error) {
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
	var total int64
	within := func(f *object.File) error {
		if total += f.Size; opt.Budget > 0 && total > opt.Budget {
			return ErrTreeTooLarge
		}
		return nil
	}
	switch entry.Mode {
	case filemode.Regular, filemode.Executable, filemode.Deprecated:
		f, err := tree.File(rel)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", rel, err)
		}
		if err := within(f); err != nil {
			return nil, nil, err
		}
		data, err := f.Contents()
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", rel, err)
		}
		return []CommitFile{{Path: rel, Content: []byte(data), Executable: entry.Mode == filemode.Executable}}, nil, nil
	case filemode.Dir:
		if opt.FileOnly {
			return nil, nil, fmt.Errorf("%s is a directory in the repository, not a file", rel)
		}
	default:
		return nil, nil, fmt.Errorf("%s is a symbolic link or a submodule in the repository, not a file", rel)
	}
	sub, err := tree.Tree(rel)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", rel, err)
	}
	// The sizes first, then the contents: nothing is read of a directory that
	// is over the budget.
	type found struct {
		path string
		file *object.File
		exec bool
	}
	var regular []found
	walker := object.NewTreeWalker(sub, true, nil)
	defer walker.Close()
	for {
		name, e, err := walker.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", rel, err)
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
			if err := within(f); err != nil {
				return nil, nil, err
			}
			regular = append(regular, found{p, f, e.Mode == filemode.Executable})
		default:
			links = append(links, p)
		}
	}
	for _, r := range regular {
		data, err := r.file.Contents()
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", r.path, err)
		}
		files = append(files, CommitFile{Path: r.path, Content: []byte(data), Executable: r.exec})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	sort.Strings(links)
	return files, links, nil
}

package gitlab

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"
)

// 2.6.1, after HO5 (the owner, 2026-12-13): the handover dialog's download
// holds what the handover commits and nothing else. It is filtered by the
// server's marks, not by what a dialog ticked: the definition, built in the
// app and marked, and each definition built in the app it uses that is marked
// too. The repository's own files are not in it, and a definition it uses
// that is not marked stays built in the app and is named in the README.
func TestHO6_AHandoverDownloadHoldsWhatIsMarkedAndNothingElse(t *testing.T) {
	reg, svc := ho7Fixture(t)
	// chain reaches up, full, byfile, inline, oneline and the sub-workflow;
	// chain, full and sub are made in the app, and the rest stay in Git.
	ho7MakeApp(t, svc, "jobs", "full")
	ho7MakeApp(t, svc, "workflows", "chain", "sub")
	chain := ho7UID(t, svc, "workflows", "chain")
	mark := func(kind, uid string) {
		t.Helper()
		if _, err := svc.db.Exec(`INSERT INTO definition_moves (kind, uid, direction, marked_by, marked_at) VALUES (?, ?, 'handover', 't', 't')`, kind, uid); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	refused := func(err error) string {
		var de *DownloadError
		if errors.As(err, &de) {
			return de.Code
		}
		return ""
	}

	// Not marked: nothing to hand over.
	if _, err := reg.Download(ctx, DownloadRequest{Kind: "workflow", UID: chain, Handover: true}); refused(err) != "not_marked" {
		t.Errorf("an unmarked definition's handover download: %v, want not_marked", err)
	}
	// A definition managed in Git has nothing to hand over either.
	if _, err := reg.Download(ctx, DownloadRequest{Kind: "job", UID: ho7UID(t, svc, "jobs", "up"), Handover: true}); refused(err) != "not_built_in_app" {
		t.Errorf("a Git definition's handover download: %v, want not_built_in_app", err)
	}

	mark("workflow", chain)
	mark("job", ho7UID(t, svc, "jobs", "full"))
	res, err := reg.Download(ctx, DownloadRequest{Kind: "workflow", UID: chain, Handover: true})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := dlPaths(res), "job jobs/full.yaml\nworkflow workflows/chain.yaml"; got != want {
		t.Errorf("the handover's files:\n%s\nwant:\n%s", got, want)
	}
	if res.Commit != "" {
		t.Errorf("a handover's download says it read the repository at %s: it reads nothing of it", res.Commit)
	}
	for _, s := range []string{
		"the files that hand the workflow chain over to",
		"USED, BUILT IN THE APP, AND NOT MARKED",
		"  workflow sub",
		"The repository's own files (the scripts, and the definitions already managed",
	} {
		if !strings.Contains(res.Readme, s) {
			t.Errorf("the README does not say %q:\n%s", s, res.Readme)
		}
	}
	if strings.Contains(res.Readme, "TO USE THEM IN ANOTHER AGENCY") {
		t.Errorf("a handover's README tells how to give the files to another agency:\n%s", res.Readme)
	}

	// Marking the sub-workflow too brings its file, and the plain download is
	// as it always was: everything, for another agency.
	mark("workflow", ho7UID(t, svc, "workflows", "sub"))
	res, err = reg.Download(ctx, DownloadRequest{Kind: "workflow", UID: chain, Handover: true})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := dlPaths(res), "job jobs/full.yaml\nworkflow workflows/chain.yaml\nworkflow workflows/sub.yaml"; got != want {
		t.Errorf("with the sub-workflow marked:\n%s\nwant:\n%s", got, want)
	}
	// A script the repository no longer holds is not taken, and is named: the
	// next sync would refuse the job's file for it (the review of HO6,
	// finding 7).
	if _, err := svc.db.Exec(`DELETE FROM scripts WHERE name = 'play'`); err != nil {
		t.Fatal(err)
	}
	res, err = reg.Download(ctx, DownloadRequest{Kind: "workflow", UID: chain, Handover: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Readme, "REFERRED TO, AND NOT AMONG") || !strings.Contains(res.Readme, "the script play, which the job ") {
		t.Errorf("a missing script is not named in the handover's README:\n%s", res.Readme)
	}
	plain, err := reg.Download(ctx, DownloadRequest{Kind: "workflow", UID: chain})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dlPaths(plain), "script scripts/body.sh") || !strings.Contains(dlPaths(plain), "job jobs/up.yaml") {
		t.Errorf("the plain download lost the repository's files:\n%s", dlPaths(plain))
	}
}

// ho6Tree writes a tree of entries into the store and returns its hash.
func ho6Tree(t *testing.T, st storer.EncodedObjectStorer, entries []object.TreeEntry) plumbing.Hash {
	t.Helper()
	// Git's order: a tree's name sorts as if it ended in "/".
	key := func(e object.TreeEntry) string {
		if e.Mode == filemode.Dir {
			return e.Name + "/"
		}
		return e.Name
	}
	sort.Slice(entries, func(i, j int) bool { return key(entries[i]) < key(entries[j]) })
	obj := st.NewEncodedObject()
	if err := (&object.Tree{Entries: entries}).Encode(obj); err != nil {
		t.Fatal(err)
	}
	h, err := st.SetEncodedObject(obj)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func ho6Blob(t *testing.T, st storer.EncodedObjectStorer, content []byte) plumbing.Hash {
	t.Helper()
	obj := st.NewEncodedObject()
	obj.SetType(plumbing.BlobObject)
	w, err := obj.Writer()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(content); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	h, err := st.SetEncodedObject(obj)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// ho6CommitWithSite writes, into the clone's own object store, a commit whose
// tree is HEAD's with scripts/site replaced by site: what a repository could
// hold, made by hand, where `git` would refuse to check it out. The download
// reads objects at the synced commit, so the repository's last_sha is set to
// it.
func ho6CommitWithSite(t *testing.T, svc *Service, site []object.TreeEntry) string {
	t.Helper()
	repo, err := gogit.PlainOpen(svc.cloneDir)
	if err != nil {
		t.Fatal(err)
	}
	st := repo.Storer
	head := grString(t, svc.db, `SELECT last_sha FROM git_repos WHERE id = ?`, fixtureRepo)
	commit, err := repo.CommitObject(plumbing.NewHash(head))
	if err != nil {
		t.Fatal(err)
	}
	root, err := commit.Tree()
	if err != nil {
		t.Fatal(err)
	}
	scripts, err := root.Tree("scripts")
	if err != nil {
		t.Fatal(err)
	}
	var sEntries []object.TreeEntry
	for _, e := range scripts.Entries {
		if e.Name != "site" {
			sEntries = append(sEntries, e)
		}
	}
	sEntries = append(sEntries, object.TreeEntry{Name: "site", Mode: filemode.Dir, Hash: ho6Tree(t, st, site)})
	var rEntries []object.TreeEntry
	for _, e := range root.Entries {
		if e.Name != "scripts" {
			rEntries = append(rEntries, e)
		}
	}
	rEntries = append(rEntries, object.TreeEntry{Name: "scripts", Mode: filemode.Dir, Hash: ho6Tree(t, st, sEntries)})
	sig := object.Signature{Name: "t", Email: "t@example.com", When: time.Now()}
	c := &object.Commit{Author: sig, Committer: sig, Message: "crafted", TreeHash: ho6Tree(t, st, rEntries), ParentHashes: []plumbing.Hash{commit.Hash}}
	obj := st.NewEncodedObject()
	if err := c.Encode(obj); err != nil {
		t.Fatal(err)
	}
	h, err := st.SetEncodedObject(obj)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.db.Exec(`UPDATE git_repos SET last_sha = ? WHERE id = ?`, h.String(), fixtureRepo); err != nil {
		t.Fatal(err)
	}
	return h.String()
}

// 2.6.0's review named a test it did not write: a crafted tree through to the
// unpacked zip. A script's project directory holds what a hostile repository
// can: a symbolic link, a submodule, a backslash in a name. The zip, unpacked
// as `unzip` would unpack it, writes only regular files under the directory
// it is unpacked in, and the README names everything left out. A tree named
// ".." or ".git" is refused by go-git's own walk (v5.19: pathutil.ValidTreePath),
// so the download is refused whole and nothing is answered. A blob over the
// bound refuses the download before anything is read.
func TestHO6_ACraftedTreeReachesNoFurtherThanTheZip(t *testing.T) {
	reg, svc := ho7Fixture(t)
	repo, err := gogit.PlainOpen(svc.cloneDir)
	if err != nil {
		t.Fatal(err)
	}
	st := repo.Storer
	blob := func(s string) plumbing.Hash { return ho6Blob(t, st, []byte(s)) }
	headSHA := grString(t, svc.db, `SELECT last_sha FROM git_repos WHERE id = ?`, fixtureRepo)
	ho6CommitWithSite(t, svc, []object.TreeEntry{
		{Name: "site.yml", Mode: filemode.Regular, Hash: blob("- hosts: all\n  tasks: []\n")},
		{Name: "run.sh", Mode: filemode.Executable, Hash: blob("#!/bin/sh\necho run\n")},
		{Name: "passwd", Mode: filemode.Symlink, Hash: blob("/etc/passwd")},
		{Name: "vendor", Mode: filemode.Submodule, Hash: plumbing.NewHash(headSHA)},
		{Name: `back\slash.sh`, Mode: filemode.Regular, Hash: blob("echo b\n")},
	})
	res, err := reg.Download(context.Background(), DownloadRequest{Kind: "job", UID: ho7UID(t, svc, "jobs", "project")})
	if err != nil {
		t.Fatal(err)
	}
	body, err := res.Zip()
	if err != nil {
		t.Fatal(err)
	}

	// Unpacked as a person's unzip does: each entry's name joined to the
	// directory.
	dir := t.TempDir()
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		if !f.Mode().IsRegular() {
			t.Errorf("the zip's entry %s is not a regular file (%v)", f.Name, f.Mode())
			continue
		}
		target := filepath.Join(dir, filepath.FromSlash(f.Name))
		if !strings.HasPrefix(target, dir+string(filepath.Separator)) {
			t.Errorf("the zip's entry %s unpacks outside its directory, at %s", f.Name, target)
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(rc)
		rc.Close()
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, data, f.Mode().Perm()); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			info, _ := d.Info()
			got = append(got, filepath.ToSlash(rel)+" "+info.Mode().Perm().String())
		}
		return nil
	})
	sort.Strings(got)
	want := []string{
		"README.txt -rw-r--r--",
		"jobs/project.yaml -rw-r--r--",
		"scripts/site.yaml -rw-r--r--",
		"scripts/site/run.sh -rwxr-xr-x",
		"scripts/site/site.yml -rw-r--r--",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("unpacked:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, s := range []string{
		"symbolic links and submodules", "scripts/site/passwd", "scripts/site/vendor",
		"not a clean path inside the repository", `back\\slash.sh`,
	} {
		if !strings.Contains(res.Readme, s) {
			t.Errorf("the README does not name %q:\n%s", s, res.Readme)
		}
	}

	// A tree that would escape, or plant a hook: refused whole.
	for name, bad := range map[string][]object.TreeEntry{
		"a tree named ..": {
			{Name: "site.yml", Mode: filemode.Regular, Hash: blob("- hosts: all\n")},
			{Name: "..", Mode: filemode.Dir, Hash: ho6Tree(t, st, []object.TreeEntry{{Name: "escaped.sh", Mode: filemode.Regular, Hash: blob("echo out\n")}})},
		},
		"a nested .git with a hook": {
			{Name: "site.yml", Mode: filemode.Regular, Hash: blob("- hosts: all\n")},
			{Name: ".git", Mode: filemode.Dir, Hash: ho6Tree(t, st, []object.TreeEntry{
				{Name: "hooks", Mode: filemode.Dir, Hash: ho6Tree(t, st, []object.TreeEntry{{Name: "post-checkout", Mode: filemode.Executable, Hash: blob("#!/bin/sh\ntouch /tmp/pwned\n")}})},
			})},
		},
	} {
		ho6CommitWithSite(t, svc, bad)
		res, err := reg.Download(context.Background(), DownloadRequest{Kind: "job", UID: ho7UID(t, svc, "jobs", "project")})
		var de *DownloadError
		if res != nil || !errors.As(err, &de) || de.Code != "unreadable" {
			t.Errorf("%s: %v %v, want the download refused whole (unreadable)", name, res, err)
		}
	}

	// A blob over the bound: refused, judged on the recorded size before any
	// file is read.
	ho6CommitWithSite(t, svc, []object.TreeEntry{
		{Name: "site.yml", Mode: filemode.Regular, Hash: blob("- hosts: all\n")},
		{Name: "big.bin", Mode: filemode.Regular, Hash: ho6Blob(t, st, make([]byte, MaxDownloadBytes+1))},
	})
	_, err = reg.Download(context.Background(), DownloadRequest{Kind: "job", UID: ho7UID(t, svc, "jobs", "project")})
	var de *DownloadError
	if !errors.As(err, &de) || de.Code != "too_large" {
		t.Errorf("a project directory over the bound: %v, want too_large", err)
	}
}

// 2.6.0's review's other unwritten test: a download while a sync is under
// way, and while a re-clone is. A download reads its rows in one read
// transaction and its files at the commit that transaction saw, so a sync
// that commits in the middle of it does not pair the new rows with the old
// commit's files; and a clone that goes away in the middle refuses the
// download, whole.
func TestHO6_ADownloadDuringASyncIsOfOneCommit(t *testing.T) {
	reg, svc := ho7Fixture(t)
	ctx := context.Background()
	up := ho7UID(t, svc, "jobs", "up")
	before := grString(t, svc.db, `SELECT last_sha FROM git_repos WHERE id = ?`, fixtureRepo)

	// The new commit takes the script `play` away and points the two jobs that
	// named it, `up` and `full`, at `site`.
	remote, err := gogit.PlainOpen(svc.repoURL)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := remote.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Remove("scripts/play.yaml"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"jobs/up.yaml", "jobs/full.yaml"} {
		if !strings.Contains(rtFiles()[p], "script_ref: play") {
			t.Fatalf("%s names no play", p)
		}
		moved := strings.Replace(rtFiles()[p], "script_ref: play", "script_ref: site", 1)
		if err := os.WriteFile(filepath.Join(svc.repoURL, p), []byte(moved), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := wt.Add(p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := wt.Commit("play goes", &gogit.CommitOptions{Author: &object.Signature{Name: "t", Email: "t@example.com", When: time.Now()}}); err != nil {
		t.Fatal(err)
	}

	// (A prune takes what this sync did not stamp, by a time of one second's
	// grain: the fixture's sync may be in the same second.)
	if _, err := svc.db.Exec(`UPDATE scripts SET synced_at = '2000-01-01T00:00:00Z' WHERE repo_id = ?`, fixtureRepo); err != nil {
		t.Fatal(err)
	}
	// The sync runs, and commits, after the download has read its first row
	// and before it reads anything else.
	synced := false
	reg.afterDownloadBegins = func() {
		if synced {
			return
		}
		synced = true
		if r := svc.SyncBlocking(ctx, "manual"); r.Status == "failed" {
			t.Errorf("the sync in the middle: %s", r.ErrorMessage)
		} else if r.Status != "success" || grString(t, svc.db, `SELECT COUNT(*) FROM scripts WHERE name = 'play'`) != "0" {
			t.Errorf("the sync in the middle did not take the script away: %s %v", r.Status, r.Errors)
		}
	}
	res, err := reg.Download(ctx, DownloadRequest{Kind: "job", UID: up})
	reg.afterDownloadBegins = nil
	if err != nil {
		t.Fatal(err)
	}
	if after := grString(t, svc.db, `SELECT last_sha FROM git_repos WHERE id = ?`, fixtureRepo); after == before || !synced {
		t.Fatalf("the sync in the middle did not commit (%s → %s)", before, after)
	}
	// Everything is of the commit the download began at: up's file as it was,
	// with the script it named then, which the new commit removed.
	if res.Commit != before {
		t.Errorf("the download read commit %s, want %s, the one it began at", res.Commit, before)
	}
	if got := ho7File(res, "jobs/up.yaml"); got != rtFiles()["jobs/up.yaml"] {
		t.Errorf("up's file is not as it was at the commit the download began at:\n%s", got)
	}
	if !strings.Contains(dlPaths(res), "script scripts/play.yaml") || strings.Contains(dlPaths(res), "scripts/site") {
		t.Errorf("the files mix two commits:\n%s", dlPaths(res))
	}
	if strings.Contains(res.Readme, "the script play") {
		t.Errorf("the README says the script is missing, as the new rows would:\n%s", res.Readme)
	}
	// And after it, a download is of the new commit.
	res, err = reg.Download(ctx, DownloadRequest{Kind: "job", UID: up})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dlPaths(res), "scripts/site") || strings.Contains(dlPaths(res), "scripts/play.yaml") {
		t.Errorf("the next download is not of the new commit:\n%s", dlPaths(res))
	}

	// A re-clone begins in the middle (the clone's directory goes): the
	// download is refused, not answered with what it had read so far.
	reg.afterDownloadBegins = func() {
		if err := os.RemoveAll(svc.cloneDir); err != nil {
			t.Error(err)
		}
	}
	_, err = reg.Download(ctx, DownloadRequest{Kind: "job", UID: up})
	reg.afterDownloadBegins = nil
	var de *DownloadError
	if !errors.As(err, &de) || de.Code != "unreadable" {
		t.Errorf("a download whose clone went in the middle: %v, want unreadable", err)
	}
}

// DownloadResult.Zip holds every entry to a clean path inside the repository
// itself, whatever a caller handed it (the review of HO6, finding 5: the
// download filters first, so only a direct call reaches this hold), and never
// lets the README take a file's name.
func TestHO6_TheZipHoldsItsOwnEntries(t *testing.T) {
	for _, bad := range []string{"../x", "/etc/passwd", ".git/hooks/post-checkout", `a\b`, "a//b"} {
		res := &DownloadResult{Files: []DownloadedFile{{CommitFile: CommitFile{Path: bad, Content: []byte("x")}}}}
		if _, err := res.Zip(); err == nil {
			t.Errorf("an entry %q was zipped", bad)
		}
	}
	res := &DownloadResult{Readme: "readme", Files: []DownloadedFile{
		{CommitFile: CommitFile{Path: "README.txt", Content: []byte("theirs")}},
		{CommitFile: CommitFile{Path: "README-cronomicon.txt", Content: []byte("theirs too")}},
	}}
	body, err := res.Zip()
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		data, _ := io.ReadAll(rc)
		rc.Close()
		names[f.Name] = string(data)
	}
	if names["README.txt"] != "theirs" || names["README-cronomicon.txt"] != "theirs too" || names["README-cronomicon-2.txt"] != "readme" || len(names) != 3 {
		t.Errorf("the zip's entries: %v", names)
	}
}

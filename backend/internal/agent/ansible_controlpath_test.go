package agent

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// The run's control-path setting replaces any other, and a fixed socket path
// is dropped (it would be shared again).
func TestAnsibleControlPathEnvReplacesEveryOtherSetting(t *testing.T) {
	env := []string{
		"PATH=/usr/bin",
		envControlPathDir + "=/var/lib/cronomicon-runner/.ansible/cp",
		envControlPath + "=/tmp/shared-%%h",
		"STAGE=prod",
		envControlPathDir + "=/elsewhere",
	}
	got := ansibleControlPathEnv(env, "/run/x/cp")
	var dirs []string
	for _, e := range got {
		k, v, _ := strings.Cut(e, "=")
		switch k {
		case envControlPathDir:
			dirs = append(dirs, v)
		case envControlPath:
			t.Errorf("%s is still set: %q", envControlPath, v)
		}
	}
	if len(dirs) != 1 || dirs[0] != "/run/x/cp" {
		t.Errorf("%s = %v, want exactly [/run/x/cp]", envControlPathDir, dirs)
	}
	if !envSliceHasKey(got, "PATH") || !envSliceHasKey(got, "STAGE") {
		t.Errorf("other variables lost: %v", got)
	}
}

// An Ansible run sees a control-path directory inside its own run directory,
// whatever the job's env says; two runs see two directories; and nothing is
// left behind.
func TestRunLocalToolchainGivesAnAnsibleRunItsOwnControlPath(t *testing.T) {
	// Short, as an installed agent's is: t.TempDir() is long enough that the
	// fallback of TestAnsibleControlPathDirFallsBackWhenTooLong would be taken.
	stateDir, err := os.MkdirTemp("", "crn-st-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	emit, lines := fakeToolchain(t, `echo "cp=$`+envControlPathDir+`"; test -d "$`+envControlPathDir+`" && echo cp-exists; echo "fixed=$`+envControlPath+`"`+"\n")
	m := &runnerproto.ManifestResponse{
		RunType: "ansible",
		Body:    "- hosts: all\n",
		Env: map[string]string{
			envControlPathDir: "/shared/cp", // a job may not choose a shared one
			envControlPath:    "/shared/sock",
		},
		EnvPassthrough: []string{},
	}
	seen := map[string]bool{}
	for i := 0; i < 2; i++ {
		if code := runLocalToolchain(context.Background(), m, Config{StateDir: stateDir}, emit); code != 0 {
			t.Fatalf("exit = %d; lines: %v", code, lines())
		}
	}
	var exists, fixed int
	for _, l := range lines() {
		switch {
		case strings.HasPrefix(l, "cp="):
			dir := strings.TrimPrefix(l, "cp=")
			if !strings.HasPrefix(dir, filepath.Join(stateDir, "cronomicon-run-")) || filepath.Base(dir) != "cp" {
				t.Errorf("control-path directory %q is not inside the run's directory under %s", dir, stateDir)
			}
			seen[dir] = true
		case l == "cp-exists":
			exists++
		case l == "fixed=":
			fixed++
		}
	}
	if len(seen) != 2 {
		t.Errorf("two runs saw %d control-path directories (%v), want 2", len(seen), seen)
	}
	if exists != 2 {
		t.Errorf("the directory existed in %d of 2 runs", exists)
	}
	if fixed != 2 {
		t.Errorf("%s reached the play in %d of 2 runs: %v", envControlPath, 2-fixed, lines())
	}
	assertNoRunDirs(t, stateDir)
}

// A shell-type run is not touched: it does not go through Ansible.
func TestBuildChildEnvLeavesControlPathToAnsibleRuns(t *testing.T) {
	stateDir := t.TempDir()
	emit, lines := fakeToolchain(t, "env\n")
	m := &runnerproto.ManifestResponse{RunType: "terraform", Body: "version\n", EnvPassthrough: []string{}}
	writeFake(t, "terraform", "#!/bin/sh\nenv\n")
	_ = runLocalToolchain(context.Background(), m, Config{StateDir: stateDir}, emit)
	for _, l := range lines() {
		if strings.HasPrefix(l, envControlPathDir+"=") {
			t.Errorf("a terraform run got %s", l)
		}
	}
}

// endControlMasters asks the master of each socket to exit, and of nothing else.
func TestEndControlMastersAsksEachSocketsMaster(t *testing.T) {
	dir, err := os.MkdirTemp("", "crn-cp-test-") // short: a socket path is limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	record := filepath.Join(t.TempDir(), "ssh-calls")
	writeFake(t, "ssh", "#!/bin/sh\necho \"$*\" >> '"+record+"'\n")

	sock := filepath.Join(dir, "abcdef0123")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := os.WriteFile(filepath.Join(dir, "not-a-socket"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	if n := endControlMasters(dir); n != 1 {
		t.Errorf("asked %d masters, want 1", n)
	}
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("ssh was not called: %v", err)
	}
	got := strings.TrimSpace(string(b))
	want := "-O exit -o ControlPath=" + sock + " cronomicon-run"
	if got != want {
		t.Errorf("ssh called with %q, want %q", got, want)
	}
	if n := endControlMasters(filepath.Join(dir, "missing")); n != 0 {
		t.Errorf("a missing directory asked %d masters", n)
	}
}

// A state directory too long for a socket path gets a directory of its own
// under the temp directory, which the caller removes.
func TestAnsibleControlPathDirFallsBackWhenTooLong(t *testing.T) {
	short := t.TempDir()
	dir, removeAfter, err := ansibleControlPathDir(short)
	if err != nil || dir != filepath.Join(short, "cp") || removeAfter != "" {
		t.Fatalf("short workdir: %q %q %v", dir, removeAfter, err)
	}
	long := filepath.Join(t.TempDir(), strings.Repeat("d", 90))
	if err := os.MkdirAll(long, 0o700); err != nil {
		t.Fatal(err)
	}
	dir, removeAfter, err = ansibleControlPathDir(long)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(removeAfter) })
	if removeAfter == "" || dir != removeAfter || strings.HasPrefix(dir, long) || len(dir) > maxControlPathDirLen {
		t.Errorf("long workdir: dir %q, removeAfter %q (limit %d)", dir, removeAfter, maxControlPathDirLen)
	}
}

// writeFake puts an executable named name on PATH, ahead of the rest.
func writeFake(t *testing.T, name, script string) {
	t.Helper()
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
}

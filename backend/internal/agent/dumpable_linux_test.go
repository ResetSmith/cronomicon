//go:build linux

package agent

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

func fileUID(fi os.FileInfo) uint32 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Uid
	}
	return ^uint32(0)
}

// TestMakeUndumpable runs in a child process: the flag cannot be turned back
// on by an unprivileged process, and the test binary's own /proc files must
// stay readable for the rest of the package.
func TestMakeUndumpable(t *testing.T) {
	if os.Getenv("CRONOMICON_TEST_UNDUMPABLE") == "1" {
		before, err := dumpable()
		if err != nil || before != 1 {
			os.Stdout.WriteString("before-not-1")
			os.Exit(3)
		}
		if err := MakeUndumpable(); err != nil {
			os.Stdout.WriteString("set-failed:" + err.Error())
			os.Exit(4)
		}
		after, err := dumpable()
		if err != nil || after != 0 {
			os.Stdout.WriteString("after-not-0")
			os.Exit(5)
		}
		// The point of it: /proc/<pid>/environ now belongs to root, so a
		// process of the same user (a job's) is refused it.
		if fi, err := os.Stat("/proc/self/environ"); err != nil || fileUID(fi) != 0 {
			os.Stdout.WriteString("environ-not-root")
			os.Exit(6)
		}
		os.Stdout.WriteString("undumpable")
		os.Exit(0)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestMakeUndumpable$")
	cmd.Env = append(os.Environ(), "CRONOMICON_TEST_UNDUMPABLE=1")
	out, err := cmd.Output()
	if err != nil || !strings.Contains(string(out), "undumpable") {
		t.Fatalf("child: %v, output %q", err, out)
	}
}

// dumpable reads the flag back.
func dumpable() (int, error) {
	const prGetDumpable = 3 // linux/prctl.h
	r, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, prGetDumpable, 0, 0)
	if e != 0 {
		return 0, e
	}
	return int(r), nil
}

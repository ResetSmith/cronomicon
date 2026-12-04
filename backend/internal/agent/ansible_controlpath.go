package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// An Ansible run's shared SSH connections are its own (2.5.7, found by the VM
// session of 2026-12-04; .aidata/20261118-2.5.7.md).
//
// Ansible's ssh connection keeps a connection open after it is used
// (ControlMaster=auto, ControlPersist=60s by default) and names its socket by a
// hash of host, port and user ONLY, under ~/.ansible/cp: the agent account's
// home, shared by every run of the agent. A play of a second run to the same
// host and user within that minute therefore logged in on the first run's
// connection, presenting no key of its own; on the VM it succeeded with a key
// the target refuses. Each Ansible run now gets a control-path directory of its
// own inside its run directory, and the masters it started are told to exit
// when it ends, before that directory is removed.
//
// What this does not cover, said in the runner guides: an operator's or a
// project's own ControlPath (ansible.cfg's control_path, or -o ControlPath in
// ANSIBLE_SSH_ARGS or ANSIBLE_SSH_COMMON_ARGS) is theirs to choose, and Ansible
// then ignores the directory set here.

const (
	// envControlPathDir is Ansible's setting for the directory its control
	// sockets are made in; it beats ansible.cfg.
	envControlPathDir = "ANSIBLE_SSH_CONTROL_PATH_DIR"
	// envControlPath names one fixed socket path, which would be shared again.
	envControlPath = "ANSIBLE_SSH_CONTROL_PATH"

	// A unix socket path holds at most 107 bytes. Ansible names a socket with
	// 10 characters of a hash, and ssh binds it first under that name plus a dot
	// and 16 random characters, so the directory may take 107-1-10-17 bytes.
	maxControlPathDirLen = 107 - 1 - 10 - 17

	// How long one master is given to answer `ssh -O exit`.
	controlMasterExitTimeout = 5 * time.Second
)

// ansibleControlPathDir makes the run's control-path directory: "cp" in the
// run's directory, or, when that path is too long for a socket (a long
// -state-dir), a directory of its own under the OS temp directory. The second
// return is a directory the caller must remove ("" when it is inside workdir,
// which is removed anyway).
func ansibleControlPathDir(workdir string) (dir, removeAfter string, err error) {
	dir = filepath.Join(workdir, "cp")
	if len(dir) <= maxControlPathDirLen {
		return dir, "", os.Mkdir(dir, 0o700)
	}
	dir, err = os.MkdirTemp("", "crn-cp-*")
	if err != nil {
		return "", "", err
	}
	return dir, dir, nil
}

// ansibleControlPathEnv returns env with ANSIBLE_SSH_CONTROL_PATH_DIR set to
// dir, replacing any value of it (the agent's environment, a job's env), and
// without ANSIBLE_SSH_CONTROL_PATH, so Ansible names each socket inside dir.
func ansibleControlPathEnv(env []string, dir string) []string {
	out := make([]string, 0, len(env)+1)
	for _, e := range env {
		k, _, _ := strings.Cut(e, "=")
		if k == envControlPathDir || k == envControlPath {
			continue
		}
		out = append(out, e)
	}
	return append(out, envControlPathDir+"="+dir)
}

// endControlMasters asks the master of every socket in dir to exit and
// returns how many it asked. A master that does not answer in time goes when
// its ControlPersist ends; its socket goes with the run's directory, so no
// other run can reach it meanwhile. Errors are not the run's: it has ended.
func endControlMasters(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	asked := 0
	for _, e := range entries {
		if e.Type()&os.ModeSocket == 0 {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), controlMasterExitTimeout)
		// The host is required by ssh's syntax and not used: -O talks to the
		// master on the socket.
		cmd := exec.CommandContext(ctx, "ssh", "-O", "exit", "-o", "ControlPath="+filepath.Join(dir, e.Name()), "cronomicon-run")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
		_ = cmd.Run()
		cancel()
		asked++
	}
	return asked
}

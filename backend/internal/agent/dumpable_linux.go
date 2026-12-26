//go:build linux

package agent

import "syscall"

// prSetDumpable is prctl(2)'s PR_SET_DUMPABLE (linux/prctl.h).
const prSetDumpable = 4

// MakeUndumpable marks the agent's process not dumpable (RK-16): the kernel
// then writes no core of it, and /proc/<pid>/environ, maps and mem belong to
// root, so a job's process, which runs as the same user, cannot read the
// agent's environment or memory, where the keys and secrets a run is handed
// pass. It does not carry to the processes the agent starts: the kernel
// resets it on execve, so Ansible, ssh and a job's own processes are dumpable
// again (the unit's LimitCORE=0 is what stops their cores).
func MakeUndumpable() error {
	if _, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, prSetDumpable, 0, 0); e != 0 {
		return e
	}
	return nil
}

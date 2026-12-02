package agent

import (
	"os"

	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// Where this agent writes delivered keys and secret files (2.5.7 RK-10).
// materializeKeys and materializeSecretFiles both write under keyBaseDir, so
// the report asks that same function and then what the directory is: /dev/shm
// being writable is not proof that it is memory (RK0 item 5).

// storageDir is the directory a delivery is written under now: keyBaseDir's
// answer, or the OS temp directory it falls back to.
func storageDir() string {
	if d := keyBaseDir(); d != "" {
		return d
	}
	return os.TempDir()
}

// storageKindOf reports whether dir is memory-backed. Replaceable, so a test
// can make the agent's storage disk on a host where /dev/shm is a tmpfs.
var storageKindOf = filesystemKind

// secretStorage is the value of the report's secretStorage: memory or disk,
// for the directory a delivery would be written under now.
func secretStorage() string {
	return storageKindOf(storageDir())
}

// deliveryDir is the agent's own refusal (RK-10): when the run's agency
// refuses runners without memory-backed storage, a delivered key or
// secret file is written to memory or not at all, whatever the agent last
// reported. It returns the directory to write under, or an error naming the
// switch.
func deliveryDir(requireMemory bool) (string, error) {
	dir := keyBaseDir()
	if !requireMemory {
		return dir, nil
	}
	where := dir
	if where == "" {
		where = os.TempDir()
	}
	if storageKindOf(where) != runnerproto.StorageMemory {
		return "", &storageRefusedError{dir: where}
	}
	return dir, nil
}

// storageRefusedError is a delivery the agent would not write: its agency (or
// the installation) refuses runners without memory-backed storage, and the
// directory it would write to is not memory.
type storageRefusedError struct{ dir string }

func (e *storageRefusedError) Error() string {
	return "this runner's agency refuses runners without memory-backed storage, and the directory this agent writes " +
		"delivered keys and secret files to (" + e.dir + ") is not memory-backed: nothing was written and the run did not start. " +
		"Make /dev/shm a writable tmpfs for the agent, or have a runner with memory-backed storage take the job"
}

// ReasonStorageRefused is the run's status reason when the agent refused to
// write a delivery to disk (RK-10).
const ReasonStorageRefused = "storage_refused"

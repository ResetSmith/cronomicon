//go:build linux

package agent

import (
	"syscall"

	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// The two memory-backed filesystems (statfs(2)'s f_type): tmpfs and ramfs.
const (
	tmpfsMagic = 0x01021994
	ramfsMagic = 0x858458f6
)

// filesystemKind is memory when dir is on a tmpfs or a ramfs, disk otherwise,
// and disk when it cannot be asked.
func filesystemKind(dir string) string {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return runnerproto.StorageDisk
	}
	switch uint32(st.Type) { //nolint:gosec,unconvert // the magic numbers are 32-bit; the field is int64 or int32 by architecture
	case tmpfsMagic, ramfsMagic:
		return runnerproto.StorageMemory
	}
	return runnerproto.StorageDisk
}

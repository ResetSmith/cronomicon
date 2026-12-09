//go:build !linux

package agent

import "github.com/ResetSmith/cronomicon/internal/runnerproto"

// filesystemKind: an agent that is not on Linux does not ask, and reports
// disk (RK0 item 5).
func filesystemKind(string) string { return runnerproto.StorageDisk }

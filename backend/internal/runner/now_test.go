package runner

import "github.com/ResetSmith/cronomicon/internal/timetext"

// now is the current moment as stored text, for the tests' fixtures. The
// package's own helper of this name went in 2.7.2 (B4): production code calls
// timetext.Now(); the tests keep the short name.
func now() string { return timetext.Now() }

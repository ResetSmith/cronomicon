// Package all registers every SSH certificate issuer kind. Import it (blank)
// from any package that looks a kind up.
package all

import (
	_ "github.com/ResetSmith/cronomicon/internal/sshca/builtin"
	_ "github.com/ResetSmith/cronomicon/internal/sshca/hashicorp"
)

package runner

import (
	"encoding/json"
	"regexp"
	"sort"

	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// The toolchains report's read half (2.5.7 RK-9). The report is stored
// verbatim on runners.toolchains for the Runners page, as it always was; from
// protocol 15 two of its fields are also copied to columns the server
// decides with: secretStorage (runners.secret_storage, read by the claim) and
// features (runners.features). The agent's word, validated so a bad value
// never fails a registration: storage that is neither memory nor disk is
// NULL, which the claim reads as disk; a feature that is not a plain name is
// dropped.

// featureNameRE is a feature's shape: lower-case words joined by hyphens.
var featureNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// maxFeatures bounds what one report may declare.
const maxFeatures = 64

// reportColumns reads the two decided-on fields from a toolchains report.
// storage is nil (NULL) unless the report says memory or disk; features is a
// JSON list, "[]" for none.
func reportColumns(toolchains json.RawMessage) (storage any, features string) {
	var r struct {
		SecretStorage string   `json:"secretStorage"`
		Features      []string `json:"features"`
	}
	features = "[]"
	if len(toolchains) == 0 || json.Unmarshal(toolchains, &r) != nil {
		return nil, features
	}
	switch r.SecretStorage {
	case runnerproto.StorageMemory, runnerproto.StorageDisk:
		storage = r.SecretStorage
	}
	seen := map[string]bool{}
	var kept []string
	for _, f := range r.Features {
		if featureNameRE.MatchString(f) && !seen[f] && len(kept) < maxFeatures {
			seen[f] = true
			kept = append(kept, f)
		}
	}
	if len(kept) > 0 {
		sort.Strings(kept)
		b, _ := json.Marshal(kept)
		features = string(b)
	}
	return storage, features
}

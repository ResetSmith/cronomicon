package gitlab

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 2.5.8 SC-19: a setup run is written with the job name
// "cronomicon:setup:<action>"; no job may hold a name starting "cronomicon:".
func TestAJobNameStartingCronomiconIsReserved(t *testing.T) {
	p := filepath.Join(t.TempDir(), "job.yaml")
	_ = os.WriteFile(p, []byte("apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: \"cronomicon:setup:prepare\"\nspec:\n  run_type: bash\n  command: echo hi\n"), 0o644)
	errs, _, err := ValidateFile(p)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range errs {
		if e.Field == "metadata.name" && strings.Contains(e.Message, "reserved") {
			found = true
		}
	}
	if !found {
		t.Errorf("no refusal: %v", errs)
	}
}

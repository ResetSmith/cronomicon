package gitlab

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTheVaultTokenIsAWarningNeverAnError: 2.5.7 RK-21. A job that still
// requires `vault` passes validation (sync and `cronomicon validate` share the
// validator) with a warning naming spec.vault_password_secret; louder when the
// job names no password, whose runs now fail.
func TestTheVaultTokenIsAWarningNeverAnError(t *testing.T) {
	job := func(extra string) string {
		return "apiVersion: cronomicon.io/v1\nkind: Job\nmetadata:\n  name: play\nspec:\n  type: ansible\n  scope: web\n" +
			"  script: site.yml\n  requires: [vault]\n" + extra
	}
	for what, c := range map[string]struct {
		body  string
		loud  bool
		quiet bool
	}{
		"no password":    {job(""), true, false},
		"one password":   {job("  vault_password_secret: VAULT_PW\n"), false, false},
		"no vault token": {strings.Replace(job(""), "  requires: [vault]\n", "", 1), false, true},
	} {
		path := filepath.Join(t.TempDir(), "play.yaml")
		if err := os.WriteFile(path, []byte(c.body), 0o600); err != nil {
			t.Fatal(err)
		}
		errs, warnings, err := ValidateFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range errs {
			if e.Field == "spec.requires" {
				t.Errorf("%s: the vault token is an error: %+v", what, e)
			}
		}
		var w string
		for _, x := range warnings {
			if x.Field == "spec.requires" {
				w = x.Message
			}
		}
		switch {
		case c.quiet && w != "":
			t.Errorf("%s: warned: %s", what, w)
		case !c.quiet && !strings.Contains(w, "spec.vault_password_secret"):
			t.Errorf("%s: warning %q does not name spec.vault_password_secret", what, w)
		case c.loud != strings.Contains(w, "NAMES NO PASSWORD"):
			t.Errorf("%s: loudness wrong: %s", what, w)
		}
	}
}

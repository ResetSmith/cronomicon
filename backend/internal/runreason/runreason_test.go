package runreason

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestWords(t *testing.T) {
	for _, c := range []struct{ stored, want string }{
		{"", ""},
		{"runner_lost", words["runner_lost"]},
		{"conflict", words["conflict"]},
		{"host_key_unverified: web-1, web-2", "the runner has no approved host key for web-1, web-2"},
		{"host_key_unverified", "the runner has no approved host key for one of its hosts"},
		{"host_key_unverified: 50%s", "the runner has no approved host key for 50%s"},
		// A code of an agent this server does not know.
		{"some_new_code", "some new code"},
		{"timeout", "timeout"},
		// Sentences, names and all, are as written.
		{"Skipped: a run for this job is already active", "Skipped: a run for this job is already active"},
		{"Skipped: an earlier step in the workflow failed", UntakenArm}, // a row from before 2.7.2
		{"timed_out", words["timed_out"]},
		{"Waiting: no online runner in web_ops", "Waiting: no online runner in web_ops"},
		{"load_customers did not start: a run for this job is already active", "load_customers did not start: a run for this job is already active"},
		// A sub-workflow step's reason begins with the step's name, which may
		// look like a code, or be one.
		{"load_customers: importer did not start: x", "load_customers: importer did not start: x"},
		{"internal: importer did not start: x", "internal: importer did not start: x"},
		// One line, whatever an agent sent: this goes into mail.
		{"broken\r\nOpen: http://evil.example\x00\n", "broken Open: http://evil.example"},
	} {
		if got := Words(c.stored); got != c.want {
			t.Errorf("Words(%q) = %q, want %q", c.stored, got, c.want)
		}
	}
	long := Words(strings.Repeat("é x", 2000))
	if n := utf8.RuneCountInString(long); n != maxWords || !utf8.ValidString(long) {
		t.Errorf("a long reason is %d characters (valid %v), want %d", n, utf8.ValidString(long), maxWords)
	}
	if n := utf8.RuneCountInString(Words("host_key_unverified: " + strings.Repeat("h, ", 2000))); n > maxWords {
		t.Errorf("a long list of hosts is %d characters", n)
	}
	if Differs("Skipped: x") != "" || Differs("runner_lost") == "" {
		t.Error("Differs: words for a code, nothing for a sentence")
	}
	for stored, want := range map[string]string{
		"runner_lost": "runner_lost", "host_key_unverified: web-1": "host_key_unverified: web-1", "some_new_code": "some_new_code",
		"": "", "importer": "", "load_customers: importer did not start: x": "", untakenArmBefore272: "",
	} {
		if got := Code(stored); got != want {
			t.Errorf("Code(%q) = %q, want %q", stored, got, want)
		}
	}
	if !IsNote("log_not_redactable") || IsNote("runner_lost") {
		t.Error("IsNote")
	}
}

// Every sentence reads after "Reason: " and after "load did not start: ": one
// clause, no final full stop, no code left in it.
func TestEverySentenceIsAClause(t *testing.T) {
	for code := range words {
		w := Words(code)
		if w == "" || strings.HasSuffix(w, ".") || strings.Contains(w, "_") || strings.Contains(w, "%") || strings.Contains(w, "\n") {
			t.Errorf("%s: %q", code, w)
		}
	}
}

// TestEveryCodeHasWords fails on a code that can end up as a run's reason and
// has no words: one stored by a statement or handed to a writer of the reason,
// one the agent ends a run with, and every refusal the manifest and certificate
// routes answer, which the agent hands back as the run's reason
// (agent.manifestRefusal, certRefusal).
func TestEveryCodeHasWords(t *testing.T) {
	const code = `([a-z]+(?:_[a-z0-9]+)*)`
	scans := []struct {
		glob string
		res  []string
		min  int
	}{
		{"../sshexec/*.go", []string{`queued_reason *= *'` + code + `'`, `finalizeReason\([^\n]*"` + code + `"\)`, `HostKeyUnverified = "` + code + `"`}, 4},
		{"../runner/*.go", []string{`queued_reason *= *'` + code + `'`, `reason[A-Za-z]* += "` + code + `"`, `"failure", nil, 0, "` + code + `"`}, 5},
		{"../workflow/*.go", []string{`queued_reason *= *'` + code + `'`, `[rR]eason[A-Za-z]* += "([a-z]+(?:_[a-z0-9]+)+)"`}, 0},
		{"../runref/*.go", []string{`QueuedReason[A-Za-z]* = "` + code + `"`, `Code[A-Z][A-Za-z]* += "` + code + `"`}, 8},
		{"../agent/*.go", []string{`Reason[A-Z][A-Za-z]* += "` + code + `"`, `"([a-z]+(?:_[a-z0-9]+)+): " \+`}, 3},
		{"../runner/manifest.go", []string{`httpx\.Fail(?:500)?\(w, [^"\n]*"` + code + `"`}, 15},
		{"../runner/run_certificate.go", []string{`httpx\.Fail(?:500)?\(w, [^"\n]*"` + code + `"`, `Code: +"` + code + `"`}, 9},
	}
	// Answers about a request, or of a producer that refuses before there is a run.
	notReasons := map[string]string{
		"checkout_requires_agent":     "a producer's 422",
		"key_binding_requires_runner": "a producer's 422",
	}
	for _, s := range scans {
		files, _ := filepath.Glob(s.glob)
		found := map[string]bool{}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, re := range s.res {
				for _, m := range regexp.MustCompile(re).FindAllSubmatch(b, -1) {
					found[string(m[1])] = true
				}
			}
		}
		if len(found) < s.min {
			t.Errorf("%s: found %d codes, expected at least %d: the scan no longer reads what it is for (%v)", s.glob, len(found), s.min, found)
		}
		for c := range found {
			if words[c] == "" && notReasons[c] == "" {
				t.Errorf("%s: %q can be a run's reason and has no words (runreason.words)", s.glob, c)
			}
		}
	}
}

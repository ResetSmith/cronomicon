package timetext

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestNoInlineNowAsText (2.7.2 B4) fails on a new way of writing the current
// moment as text outside this package: time.Now() formatted with an RFC 3339
// layout in one expression, or SQLite's date('now'), time('now'),
// datetime('now', …) or CURRENT_TIMESTAMP / _DATE / _TIME in a statement
// (each writes "2026-12-21 14:22:05", not the stored form). A stored time is
// written one way, by Now or Of: the code compares and orders them as strings.
//
// It reads production Go only (tests write whatever their fixtures need), and
// reads bytes, not lines through a tool that might skip a file.
//
// What it does NOT catch (the review of phase 2): the two-step form,
// now := time.Now().UTC(); …; now.Format(time.RFC3339), about 30 sites, all
// of a UTC clock when checked (2026-12-21), which a later local `now` would
// turn into an offset form unseen; a layout other than time.RFC3339; and a
// .sql migration (they use strftime('%Y-%m-%dT%H:%M:%SZ', 'now'), the stored
// form, except 810's access_grants.created_at). strftime with that Z format
// is the stored form and is allowed.
var (
	inline = regexp.MustCompile(`time\.Now\(\)(\.UTC\(\))?\.Format\(time\.RFC3339`)
	sqlNow = regexp.MustCompile(`(?i)\b(datetime|date|time)\(\s*'now'|\bCURRENT_(TIMESTAMP|DATE|TIME)\b`)
)

// The guard's patterns, held to what they are meant to catch and to pass.
func TestTheGuardsPatterns(t *testing.T) {
	for _, tc := range []struct {
		line string
		bad  bool
	}{
		{"x := time.Now().UTC().Format(time.RFC3339)", true},
		{"x := time.Now().Format(time.RFC3339Nano)", true},
		{"VALUES (?, datetime('now'))", true},
		{"WHERE at < datetime('now', '-1 day')", true},
		{"SELECT date( 'now')", true},
		{"DEFAULT CURRENT_TIMESTAMP", true},
		{"WHERE d = current_date", true},
		{"x := timetext.Now()", false},
		{"strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-1 day')", false},
		{"t.UTC().Format(time.RFC3339)", false}, // a time value: Of's to write, not a "now"
		{"SELECT runtime('now')", false},        // a word that only ends in "time"
	} {
		got := inline.MatchString(tc.line) || sqlNow.MatchString(tc.line)
		if got != tc.bad {
			t.Errorf("%q: matched %v, want %v", tc.line, got, tc.bad)
		}
	}
}

func TestNoInlineNowAsText(t *testing.T) {
	var bad []string
	for _, root := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			if strings.Contains(filepath.ToSlash(path), "/internal/timetext/") {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for i, line := range strings.Split(string(b), "\n") {
				code := line
				if c := strings.Index(code, "//"); c >= 0 {
					code = code[:c] // a comment may name what not to do
				}
				if inline.MatchString(code) || sqlNow.MatchString(code) {
					bad = append(bad, filepath.ToSlash(path)+":"+itoa(i+1)+": "+strings.TrimSpace(line))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(bad) > 0 {
		t.Errorf("the current moment written as text outside timetext; use timetext.Now() (or Of):\n%s", strings.Join(bad, "\n"))
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

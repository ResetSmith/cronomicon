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
// layout, or SQLite's datetime('now') / CURRENT_TIMESTAMP in a statement. Each
// writes a stored time, and a stored time is written one way, by Now or Of:
// the code compares and orders them as strings.
//
// It reads production Go only (tests write whatever their fixtures need), and
// reads bytes, not lines through a tool that might skip a file.
func TestNoInlineNowAsText(t *testing.T) {
	inline := regexp.MustCompile(`time\.Now\(\)(\.UTC\(\))?\.Format\(time\.RFC3339`)
	sqlNow := regexp.MustCompile(`(?i)datetime\('now'\)|CURRENT_TIMESTAMP`)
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

package timetext

import (
	"strings"
	"testing"
	"time"
)

func TestOfIsUTCToTheSecond(t *testing.T) {
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Skip("no zone data")
	}
	in := time.Date(2026, 12, 21, 6, 22, 5, 999_000_000, la)
	if got := Of(in); got != "2026-12-21T14:22:05Z" {
		t.Errorf("Of = %q, want 2026-12-21T14:22:05Z (UTC, no fraction)", got)
	}
}

func TestNowParsesBackAndIsUTC(t *testing.T) {
	s := Now()
	if !strings.HasSuffix(s, "Z") || strings.Contains(s, ".") {
		t.Errorf("Now = %q, want UTC to the second", s)
	}
	if _, err := time.Parse(Layout, s); err != nil {
		t.Errorf("Now = %q does not parse with Layout: %v", s, err)
	}
}

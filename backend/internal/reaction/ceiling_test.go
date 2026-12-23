package reaction

import "testing"

func TestIntervalCeiling(t *testing.T) {
	for _, tc := range []struct {
		days    int
		seconds int
		ok      bool
	}{
		{90, 90 * 86400, true},
		{30, 30 * 86400, true},
		{1, 86400, true},
		{0, 0, false},  // runs kept forever: nothing is pruned, no ceiling
		{-1, 0, false}, // never stored (validate refuses it), read as "no window"
	} {
		got, ok := IntervalCeiling(tc.days)
		if got != tc.seconds || ok != tc.ok {
			t.Errorf("IntervalCeiling(%d) = (%d, %v), want (%d, %v)", tc.days, got, ok, tc.seconds, tc.ok)
		}
	}
}

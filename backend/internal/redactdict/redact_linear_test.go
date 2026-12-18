package redactdict

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// The review of 2.7.0: the single-pass Redact checked every match against
// every stretch found so far, so a line repeating a short secret was
// quadratic (160k matches in a 1 MiB line took two minutes). One sweep per
// value keeps it linear.
func TestRedactOfALongLineOfRepeatsIsFast(t *testing.T) {
	d := FromValues([]string{"s3cr3"})
	line := bytes.Repeat([]byte("s3cr3,"), (1<<20)/6)
	start := time.Now()
	out := d.Redact(line)
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("1 MiB line took %v", took)
	}
	if bytes.Contains(out, []byte("s3cr3")) {
		t.Fatal("a value was left in clear")
	}
	if got, want := bytes.Count(out, []byte(Mask)), (1<<20)/6; got != want {
		t.Fatalf("masks = %d, want %d", got, want)
	}
}

// Two values that partly overlap, many times over, with a third inside the
// first: still linear, and every stretch masked whole.
func TestRedactOfManyOverlapsIsFastAndWhole(t *testing.T) {
	d := FromValues([]string{"abcdef", "defghi", "bcd"})
	line := []byte(strings.Repeat("abcdefghi|", (1<<20)/10))
	start := time.Now()
	out := d.Redact(line)
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("took %v", took)
	}
	if got, want := string(out[:len(Mask)+1]), Mask+"|"; got != want {
		t.Fatalf("first stretch = %q, want %q", got, want)
	}
	for _, v := range []string{"abc", "def", "ghi", "bcd"} {
		if bytes.Contains(out, []byte(v)) {
			t.Fatalf("%q left in clear", v)
		}
	}
}

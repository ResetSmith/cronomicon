package redactdict

import (
	"bytes"
	"math/rand"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// oracleRedact is Redact as 2.7.0 first wrote it (every match checked against
// every stretch found so far): slow, and kept here only as the statement of
// the rules the one-sweep merge must follow.
func (d *Dictionary) oracleRedact(p []byte) []byte {
	var spans []span
	for i, v := range d.values {
		if v == "" {
			continue
		}
		vb := []byte(v)
		for from := 0; from <= len(p)-len(vb); {
			k := bytes.Index(p[from:], vb)
			if k < 0 {
				break
			}
			start := from + k
			from = start + len(vb)
			spans = oracleAddSpan(spans, start, from, i)
		}
	}
	if len(spans) == 0 {
		return p
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	out := make([]byte, 0, len(p))
	at := 0
	for _, sp := range spans {
		out = append(out, p[at:sp.start]...)
		out = append(out, d.maskFor(sp.values)...)
		at = sp.end
	}
	return append(out, p[at:]...)
}

func oracleAddSpan(spans []span, start, end, i int) []span {
	for _, sp := range spans {
		if start >= sp.start && end <= sp.end {
			return spans
		}
	}
	merged := span{start: start, end: end, values: []int{i}}
	kept := spans[:0]
	for _, sp := range spans {
		if start < sp.end && sp.start < end {
			merged.start = min(merged.start, sp.start)
			merged.end = max(merged.end, sp.end)
			merged.values = append(append([]int{}, sp.values...), merged.values...)
			continue
		}
		kept = append(kept, sp)
	}
	return append(kept, merged)
}

var namedMask = regexp.MustCompile(`\[REDACTED:([^\]]*)\]`)

// sortNames puts the names inside each named mask in order: the sweep may list
// a stretch's names in another order than the oracle when three or more
// matches overlap; which names, and what is masked, must not differ.
func sortNames(s string) string {
	return namedMask.ReplaceAllStringFunc(s, func(m string) string {
		names := strings.Split(namedMask.FindStringSubmatch(m)[1], ", ")
		sort.Strings(names)
		return "[REDACTED:" + strings.Join(names, ", ") + "]"
	})
}

// The one-sweep merge masks exactly what the oracle masks, byte for byte
// without names, and under the same names with them, over random texts and
// dictionaries built to overlap (a two-letter alphabet).
func TestRedactAgreesWithTheOracle(t *testing.T) {
	rng := rand.New(rand.NewSource(270))
	word := func(n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = "ab"[rng.Intn(2)]
		}
		return string(b)
	}
	for trial := range 20000 {
		nv := 1 + rng.Intn(3)
		seen := map[string]bool{}
		var vals []string
		for len(vals) < nv {
			v := word(minLen + rng.Intn(4))
			if !seen[v] {
				seen[v] = true
				vals = append(vals, v)
			}
		}
		text := []byte(word(rng.Intn(80)))

		plain := FromValues(vals)
		if got, want := plain.Redact(text), plain.oracleRedact(text); !bytes.Equal(got, want) {
			t.Fatalf("trial %d, values %q, text %q:\n got %q\nwant %q", trial, vals, text, got, want)
		}

		named := FromValues(vals)
		named.names = make([][]string, len(named.values))
		for i := range named.values {
			named.names[i] = []string{"N" + named.values[i]}
		}
		if got, want := sortNames(string(named.Redact(text))), sortNames(string(named.oracleRedact(text))); got != want {
			t.Fatalf("trial %d (named), values %q, text %q:\n got %q\nwant %q", trial, vals, text, got, want)
		}
	}
}

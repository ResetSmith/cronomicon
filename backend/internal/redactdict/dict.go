// Package redactdict is the process-wide redaction dictionary (AM-4a,
// the audit-redaction plan): every value the server can know is
// secret, regardless of scope, so that a masker with no per-run context — the
// audit writers — can still scrub it.
//
// It is the second consumer of one set of rules. runner.NewRedactor builds a
// per-run dictionary (this set narrowed to a scope, plus the dispatch-time
// values only that run knows: Vault-sourced secrets, delivered SSH keys). Both
// use Skip/AddValue/Mask from here so they cannot drift on what counts as a
// secret.
//
// Imports secrets, config, metrics and the leaf auditlog (for the installer's
// self-audit row); imported by runner and main. It must never import settings
// or sshkeys — those are the writers whose changes invalidate it, and they
// reach it through secrets.RedactionSourceChanged.
package redactdict

import (
	"bytes"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// Mask is the replacement text for a value with no name to show.
const Mask = "[REDACTED]"

// A named value is masked as NamedPrefix + its names + NamedSuffix (2.7.0):
// "[REDACTED:DB_PASSWORD]". The prefix is Mask's own beginning on purpose, so
// a search for "[REDACTED" finds both forms.
const (
	NamedPrefix = "[REDACTED:"
	NamedSuffix = "]"
)

// maxNames is how many names one mask lists before "+N more". A password
// reused across many secrets would otherwise print them all on every match.
const maxNames = 3

// maxNameLen bounds one name inside a mask.
const maxNameLen = 80

// minLen: values shorter than this are never added. Short values cause
// false-positive scrambling of normal text; the residual (a genuine secret
// under 5 chars is not masked) is intentional and accepted (V1.1-9).
const minLen = 5

// commonLiterals are non-sensitive runtime tokens that must never enter a
// dictionary even if a secret happens to equal one — they would otherwise
// scramble ordinary text (V1.1-9). Lowercased; matched case-insensitively.
var commonLiterals = map[string]struct{}{
	"true": {}, "false": {}, "null": {}, "none": {}, "nil": {},
	"trace": {}, "debug": {}, "info": {}, "warn": {}, "warning": {}, "error": {}, "fatal": {},
	"prod": {}, "production": {}, "dev": {}, "development": {}, "stage": {}, "staging": {}, "test": {}, "testing": {},
	"local": {}, "localhost": {}, "default": {}, "unknown": {},
	"enabled": {}, "disabled": {}, "active": {}, "inactive": {}, "online": {}, "offline": {},
}

// Skip reports whether a candidate value is too short or too common to safely
// add to a dictionary (V1.1-9).
func Skip(v string) bool {
	if len(v) < minLen {
		return true
	}
	_, common := commonLiterals[strings.ToLower(strings.TrimSpace(v))]
	return common
}

// AddValue appends v to vals (when not skipped) and — for a multi-line value
// such as a PEM private key — ALSO each of its lines (PP-B4a). Redaction runs
// per single log line, so a multi-line secret echoed by a job would never match
// as one blob; adding the discriminating lines (the long, unique base64 body
// lines) lets a line-by-line redactor mask it. Trivial fragments are dropped
// via Skip.
func AddValue(vals []string, v string) []string {
	if v == "" {
		return vals
	}
	if !Skip(v) {
		vals = append(vals, v)
	}
	if strings.ContainsAny(v, "\r\n") {
		for _, line := range strings.FieldsFunc(v, func(r rune) bool { return r == '\n' || r == '\r' }) {
			line = strings.TrimSpace(line)
			if line != "" && !Skip(line) {
				vals = append(vals, line)
			}
		}
	}
	return vals
}

// Entry is one value to mask and, optionally, the name it is known by (2.7.0):
// a stored secret's key, or "key <label>" for an SSH key. An empty Name is an
// unnamed value, masked as Mask. Owner is the owning agency's NAME, shown only
// when one value is held under names of different agencies.
//
// Only a per-run dictionary carries names (runner.NewRedactor). The
// process-wide audit dictionary is built by New/FromValues and names nothing:
// an audit row has no run whose readers the names could be judged against.
type Entry struct {
	Value string
	Name  string
	Owner string
	// Fragment marks a LINE of a multi-line value (AddEntry). A line shared by
	// more than one named row is not named: "-----BEGIN OPENSSH PRIVATE
	// KEY-----" is a line of every stored key, and would print all their labels.
	Fragment bool
}

// AddEntry is AddValue for a named value: the whole value (when not skipped)
// and, for a multi-line one, each of its lines as a Fragment of the same name.
func AddEntry(entries []Entry, e Entry) []Entry {
	for _, v := range AddValue(nil, e.Value) {
		entries = append(entries, Entry{Value: v, Name: e.Name, Owner: e.Owner, Fragment: v != e.Value})
	}
	return entries
}

// cleanName makes a stored name safe inside a mask: no control characters, no
// brackets (a name must not be able to close the mask or open another), and a
// bounded length. It returns "" for a name with nothing left to show.
func cleanName(name string) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.TrimSpace(name) {
		switch {
		case unicode.IsControl(r):
			continue
		case r == '[':
			r = '('
		case r == ']':
			r = ')'
		}
		if n == maxNameLen {
			b.WriteString("…")
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// Dictionary is an immutable, longest-first ordered set of values to mask.
type Dictionary struct {
	values []string
	// names[i] are the names values[i] is shown under, in order; nil for an
	// unnamed value. Nil altogether for a dictionary built without names.
	names [][]string
}

// New builds a Dictionary from raw candidate values, applying AddValue to each
// and ordering longest-first so greedy replacement masks superstrings before
// substrings.
func New(raw ...string) *Dictionary {
	var vals []string
	for _, v := range raw {
		vals = AddValue(vals, v)
	}
	return FromValues(vals)
}

// FromValues wraps values that have ALREADY been through AddValue (a caller
// composing a base set with per-run extras). It sorts; it does not filter.
func FromValues(vals []string) *Dictionary {
	out := make([]string, len(vals))
	copy(out, vals)
	sort.SliceStable(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return &Dictionary{values: out}
}

// FromEntries is FromValues for entries that have ALREADY been through
// AddEntry. Each distinct value appears once, under every name it was given:
// the same value held by two secrets shows both. A name is qualified by its
// owner, "NAME (Agency)", only when the value's names belong to different
// owners.
func FromEntries(entries []Entry) *Dictionary {
	type named struct{ name, owner string }
	type group struct {
		value    string
		names    []named
		fragment bool
	}
	index := map[string]int{}
	var groups []group
	for _, e := range entries {
		i, ok := index[e.Value]
		if !ok {
			i = len(groups)
			index[e.Value] = i
			groups = append(groups, group{value: e.Value})
		}
		g := &groups[i]
		name := cleanName(e.Name)
		if name == "" {
			continue
		}
		g.fragment = g.fragment || e.Fragment
		n := named{name: name, owner: cleanName(e.Owner)}
		seen := false
		for _, have := range g.names {
			if have == n {
				seen = true
				break
			}
		}
		if !seen {
			g.names = append(g.names, n)
		}
	}
	sort.SliceStable(groups, func(i, j int) bool { return len(groups[i].value) > len(groups[j].value) })

	d := &Dictionary{values: make([]string, len(groups)), names: make([][]string, len(groups))}
	for i, g := range groups {
		d.values[i] = g.value
		if len(g.names) == 0 || (g.fragment && len(g.names) > 1) {
			continue
		}
		owners := map[string]struct{}{}
		for _, n := range g.names {
			owners[n.owner] = struct{}{}
		}
		var shown []string
		for _, n := range g.names {
			label := n.name
			if len(owners) > 1 && n.owner != "" {
				label += " (" + n.owner + ")"
			}
			dup := false
			for _, have := range shown {
				if have == label {
					dup = true
					break
				}
			}
			if !dup {
				shown = append(shown, label)
			}
		}
		sort.Strings(shown)
		d.names[i] = shown
	}
	return d
}

// Len is the number of values, for the size gauge and tests.
func (d *Dictionary) Len() int {
	if d == nil {
		return 0
	}
	return len(d.values)
}

// Values returns a copy of the ordered values, for composing a per-run
// dictionary on top. Never log them (S7).
func (d *Dictionary) Values() []string {
	if d == nil {
		return nil
	}
	out := make([]string, len(d.values))
	copy(out, d.values)
	return out
}

// span is one stretch of the ORIGINAL text to mask, and the values found in it.
type span struct {
	start, end int
	values     []int
}

// Redact replaces every known value in p with its mask: Mask, or the named
// form when the dictionary knows a name for it. Returns the redacted bytes;
// never logs the original (S7). A nil Dictionary masks nothing.
//
// The matches are all found on the ORIGINAL text and the output is built once
// (2.7.0). Replacing value after value over text already masked, as this did
// while every mask was the same word, would mask INSIDE a mask as soon as one
// secret's value is part of another's name. Longest value first, as before: a
// value inside a longer match is part of that match and adds no name; two
// matches that partly overlap are masked as one stretch, under both names
// (the sequential replace left the second one's tail in clear).
func (d *Dictionary) Redact(p []byte) []byte {
	if d == nil || len(d.values) == 0 || len(p) == 0 {
		return p
	}
	// spans stays sorted by start and disjoint. Each value's matches come out
	// of bytes.Index in order and do not overlap one another, so a value's
	// matches are merged into the spans in ONE sweep: linear per value that
	// matched, where checking every match against every span found so far was
	// quadratic in the matches (a 1 MiB line repeating a short secret held the
	// log ingest for minutes; the review of 2.7.0).
	var spans []span
	var starts []int
	for i, v := range d.values {
		if v == "" {
			continue
		}
		vb := []byte(v)
		starts = starts[:0]
		for from := 0; from <= len(p)-len(vb); {
			k := bytes.Index(p[from:], vb)
			if k < 0 {
				break
			}
			start := from + k
			starts = append(starts, start)
			from = start + len(vb)
		}
		if len(starts) > 0 {
			spans = mergeMatches(spans, starts, len(vb), i)
		}
	}
	if len(spans) == 0 {
		return p
	}
	out := make([]byte, 0, len(p)+len(spans)*len(Mask))
	at := 0
	for _, sp := range spans {
		out = append(out, p[at:sp.start]...)
		out = append(out, d.maskFor(sp.values)...)
		at = sp.end
	}
	return append(out, p[at:]...)
}

// mergeMatches adds value i's matches (starts, each n bytes long, in order and
// not overlapping) to spans (sorted by start, disjoint), and returns the new
// sorted, disjoint spans. The rules are Redact's: a match that lies inside a
// stretch already found adds nothing (a longer value's match holds it, values
// being longest first); a match that partly overlaps one is merged with it,
// and the stretch carries both values. At an equal start the stretch already
// found goes first, so a match inside it is dropped rather than merged.
func mergeMatches(spans []span, starts []int, n, i int) []span {
	out := make([]span, 0, len(spans)+len(starts))
	// cur: the last stretch out holds value i (it is then its last value).
	cur := false
	si, mi := 0, 0
	for si < len(spans) || mi < len(starts) {
		if si < len(spans) && (mi >= len(starts) || spans[si].start <= starts[mi]) {
			sp := spans[si]
			si++
			if k := len(out) - 1; k >= 0 && sp.start < out[k].end {
				last := &out[k]
				last.end = max(last.end, sp.end)
				vals := make([]int, 0, len(last.values)+len(sp.values))
				if cur {
					vals = append(append(append(vals, last.values[:len(last.values)-1]...), sp.values...), i)
				} else {
					vals = append(append(vals, last.values...), sp.values...)
				}
				last.values = vals
				continue
			}
			out = append(out, sp)
			cur = false
			continue
		}
		start, end := starts[mi], starts[mi]+n
		mi++
		if k := len(out) - 1; k >= 0 && start < out[k].end {
			last := &out[k]
			if end <= last.end {
				continue // inside a stretch already found
			}
			last.end = end
			if !cur {
				last.values = append(append(make([]int, 0, len(last.values)+1), last.values...), i)
				cur = true
			}
			continue
		}
		out = append(out, span{start: start, end: end, values: []int{i}})
		cur = true
	}
	return out
}

// maskFor is the mask of one stretch: the names of the values found in it, at
// most maxNames of them, or Mask when none has a name.
func (d *Dictionary) maskFor(values []int) string {
	if d.names == nil {
		return Mask
	}
	var names []string
	for _, i := range values {
		for _, n := range d.names[i] {
			dup := false
			for _, have := range names {
				if have == n {
					dup = true
					break
				}
			}
			if !dup {
				names = append(names, n)
			}
		}
	}
	if len(names) == 0 {
		return Mask
	}
	more := ""
	if len(names) > maxNames {
		more = ", +" + strconv.Itoa(len(names)-maxNames) + " more"
		names = names[:maxNames]
	}
	return NamedPrefix + strings.Join(names, ", ") + more + NamedSuffix
}

// RedactString is Redact over a string.
func (d *Dictionary) RedactString(s string) string {
	if d == nil || len(d.values) == 0 || s == "" {
		return s
	}
	return string(d.Redact([]byte(s)))
}

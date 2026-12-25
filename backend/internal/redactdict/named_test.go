package redactdict

import (
	"strings"
	"testing"
)

// 2.7.0: a value the dictionary knows by name is masked under it.

func entries(es ...Entry) []Entry {
	var out []Entry
	for _, e := range es {
		out = AddEntry(out, e)
	}
	return out
}

func TestNamedValueIsMaskedUnderItsName(t *testing.T) {
	d := FromEntries(entries(
		Entry{Value: "s3cr3t-db-pass", Name: "DB_PASSWORD", Owner: "Ops"},
		Entry{Value: "settings-token-1"},
	))
	got := d.RedactString("login with s3cr3t-db-pass then settings-token-1 done")
	want := "login with [REDACTED:DB_PASSWORD] then [REDACTED] done"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if !strings.HasPrefix(NamedPrefix, strings.TrimSuffix(Mask, "]")) {
		t.Fatalf("the named form must begin as the plain mask does, so one search finds both")
	}
}

// One value held by two secrets shows both; the owner only when they differ.
func TestSameValueUnderSeveralNames(t *testing.T) {
	same := FromEntries(entries(
		Entry{Value: "shared-value-1", Name: "API_TOKEN", Owner: "Ops"},
		Entry{Value: "shared-value-1", Name: "LEGACY_TOKEN", Owner: "Ops"},
		Entry{Value: "shared-value-1", Name: "API_TOKEN", Owner: "Ops"}, // the same row twice (stored and injected)
	))
	if got, want := same.RedactString("x shared-value-1 y"), "x [REDACTED:API_TOKEN, LEGACY_TOKEN] y"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	differ := FromEntries(entries(
		Entry{Value: "shared-value-1", Name: "API_TOKEN", Owner: "Ops"},
		Entry{Value: "shared-value-1", Name: "API_TOKEN", Owner: "Administration"},
	))
	if got, want := differ.RedactString("shared-value-1"), "[REDACTED:API_TOKEN (Administration), API_TOKEN (Ops)]"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// A named row and an unnamed source of the same value: the name is shown.
	mixed := FromEntries(entries(Entry{Value: "shared-value-1"}, Entry{Value: "shared-value-1", Name: "API_TOKEN"}))
	if got, want := mixed.RedactString("shared-value-1"), "[REDACTED:API_TOKEN]"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestNameListIsCapped(t *testing.T) {
	var es []Entry
	for _, n := range []string{"A_KEY", "B_KEY", "C_KEY", "D_KEY", "E_KEY"} {
		es = append(es, Entry{Value: "reused-password", Name: n})
	}
	got := FromEntries(entries(es...)).RedactString("reused-password")
	if want := "[REDACTED:A_KEY, B_KEY, C_KEY, +2 more]"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// A line every stored key shares names none of them; a line only one key has
// names that key.
func TestSharedKeyLineIsNotNamed(t *testing.T) {
	const head = "-----BEGIN OPENSSH PRIVATE KEY-----"
	a := head + "\nAAAAbodyOfKeyNumberOne111\n-----END OPENSSH PRIVATE KEY-----"
	b := head + "\nBBBBbodyOfKeyNumberTwo222\n-----END OPENSSH PRIVATE KEY-----"
	d := FromEntries(entries(Entry{Value: a, Name: "key deploy"}, Entry{Value: b, Name: "key backup"}))

	if got := d.RedactString(head); got != Mask {
		t.Fatalf("a line of every key: got %q, want the plain mask", got)
	}
	if got, want := d.RedactString("AAAAbodyOfKeyNumberOne111"), "[REDACTED:key deploy]"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got, want := d.RedactString("BBBBbodyOfKeyNumberTwo222"), "[REDACTED:key backup]"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// The reason the matching is one pass over the original text: a secret whose
// value is part of another secret's NAME must not be masked inside the mask.
func TestAValueThatIsPartOfAnotherNameIsNotMaskedInsideTheMask(t *testing.T) {
	d := FromEntries(entries(
		Entry{Value: "the-long-secret-value", Name: "deploy-token"},
		Entry{Value: "deploy", Name: "ENV_NAME"},
		Entry{Value: "REDACTED", Name: "ODD_ONE"},
	))
	got := d.RedactString("a the-long-secret-value b")
	if want := "a [REDACTED:deploy-token] b"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got, want := d.RedactString("deploy"), "[REDACTED:ENV_NAME]"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// A shorter value inside a longer match adds no name; two matches that partly
// overlap are one stretch under both names, with nothing of either left over.
func TestContainedAndOverlappingMatches(t *testing.T) {
	d := FromEntries(entries(
		Entry{Value: "abcdefghij", Name: "LONG"},
		Entry{Value: "cdefg", Name: "INNER"},
		Entry{Value: "hijklmn", Name: "TAIL"},
	))
	if got, want := d.RedactString("<abcdefghij>"), "<[REDACTED:LONG]>"; got != want {
		t.Fatalf("contained: got %q, want %q", got, want)
	}
	got := d.RedactString("<abcdefghijklmn>")
	if want := "<[REDACTED:LONG, TAIL]>"; got != want {
		t.Fatalf("overlapping: got %q, want %q", got, want)
	}
	if strings.Contains(got, "klmn") {
		t.Fatalf("the second value's tail is in clear: %q", got)
	}
}

// A stored name cannot close the mask, open another or carry a line break.
func TestNamesAreMadeSafe(t *testing.T) {
	d := FromEntries(entries(Entry{Value: "value-one-two", Name: "odd]name[\nx\x1b[0m"}))
	got := d.RedactString("value-one-two")
	if want := "[REDACTED:odd)name(x(0m]"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	long := FromEntries(entries(Entry{Value: "value-one-two", Name: strings.Repeat("n", 200)}))
	if got := long.RedactString("value-one-two"); len([]rune(got)) > len(NamedPrefix)+maxNameLen+2 {
		t.Fatalf("a name is not bounded: %d runes", len([]rune(got)))
	}
}

// The dictionary with no names (the audit stream's) is what it was.
func TestUnnamedDictionaryIsUnchanged(t *testing.T) {
	d := fromRaw("supersecret", "password123", "SECRETLONG", "SECRET")
	cases := map[string]string{
		"a supersecret b password123":  "a [REDACTED] b [REDACTED]",
		"SECRETLONG and SECRET":        "[REDACTED] and [REDACTED]",
		"supersecretsupersecret":       "[REDACTED][REDACTED]",
		"nothing here":                 "nothing here",
		"":                             "",
		"password123password123 tail":  "[REDACTED][REDACTED] tail",
		"xSECRETLONGx SECRETx SECRETL": "x[REDACTED]x [REDACTED]x [REDACTED]L",
	}
	for in, want := range cases {
		if got := d.RedactString(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	if got := FromEntries(entries(Entry{Value: "supersecret"})).RedactString("supersecret"); got != Mask {
		t.Fatalf("entries with no name: got %q", got)
	}
}

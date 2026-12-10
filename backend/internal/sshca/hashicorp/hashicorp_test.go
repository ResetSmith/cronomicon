package hashicorp

import (
	"testing"

	"github.com/ResetSmith/cronomicon/internal/sshca"
)

// SC-6: the store's serial is hexadecimal with no leading zeros (15 digits
// seen as well as 16), may exceed 2^63, and is compared as an unsigned
// 64-bit number, never as text or signed.
func TestParseSerial(t *testing.T) {
	for in, want := range map[string]uint64{
		"c73f26d2340276aa":        0xc73f26d2340276aa,
		"73f26d2340276aa":         0x073f26d2340276aa,
		"ffffffffffffffff":        ^uint64(0),
		"c7:3f:26:d2:34:02:76:aa": 0xc73f26d2340276aa,
		"C7-3F-26-D2-34-02-76-AA": 0xc73f26d2340276aa,
		"1":                       1,
	} {
		got, err := ParseSerial(in)
		if err != nil || got != want {
			t.Errorf("%q: %x %v, want %x", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "10000000000000000", "-1", "zz", "12 34"} {
		if _, err := ParseSerial(bad); err == nil {
			t.Errorf("%q read as a serial", bad)
		}
	}
}

func TestValidate(t *testing.T) {
	k, err := sshca.Lookup(sshca.KindHashicorp)
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Validate(map[string]string{"mount": "ssh/agency-a", "role": "cronomicon"}); err != nil {
		t.Errorf("a nested mount: %v", err)
	}
	for name, s := range map[string]map[string]string{
		"no role":       {"mount": "ssh"},
		"no mount":      {"role": "r"},
		"an extra key":  {"mount": "ssh", "role": "r", "issuer_ref": "x"},
		"a .. segment":  {"mount": "ssh/..", "role": "r"},
		"a leading /":   {"mount": "/ssh", "role": "r"},
		"auth":          {"mount": "auth/approle", "role": "r"},
		"a role with /": {"mount": "ssh", "role": "a/b"},
	} {
		if err := k.Validate(s); err == nil {
			t.Errorf("%s: valid", name)
		}
	}
	if _, err := k.New(sshca.Config{Settings: map[string]string{"mount": "ssh", "role": "r"}}); err == nil {
		t.Error("built with no store")
	}
}

package logarchive

import (
	"strings"
	"testing"
)

// TestResolveCreds_Static verifies that when both the access key and secret
// key are configured, ResolveCreds picks static V4 credentials. (V1.1-11)
func TestResolveCreds_Static(t *testing.T) {
	creds, mode := ResolveCreds("AKIAEXAMPLE", "secretexample")
	if creds == nil {
		t.Fatal("expected non-nil credentials")
	}
	if mode != "static" {
		t.Fatalf("expected mode %q, got %q", "static", mode)
	}
}

// TestResolveCreds_AmbientWhenMissing verifies that when either key is
// missing, ResolveCreds falls back to the ambient AWS credential chain. The
// test stays offline: it only asserts the selection branch and that the
// credentials object is non-nil — it never calls AWS/IMDS. (V1.1-11)
func TestResolveCreds_AmbientWhenMissing(t *testing.T) {
	cases := []struct {
		name      string
		accessKey string
		secretKey string
	}{
		{name: "both empty", accessKey: "", secretKey: ""},
		{name: "only access key", accessKey: "AKIAEXAMPLE", secretKey: ""},
		{name: "only secret key", accessKey: "", secretKey: "secretexample"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			creds, mode := ResolveCreds(tc.accessKey, tc.secretKey)
			if creds == nil {
				t.Fatal("expected non-nil credentials")
			}
			if !strings.Contains(mode, "ambient") || !strings.Contains(mode, "chain") {
				t.Fatalf("expected ambient chain mode, got %q", mode)
			}
		})
	}
}

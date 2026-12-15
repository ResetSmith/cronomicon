package gitlab

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	plumbing "github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/transport"
	gogithttp "github.com/go-git/go-git/v5/plumbing/transport/http"
)

// 2.6.1 HO-12: a GitHub delivery is verified by X-Hub-Signature-256, the hex
// HMAC-SHA256 of the raw body under the hook's secret. GitHub's own published
// example ("Validating webhook deliveries", read 2026-12-12) is the first case.
func TestHO6_AGitHubSignatureIsVerifiedAsGitHubPublishesIt(t *testing.T) {
	const secret, body = "It's a Secret to Everybody", "Hello, World!"
	const sig = "sha256=757107ea0eb2509fc211221cce984b8a37570b6d7586c22c46f4379c8b043e17"
	for _, c := range []struct {
		name    string
		secrets []string
		body    string
		sig     string
		want    bool
	}{
		{"GitHub's example", []string{secret}, body, sig, true},
		{"the previous secret, in a rotation's overlap", []string{"the-new-one", secret}, body, sig, true},
		{"another secret", []string{"not it"}, body, sig, false},
		{"a body changed by one byte", []string{secret}, body + " ", sig, false},
		{"no secret stored", nil, body, sig, false},
		{"no signature", []string{secret}, body, "", false},
		{"the bare hex, without sha256=", []string{secret}, body, strings.TrimPrefix(sig, "sha256="), false},
		{"sha1's header shape", []string{secret}, body, "sha1=" + strings.TrimPrefix(sig, "sha256="), false},
		{"upper-case hex", []string{secret}, body, "sha256=" + strings.ToUpper(strings.TrimPrefix(sig, "sha256=")), true},
		{"a short signature", []string{secret}, body, sig[:20], false},
		{"an empty secret is no secret", []string{""}, body, "sha256=" + strings.Repeat("0", 64), false},
	} {
		got, err := verifyGitHubSignature(c.secrets, strings.NewReader(c.body), c.sig)
		if err != nil || got != c.want {
			t.Errorf("%s: %v %v, want %v", c.name, got, err, c.want)
		}
	}
	// The bound is GitHub's payload cap: one byte over is refused as too
	// large, before any answer about the signature.
	big := bytes.Repeat([]byte("x"), MaxGitHubDelivery+1)
	if ok, err := verifyGitHubSignature([]string{secret}, bytes.NewReader(big), sig); ok || !errors.Is(err, errDeliveryTooLarge) {
		t.Errorf("a body over the cap: %v %v, want errDeliveryTooLarge", ok, err)
	}
	if _, err := verifyGitHubSignature([]string{secret}, bytes.NewReader(big[:MaxGitHubDelivery]), sig); err != nil {
		t.Errorf("a body at the cap: %v, want it read", err)
	}
}

// 2.6.1 HO-13 (question 294; ON-h): a remote that answers with a redirect is
// not followed (SU-8), and the failure names the fix instead of go-git's bare
// status. The error is go-git's own, from its HTTP transport against a server
// that redirects as GitLab does for an address without ".git".
func TestHO6_ARedirectSaysWhatToDo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/fin/defs.git/") {
			http.Redirect(w, r, "/fin/defs.git"+strings.TrimPrefix(r.URL.Path, "/fin/defs")+"?"+r.URL.RawQuery, http.StatusMovedPermanently)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	client := gogithttp.NewClient(&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }})
	ep, err := transport.NewEndpoint(srv.URL + "/fin/defs")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := client.NewUploadPackSession(ep, nil)
	if err == nil {
		_, err = sess.AdvertisedReferencesContext(context.Background())
	}
	var ue *plumbing.UnexpectedError
	if !errors.As(err, &ue) {
		t.Fatalf("go-git's answer to a redirect is %T %v, not the error the hint reads", err, err)
	}
	got := withRedirectHint(err).Error()
	for _, want := range []string{
		"answered with a redirect (status 301), which Cronomicon does not follow",
		"it points to " + srv.URL + "/fin/defs.git, so give that address instead",
		"For GitLab, end the address with .git",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the message %q does not say %q", got, want)
		}
	}
	// A redirect to another host (a proxy's sign-in page) is not offered as
	// the repository's address (the review of HO6, finding 3).
	sso := plumbing.NewUnexpectedError(&gogithttp.Err{Response: &http.Response{
		StatusCode: http.StatusFound,
		Header:     http.Header{"Location": {"https://sso.example/login?next=/fin/defs/info/refs"}},
		Request:    httptest.NewRequest(http.MethodGet, "https://git.example.org/fin/defs/info/refs?service=git-upload-pack", nil),
	}})
	if got := redirectHint(sso); !strings.Contains(got, "it points to another host, https://sso.example/login, which is not followed") ||
		strings.Contains(got, "give that address instead") || strings.Contains(got, ".git") {
		t.Errorf("a redirect to another host says %q", got)
	}
	// A redirect answered on the upload-pack POST names the repository, not the
	// path git asked for.
	post := plumbing.NewUnexpectedError(&gogithttp.Err{Response: &http.Response{
		StatusCode: http.StatusMovedPermanently,
		Header:     http.Header{"Location": {"/fin/defs.git/git-upload-pack"}},
		Request:    httptest.NewRequest(http.MethodPost, "https://git.example.org/fin/defs/git-upload-pack", nil),
	}})
	if got := redirectHint(post); !strings.Contains(got, "it points to https://git.example.org/fin/defs.git, so give that address instead") {
		t.Errorf("a redirect of the POST says %q", got)
	}

	// Any other failure is as it was.
	other := errors.New("dial tcp: connection refused")
	if withRedirectHint(other) != other {
		t.Errorf("a failure that is not a redirect was changed")
	}
	if redirectHint(plumbing.NewUnexpectedError(&gogithttp.Err{Response: &http.Response{StatusCode: 500}})) != "" {
		t.Errorf("a 500 was read as a redirect")
	}
}

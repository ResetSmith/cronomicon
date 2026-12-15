package gitlab

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// readCounter counts what a handler reads of a body.
type readCounter struct {
	r io.Reader
	n int
}

func (c *readCounter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// The three checks before a GitHub delivery's body is read (the owner,
// 2026-12-13, after the review of HO6): a declared length over the cap is 413
// and a signature header of the wrong shape the one 401, neither reading a
// byte; a body that does not arrive in time is 408.
func TestHO6_AGitHubDeliveryIsCheckedBeforeItsBodyIsRead(t *testing.T) {
	h := &Handlers{} // no repository: the path an unknown id takes
	shaped := "sha256=" + strings.Repeat("ab", 32)
	for _, c := range []struct {
		name, signature string
		length          int64
		code            int
		read            bool
	}{
		{"no signature", "", 10, http.StatusUnauthorized, false},
		{"bare hex", strings.Repeat("ab", 32), 10, http.StatusUnauthorized, false},
		{"sha1's shape", "sha1=" + strings.Repeat("ab", 20), 10, http.StatusUnauthorized, false},
		{"short", "sha256=abcd", 10, http.StatusUnauthorized, false},
		{"not hex", "sha256=" + strings.Repeat("zz", 32), 10, http.StatusUnauthorized, false},
		{"declared over the cap", shaped, MaxGitHubDelivery + 1, http.StatusRequestEntityTooLarge, false},
		{"well shaped, wrong: read, then refused", shaped, 10, http.StatusUnauthorized, true},
	} {
		body := &readCounter{r: strings.NewReader(strings.Repeat("x", 10))}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/github/repo-nope", body)
		req.SetPathValue("repoId", "repo-nope")
		req.ContentLength = c.length
		if c.signature != "" {
			req.Header.Set("X-Hub-Signature-256", c.signature)
		}
		rec := httptest.NewRecorder()
		h.WebhookGitHub(rec, req)
		if rec.Code != c.code || (body.n > 0) != c.read {
			t.Errorf("%s: %d, %d bytes read; want %d, read %v", c.name, rec.Code, body.n, c.code, c.read)
		}
	}
	// Every 401 is the same answer.
	a, b := httptest.NewRecorder(), httptest.NewRecorder()
	for i, sig := range []string{"", shaped} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/github/repo-nope", strings.NewReader("{}"))
		req.SetPathValue("repoId", "repo-nope")
		if sig != "" {
			req.Header.Set("X-Hub-Signature-256", sig)
		}
		h.WebhookGitHub([]*httptest.ResponseRecorder{a, b}[i], req)
	}
	if a.Body.String() != b.Body.String() {
		t.Errorf("a missing and a wrong signature answer differently: %q, %q", a.Body, b.Body)
	}

	// A body trickled slower than the deadline: 408, on a real connection.
	defer func(d time.Duration) { githubBodyDeadline = d }(githubBodyDeadline)
	githubBodyDeadline = 300 * time.Millisecond
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/webhooks/github/{repoId}", h.WebhookGitHub)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start := time.Now()
	fmt.Fprintf(conn, "POST /api/v1/webhooks/github/repo-nope HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\nX-Hub-Signature-256: %s\r\n\r\n0123456789", shaped)
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no answer to a trickled body: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestTimeout || time.Since(start) > 5*time.Second {
		t.Errorf("a trickled body = %d after %s, want 408 at the deadline", resp.StatusCode, time.Since(start))
	}
}

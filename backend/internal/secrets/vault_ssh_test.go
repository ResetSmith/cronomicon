package secrets

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/httpx"
)

// 2.5.8 SC-5: signing is the one write a secret store client makes, the
// recorded exception to 2.5.5's read-only stores. This pins it two ways: the
// HashiCorp client's exported methods are exactly these (a new one, a Write
// say, fails here and is a decision, not a convenience), and driving every
// one of them sends no request but a GET, except the AppRole login and
// <mount>/sign/<role> for the mounts asked (an agency has two issuer rows at
// most). A sign is sent once, never retried. The client is built as an
// agency's connection builds it (AppRole, no wrapped secret id): the one other
// write the type can send, sys/wrapping/unwrap, is the installation's client's
// alone (SecretIDWrapped), never an agency's.
func TestTheStoreClientsWritesAreTheLoginAndTheSigns(t *testing.T) {
	var (
		mu    sync.Mutex
		calls []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.URL.Path == "/v1/auth/approle/login":
			_ = json.NewEncoder(w).Encode(map[string]any{"auth": map[string]any{"client_token": "t", "lease_duration": 600}})
		case r.URL.Path == "/v1/sys/health":
			_, _ = w.Write([]byte(`{}`))
		case strings.HasSuffix(r.URL.Path, "/public_key"):
			_, _ = w.Write([]byte("ssh-ed25519 AAAA\n"))
		case r.URL.Path == "/v1/ssh-down/sign/r":
			http.Error(w, `{"errors":["upstream"]}`, http.StatusBadGateway)
		case r.URL.Path == "/v1/ssh-refuses/sign/r":
			http.Error(w, `{"errors":["setting key_id is not allowed by role"]}`, http.StatusBadRequest)
		case strings.Contains(r.URL.Path, "/sign/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"serial_number": "a1", "signed_key": "cert"}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": map[string]any{"value": "v"}}})
		}
	}))
	defer srv.Close()
	vc, err := NewVaultClientWithOptions(srv.URL, "role", "secret", VaultOptions{AuthMethod: "approle",
		Egress: httpx.EgressPolicy{AllowPrivate: true, AllowLoopback: true}})
	if err != nil {
		t.Fatal(err)
	}

	want := []string{"Fetch", "Health", "Login", "SSHCAPublicKey", "SignSSH"}
	var got []string
	ty := reflect.TypeOf(vc)
	for i := range ty.NumMethod() {
		got = append(got, ty.Method(i).Name)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the HashiCorp client's methods are %v, want %v: a new method of a store client is a decision (2.5.5 SM-8, 2.5.8 SC-5)", got, want)
	}

	hc := vc.(*httpVaultClient)
	ctx := t.Context()
	req := SSHSignRequest{PublicKey: "ssh-ed25519 AAAA", TTL: time.Minute, ValidPrincipals: []string{"deploy"}, KeyID: "k"}
	if err := hc.Login(); err != nil {
		t.Fatal(err)
	}
	_ = hc.Health()
	if _, err := hc.Fetch("secret/data/x#value"); err != nil {
		t.Fatal(err)
	}
	if _, err := hc.SSHCAPublicKey(ctx, "ssh-a"); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"ssh-a", "ssh-a-next"} {
		if _, err := hc.SignSSH(ctx, m, "cronomicon", req); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := hc.SignSSH(ctx, "ssh-down", "r", req); err == nil || errors.Is(err, ErrStoreRefused) {
		t.Errorf("a 502 on sign: %v, want an outage, not a refusal", err)
	}
	if _, err := hc.SignSSH(ctx, "ssh-refuses", "r", req); !errors.Is(err, ErrStoreRefused) || !strings.Contains(err.Error(), "key_id is not allowed") {
		t.Errorf("a 400 on sign: %v, want ErrStoreRefused with the store's words", err)
	}
	for name, bad := range map[string][2]string{"a mount with ..": {"a/../sys", "r"}, "sys": {"sys", "r"}, "a role with /": {"ssh-a", "a/b"}} {
		if _, err := hc.SignSSH(ctx, bad[0], bad[1], req); err == nil {
			t.Errorf("%s: signed", name)
		}
	}

	allowed := map[string]bool{
		"POST /v1/auth/approle/login":         true,
		"POST /v1/ssh-a/sign/cronomicon":      true,
		"POST /v1/ssh-a-next/sign/cronomicon": true,
		"POST /v1/ssh-down/sign/r":            true,
		"POST /v1/ssh-refuses/sign/r":         true,
	}
	mu.Lock()
	defer mu.Unlock()
	downs := 0
	for _, c := range calls {
		if c == "POST /v1/ssh-down/sign/r" {
			downs++
		}
		if !strings.HasPrefix(c, "GET ") && !allowed[c] {
			t.Errorf("a request that is not a GET, a login or a sign: %s", c)
		}
	}
	if downs != 1 {
		t.Errorf("a failed sign was sent %d times, want once", downs)
	}
}

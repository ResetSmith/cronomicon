package api_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 2.6.1 HO-12 and HO-17 (questions 292 and 298): a GitHub repository's
// deliveries come to POST /webhooks/github/{repoId}, verified by
// X-Hub-Signature-256 over the raw body with the repository's webhook secret
// (and the previous one in a rotation's overlap). Which route takes a
// repository's deliveries is its recorded kind: a delivery to the other is
// answered as a wrong secret is. Through the whole router, so the body limit
// is the route's own (GitHub's 25 MiB cap, not the API's 2 MiB).
func TestHO6_AGitHubRepositorysPushStartsItsSync(t *testing.T) {
	h, pool := repoGateServer(t)
	rec := gateReq(t, h, http.MethodPut, "/api/v1/agencies/ag:FIN/git-repo", gFinAdmin,
		`{"repoUrl":"http://127.0.0.1:1/fin.git","pat":"glpat-fin-1234","webhookEnabled":true,"webhookEvents":{"push":true,"mr":true,"tag":true}}`)
	var made struct{ ID, Kind string }
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &made) != nil || made.ID == "" || made.Kind != "gitlab" {
		t.Fatalf("connect: %d %s", rec.Code, rec.Body)
	}
	syncsSettled(t, pool)
	rotate := func(body string) string {
		t.Helper()
		rec := gateReq(t, h, http.MethodPost, "/api/v1/agencies/ag:FIN/git-repo/webhook-secret/rotate", gFinAdmin, body)
		var got struct {
			Secret        string
			GitlabUpdated bool
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Secret == "" || got.GitlabUpdated {
			t.Fatalf("rotate: %d %s", rec.Code, rec.Body)
		}
		return got.Secret
	}
	sign := func(secret, body string) string {
		m := hmac.New(sha256.New, []byte(secret))
		m.Write([]byte(body))
		return "sha256=" + hex.EncodeToString(m.Sum(nil))
	}
	deliver := func(repo, event, signature, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/github/"+repo, strings.NewReader(body))
		req.RemoteAddr = "192.0.2.10:40000"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "GitHub-Hookshot/abc123")
		if event != "" {
			req.Header.Set("X-GitHub-Event", event)
		}
		if signature != "" {
			req.Header.Set("X-Hub-Signature-256", signature)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	webhookSyncs := func() int {
		return count(t, pool, `SELECT COUNT(*) FROM git_sync_events WHERE repo_id = ? AND triggered_by = 'webhook'`, made.ID)
	}
	const push = `{"ref":"refs/heads/main","repository":{"full_name":"fin/defs"}}`

	// A GitLab repository: its secret, rightly signed, is refused on GitHub's
	// route, as a wrong signature is (the repository's kind decides its route).
	// A secret rotated while it was GitLab's is still the secret.
	// Connecting makes no webhook secret: the repository says so until one is
	// made, and a delivery before then is refused.
	if !strings.Contains(rec.Body.String(), `"webhookSecretSet":false`) {
		t.Errorf("a new connection says it has a webhook secret: %s", rec.Body)
	}
	if rec := gateReqWithHeader(t, h, http.MethodPost, "/api/v1/webhooks/gitlab/"+made.ID, gFinViewer, `{}`, "X-Gitlab-Token", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("a delivery before any secret = %d, want 401", rec.Code)
	}
	secret := rotate(`{"updateGitlab":false}`)
	if rec := gateReq(t, h, http.MethodGet, "/api/v1/agencies/ag:FIN/git-repo", gFinAdmin, ``); !strings.Contains(rec.Body.String(), `"webhookSecretSet":true`) {
		t.Errorf("after a rotation the repository says it has no secret: %d %s", rec.Code, rec.Body)
	}
	if rec := deliver(made.ID, "push", sign(secret, push), push); rec.Code != http.StatusUnauthorized {
		t.Errorf("a GitHub delivery to a GitLab repository = %d %s, want 401", rec.Code, rec.Body)
	}
	if rec := gateReqWithHeader(t, h, http.MethodPost, "/api/v1/webhooks/gitlab/"+made.ID, gFinViewer, `{}`, "X-Gitlab-Token", secret); rec.Code != http.StatusAccepted {
		t.Fatalf("the GitLab delivery while it is GitLab's = %d, want 202", rec.Code)
	}
	syncsSettled(t, pool)

	// Recorded as GitHub's (an edit of the kind alone is not tested again).
	rec = gateReq(t, h, http.MethodPut, "/api/v1/agencies/ag:FIN/git-repo", gFinAdmin,
		`{"repoUrl":"http://127.0.0.1:1/fin.git","webhookEnabled":true,"webhookEvents":{"push":true,"mr":true,"tag":true},"kind":"github"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"kind":"github"`) {
		t.Fatalf("set the kind: %d %s", rec.Code, rec.Body)
	}
	syncsSettled(t, pool)
	if rec := gateReqWithHeader(t, h, http.MethodPost, "/api/v1/webhooks/gitlab/"+made.ID, gFinViewer, `{}`, "X-Gitlab-Token", secret); rec.Code != http.StatusUnauthorized {
		t.Errorf("a GitLab delivery to a GitHub repository = %d, want 401", rec.Code)
	}

	// The ping GitHub sends when a hook is made.
	if rec := deliver(made.ID, "ping", sign(secret, `{"zen":"Keep it logically awesome."}`), `{"zen":"Keep it logically awesome."}`); rec.Code != http.StatusOK {
		t.Errorf("a ping = %d %s, want 200", rec.Code, rec.Body)
	}
	// Refusals, every one the same 401 and none starting a sync.
	before := webhookSyncs()
	for name, c := range map[string]struct{ repo, sig string }{
		"no signature":        {made.ID, ""},
		"another secret":      {made.ID, sign("not-the-secret", push)},
		"a body it never saw": {made.ID, sign(secret, push+" ")},
		"no such repository":  {"repo-nope", sign(secret, push)},
		"the built-in agency": {"global", sign(secret, push)},
	} {
		rec := deliver(c.repo, "push", c.sig, push)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "invalid X-Hub-Signature-256") {
			t.Errorf("%s = %d %s, want the one 401", name, rec.Code, rec.Body)
		}
	}
	// An event it takes no action on: accepted, nothing done.
	if rec := deliver(made.ID, "issues", sign(secret, push), push); rec.Code != http.StatusAccepted {
		t.Errorf("an issues event = %d, want 202", rec.Code)
	}
	time.Sleep(100 * time.Millisecond)
	if n := webhookSyncs(); n != before {
		t.Errorf("a refused or ignored delivery started a sync (%d → %d)", before, n)
	}

	// A push starts the repository's sync. Over 2 MiB, which no other API
	// route takes: GitHub's cap is 25 MB.
	big := `{"ref":"refs/heads/main","pad":"` + strings.Repeat("x", 3<<20) + `"}`
	if rec := deliver(made.ID, "push", sign(secret, big), big); rec.Code != http.StatusAccepted {
		t.Fatalf("a signed push of 3 MiB = %d %s, want 202", rec.Code, rec.Body)
	}
	deadline := time.Now().Add(20 * time.Second)
	for webhookSyncs() == before {
		if time.Now().After(deadline) {
			t.Fatalf("the push started no sync")
		}
		time.Sleep(50 * time.Millisecond)
	}
	syncsSettled(t, pool)

	// Over GitHub's cap: refused before any answer about the signature.
	huge := strings.Repeat("x", 25<<20+1)
	if rec := deliver(made.ID, "push", sign(secret, huge), huge); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("a body over 25 MiB = %d, want 413", rec.Code)
	}

	// A rotation (GitHub's: the hook is never updated from here, whatever the
	// request says, so the unreachable address is never asked) leaves the
	// previous secret good for its overlap, beside the new one.
	newSecret := rotate(`{"updateGitlab":true}`)
	for name, s := range map[string]string{"the new secret": newSecret, "the previous one, in its overlap": secret} {
		if rec := deliver(made.ID, "ping", sign(s, `{}`), `{}`); rec.Code != http.StatusOK {
			t.Errorf("%s = %d, want 200", name, rec.Code)
		}
	}
	mustExec(t, pool)(`UPDATE git_repos SET webhook_overlap_until = '2000-01-01T00:00:00Z' WHERE id = ?`, made.ID)
	if rec := deliver(made.ID, "ping", sign(secret, `{}`), `{}`); rec.Code != http.StatusUnauthorized {
		t.Errorf("the previous secret after its overlap = %d, want 401", rec.Code)
	}

	// Turned off: 403, after the signature.
	mustExec(t, pool)(`UPDATE git_repos SET webhook_enabled = 0 WHERE id = ?`, made.ID)
	if rec := deliver(made.ID, "push", sign(newSecret, push), push); rec.Code != http.StatusForbidden {
		t.Errorf("a delivery while the webhook is off = %d, want 403", rec.Code)
	}
	if rec := deliver(made.ID, "push", sign("not-the-secret", push), push); rec.Code != http.StatusUnauthorized {
		t.Errorf("a wrong signature while the webhook is off = %d, want 401 (the policy is not told)", rec.Code)
	}
}

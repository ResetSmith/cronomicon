package gitlab

import (
	"context"
	"strings"
	"testing"
)

// GR-10 is asked at every sync and publish, not only when a connection is
// written: an agency's repository on a host that is not allowed (never was,
// or was taken off the list since) is not fetched and not pushed to, and the
// sync's failure says why. Global's repository is exempt.
func TestASyncAndAPublishAreHeldToTheAllowedHosts(t *testing.T) {
	a, _, _ := newSyncFixture(t)
	ctx := context.Background()
	if r := a.SyncBlocking(ctx, "manual"); r.Status == "failed" {
		t.Fatalf("Global's sync, from a path on disk, which the list does not govern: %s", r.ErrorMessage)
	}
	if _, err := a.db.Exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-b', 'B', 't')`); err != nil {
		t.Fatal(err)
	}
	b := &Service{db: a.db, log: a.log, repoID: "repo-b", agencyID: "ag-b", cloneDir: t.TempDir() + "/clone", Cfg: a.Cfg}
	allow := func(hosts string) {
		t.Helper()
		if _, err := a.db.Exec(`INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES ('gitAllowedHosts', ?, 't', 't')
		                        ON CONFLICT(key) DO UPDATE SET value = excluded.value`, hosts); err != nil {
			t.Fatal(err)
		}
	}
	sync := func(url string) string {
		t.Helper()
		b.repoURL = url
		r := b.SyncBlocking(ctx, "manual")
		if r.Status != "failed" {
			t.Fatalf("a sync of %s: %s, want failed (nothing answers there)", url, r.Status)
		}
		return r.ErrorMessage
	}

	// Nothing is listed.
	if msg := sync("http://127.0.0.1:1/b.git"); !strings.Contains(msg, "no host is allowed") {
		t.Errorf("with nothing listed the sync failed with %q, want the list's refusal", msg)
	}
	// Another host is listed.
	allow(`["git.example.com"]`)
	if msg := sync("http://127.0.0.1:1/b.git"); !strings.Contains(msg, "127.0.0.1:1 is not on the list") {
		t.Errorf("with another host listed the sync failed with %q, want the list's refusal", msg)
	}
	// A scheme the guard does not cover, on a listed host.
	if msg := sync("ssh://git@git.example.com/b.git"); !strings.Contains(msg, "ssh:// is not accepted") {
		t.Errorf("an ssh URL failed with %q, want the scheme's refusal", msg)
	}
	if msg := sync("file:///etc"); !strings.Contains(msg, "is not accepted") && !strings.Contains(msg, "https://") {
		t.Errorf("a file URL failed with %q, want the scheme's refusal", msg)
	}
	// Its host is listed: the list lets it through, and it fails as a fetch
	// that nothing answers (the outbound guard, or the dial).
	allow(`["127.0.0.1:1"]`)
	if msg := sync("http://127.0.0.1:1/b.git"); strings.Contains(msg, "is not on the list") || strings.Contains(msg, "no host is allowed") || strings.Contains(msg, "not accepted") {
		t.Errorf("with its host listed the sync was still refused by the list: %q", msg)
	}
	// Taken off the list again: the next sync is refused, with nothing saved anew.
	allow(`[]`)
	if msg := sync("http://127.0.0.1:1/b.git"); !strings.Contains(msg, "no host is allowed") {
		t.Errorf("after its host was taken off the list the sync failed with %q, want the list's refusal", msg)
	}

	// A publish is held to it too, before anything is written.
	b.repoURL = "http://127.0.0.1:1/b.git"
	_, err := b.Publish(ctx, PublishRequest{FilePath: "jobs/p.yaml", Content: jobYAML("p")}, "0000", "a@example.com")
	if err == nil || !strings.Contains(err.Error(), "no host is allowed") {
		t.Errorf("a publish to a host that is not allowed answered %v, want the list's refusal", err)
	}
}

// 2.5.6 ON-5: with the list switched off, the host test is skipped and nothing
// else: the scheme and the no-user rules still refuse, and the fetch still
// goes through the outbound guard, which refuses loopback. Switched on again,
// the next sync is refused by the list, with nothing saved anew.
func TestASyncWithTheAllowedHostsSwitchedOff(t *testing.T) {
	a, _, _ := newSyncFixture(t)
	ctx := context.Background()
	if _, err := a.db.Exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-b', 'B', 't')`); err != nil {
		t.Fatal(err)
	}
	b := &Service{db: a.db, log: a.log, repoID: "repo-b", agencyID: "ag-b", cloneDir: t.TempDir() + "/clone", Cfg: a.Cfg}
	set := func(key, value string) {
		t.Helper()
		if _, err := a.db.Exec(`INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES (?, ?, 't', 't')
		                        ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value); err != nil {
			t.Fatal(err)
		}
	}
	sync := func(url string) string {
		t.Helper()
		b.repoURL = url
		r := b.SyncBlocking(ctx, "manual")
		if r.Status != "failed" {
			t.Fatalf("a sync of %s: %s, want failed (nothing answers there)", url, r.Status)
		}
		return r.ErrorMessage
	}
	set("gitAllowedHosts", `["git.example.com"]`)
	set("gitAllowedHostsEnforced", "false")

	msg := sync("http://127.0.0.1:1/b.git")
	if strings.Contains(msg, "is not on the list") || strings.Contains(msg, "no host is allowed") {
		t.Errorf("with the list off, an unlisted host was refused by the list: %q", msg)
	}
	if !strings.Contains(msg, "loopback") {
		t.Errorf("with the list off, a loopback fetch failed with %q, want the outbound guard's refusal", msg)
	}
	if msg := sync("ssh://git@elsewhere.example/b.git"); !strings.Contains(msg, "ssh:// is not accepted") {
		t.Errorf("with the list off, an ssh URL failed with %q, want the scheme's refusal", msg)
	}
	if msg := sync("https://user:pw@elsewhere.example/b.git"); !strings.Contains(msg, "must not carry a user") {
		t.Errorf("with the list off, a URL with a password failed with %q, want the no-user refusal", msg)
	}

	set("gitAllowedHostsEnforced", "true")
	if msg := sync("http://127.0.0.1:1/b.git"); !strings.Contains(msg, "127.0.0.1:1 is not on the list") {
		t.Errorf("with the list on again the sync failed with %q, want the list's refusal", msg)
	}
}

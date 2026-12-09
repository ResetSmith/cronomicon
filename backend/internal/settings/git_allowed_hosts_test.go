package settings

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// GR-10: an agency's repository is on a host a global administrator has
// listed, reached over http or https, with no user in its URL. Global's is
// exempt. The list is one of the general settings, and a write that does not
// carry it leaves it alone.
func TestAnAgencysRepositoryURLIsHeldToTheAllowedHosts(t *testing.T) {
	pool := membershipDB(t)
	ctx := context.Background()
	check := func(repo, url string) error { return CheckRepoURL(ctx, pool, repo, url) }
	refused := func(what, repo, url, wantSays string) {
		t.Helper()
		err := check(repo, url)
		if !errors.Is(err, ErrRepoURLNotAllowed) || !errors.Is(err, ErrValidation) {
			t.Errorf("%s: %q answered %v, want it refused as a validation error", what, url, err)
			return
		}
		if !strings.Contains(err.Error(), wantSays) {
			t.Errorf("%s: the refusal %q does not say %q", what, err, wantSays)
		}
	}
	allowed := func(what, repo, url string) {
		t.Helper()
		if err := check(repo, url); err != nil {
			t.Errorf("%s: %q is refused: %v", what, url, err)
		}
	}

	// As a new installation is: nothing is listed, and Global's is exempt.
	if got, err := GitAllowedHosts(ctx, pool); err != nil || len(got) != 0 {
		t.Fatalf("the list on a new installation: %v (%v), want empty", got, err)
	}
	refused("nothing listed", "repo-fin", "https://git.example.com/fin.git", "no host is allowed")
	allowed("Global's, nothing listed", "global", "https://anywhere.example/global.git")
	allowed("Global's, a path", "global", "/srv/git/global.git")
	allowed("Global's, by its empty id", "", "ssh://git@host/global.git")
	allowed("no URL yet", "repo-fin", "")

	// A global administrator lists hosts. What is stored is normalized.
	set := func(hosts ...string) error {
		gs, err := GetGlobalSettings(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		gs.GitAllowedHosts = &hosts
		_, err = UpdateGlobalSettings(ctx, pool, *gs, "root@example.com")
		return err
	}
	if err := set(" Git.Example.com ", "internal-git:8443", "git.example.com", "", "[2001:db8::1]:8443"); err != nil {
		t.Fatalf("write the list: %v", err)
	}
	gs, err := GetGlobalSettings(ctx, pool)
	if err != nil || gs.GitAllowedHosts == nil {
		t.Fatalf("read the settings: %+v (%v)", gs, err)
	}
	if want := []string{"[2001:db8::1]:8443", "git.example.com", "internal-git:8443"}; !reflect.DeepEqual(*gs.GitAllowedHosts, want) {
		t.Errorf("the stored list is %v, want %v", *gs.GitAllowedHosts, want)
	}

	allowed("a listed host", "repo-fin", "https://git.example.com/fin.git")
	allowed("a listed host, any port", "repo-fin", "https://git.example.com:8443/fin.git")
	allowed("a listed host, another case", "repo-fin", "https://GIT.Example.COM/fin.git")
	allowed("a listed host, over http", "repo-fin", "http://git.example.com/fin.git")
	allowed("a host listed with its port", "repo-fin", "https://internal-git:8443/fin.git")
	allowed("an IPv6 host listed with its port", "repo-fin", "https://[2001:db8::1]:8443/fin.git")
	refused("a host listed with another port", "repo-fin", "https://internal-git:9000/fin.git", "internal-git:9000 is not on the list")
	refused("a host listed with a port, on the default one", "repo-fin", "https://internal-git/fin.git", "is not on the list")
	refused("a host that is not listed", "repo-fin", "https://evil.example.net/fin.git", "evil.example.net is not on the list")
	refused("a listed host as a suffix", "repo-fin", "https://git.example.com.evil.net/fin.git", "is not on the list")
	refused("a listed host as the user", "repo-fin", "https://git.example.com@evil.net/fin.git", "must not carry a user")
	refused("a token in the URL", "repo-fin", "https://oauth2:tok@git.example.com/fin.git", "must not carry a user")
	refused("a path on the server's disk", "repo-fin", "/var/lib/cronomicon/git-cache/job-definitions", "https://")
	refused("a file URL", "repo-fin", "file:///var/lib/cronomicon/git-cache/job-definitions", "https://")
	refused("ssh", "repo-fin", "ssh://git@git.example.com/fin.git", "ssh:// is not accepted")
	refused("the scp form", "repo-fin", "git@git.example.com:fin.git", "https://")
	refused("git", "repo-fin", "git://git.example.com/fin.git", "git:// is not accepted")

	// A host listed as host:443 allows the default https port.
	if err := set("only-tls.example:443"); err != nil {
		t.Fatal(err)
	}
	allowed("the default port, listed", "repo-fin", "https://only-tls.example/fin.git")
	refused("http on a host listed for 443", "repo-fin", "http://only-tls.example/fin.git", "is not on the list")

	// A write of the general settings that does not carry the list leaves it.
	gs, _ = GetGlobalSettings(ctx, pool)
	gs.GitAllowedHosts = nil
	gs.AppName = "Renamed"
	if _, err := UpdateGlobalSettings(ctx, pool, *gs, "root@example.com"); err != nil {
		t.Fatal(err)
	}
	if got, _ := GitAllowedHosts(ctx, pool); !reflect.DeepEqual(got, []string{"only-tls.example:443"}) {
		t.Errorf("a write without the list left it as %v, want it untouched", got)
	}
	// An empty list, written, empties it.
	if err := set(); err != nil {
		t.Fatal(err)
	}
	if got, _ := GitAllowedHosts(ctx, pool); len(got) != 0 {
		t.Errorf("an empty list, written, left %v", got)
	}

	// An entry that is more than a host is refused, and nothing is stored.
	for _, bad := range []string{"https://git.example.com", "git.example.com/path", "*.example.com", "user@git.example.com", "git.example.com:0", "git.example.com:port", "host name"} {
		if err := set("ok.example", bad); !errors.Is(err, ErrValidation) {
			t.Errorf("the entry %q was accepted (%v), want a validation error", bad, err)
		}
	}
	if got, _ := GitAllowedHosts(ctx, pool); len(got) != 0 {
		t.Errorf("a refused write stored %v", got)
	}
}

// 2.5.6 ON-3: the refusal names the screen and the agency it is on, by the
// built-in agency's current name, and no longer the setting's key. An
// agency's administrator is the one who meets it and cannot see the card.
func TestTheAllowedHostsRefusalNamesTheScreenAndTheAgency(t *testing.T) {
	pool := membershipDB(t)
	ctx := context.Background()
	says := func(what, url string, want ...string) {
		t.Helper()
		err := CheckRepoURL(ctx, pool, "repo-fin", url)
		if err == nil {
			t.Fatalf("%s: %q was not refused", what, url)
		}
		for _, w := range want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: the refusal %q does not say %q", what, err, w)
			}
		}
		if strings.Contains(err.Error(), "gitAllowedHosts") {
			t.Errorf("%s: the refusal still names the setting's key: %q", what, err)
		}
	}
	if _, err := pool.Exec(`UPDATE agencies SET name = 'Administration' WHERE id = 'global'`); err != nil {
		t.Fatal(err)
	}
	says("nothing listed", "https://git.example.com/fin.git",
		"no host is allowed", "on Settings → Repositories, working in Administration")

	gs, err := GetGlobalSettings(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	hosts := []string{"git.example.com"}
	gs.GitAllowedHosts = &hosts
	if _, err := UpdateGlobalSettings(ctx, pool, *gs, "root@example.com"); err != nil {
		t.Fatal(err)
	}
	// Renamed again: the sentence follows the name, read by id.
	if _, err := pool.Exec(`UPDATE agencies SET name = 'Central' WHERE id = 'global'`); err != nil {
		t.Fatal(err)
	}
	says("not listed", "https://elsewhere.example.net/fin.git",
		"elsewhere.example.net is not on the list", "on Settings → Repositories, working in Central")
}

// 2.5.6 ON-5 to ON-7 (questions 219 to 221): a global administrator can
// switch the list off. Absent is on, for new and existing installations
// alike; off skips the host test and nothing else; the list is kept and
// applies again when it is turned on; a change of the switch is its own
// change-log row; the Vault allowed hosts are not affected.
func TestTheAllowedHostsListCanBeSwitchedOff(t *testing.T) {
	pool := membershipDB(t)
	ctx := context.Background()
	write := func(gs GlobalSettings) {
		t.Helper()
		if _, err := UpdateGlobalSettings(ctx, pool, gs, "root@example.com"); err != nil {
			t.Fatal(err)
		}
	}
	read := func() *GlobalSettings {
		t.Helper()
		gs, err := GetGlobalSettings(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		return gs
	}
	changes := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(`SELECT COUNT(*) FROM change_log WHERE action = 'git-allowed-hosts'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	off, on := false, true
	hosts := []string{"git.example.com"}

	// Never set: on.
	if gs := read(); gs.GitAllowedHostsEnforced == nil || !*gs.GitAllowedHostsEnforced {
		t.Fatalf("a new installation's switch reads %v, want on", gs.GitAllowedHostsEnforced)
	}
	gs := read()
	gs.GitAllowedHosts = &hosts
	write(*gs)
	if err := CheckRepoURL(ctx, pool, "repo-fin", "https://elsewhere.example/fin.git"); !errors.Is(err, ErrRepoURLNotAllowed) {
		t.Fatalf("an unlisted host with the switch never set: %v, want refused", err)
	}

	// Off: the host test is skipped, the rest is not.
	gs = read()
	gs.GitAllowedHostsEnforced = &off
	write(*gs)
	if err := CheckRepoURL(ctx, pool, "repo-fin", "https://elsewhere.example/fin.git"); err != nil {
		t.Errorf("an unlisted host with the list off: %v, want allowed", err)
	}
	for _, url := range []string{"ftp://elsewhere.example/fin.git", "https://user:pw@elsewhere.example/fin.git", "file:///etc"} {
		if err := CheckRepoURL(ctx, pool, "repo-fin", url); !errors.Is(err, ErrRepoURLNotAllowed) {
			t.Errorf("%s with the list off: %v, want refused", url, err)
		}
	}
	if n := changes(); n != 1 {
		t.Errorf("change-log rows for the switch after turning it off = %d, want 1", n)
	}
	// It survives a read from the store (a restart reads nothing else), and
	// the list is kept.
	if gs := read(); *gs.GitAllowedHostsEnforced || len(*gs.GitAllowedHosts) != 1 {
		t.Fatalf("after turning it off: enforced %v, hosts %v", *gs.GitAllowedHostsEnforced, *gs.GitAllowedHosts)
	}
	// A write that does not carry it leaves it as it is, and writes no row.
	gs = read()
	gs.GitAllowedHostsEnforced = nil
	write(*gs)
	if gs := read(); *gs.GitAllowedHostsEnforced {
		t.Errorf("a write without the switch turned it back on")
	}
	if n := changes(); n != 1 {
		t.Errorf("change-log rows after a write without the switch = %d, want 1", n)
	}
	// The Vault allowed hosts are not affected (ON-7).
	if err := CheckVaultURL(ctx, pool, "https://vault.elsewhere.example:8200"); err == nil {
		t.Errorf("an unlisted Vault host is allowed with the Git list off")
	}

	// On again: the list applies again.
	gs = read()
	gs.GitAllowedHostsEnforced = &on
	write(*gs)
	if err := CheckRepoURL(ctx, pool, "repo-fin", "https://elsewhere.example/fin.git"); !errors.Is(err, ErrRepoURLNotAllowed) {
		t.Errorf("an unlisted host with the list on again: %v, want refused", err)
	}
	if n := changes(); n != 2 {
		t.Errorf("change-log rows after turning it on again = %d, want 2", n)
	}
	// An unreadable value is on: the switch fails closed.
	if _, err := pool.Exec(`UPDATE settings SET value = 'nonsense' WHERE key = 'gitAllowedHostsEnforced'`); err != nil {
		t.Fatal(err)
	}
	if on, err := GitAllowedHostsEnforced(ctx, pool); err != nil || !on {
		t.Errorf("an unreadable switch reads %v (%v), want on", on, err)
	}
}

// ON-6: which connected repositories a list would stop, judged on the list
// given, whether or not it is in force.
func TestTheReposOutsideAListAreNamed(t *testing.T) {
	pool := membershipDB(t)
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO agencies (id, name, created_at) VALUES ('ag-gto', 'GTO', 't'), ('ag-ops', 'Ops', 't'), ('ag-new', 'New', 't')`,
		`INSERT INTO git_repos (id, agency_id, url, branch) VALUES
		   ('repo-gto', 'ag-gto', 'https://siggitlab.state.nv.us/gto/defs.git', 'main'),
		   ('repo-ops', 'ag-ops', 'https://git.example.com/ops/defs.git', 'main'),
		   ('repo-new', 'ag-new', '', 'main')`,
	} {
		if _, err := pool.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ReposOutsideHosts(ctx, pool, []string{"Git.Example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].RepoID != "repo-gto" || got[0].AgencyName != "GTO" || got[0].Host != "siggitlab.state.nv.us" {
		t.Fatalf("outside [git.example.com] = %+v, want GTO's alone", got)
	}
	if got, _ := ReposOutsideHosts(ctx, pool, nil); len(got) != 2 {
		t.Errorf("outside an empty list = %d repositories, want the two connected ones", len(got))
	}
	if _, err := ReposOutsideHosts(ctx, pool, []string{"https://x"}); !errors.Is(err, ErrValidation) {
		t.Errorf("a bad entry = %v, want a validation error", err)
	}
}

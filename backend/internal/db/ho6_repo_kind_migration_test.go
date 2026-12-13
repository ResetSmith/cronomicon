package db

import (
	"fmt"
	"testing"
)

// repoKindCases are the addresses migration 1970 judges, with the kind it
// gives each. settings.TestHO6_TheKindAnAddressNames holds RepoKindFromURL,
// the form's and a write's rule, to the same table: change one, change both.
var repoKindCases = []struct{ url, kind string }{
	{"https://github.com/fin/defs.git", "github"},
	{"https://GitHub.com/fin/defs", "github"},
	{"http://github.com/fin/defs.git", "github"},
	{"https://github.com:443/fin/defs.git", "github"},
	{"https://github.com", "github"},
	{"  https://github.com/fin/defs.git  ", "github"},
	{"https://gitlab.example.org/fin/defs.git", "gitlab"},
	{"https://github.com.evil.example/fin/defs.git", "gitlab"},
	{"https://ghe.example.org/fin/defs.git", "gitlab"},
	{"https://gitlab.com/github.com/defs.git", "gitlab"},
	{"", "gitlab"},
	{"https://github.com:x@evil.example/fin/defs.git", "gitlab"},
}

// 2.6.1 HO-17 (question 298): 1970 gives every repository a kind, filled from
// its address by the rule the form pre-fills with; its down forgets it. 1980
// drops the bot's name and email (question 293); its down brings the columns
// back with their defaults.
func TestHO6_Migrations1970And1980(t *testing.T) {
	h := openAt(t, 1960)
	for i, c := range repoKindCases {
		h.exec(`INSERT INTO agencies (id, name, created_at) VALUES (?, ?, 't')`, fmt.Sprintf("ag-%d", i), fmt.Sprintf("A%d", i))
		h.exec(`INSERT INTO git_repos (id, agency_id, url, bot_name) VALUES (?, ?, ?, 'old-bot')`, fmt.Sprintf("repo-%d", i), fmt.Sprintf("ag-%d", i), c.url)
	}
	h.to(1970)
	for i, c := range repoKindCases {
		if got := h.str(`SELECT kind FROM git_repos WHERE id = ?`, fmt.Sprintf("repo-%d", i)); got != c.kind {
			t.Errorf("1970 gave %q the kind %q, want %q", c.url, got, c.kind)
		}
	}
	if _, err := h.pool.Exec(`UPDATE git_repos SET kind = 'bitbucket' WHERE id = 'repo-0'`); err == nil {
		t.Errorf("a kind that is neither was stored")
	}
	h.to(1980)
	if n := h.count(`SELECT COUNT(*) FROM pragma_table_info('git_repos') WHERE name IN ('bot_name', 'bot_email')`); n != 0 {
		t.Errorf("after 1980 git_repos still has %d of the bot's columns", n)
	}
	h.to(1970)
	if got := h.str(`SELECT bot_name || '|' || bot_email FROM git_repos WHERE id = 'repo-0'`); got != "cronomicon-bot|cronomicon-bot@cronomicon.io" {
		t.Errorf("1980's down gave back %q, want the defaults", got)
	}
	h.to(1960)
	if n := h.count(`SELECT COUNT(*) FROM pragma_table_info('git_repos') WHERE name = 'kind'`); n != 0 {
		t.Errorf("1970's down left the kind")
	}
}

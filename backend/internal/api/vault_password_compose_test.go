package api_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// 2.5.6 VP-1, VP-3: a composed job names the secret(s) holding its Ansible
// Vault password, with the become password's rules (an Ansible job; a secret
// available to the job's scope; manageEnvVars on the secret's agency to set or
// change it). Stored, read back on the job's detail, and used by nothing in
// 2.5.6. The fixture is the become password's (becomeGateServer), with a
// second secret of prod's for a list of two.

func vaultComposeServer(t *testing.T) (http.Handler, *sql.DB) {
	t.Helper()
	h, pool := becomeGateServer(t)
	if _, err := pool.Exec(`INSERT INTO secrets(id,key,source,scope,owner_agency,created_at)
	      VALUES('sec-prod-2','VAULT_SHARED','stored','prod','ag:prod','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`INSERT INTO secret_agencies(secret_id,agency_id) VALUES('sec-prod-2','ag:prod')`); err != nil {
		t.Fatal(err)
	}
	return h, pool
}

func vpJobPath(t *testing.T, pool *sql.DB, name string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(`SELECT CAST(rowid AS TEXT) FROM jobs WHERE source='cronomicon' AND name=?`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return "/api/v1/jobs/" + id
}

func storedVaultPasswords(t *testing.T, pool *sql.DB, name string) string {
	t.Helper()
	var raw string
	if err := pool.QueryRow(`SELECT vault_passwords_json FROM jobs WHERE source='cronomicon' AND name=?`, name).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestVP1_AComposedJobNamesItsVaultPassword(t *testing.T) {
	h, pool := vaultComposeServer(t)

	// The one-entry form: no id (Ansible's default vault id).
	one := `{"name":"j-one","scriptRef":"play","scope":"prod","vaultPasswordSecret":" BECOME_PASSWORD "}`
	if rec := reqAs(t, h, http.MethodPost, "/api/v1/jobs", "sec-admins", one); rec.Code != http.StatusCreated {
		t.Fatalf("one password = %d %s", rec.Code, rec.Body)
	}
	if got := storedVaultPasswords(t, pool, "j-one"); got != `[{"id":"","secret":"BECOME_PASSWORD"}]` {
		t.Errorf("stored one password = %s", got)
	}

	// Several, one per vault id; read back on the job's detail.
	two := `{"name":"j-two","scriptRef":"play","scope":"prod","vaultPasswords":[{"id":"prod","secret":"BECOME_PASSWORD"},{"id":"shared","secret":"VAULT_SHARED"}]}`
	if rec := reqAs(t, h, http.MethodPost, "/api/v1/jobs", "sec-admins", two); rec.Code != http.StatusCreated {
		t.Fatalf("two passwords = %d %s", rec.Code, rec.Body)
	}
	rec := reqAs(t, h, http.MethodGet, vpJobPath(t, pool, "j-two"), "sec-admins", "")
	var detail struct {
		VaultPasswords []struct{ ID, Secret string } `json:"vaultPasswords"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &detail) != nil || len(detail.VaultPasswords) != 2 ||
		detail.VaultPasswords[1].ID != "shared" || detail.VaultPasswords[1].Secret != "VAULT_SHARED" {
		t.Fatalf("the job's detail = %d %s", rec.Code, rec.Body)
	}

	// Refused, and nothing written: both forms at once, an id twice, no id in a
	// list of two, a bash job, a name no secret answers to.
	for _, c := range []struct{ what, body, says string }{
		{"both forms", `{"name":"j-x","scriptRef":"play","scope":"prod","vaultPasswordSecret":"BECOME_PASSWORD","vaultPasswords":[{"id":"a","secret":"VAULT_SHARED"}]}`, "not both"},
		{"an id twice", `{"name":"j-x","scriptRef":"play","scope":"prod","vaultPasswords":[{"id":"a","secret":"BECOME_PASSWORD"},{"id":"a","secret":"VAULT_SHARED"}]}`, "named twice"},
		{"no id in a list of two", `{"name":"j-x","scriptRef":"play","scope":"prod","vaultPasswords":[{"secret":"BECOME_PASSWORD"},{"id":"b","secret":"VAULT_SHARED"}]}`, "has no id"},
		{"an id with an @", `{"name":"j-x","scriptRef":"play","scope":"prod","vaultPasswords":[{"id":"a@b","secret":"BECOME_PASSWORD"}]}`, "not a vault id"},
		{"a bash job", `{"name":"j-x","scriptRef":"shell","scope":"prod","vaultPasswordSecret":"BECOME_PASSWORD"}`, "only to ansible"},
		{"no such secret", `{"name":"j-x","scriptRef":"play","scope":"prod","vaultPasswordSecret":"NO_SUCH"}`, "no Secret named NO_SUCH"},
	} {
		rec := reqAs(t, h, http.MethodPost, "/api/v1/jobs", "sec-admins", c.body)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), c.says) {
			t.Errorf("%s = %d %s, want 422 saying %q", c.what, rec.Code, rec.Body, c.says)
		}
	}
	var n int
	if err := pool.QueryRow(`SELECT COUNT(*) FROM jobs WHERE name='j-x'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("refused jobs written = %d (%v)", n, err)
	}
}

// The gate is the become password's: another department's secret is refused,
// a viewer names none, and an unchanged list resent does not lock an editor
// out.
func TestVP1_NamingAVaultPasswordIsGatedAsTheBecomePasswordIs(t *testing.T) {
	h, pool := vaultComposeServer(t)
	if rec := reqAs(t, h, http.MethodPost, "/api/v1/jobs", "sec-admins",
		`{"name":"j-fin","scriptRef":"play","scope":"finance","vaultPasswordSecret":"BECOME_PASSWORD"}`); rec.Code != http.StatusForbidden {
		t.Errorf("another department's secret = %d %s, want 403", rec.Code, rec.Body)
	}
	if rec := reqAs(t, h, http.MethodPost, "/api/v1/jobs", "sec-viewers",
		`{"name":"j-v","scriptRef":"play","scope":"prod","vaultPasswordSecret":"BECOME_PASSWORD"}`); rec.Code != http.StatusForbidden {
		t.Errorf("a viewer naming one = %d, want 403", rec.Code)
	}
	create := `{"name":"j-keep","scriptRef":"play","scope":"prod","vaultPasswordSecret":"BECOME_PASSWORD"}`
	if rec := reqAs(t, h, http.MethodPost, "/api/v1/jobs", "sec-admins", create); rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	// The edits are made by a person who may compose prod's jobs and may not
	// bind a secret (sec-admins hold Manage Env Vars and pass either way).
	addProdComposer(t, pool)
	same := `{"name":"j-keep","scriptRef":"play","scope":"prod","vaultPasswordSecret":"BECOME_PASSWORD","description":"edited"}`
	keep := vpJobPath(t, pool, "j-keep")
	if rec := reqAs(t, h, http.MethodPut, keep, "sec-composers", same); rec.Code != http.StatusOK {
		t.Errorf("resending an unchanged password = %d %s, want 200", rec.Code, rec.Body)
	}
	cleared := `{"name":"j-keep","scriptRef":"play","scope":"prod"}`
	if rec := reqAs(t, h, http.MethodPut, keep, "sec-composers", cleared); rec.Code != http.StatusOK {
		t.Errorf("clearing it = %d %s, want 200", rec.Code, rec.Body)
	}
	if got := storedVaultPasswords(t, pool, "j-keep"); got != "[]" {
		t.Errorf("after clearing, stored = %s, want []", got)
	}
	// Naming it again is a change this person may not make.
	if rec := reqAs(t, h, http.MethodPut, keep, "sec-composers", same); rec.Code != http.StatusForbidden {
		t.Errorf("naming a password without Manage Env Vars = %d %s, want 403", rec.Code, rec.Body)
	}
}

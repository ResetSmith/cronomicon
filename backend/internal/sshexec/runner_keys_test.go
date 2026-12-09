package sshexec

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/settings"
	"golang.org/x/crypto/ssh"
)

// TestTheLocalRunnerLoadsARestrictedKeyOnlyWhenAssigned: 2.5.7 RK-5 on the
// server's side. The local runner is a runner: a restricted key reaches it
// only when it is assigned, by every way this package loads an ssh_credentials
// row (by id, as a host record or connect-as names it; by name under a checked
// guard, as a run does; by name unchecked). Refused, nothing is opened.
func TestTheLocalRunnerLoadsARestrictedKeyOnlyWhenAssigned(t *testing.T) {
	svc, ids, pubs := guardFixture(t)
	ctx := context.Background()
	localID, _, err := settings.EnsureLocalRunner(ctx, svc.db, true, 4)
	if err != nil {
		t.Fatal(err)
	}
	fin := keyGuard{checked: true, scope: "fin-prod", agencies: []string{"finance"}}
	loads := map[string]func() (ssh.Signer, error){
		"by id, checked": func() (ssh.Signer, error) { return loadSigner(ctx, svc.db, svc.cfg, svc.sec, ids["fin"], "", fin) },
		"by name, checked": func() (ssh.Signer, error) {
			return loadSigner(ctx, svc.db, svc.cfg, svc.sec, "", "CRONOMICON_KEY_finkey", fin)
		},
		"by name, unchecked": func() (ssh.Signer, error) {
			return loadSigner(ctx, svc.db, svc.cfg, svc.sec, "", "CRONOMICON_KEY_finkey", keyGuard{})
		},
	}
	for name, load := range loads {
		if _, err := load(); err != nil {
			t.Fatalf("%s: an unrestricted key must load as before 2.5.7: %v", name, err)
		}
	}

	if _, err := svc.db.Exec(`UPDATE ssh_credentials SET runner_restricted = 1 WHERE id = ?`, ids["fin"]); err != nil {
		t.Fatal(err)
	}
	for name, load := range loads {
		_, err := load()
		if !errors.Is(err, execspec.ErrKeyNotAssigned) {
			t.Errorf("%s: restricted and unassigned: err = %v, want ErrKeyNotAssigned", name, err)
			continue
		}
		if !strings.Contains(err.Error(), "finkey") || !strings.Contains(err.Error(), "local runner") {
			t.Errorf("%s: the refusal must name the key and the local runner: %v", name, err)
		}
	}
	// Another runner's assignment does not open it to the server.
	if _, err := svc.db.Exec(`INSERT INTO runner_keys (credential_id, runner_id, granted_at) VALUES (?, 'some-agent', 't')`, ids["fin"]); err != nil {
		t.Fatal(err)
	}
	if _, err := loads["by id, checked"](); !errors.Is(err, execspec.ErrKeyNotAssigned) {
		t.Errorf("assigned to an agent only: err = %v, want ErrKeyNotAssigned", err)
	}

	if _, err := svc.db.Exec(`INSERT INTO runner_keys (credential_id, runner_id, granted_at) VALUES (?, ?, 't')`, ids["fin"], localID); err != nil {
		t.Fatal(err)
	}
	for name, load := range loads {
		s, err := load()
		if err != nil || string(s.PublicKey().Marshal()) != pubs["fin"] {
			t.Errorf("%s: assigned to the local runner: err = %v, want finkey", name, err)
		}
	}
}

// TestTestConnectionRefusesARestrictedKeyTheServerIsNotAssigned: the probe
// behind "Test connection" dials from the server, so it is the local runner's
// connection and asks the same question before it opens the key.
func TestTestConnectionRefusesARestrictedKeyTheServerIsNotAssigned(t *testing.T) {
	svc, pool := probeFixture(t)
	if _, _, err := settings.EnsureLocalRunner(context.Background(), pool, true, 4); err != nil {
		t.Fatal(err)
	}
	client, clientPEM := newKey(t)
	addr, hostKey := testSSHServer(t, client.PublicKey(), "x")
	host, port, _ := net.SplitHostPort(addr)
	credID := createCred(t, svc, "deploy_key", clientPEM)
	if _, err := pool.Exec(`UPDATE ssh_credentials SET runner_restricted = 1 WHERE id = ?`, credID); err != nil {
		t.Fatal(err)
	}
	insertHostCred(t, pool, "h1", host, atoiPort(port), "tester", credID, string(ssh.MarshalAuthorizedKey(hostKey)), "")

	res, err := svc.ProbeHost(context.Background(), "h1")
	if err != nil {
		t.Fatalf("ProbeHost: %v", err)
	}
	if res.Status == StatusVerified || !strings.Contains(res.Message, "restricted") {
		t.Fatalf("probe with an unassigned restricted key = %q (%s), want a refusal that says the key is restricted", res.Status, res.Message)
	}
}

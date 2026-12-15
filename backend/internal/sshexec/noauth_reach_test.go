package sshexec

import (
	"context"
	"net"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// TestNoAuthErrorNeverReachesCredMsg is the reachability proof DM-5 is built on,
// and it is written as a test rather than settled by reading because LB17 was
// itself a reading error twice over.
//
// The history: credMsg matched the substring "no authKeyEnvVar", which no error
// in the codebase ever produced, so a keyless host was reported as an
// unparseable key. DD-3 (v1.5.36) "fixed" that on the claim that the branch was
// reachable through a bastion's key loading inside dial, which was false (and
// bastions are gone since 2.6.0).
//
// The path into loadSigner from the probe guards the empty case first, which
// is what this test pins. If a future change removes a
// guard, the corresponding subtest fails and whoever removed it learns that
// credMsg's branch became live again, which is the moment to reinstate it.
//
// The error itself is NOT dead: sshexec.go's runTarget calls loadSigner with no
// guard, so a keyless target in a real run produces it and it is written to the
// run log. It simply never travels through the probe's message mapping.
func TestNoAuthErrorNeverReachesCredMsg(t *testing.T) {
	t.Run("loadSigner does produce it, for the executor", func(t *testing.T) {
		svc, _ := probeFixture(t)
		_, err := loadSigner(context.Background(), svc.db, svc.cfg, svc.sec, "", "", keyGuard{})
		if err == nil {
			t.Fatal("loadSigner(\"\", \"\") returned no error — runTarget relies on this being an error")
		}
		if !strings.Contains(err.Error(), "no auth credential") {
			t.Fatalf("loadSigner error = %q, want the no-auth error", err)
		}
	})

	t.Run("ProbeHost routes a keyless target to the reachability tier", func(t *testing.T) {
		svc, pool := probeFixture(t)
		client, _ := newKey(t)
		addr, hostKey := testSSHServer(t, client.PublicKey(), "x")
		host, port, _ := net.SplitHostPort(addr)
		// No key name on the row: the guard at the top of ProbeHost must send
		// this to probeReachableHost BEFORE loadSigner is ever called.
		insertHost(t, pool, "keyless", host, atoiPort(port), "tester", "",
			string(ssh.MarshalAuthorizedKey(hostKey)))

		res, err := svc.ProbeHost(context.Background(), "keyless")
		if err != nil {
			t.Fatalf("ProbeHost err: %v", err)
		}
		if res.Status != StatusReachable {
			t.Fatalf("status = %q (%s), want %q — a keyless target must take the reachability tier, not reach loadSigner",
				res.Status, res.Message, StatusReachable)
		}
	})
}

package runner

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/agent"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/db"
)

// requestTest asks for a connection test as an operator and returns the
// status and the answer.
func requestTest(t *testing.T, svc *Service, runnerID, body string) (int, connectionTest, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/runners/"+runnerID+"/connection-tests", strings.NewReader(body))
	req.SetPathValue("id", runnerID)
	req = req.WithContext(auth.WithIdentity(req.Context(), auth.Identity{Email: "ops@x"}))
	rec := httptest.NewRecorder()
	svc.HandleRequestConnectionTest(rec, req)
	var ct connectionTest
	_ = json.Unmarshal(rec.Body.Bytes(), &ct)
	return rec.Code, ct, rec.Body.String()
}

// opsKey stores a key of the fixtures' agency, with material, and returns its id.
func opsKey(t *testing.T, svc *Service, label, material string) string {
	t.Helper()
	seedKeyCredential(t, svc, label, material)
	var id string
	if err := svc.db.QueryRow(`SELECT id FROM ssh_credentials WHERE label = ?`, label).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.db.Exec(`INSERT OR IGNORE INTO agencies (id, name, created_at) VALUES (?, ?, ?)`, opsAgencyID, opsAgencyName, now()); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE ssh_credentials SET owner_agency = '` + opsAgencyID + `' WHERE id = ?`,
		`INSERT INTO ssh_credential_agencies (credential_id, agency_id) VALUES (?, '` + opsAgencyID + `')`,
	} {
		if _, err := svc.db.Exec(q, id); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

// opsHost writes a host record of the fixtures' agency, by hand (no scope).
func opsHost(t *testing.T, svc *Service, name, addr string) {
	t.Helper()
	host, portStr, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(portStr)
	if _, err := svc.db.Exec(`INSERT INTO ssh_hosts(id, hostname, address, port, username, owner_agency, created_at)
		VALUES (?, ?, ?, ?, 'tester', ?, ?)`, db.NewID(), name, host, port, opsAgencyID, now()); err != nil {
		t.Fatal(err)
	}
}

// TestRunnerAgentE2EAConnectionTestGivesEachOfItsAnswers: 2.5.7 RK-8 with the
// real agent and real SSH servers, one per answer: a host that takes the key
// (connected), one whose host key the runner does not trust, one that refuses
// the key, a closed port (unreachable), and one that accepts the connection
// and never speaks (timed out). The connected test is recorded once in
// secret_uses (via test) and once in the change log, with the asker's relation.
func TestRunnerAgentE2EAConnectionTestGivesEachOfItsAnswers(t *testing.T) {
	h := newE2EHarness(t, "irrelevant")
	enableInjection(h.svc)
	agentPEM, err := os.ReadFile(h.agentKey)
	if err != nil {
		t.Fatal(err)
	}
	goodKey := opsKey(t, h.svc, "good_key", string(agentPEM))
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	otherBlock, _ := ssh.MarshalPrivateKey(otherPriv, "")
	otherKey := opsKey(t, h.svc, "other_key", string(pem.EncodeToMemory(otherBlock)))

	clientSigner, _ := ssh.ParsePrivateKey(agentPEM)
	untrustedAddr, _ := e2eSSHServer(t, clientSigner.PublicKey(), "x") // its host key is in no known_hosts
	closed, _ := net.Listen("tcp", "127.0.0.1:0")
	closedAddr := closed.Addr().String()
	closed.Close()
	silent, _ := net.Listen("tcp", "127.0.0.1:0")
	t.Cleanup(func() { silent.Close() })
	go func() {
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() })
		}
	}()
	opsHost(t, h.svc, "good", h.sshAddr)
	opsHost(t, h.svc, "untrusted", untrustedAddr)
	opsHost(t, h.svc, "closed", closedAddr)
	opsHost(t, h.svc, "silent", silent.Addr().String())

	cfg := h.agentConfig(t, "e2e-conntest", "AGENT_KEY")
	cfg.ConnectionTestTimeout = 2 * time.Second
	a, err := agent.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	done := make(chan struct{})
	go func() { _ = a.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	var runnerID string
	if !waitFor(t, 20*time.Second, func() bool {
		_ = h.svc.db.QueryRow(`SELECT id FROM runners WHERE name = 'e2e-conntest' AND features LIKE '%test-connection%'`).Scan(&runnerID)
		return runnerID != ""
	}) {
		t.Fatal("the agent did not register with the test-connection feature")
	}
	if _, err := h.svc.db.Exec(`UPDATE runners SET allow_secret_injection = 1 WHERE id = ?`, runnerID); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct{ host, key, want string }{
		{"good", goodKey, "connected"},
		{"untrusted", goodKey, "host_key_untrusted"},
		{"good", otherKey, "auth_refused"},
		{"closed", goodKey, "unreachable"},
		{"silent", goodKey, "timed_out"},
	} {
		code, ct, body := requestTest(t, h.svc, runnerID, `{"credentialId":"`+c.key+`","host":"`+c.host+`"}`)
		if code != http.StatusAccepted {
			t.Fatalf("%s: request %d %s", c.want, code, body)
		}
		var got *connectionTest
		if !waitFor(t, 20*time.Second, func() bool {
			got, _ = h.svc.readTest(context.Background(), runnerID, ct.ID)
			return got != nil && testFinal[got.Status]
		}) {
			t.Fatalf("%s: the test did not end: %+v", c.want, got)
		}
		if got.Status != c.want {
			d := ""
			if got.Detail != nil {
				d = *got.Detail
			}
			t.Errorf("host %s with %s: %s (%s), want %s", c.host, c.key, got.Status, d, c.want)
		}
		if c.want == "connected" {
			var uses, logs int
			var scope *string
			_ = h.svc.db.QueryRow(`SELECT COUNT(*), MAX(scope) FROM secret_uses WHERE trace_id = ? AND via = 'test' AND row_id = ? AND runner_id = ?`,
				"test:"+ct.ID, goodKey, runnerID).Scan(&uses, &scope)
			_ = h.svc.db.QueryRow(`SELECT COUNT(*) FROM change_log WHERE category = 'SSH Keys' AND action = 'connection test'
				AND target = 'good_key' AND actor = 'ops@x' AND agency_id = ? AND actor_relation IS NOT NULL`, opsAgencyID).Scan(&logs)
			if uses != 1 || logs != 1 {
				t.Errorf("the connected test recorded %d uses and %d change-log rows, want 1 and 1", uses, logs)
			}
		}
	}
}

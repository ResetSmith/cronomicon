package agent

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// Connection tests (2.5.7 RK-8). The poll hands the agent a test's id only;
// the agent fetches the host and the key with its own key, once, logs in to
// the host as a run would (the same dial, the same known_hosts, the same
// bastion hop), and answers. The key is parsed in memory and never written to
// disk. Nothing is run on the host: a login that succeeds is the answer.

// connTestBudget bounds the attempt, well inside the server's
// ConnectionTestTimeout, which also covers the wait for the poll and the
// answer's trip. Config.ConnectionTestTimeout replaces it when set.
const connTestBudget = 30 * time.Second

// maxAgentTestDetail bounds the detail sent back.
const maxAgentTestDetail = 400

// handleConnectionTest runs one test. It is started from the poll on
// outlivingPoll's context, like a key scan: the poll that delivered it must
// not be able to cancel it.
func (a *Agent) handleConnectionTest(ctx context.Context, testID string) {
	if testID == "" {
		return
	}
	id := a.identity()
	m, err := a.client.ConnectionTestMaterial(ctx, id, testID)
	if err != nil {
		// Refused (the key is no longer this runner's, the test timed out) or
		// unreachable: the server closes the test itself, so there is no answer.
		a.log.Warn("connection test: could not fetch it", "test_id", testID, "error", err)
		return
	}
	budget := a.cfg.ConnectionTestTimeout
	if budget <= 0 {
		budget = connTestBudget
	}
	if m.Key == nil || m.Target == nil {
		// A certificate test (2.5.8 SC-14) is handed to an agent that
		// declares ssh-certificates, which this one does not yet: SC4 teaches
		// it. Answered, so the test does not wait out its window.
		res := runnerproto.ConnectionTestResult{Result: runnerproto.TestAuthRefused,
			Detail: "this agent cannot run a certificate connection test"}
		if err := a.client.ConnectionTestResult(ctx, id, testID, res); err != nil {
			a.log.Warn("connection test: could not send the answer", "test_id", testID, "error", err)
		}
		return
	}
	res := a.exec.ssh.testConnection(ctx, m, budget)
	a.log.Info("connection test", "test_id", testID, "host", m.Target.Name, "key", m.Key.Name, "result", res.Result)
	if err := a.client.ConnectionTestResult(ctx, id, testID, res); err != nil {
		a.log.Warn("connection test: could not send the answer", "test_id", testID, "error", err)
	}
}

// testConnection logs in to m's host with m's key, and says how it went.
func (r *sshRunner) testConnection(ctx context.Context, m *runnerproto.ConnectionTestMaterial, budget time.Duration) runnerproto.ConnectionTestResult {
	signer, err := ssh.ParsePrivateKey([]byte(normalizeKeyMaterial(m.Key.Material)))
	if err != nil {
		return runnerproto.ConnectionTestResult{Result: runnerproto.TestAuthRefused,
			Detail: "the key " + m.Key.Name + " could not be read as a private key on this runner"}
	}
	tctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	_, closeFn, err := r.dial(tctx, *m.Target, signer)
	if err == nil {
		closeFn()
		return runnerproto.ConnectionTestResult{Result: runnerproto.TestConnected}
	}
	return classifyTestError(tctx, *m.Target, err)
}

// classifyTestError sorts a failed login into the test's answers.
func classifyTestError(ctx context.Context, t runnerproto.ManifestTarget, err error) runnerproto.ConnectionTestResult {
	detail := err.Error()
	if len(detail) > maxAgentTestDetail {
		detail = detail[:maxAgentTestDetail]
	}
	var ne net.Error
	switch {
	case isHostKeyError(err):
		return runnerproto.ConnectionTestResult{Result: runnerproto.TestHostKeyUntrusted,
			Detail: "this runner does not trust " + dialAddr(t.Address, t.Name, t.Port) + "'s host key: approve it in the runner's Trusted host keys"}
	case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded),
		errors.As(err, &ne) && ne.Timeout():
		return runnerproto.ConnectionTestResult{Result: runnerproto.TestTimedOut, Detail: detail}
	case strings.Contains(detail, "unable to authenticate"), strings.Contains(detail, "no supported methods remain"):
		return runnerproto.ConnectionTestResult{Result: runnerproto.TestAuthRefused, Detail: detail}
	default:
		return runnerproto.ConnectionTestResult{Result: runnerproto.TestUnreachable, Detail: detail}
	}
}

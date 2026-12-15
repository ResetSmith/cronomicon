package agent

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"sync"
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
	started := time.Now()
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
	if m.Auth == runnerproto.TestAuthCertificate {
		res := a.certificateTest(ctx, id, testID, m, started)
		a.log.Info("connection test with a certificate", "test_id", testID, "pairs", len(res.Hosts), "result", res.Result)
		if err := a.client.ConnectionTestResult(ctx, id, testID, res); err != nil {
			a.log.Warn("connection test: could not send the answer", "test_id", testID, "error", err)
		}
		return
	}
	if m.Key == nil || m.Target == nil {
		res := runnerproto.ConnectionTestResult{Result: runnerproto.TestAuthRefused,
			Detail: "the server handed this connection test no host or no key"}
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
	_, closeFn, err := r.dial(tctx, *m.Target, ssh.PublicKeys(signer))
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

// certTestConcurrency bounds the logins a certificate test tries at once: its
// answer window allows about 3 seconds a pair (the server's certTestWindow),
// and an unreachable host takes the dial timeout.
const certTestConcurrency = 16

// certTestPairTimeout bounds one host and login of a certificate test: the
// connection and the handshake.
var certTestPairTimeout = 20 * time.Second

// certTestMargin is how long before its answer window closes a certificate
// test stops trying and answers with what it has: an answer that arrives
// late is lost whole.
const certTestMargin = 5 * time.Second

// certificateTest runs a certificate connection test (2.5.8 SC-14): it makes
// a key of the type the handover names, asks for the test's certificate, and
// logs in to every host handed with every login the certificate carries (the
// server answers the logins it does not carry, and the hosts it would not
// hand), in parallel, until the answer window is nearly over. A pair not tried
// by then is left out of the answer, and the server records it timed out.
func (a *Agent) certificateTest(ctx context.Context, id Identity, testID string, m *runnerproto.ConnectionTestMaterial,
	started time.Time) runnerproto.ConnectionTestResult {
	window := time.Duration(m.AnswerWindowSeconds) * time.Second
	if window <= 0 {
		window = 60 * time.Second
	}
	deadline := started.Add(window - certTestMargin)
	tctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	rc, err := obtainCert(tctx, m.KeyType, func(ctx context.Context, pub ssh.PublicKey) (*signedCertificate, error) {
		return a.client.TestCertificate(ctx, id, testID, pub)
	})
	if err != nil {
		return runnerproto.ConnectionTestResult{Result: runnerproto.TestAuthRefused,
			Detail: clipDetail("no certificate was signed for the test: " + err.Error())}
	}
	return a.exec.ssh.withCertificate(rc).tryCertificate(tctx, m.Targets, rc.principals())
}

// tryCertificate logs in to each target as each login with r's certificate.
func (r *sshRunner) tryCertificate(ctx context.Context, targets []runnerproto.ManifestTarget, logins []string) runnerproto.ConnectionTestResult {
	type pair struct {
		t     runnerproto.ManifestTarget
		login string
	}
	// Login by login, so the pairs tried at once are of different hosts (an
	// sshd's MaxStartups; the review of SC4, finding 4).
	var pairs []pair
	for _, l := range logins {
		for _, t := range targets {
			if strings.TrimSpace(t.Via) != "" {
				continue // never handed by the server, which answers it (SC-22 c)
			}
			pairs = append(pairs, pair{t, l})
		}
	}
	deadline, hasDeadline := ctx.Deadline()
	cutOff := func() bool { return ctx.Err() != nil || hasDeadline && !time.Now().Before(deadline) }
	results := make([]*runnerproto.ConnectionTestHostResult, len(pairs))
	sem := make(chan struct{}, certTestConcurrency)
	var wg sync.WaitGroup
	for i, p := range pairs {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		wg.Go(func() {
			defer func() { <-sem }()
			t := p.t
			t.User = p.login
			// A pair of its own deadline, so a host that takes the connection
			// and never speaks holds one slot for a while, not to the window.
			pctx, pcancel := context.WithTimeout(ctx, certTestPairTimeout)
			defer pcancel()
			res := runnerproto.ConnectionTestResult{Result: runnerproto.TestConnected}
			if _, closeFn, err := r.dial(pctx, t, r.cert.authMethod()); err == nil {
				closeFn()
			} else {
				res = classifyTestError(pctx, t, err)
				if res.Result == runnerproto.TestAuthRefused && certUsesEd25519(r.cert.current().cert) {
					res.Detail = clipDetail(res.Detail + "; " + fipsEd25519Note)
				}
			}
			if res.Result != runnerproto.TestConnected && cutOff() {
				return // cut off by the window: not an answer
			}
			results[i] = &runnerproto.ConnectionTestHostResult{Host: p.t.Name, Login: p.login, Result: res.Result, Detail: res.Detail}
		})
	}
	wg.Wait()
	var out runnerproto.ConnectionTestResult
	for _, r := range results {
		if r != nil {
			out.Hosts = append(out.Hosts, *r)
		}
	}
	if len(out.Hosts) == 0 {
		out.Result, out.Detail = runnerproto.TestTimedOut, "no host and login was tried within the test's answer window"
	}
	return out
}

// clipDetail bounds a detail sent back.
func clipDetail(d string) string {
	if len(d) > maxAgentTestDetail {
		return d[:maxAgentTestDetail]
	}
	return d
}

package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// errReaped signals that the server returned 404 for this runner's poll — it
// was reaped or deregistered (D4). The lifecycle loop discards the stored
// identity and re-registers.
var errReaped = fmt.Errorf("runner not found on server (reaped/deregistered)")

// errIdentityRejected signals that the server returned 401 for this runner's
// poll: the per-runner token is no longer accepted (the runner was deleted, or
// the server's token store was reset/rebuilt). Like errReaped this is terminal
// for the current identity, so the loop discards it and re-registers instead of
// polling a dead token forever (which otherwise strands the runner invisibly,
// as only a 404 previously triggered recovery).
var errIdentityRejected = fmt.Errorf("runner token rejected by server (401 — deleted or token store reset)")

// errProtocolTooOld signals that the server returned 426 for this runner's poll
// — this binary speaks an older wire protocol than the server's floor. Unlike
// errReaped and errIdentityRejected this is NOT an identity problem, so the
// recovery is NOT to re-register: a fresh registration declares the same old
// protocol and is refused the same way. The identity file is kept, the agent
// keeps polling (and keeps saying so in its log), and the fix — upgrading this
// binary — resolves it with no operator surgery on the server side.
var errProtocolTooOld = fmt.Errorf("server refused this agent's wire protocol (426 — upgrade the cronomicon-runner binary)")

// errNoWork signals a poll that returned 204 No Content (no assignment, no
// control). Not an error condition — the loop just waits for the next tick.
var errNoWork = fmt.Errorf("no work")

// Client is the agent's HTTP transport to the Cronomicon server. It speaks the
// runnerproto wire types and carries the per-runner bearer once registered.
type Client struct {
	baseURL string
	http    *http.Client
}

// NewClient builds a Client. caCertPath, if set, is a PEM CA bundle to trust
// (otherwise the system store is used). pollHoldTimeout bounds a single poll
// request (the server long-polls ~30s, so this must exceed that).
func NewClient(baseURL, caCertPath string) (*Client, error) {
	transport := &http.Transport{
		// A fresh dialer per request would defeat keep-alive; defaults are fine.
		MaxIdleConns:        10,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 15 * time.Second,
	}
	if caCertPath != "" {
		pem, err := os.ReadFile(caCertPath)
		if err != nil {
			return nil, fmt.Errorf("read CA cert %q: %w", caCertPath, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("CA cert %q contained no valid certificates", caCertPath)
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	return &Client{
		baseURL: baseURL,
		// No global timeout: the poll long-polls and log streams are long-lived;
		// per-request deadlines are applied via context instead.
		http: &http.Client{Transport: transport},
	}, nil
}

// declareBody builds the declared-config JSON shared by Register and Redeclare:
// protocolVersion, the inventory mode (R2.4), the WIDENED capability tokens
// (run-types + detected checkout/vault/collection tokens, RX.7), and the
// toolchain display detail.
func declareBody(cfg Config, caps []string, tc Toolchains) []byte {
	buf, _ := json.Marshal(map[string]any{
		"name":            cfg.Name,
		"os":              cfg.OS,
		"capabilities":    caps,
		"version":         agentVersion,
		"maxConcurrent":   cfg.MaxConcurrent,
		"inventory":       cfg.Inventory,
		"protocolVersion": runnerproto.ProtocolVersion,
		"toolchains":      tc,
	})
	return buf
}

// Register performs POST /api/v1/runners/register with the shared registration
// token and returns the minted identity.
func (c *Client) Register(ctx context.Context, cfg Config, caps []string, tc Toolchains) (Identity, error) {
	buf := declareBody(cfg, caps, tc)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.baseURL+"/api/v1/runners/register", bytes.NewReader(buf))
	if err != nil {
		return Identity{}, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.RegistrationToken)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return Identity{}, fmt.Errorf("register request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return Identity{}, fmt.Errorf("register: server returned %s: %s",
			resp.Status, readSnippet(resp.Body))
	}
	var out struct {
		Runner struct {
			ID string `json:"id"`
		} `json:"runner"`
		APIKey string `json:"apiKey"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return Identity{}, fmt.Errorf("decode register response: %w", err)
	}
	if out.Runner.ID == "" || out.APIKey == "" {
		return Identity{}, fmt.Errorf("register response missing id/apiKey")
	}
	return Identity{ID: out.Runner.ID, APIKey: out.APIKey}, nil
}

// Redeclare performs POST /api/v1/runners/{id}/redeclare (protocol v4) — the
// id-preserving re-declaration triggered by the "re-register" control op. It
// authenticates with the runner's EXISTING API key, never a registration token
// (registration tokens are first-contact-only); the identity is unchanged.
// A 404 maps to errReaped: the row is gone, and the caller falls back to the
// discard-identity + fresh-register path.
// UploadHostKeys posts the keys the agent scanned for operator approval (Phase
// 5), authenticated with the runner's own key.
// POST /api/v1/runners/{id}/hostkeys
// ReportFileSightings uploads observed file arrivals (ET-D). Mirrors
// UploadHostKeys: the agent reports what it saw and the server decides what
// that means — the agent never triggers a run itself.
func (c *Client) ReportFileSightings(ctx context.Context, id Identity, sightings []sightingOut) error {
	buf, err := json.Marshal(map[string]any{"sightings": sightings})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.baseURL+"/api/v1/runners/"+id.ID+"/file-sightings", bytes.NewReader(buf))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+id.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("file-sightings request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("file-sightings: server returned %s: %s", resp.Status, readSnippet(resp.Body))
	}
	return nil
}

func (c *Client) UploadHostKeys(ctx context.Context, id Identity, entries []scannedHostKey) error {
	buf, err := json.Marshal(map[string]any{"entries": entries})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.baseURL+"/api/v1/runners/"+id.ID+"/hostkeys", bytes.NewReader(buf))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+id.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("hostkeys upload request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("hostkeys upload: server returned %s: %s", resp.Status, readSnippet(resp.Body))
	}
	return nil
}

// UploadKnownHosts reports the agent's known_hosts entries (protocol 14).
func (c *Client) UploadKnownHosts(ctx context.Context, id Identity, entries []knownHostsEntry, truncated bool) error {
	if entries == nil {
		entries = []knownHostsEntry{}
	}
	buf, err := json.Marshal(map[string]any{"entries": entries, "truncated": truncated})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.baseURL+"/api/v1/runners/"+id.ID+"/known-hosts", bytes.NewReader(buf))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+id.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("known-hosts report request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("known-hosts report: server returned %s: %s", resp.Status, readSnippet(resp.Body))
	}
	return nil
}

// ConnectionTestMaterial fetches a connection test's host and key (2.5.7
// RK-8), once. The server answers 409 for a test that is not waiting for it.
func (c *Client) ConnectionTestMaterial(ctx context.Context, id Identity, testID string) (*runnerproto.ConnectionTestMaterial, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.baseURL+"/api/v1/runners/"+id.ID+"/connection-tests/"+url.PathEscape(testID)+"/material", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+id.APIKey)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("connection test material request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("connection test material: server returned %s: %s", resp.Status, readSnippet(resp.Body))
	}
	var m runnerproto.ConnectionTestMaterial
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&m); err != nil {
		return nil, fmt.Errorf("decode connection test material: %w", err)
	}
	return &m, nil
}

// ConnectionTestResult sends the answer to a connection test.
func (c *Client) ConnectionTestResult(ctx context.Context, id Identity, testID string, res runnerproto.ConnectionTestResult) error {
	buf, err := json.Marshal(res)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.baseURL+"/api/v1/runners/"+id.ID+"/connection-tests/"+url.PathEscape(testID)+"/result", bytes.NewReader(buf))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+id.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("connection test result request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("connection test result: server returned %s: %s", resp.Status, readSnippet(resp.Body))
	}
	return nil
}

func (c *Client) Redeclare(ctx context.Context, id Identity, cfg Config, caps []string, tc Toolchains) error {
	buf := declareBody(cfg, caps, tc)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.baseURL+"/api/v1/runners/"+id.ID+"/redeclare", bytes.NewReader(buf))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+id.APIKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("redeclare request: %w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusNotFound:
		return errReaped
	default:
		return fmt.Errorf("redeclare: server returned %s: %s",
			resp.Status, readSnippet(resp.Body))
	}
}

// pollState is what a poll tells the server about this process, beyond being
// alive.
type pollState struct {
	// started: no poll of this process has been answered yet, so it holds no
	// run. The server closes any run it still shows as running here: they were
	// this runner's before it stopped, and nothing will ever report on them.
	started bool
	// noClaim: the agent can start no run now. It was told to stop and is
	// finishing its runs, or every concurrency slot is taken. The poll is a
	// heartbeat and a way to receive a kill; it must not be handed new work,
	// because a run the agent is handed and cannot start has no owner: the
	// server shows it as running, and nothing here will ever report on it.
	noClaim bool
	// process: this process's own value (runnerproto.PollParamProcess), the
	// same on every poll it makes. Empty sends nothing.
	process string
}

// Poll performs GET /api/v1/runners/{id}/poll. The server holds the request
// ~30s. configDigest, when non-empty, rides as a query param so the server
// can detect declared-config drift and request a re-register (Phase 5).
// settingsVersion is the managed-settings version the agent has APPLIED; it
// ALWAYS rides (even 0), which is how the server knows the agent is
// settings-capable (Phase 4) and can safely send it settings.
// st says where this process is in its life, and which process it is
// (pollState); each field is a query param that an older server ignores.
// Returns:
//   - (resp, nil)         on 200 with a body (may carry an assignment/control)
//   - (nil, errNoWork)    on 204 No Content
//   - (nil, errReaped)    on 404 (runner reaped/deregistered — re-register)
//   - (nil, errProtocolTooOld) on 426 (this binary is below the server's floor)
func (c *Client) Poll(ctx context.Context, id Identity, configDigest string, settingsVersion int, st pollState) (*runnerproto.PollResponse, error) {
	q := url.Values{}
	if configDigest != "" {
		q.Set("configDigest", configDigest)
	}
	if st.started {
		q.Set(runnerproto.PollParamStarted, "1")
	}
	if st.noClaim {
		q.Set(runnerproto.PollParamClaim, "0")
	}
	if st.process != "" {
		q.Set(runnerproto.PollParamProcess, st.process)
	}
	// The protocol this binary speaks (15): a row a server upgrade left at an
	// older number is then answered with re-register, not refused.
	q.Set(runnerproto.PollParamProtocol, strconv.Itoa(runnerproto.ProtocolVersion))
	// Always present (even "0") so the server can tell a Phase-4 agent from an
	// older one and only then include managed settings in the response.
	q.Set("settingsVersion", strconv.Itoa(settingsVersion))
	pollURL := c.baseURL + "/api/v1/runners/" + id.ID + "/poll?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pollURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+id.APIKey)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("poll request: %w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNoContent:
		return nil, errNoWork
	case http.StatusNotFound:
		return nil, errReaped
	case http.StatusUnauthorized:
		return nil, errIdentityRejected
	case http.StatusUpgradeRequired:
		// Carry the server's own sentence: it names both versions, which is the
		// whole diagnostic. Wrapped so the caller can still match the sentinel.
		return nil, fmt.Errorf("%w: %s", errProtocolTooOld, readSnippet(resp.Body))
	case http.StatusOK:
		var pr runnerproto.PollResponse
		if err := json.NewDecoder(resp.Body).Decode(&pr); err != nil {
			return nil, fmt.Errorf("decode poll response: %w", err)
		}
		return &pr, nil
	default:
		return nil, fmt.Errorf("poll: server returned %s: %s", resp.Status, readSnippet(resp.Body))
	}
}

// CheckHealth GETs /healthz for the doctor preflight. It distinguishes the
// failure modes that stalled real deployments: unreachable/TLS (transport
// error), a non-200, and — the SSO-proxy case — a 200/redirect whose body is an
// HTML login page rather than the app's health response.
func (c *Client) CheckHealth(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("unreachable: %w", err)
	}
	defer resp.Body.Close()
	snippet := readSnippet(resp.Body)
	looksHTML := strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "html") ||
		strings.Contains(strings.ToLower(snippet), "<!doctype") || strings.Contains(strings.ToLower(snippet), "<html")
	if looksHTML {
		return fmt.Errorf("got HTTP %d with an HTML body — a reverse proxy is intercepting runner endpoints (expected a plain health response). Add the runner paths to the proxy auth-bypass; see the runner install guide", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health check returned HTTP %d: %s", resp.StatusCode, snippet)
	}
	return nil
}

// Manifest performs GET /api/v1/runs/{traceId}/manifest. Only the owning runner
// may fetch it (else 404).
func (c *Client) Manifest(ctx context.Context, id Identity, traceID string) (*runnerproto.ManifestResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.baseURL+"/api/v1/runs/"+traceID+"/manifest", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+id.APIKey)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("manifest request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body := readSnippet(resp.Body)
		err := fmt.Errorf("manifest %s: server returned %s: %s", traceID, resp.Status, body)
		// Cronomicon's own refusal of the run (a 4xx with its {"code": …} body:
		// key_not_assigned, secret_injection_not_allowed, …) is why the run
		// ends; the code becomes the run's status reason (2.5.7 RK1).
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
			if code := refusalCode(body); code != "" {
				return nil, &manifestRefusal{code: code, err: err}
			}
		}
		return nil, err
	}
	var m runnerproto.ManifestResponse
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return nil, fmt.Errorf("decode manifest: %w", err)
	}
	return &m, nil
}

// postLogResult reports the outcome of a single log-POST attempt.
type postLogResult struct {
	// committed is the absolute byte offset the server has persisted after this
	// attempt (the offset to resume from if a later attempt is needed).
	committed int64
	// resumeMismatch is true when the server replied 409 with a persistedOffset
	// that differs from the offset we sent; persistedOffset carries the truth.
	resumeMismatch  bool
	persistedOffset int64
	// runClosed is true when the server replied 409 because the run is already
	// terminal there: it takes no more of this run's log, at any offset.
	runClosed bool
}

// postLog streams a chunk to POST /api/v1/runs/{traceId}/log starting at
// resumeOffset. body is the raw newline-delimited payload for THIS attempt
// (already offset-trimmed by the caller). On a 409 it parses persistedOffset so
// the caller can re-slice and retry from exactly there (R2.3). partial marks a
// mid-run flush (v12 live tailing): the server persists + advances the offset
// but does not treat the chunk's last line as the trailing envelope.
func (c *Client) postLog(ctx context.Context, id Identity, traceID string,
	resumeOffset int64, body io.Reader, partial bool) (postLogResult, error) {

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.baseURL+"/api/v1/runs/"+traceID+"/log", body)
	if err != nil {
		return postLogResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+id.APIKey)
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	// Always send the offset (even 0) so the server can detect a mismatch and
	// reply 409 with persistedOffset — without it the server blindly appends,
	// which would duplicate bytes if it already has some (R2.3).
	req.Header.Set("X-Resume-Offset", strconv.FormatInt(resumeOffset, 10))
	if partial {
		req.Header.Set("X-Log-Partial", "1")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return postLogResult{}, fmt.Errorf("log post: %w", err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNoContent, http.StatusOK:
		return postLogResult{committed: resumeOffset}, nil
	case http.StatusConflict:
		// Resume-offset mismatch: parse persistedOffset and let the caller
		// re-slice from there.
		var c409 struct {
			PersistedOffset *int64 `json:"persistedOffset"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&c409)
		if c409.PersistedOffset == nil {
			// The other 409 this route answers: the run is no longer running
			// (an operator stopped it, or it was closed as lost), so there is
			// no offset to resume from and nothing more will be accepted.
			return postLogResult{runClosed: true}, nil
		}
		return postLogResult{resumeMismatch: true, persistedOffset: *c409.PersistedOffset}, nil
	default:
		snippet := readSnippet(resp.Body)
		return postLogResult{}, &logStatusError{code: resp.StatusCode, refusal: isServerRefusal(snippet),
			msg: fmt.Sprintf("log post: server returned %s: %s", resp.Status, snippet)}
	}
}

// logStatusError is a log upload the server answered with a status the agent
// does not take as an answer (anything but 200, 204 and 409). The status, and
// whether the answer is Cronomicon's own, are kept so a run's final upload knows
// whether sending it again can ever succeed (finalUploadRetryable; 2.5.0 C12).
type logStatusError struct {
	code    int
	refusal bool // the body is the server's JSON refusal ({"code": …})
	msg     string
}

func (e *logStatusError) Error() string { return e.msg }

// isServerRefusal says whether an error body is Cronomicon's own refusal: a
// JSON object with a non-empty "code", as every refusal of the server is
// written (httpx.Fail). A proxy in front of the server writes its own body
// (Traefik's "404 page not found" while the server's container is stopped).
// manifestRefusal is the server refusing a run's manifest, with its code.
type manifestRefusal struct {
	code string
	err  error
}

func (e *manifestRefusal) Error() string { return e.err.Error() }
func (e *manifestRefusal) Unwrap() error { return e.err }

// refusalCode is the code of Cronomicon's {"code": …} refusal body, when it is
// one and the code is a plain reason code (lower case, digits, underscores, at
// most 64): it is stored as a run's status reason, so nothing else passes.
func refusalCode(body string) string {
	var e struct {
		Code string `json:"code"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(body)), &e) != nil {
		return ""
	}
	return plainCode(e.Code)
}

// plainCode is code when it is a plain reason code (lower case, digits,
// underscores, at most 64), else "".
func plainCode(code string) string {
	if code == "" || len(code) > 64 {
		return ""
	}
	for _, c := range code {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return ""
		}
	}
	return code
}

func isServerRefusal(body string) bool {
	var e struct {
		Code string `json:"code"`
	}
	return json.Unmarshal([]byte(strings.TrimSpace(body)), &e) == nil && e.Code != ""
}

// finalUploadRetryable says whether a run's final upload that failed with err is
// worth sending again. Only Cronomicon's own refusal with a 4xx other than 429
// is its answer for good: 413 (the run's log reached its cap; since C12 the
// server takes a final chunk there, so only an older server says it), 401 (the
// runner's key was revoked by a deregister) and 404 (no such run for this
// runner) were re-sent every minute for as long as the agent lived, holding the
// run's slot (present defect 92). A transport error, a 5xx (a server
// restarting, Vault away: 503 redactor_unavailable), 429, and any status a proxy
// answered in the server's place (a 404 or 502 while it restarts) may clear.
func finalUploadRetryable(err error) bool {
	var se *logStatusError
	if errors.As(err, &se) {
		return !se.refusal || se.code >= 500 || se.code == http.StatusTooManyRequests
	}
	return true
}

// readSnippet reads a bounded prefix of an error body for diagnostics.
func readSnippet(r io.Reader) string {
	b, _ := io.ReadAll(io.LimitReader(r, 512))
	return string(bytes.TrimSpace(b))
}

// certRefusal is the server's refusal of an SSH certificate (2.5.8 SC-10,
// SC-14): its status, its code and, for wrong_key_type, the key type the
// signing CA wants.
type certRefusal struct {
	status  int
	code    string
	message string
	keyType string
}

func (e *certRefusal) Error() string {
	if e.message != "" {
		return e.message + " (" + e.code + ")"
	}
	return fmt.Sprintf("the server refused the certificate: %d %s", e.status, e.code)
}

// signedCertificate is a certificate the server signed, with the server's own
// clock at the answer (its Date header; zero when it sent none), which is
// what the agent times a renewal by: the agent's clock may differ from the
// server's (the plan's Answers row 27).
type signedCertificate struct {
	runnerproto.RunCertificateResponse
	serverNow time.Time
}

// RunCertificate asks for the run's SSH certificate, or its renewal (2.5.8
// SC-10): POST /api/v1/runs/{traceId}/ssh-certificate.
func (c *Client) RunCertificate(ctx context.Context, id Identity, traceID string, pub ssh.PublicKey) (*signedCertificate, error) {
	return c.postCertificate(ctx, id, c.baseURL+"/api/v1/runs/"+url.PathEscape(traceID)+"/ssh-certificate", pub)
}

// TestCertificate asks for a connection test's SSH certificate (2.5.8
// SC-14): POST /api/v1/runners/{id}/connection-tests/{testId}/ssh-certificate.
func (c *Client) TestCertificate(ctx context.Context, id Identity, testID string, pub ssh.PublicKey) (*signedCertificate, error) {
	return c.postCertificate(ctx, id,
		c.baseURL+"/api/v1/runners/"+id.ID+"/connection-tests/"+url.PathEscape(testID)+"/ssh-certificate", pub)
}

func (c *Client) postCertificate(ctx context.Context, id Identity, target string, pub ssh.PublicKey) (*signedCertificate, error) {
	buf, err := json.Marshal(runnerproto.RunCertificateRequest{PublicKey: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(buf))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+id.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("certificate request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body := readSnippet(resp.Body)
		var r runnerproto.WrongKeyTypeResponse
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && json.Unmarshal([]byte(strings.TrimSpace(body)), &r) == nil && r.Code != "" {
			return nil, &certRefusal{status: resp.StatusCode, code: r.Code, message: r.Message, keyType: r.KeyType}
		}
		return nil, fmt.Errorf("certificate: server returned %s: %s", resp.Status, body)
	}
	var out signedCertificate
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out.RunCertificateResponse); err != nil {
		return nil, fmt.Errorf("decode certificate: %w", err)
	}
	if d, err := http.ParseTime(resp.Header.Get("Date")); err == nil {
		out.serverNow = d
	}
	return &out, nil
}

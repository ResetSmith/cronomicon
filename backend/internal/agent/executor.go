package agent

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/runnerproto"
	"github.com/ResetSmith/cronomicon/internal/runreason"
)

// localRunTypes are the run-types executed by a local toolchain ON the agent
// host (ansible/terraform) rather than over SSH to remote targets.
var localRunTypes = map[string]bool{
	"ansible":   true,
	"terraform": true,
}

// executor runs a single manifest to completion: it builds the command, dials
// targets (SSH) or shells out locally (ansible/terraform), streams output into
// the log buffer, and seals the buffer with the trailing envelope. It returns
// the buffer ready to stream to the server.
type executor struct {
	ssh *sshRunner
	cfg Config
	inv localInventory // nil unless inventory == "local"
	// settings layers server-managed overrides (sandbox caps, checkout policy)
	// onto cfg per run (Phase 4). Shared with the owning Agent.
	settings *settingsStore
	// askCert asks the server for a run's SSH certificate (2.5.8 SC-10). nil
	// on an executor no Agent made (tests): a certificate run then fails.
	askCert func(ctx context.Context, traceID string, pub ssh.PublicKey) (*signedCertificate, error)
}

// sshAuthCertificate is ManifestResponse.SSHAuth for a run whose scope logs in
// with SSH certificates (2.5.8 SC-8).
const sshAuthCertificate = "certificate"

// needsCertificate: the run logs in over SSH with a certificate. Terraform
// never logs in over SSH, and asks for none (the server refuses it one).
func needsCertificate(m *runnerproto.ManifestResponse) bool {
	return m.SSHAuth == sshAuthCertificate && m.RunType != "terraform"
}

// startCertificate obtains a certificate run's certificate and starts its
// renewal; stop ends the renewal and waits for it. A certificate the server
// would not sign ends the run with its refusal as the reason (SC-7: nothing
// falls back to a key).
func (e *executor) startCertificate(ctx context.Context, m *runnerproto.ManifestResponse, start time.Time,
	emit func(string)) (rc *runCert, stop func(), reason string, err error) {
	if e.askCert == nil {
		return nil, nil, "", errors.New("this agent cannot ask for an SSH certificate")
	}
	rc, err = obtainCert(ctx, m.SSHKeyType, func(ctx context.Context, pub ssh.PublicKey) (*signedCertificate, error) {
		return e.askCert(ctx, m.TraceID, pub)
	})
	if err != nil {
		return nil, nil, certReason(err), err
	}
	c := rc.current()
	emit(fmt.Sprintf("cronomicon: ssh: this run logs in with an SSH certificate and nothing else (%s key, key id %s, serial %s, logins %s, valid until %s)",
		c.keyType, c.resp.KeyID, c.resp.Serial, strings.Join(c.cert.ValidPrincipals, ", "), c.resp.ValidBefore))
	if from := certSourceAddresses(c.cert); from != "" {
		emit("cronomicon: ssh: " + sourceAddressNote(from))
	}
	var needUntil time.Time
	if m.TimeoutSeconds > 0 {
		needUntil = start.Add(time.Duration(m.TimeoutSeconds) * time.Second)
	}
	rctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() { rc.renewLoop(rctx, needUntil, emit) })
	var once sync.Once
	return rc, func() { once.Do(func() { cancel(); wg.Wait() }) }, "", nil
}

// run executes the manifest under ctx (cancelled on kill), populating buf and
// returning the final exit code. All output is streamed RAW into buf — the
// server redacts on ingest.
//
// The job's timeout_seconds rides the manifest and is enforced HERE at the
// process level (§6.1 — previously shipped but never enforced by the agent,
// mirroring the in-app SSH executor's A12 fix): the deadline cancels ctx,
// which kills the local-toolchain process / aborts the SSH fan-out.
func (e *executor) run(ctx context.Context, m *runnerproto.ManifestResponse, buf *logBuffer) int {
	start := time.Now()
	emit := func(line string) { buf.writeLine(line) }

	runCtx := ctx
	if m.TimeoutSeconds > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, time.Duration(m.TimeoutSeconds)*time.Second)
		defer cancel()
	}

	// D8: materialize any delivered SSH-key material to 0600 files off the run tree.
	// deliveredKeys (bare NAME → path) feeds the key resolver (delivered wins,
	// key-dir is the fallback); keyEnv (CRONOMICON_KEY_<name> → path) is exposed in the
	// run env. cleanup wipes the files when run returns — including on early error.
	//
	// 2.5.7 RK-10: when the run's agency (or the installation) refuses runners
	// without memory-backed storage, neither writer writes anywhere but memory,
	// whatever this agent last reported, and the run ends with the reason.
	requireMemory := m.RequireMemoryStorage
	deliveredKeys, keyEnv, cleanupKeys, kerr := materializeKeys(m.Keys, requireMemory)
	defer cleanupKeys()
	if kerr != nil {
		emit("cronomicon: " + kerr.Error())
		buf.seal(makeEnvelope(-1, start, time.Now(), deliveryReason(kerr)))
		return -1
	}
	if len(keyEnv) > 0 {
		if m.Secrets == nil {
			m.Secrets = map[string]string{}
		}
		// path only, never material — flows through both exec paths
		maps.Copy(m.Secrets, keyEnv)
	}

	// RA-12: the same treatment for file-delivered secrets. Their references land in
	// m.Secrets as PATHS, which is how exec_local resolves BecomePasswordRef to the
	// file it passes to --become-password-file.
	fileEnv, cleanupFiles, ferr := materializeSecretFiles(m.SecretFiles, requireMemory)
	defer cleanupFiles()
	if ferr != nil {
		emit("cronomicon: " + ferr.Error())
		buf.seal(makeEnvelope(-1, start, time.Now(), deliveryReason(ferr)))
		return -1
	}
	if len(fileEnv) > 0 {
		if m.Secrets == nil {
			m.Secrets = map[string]string{}
		}
		maps.Copy(m.Secrets, fileEnv)
	}

	// 2.5.8 SC-13: a certificate run's key and certificate, made and signed
	// before anything connects, renewed while the run runs.
	var rc *runCert
	stopRenewal := func() {}
	if needsCertificate(m) {
		var why string
		var cerr error
		rc, stopRenewal, why, cerr = e.startCertificate(runCtx, m, start, emit)
		if cerr != nil {
			emit("cronomicon: ssh: this run logs in with an SSH certificate, and none was signed: " + cerr.Error())
			buf.seal(makeEnvelope(-1, start, time.Now(), why))
			return -1
		}
		defer stopRenewal() // idempotent: stopped below, before the log is sealed
	}

	var exitCode int
	var reason string
	if localRunTypes[m.RunType] {
		// Local toolchain (ansible/terraform) runs ON the agent host. Snapshot
		// the effective config (declared + any server-managed sandbox/checkout
		// overrides) once here, so the per-run reads downstream see a stable,
		// race-free value (Phase 4). D8: overlay delivered keys onto the key-map so
		// ansible's private-key bridge resolves a bound key to its delivered path.
		//
		// 2.5.7 RK-11: with "Allow keys kept on this runner" off, effectiveConfig
		// has emptied the key-map and key-dir, so the delivered keys are all the
		// run may resolve.
		cfg := e.settings.effectiveConfig(e.cfg)
		cfg.KeyMap = mergeKeyMap(cfg.KeyMap, deliveredKeys)
		exitCode, reason = runLocalToolchainReason(runCtx, m, cfg, rc, emit)
	} else {
		// SSH run-types (bash/perl/powershell/python) fan out to targets.
		targets, err := e.resolveTargets(m)
		if err != nil {
			emit("cronomicon: " + err.Error())
			exitCode = 1
		} else {
			cmd := buildRemoteCommand(m)
			// D8: a per-run runner whose key-map includes the delivered keys, so a
			// target's auth key resolves to the delivered material (delivered wins over
			// the runner's own key custody; key-dir remains the fallback).
			//
			// 2.5.7 RK-11: with "Allow keys kept on this runner" off, the per-run
			// runner holds the delivered keys and nothing else: no key-map, no
			// key-dir, no PEM from the agent's environment.
			runner := e.ssh
			switch {
			case rc != nil:
				runner = e.ssh.withCertificate(rc)
			case !e.settings.localKeysAllowed():
				runner = e.ssh.withoutLocalKeys(deliveredKeys)
			case len(deliveredKeys) > 0:
				clone := *e.ssh
				clone.keyMap = mergeKeyMap(e.ssh.keyMap, deliveredKeys)
				runner = &clone
			}
			exitCode, reason = runner.fanOut(runCtx, targets, cmd, emit)
		}
	}

	stopRenewal()
	if runCtx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
		emit(fmt.Sprintf("cronomicon: run timed out after %ds; process killed", m.TimeoutSeconds))
		if exitCode == 0 {
			exitCode = -1
		}
		if reason == "" { // a host key or a refused key names what to fix
			reason = runreason.TimedOut
		}
	}
	// A run the agent itself ended, because it was told to stop a second time
	// before the run had finished (Abort). Said in the log, or the run reads as
	// a job that failed by itself.
	if errors.Is(context.Cause(ctx), errAgentStopped) {
		emit("cronomicon: the runner agent was stopped before this run finished; the run was cancelled")
		if exitCode == 0 {
			exitCode = -1
		}
	}

	buf.seal(makeEnvelope(exitCode, start, time.Now(), reason))
	return exitCode
}

// deliveryReason is the run's status reason for a delivery the agent did not
// write: storage_refused for the agency's refusal (RK-10), none otherwise.
func deliveryReason(err error) string {
	var refused *storageRefusedError
	if errors.As(err, &refused) {
		return ReasonStorageRefused
	}
	return ""
}

// resolveTargets picks the host list for an SSH run. In "cronomicon" mode the
// manifest already carries fully-resolved targets; in "local" mode the agent
// resolves the scope against its OWN inventory (T-b network-isolated segments).
func (e *executor) resolveTargets(m *runnerproto.ManifestResponse) ([]runnerproto.ManifestTarget, error) {
	if m.InventoryMode == "local" || e.cfg.Inventory == "local" {
		return resolveLocalScope(e.inv, m.Scope)
	}
	return m.Targets, nil
}

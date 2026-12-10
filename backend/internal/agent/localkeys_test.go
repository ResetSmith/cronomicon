package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// testKeyPEM is a fresh ed25519 private key in OpenSSH PEM form (with a
// passphrase when one is given) and its public fingerprint.
func testKeyPEM(t *testing.T, passphrase string) (pemBytes []byte, pub ssh.PublicKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var block *pem.Block
	if passphrase == "" {
		block, err = ssh.MarshalPrivateKey(priv, "")
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte(passphrase))
	}
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(block), signer.PublicKey()
}

func writeFile(t *testing.T, path string, b []byte) string {
	t.Helper()
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestTheReportListsKeptKeysByFingerprint: RK-11's report. A key-map file, a
// key-dir file, a PEM in the environment, a passphrase-protected key (its
// OpenSSH form carries the public half), one with only a .pub beside it, and
// one nothing can be read from. Names, sources and fingerprints only.
func TestTheReportListsKeptKeysByFingerprint(t *testing.T) {
	dir := t.TempDir()
	mapPEM, mapPub := testKeyPEM(t, "")
	dirPEM, dirPub := testKeyPEM(t, "")
	envPEM, envPub := testKeyPEM(t, "")
	lockedPEM, lockedPub := testKeyPEM(t, "secret")
	_, pubOnly := testKeyPEM(t, "")

	keyDir := filepath.Join(dir, "keys")
	if err := os.Mkdir(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(keyDir, "deploy.pem"), dirPEM)
	writeFile(t, filepath.Join(keyDir, "locked"), lockedPEM)
	writeFile(t, filepath.Join(keyDir, "garbled.key"), []byte("-----BEGIN PRIVATE KEY-----\nnope\n-----END PRIVATE KEY-----\n"))
	writeFile(t, filepath.Join(keyDir, "pubonly"), []byte("-----BEGIN OPENSSH PRIVATE KEY-----\nnot-a-key\n-----END OPENSSH PRIVATE KEY-----\n"))
	writeFile(t, filepath.Join(keyDir, "pubonly.pub"), ssh.MarshalAuthorizedKey(pubOnly))
	cfg := Config{
		KeyMap: map[string]string{"mapped": writeFile(t, filepath.Join(dir, "mapped"), mapPEM)},
		KeyDir: keyDir,
	}
	environ := []string{"ENV_KEY=" + string(envPEM), "PATH=/bin", "CRONOMICON_RUNNER_TOKEN=" + string(envPEM)}

	got := map[string]runnerproto.LocalKey{}
	for _, k := range declaredLocalKeys(cfg, environ) {
		got[k.Source+"/"+k.Name] = k
	}
	want := map[string]string{
		"key-map/mapped":  ssh.FingerprintSHA256(mapPub),
		"key-dir/deploy":  ssh.FingerprintSHA256(dirPub),
		"key-dir/locked":  ssh.FingerprintSHA256(lockedPub),
		"key-dir/pubonly": ssh.FingerprintSHA256(pubOnly),
		"key-dir/garbled": runnerproto.LocalKeyUnreadable,
		"env/ENV_KEY":     ssh.FingerprintSHA256(envPub),
	}
	if len(got) != len(want) {
		t.Errorf("reported %d keys, want %d: %+v", len(got), len(want), got)
	}
	for k, fp := range want {
		if got[k].Fingerprint != fp {
			t.Errorf("%s: fingerprint %q, want %q", k, got[k].Fingerprint, fp)
		}
	}
	b, _ := json.Marshal(declaredLocalKeys(cfg, environ))
	if strings.Contains(string(b), dir) || strings.Contains(string(b), "PRIVATE KEY") {
		t.Errorf("the report carries a path or key material: %s", b)
	}
}

// TestLocalKeysOffRefusesAKeyKeptOnTheRunner: RK-11 on the Go-SSH path. With
// the switch off a key from the key-map, the key-dir or the environment is
// refused with the setting's name; a delivered key of the same name is used.
func TestLocalKeysOffRefusesAKeyKeptOnTheRunner(t *testing.T) {
	dir := t.TempDir()
	keyPEM, _ := testKeyPEM(t, "")
	mapped := writeFile(t, filepath.Join(dir, "mapped"), keyPEM)
	keyDir := filepath.Join(dir, "kd")
	_ = os.Mkdir(keyDir, 0o700)
	writeFile(t, filepath.Join(keyDir, "indir.pem"), keyPEM)
	t.Setenv("ENV_HELD", string(keyPEM))
	base := &sshRunner{keyMap: map[string]string{"mapped": mapped}, keyDir: keyDir}

	for _, name := range []string{"mapped", "indir", "ENV_HELD"} {
		if _, err := base.loadSigner(name); err != nil {
			t.Fatalf("switch on, %s: %v", name, err)
		}
		_, err := base.withoutLocalKeys(nil).loadSigner(name)
		if !errors.Is(err, errLocalKeysOff) || !strings.Contains(err.Error(), "Allow keys kept on this runner") {
			t.Errorf("switch off, %s: %v, want the refusal naming the setting", name, err)
		}
	}
	delivered := writeFile(t, filepath.Join(dir, "delivered"), keyPEM)
	if _, err := base.withoutLocalKeys(map[string]string{"mapped": delivered}).loadSigner("mapped"); err != nil {
		t.Errorf("a delivered key under the switch: %v", err)
	}
	if _, err := base.withoutLocalKeys(nil).loadSigner("nowhere"); err == nil || errors.Is(err, errLocalKeysOff) {
		t.Errorf("a key kept nowhere is missing, not refused: %v", err)
	}

	// The run's reason.
	code, reason := base.withoutLocalKeys(nil).fanOut(context.Background(),
		[]runnerproto.ManifestTarget{{Name: "h1", Address: "127.0.0.1", AuthKeyEnvVar: "mapped"}}, buildRemoteCommand(&runnerproto.ManifestResponse{RunType: "bash", Body: "true"}), func(string) {})
	if code == 0 || reason != ReasonLocalKeysOff {
		t.Errorf("fanOut = %d %q, want a failure with %q", code, reason, ReasonLocalKeysOff)
	}
}

// TestAnExecutorToldToRefuseLocalKeysFailsARunThatNeedsOne: the plan's RK3
// test, through the executor and the managed setting, for a shell run and an
// Ansible run (connect-as with a key the runner keeps). The run ends with the
// reason in its envelope.
func TestAnExecutorToldToRefuseLocalKeysFailsARunThatNeedsOne(t *testing.T) {
	dir := t.TempDir()
	keyPEM, _ := testKeyPEM(t, "")
	cfg := Config{KeyMap: map[string]string{"deploy": writeFile(t, filepath.Join(dir, "deploy"), keyPEM)}, StateDir: dir, NoSandbox: true}
	off := false
	st := &settingsStore{}
	st.apply(&runnerproto.PollSettings{Version: 1, Values: runnerproto.PollSettingsValues{LocalKeys: &off}})
	e := &executor{ssh: sshRunnerFor(cfg), cfg: cfg, settings: st}

	for _, m := range []*runnerproto.ManifestResponse{
		{TraceID: "t1", RunType: "bash", Body: "true", Targets: []runnerproto.ManifestTarget{{Name: "h1", Address: "127.0.0.1", AuthKeyEnvVar: "deploy"}}},
		{TraceID: "t2", RunType: "ansible", Body: "- hosts: all\n", SSHKeyRef: "deploy"},
	} {
		buf := &logBuffer{}
		if code := e.run(context.Background(), m, buf); code == 0 {
			t.Errorf("%s run succeeded with the switch off", m.RunType)
		}
		env := lastEnvelope(t, buf)
		if env.Reason != ReasonLocalKeysOff {
			t.Errorf("%s run's reason = %q, want %q\n%s", m.RunType, env.Reason, ReasonLocalKeysOff, buf.pending())
		}
		if !strings.Contains(string(buf.pending()), "Allow keys kept on this runner") {
			t.Errorf("%s run's log does not name the setting:\n%s", m.RunType, buf.pending())
		}
	}
}

func lastEnvelope(t *testing.T, buf *logBuffer) runnerproto.TrailingEnvelope {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(string(buf.pending())), "\n")
	var env runnerproto.TrailingEnvelope
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &env); err != nil {
		t.Fatalf("last line is not the envelope: %v\n%s", err, buf.pending())
	}
	return env
}

// TestAnAgentToldToRequireMemoryStorageRefusesToWriteWhenItHasNone: the
// plan's RK3 test (RK-10). The agent's storage is disk (whatever it last
// reported: the claim would not have handed such a run to a runner that said
// disk), the manifest says the run's agency refuses disk: nothing is written and the run ends with
// storage_refused. With memory, the same delivery is written.
func TestAnAgentToldToRequireMemoryStorageRefusesToWriteWhenItHasNone(t *testing.T) {
	kind := runnerproto.StorageDisk
	old := storageKindOf
	storageKindOf = func(string) string { return kind }
	t.Cleanup(func() { storageKindOf = old })

	keyPEM, _ := testKeyPEM(t, "")
	keys := []runnerproto.ManifestKey{{Name: "deploy", Reference: "CRONOMICON_KEY_deploy", Material: string(keyPEM)}}
	files := []runnerproto.ManifestSecretFile{{Name: "P", Reference: "CRONOMICON_SECRET_P", Value: "pw"}}

	var refused *storageRefusedError
	if _, _, _, err := materializeKeys(keys, true); !errors.As(err, &refused) {
		t.Errorf("keys to disk under the refusal: %v", err)
	}
	if _, _, err := materializeSecretFiles(files, true); !errors.As(err, &refused) {
		t.Errorf("a secret file to disk under the refusal: %v", err)
	}
	if _, _, cleanup, err := materializeKeys(keys, false); err != nil {
		t.Errorf("keys to disk without the refusal: %v", err)
	} else {
		cleanup()
	}

	dir := t.TempDir()
	e := &executor{ssh: &sshRunner{}, cfg: Config{StateDir: dir}, settings: &settingsStore{}}
	buf := &logBuffer{}
	m := &runnerproto.ManifestResponse{TraceID: "t", RunType: "bash", Body: "true", Keys: keys, RequireMemoryStorage: true}
	if code := e.run(context.Background(), m, buf); code == 0 {
		t.Fatal("the run started with its key refused")
	}
	if env := lastEnvelope(t, buf); env.Reason != ReasonStorageRefused {
		t.Errorf("reason = %q, want %q", env.Reason, ReasonStorageRefused)
	}

	kind = runnerproto.StorageMemory
	_, _, cleanup, err := materializeKeys(keys, true)
	if err != nil {
		t.Errorf("keys to memory under the refusal: %v", err)
	}
	cleanup()
}

// TestDevShmIsMemory: the report's own probe, where the host has a tmpfs at
// /dev/shm (every Linux this runs on, and the container images).
func TestDevShmIsMemory(t *testing.T) {
	var st os.FileInfo
	var err error
	if st, err = os.Stat("/dev/shm"); err != nil || !st.IsDir() {
		t.Skip("no /dev/shm here")
	}
	if got := filesystemKind("/dev/shm"); got != runnerproto.StorageMemory {
		t.Skipf("/dev/shm is %s on this host (not a tmpfs)", got)
	}
	if got := filesystemKind(filepath.Join(string(os.PathSeparator), "nonexistent-dir-for-test")); got != runnerproto.StorageDisk {
		t.Errorf("a directory that cannot be asked = %s, want disk", got)
	}
}

// TestTheReportIsDeclaredWithStorageAndFeatures: what the agent sends.
func TestTheReportIsDeclaredWithStorageAndFeatures(t *testing.T) {
	old := storageKindOf
	storageKindOf = func(string) string { return runnerproto.StorageMemory }
	t.Cleanup(func() { storageKindOf = old })
	_, tc := detectCapabilities(context.Background(), Config{Capabilities: []string{"bash"}})
	if tc.SecretStorage != runnerproto.StorageMemory {
		t.Errorf("secretStorage = %q", tc.SecretStorage)
	}
	body := string(declareBody(Config{Name: "n"}, []string{"bash"}, tc))
	for _, want := range []string{`"secretStorage":"memory"`, `"features":["local-keys-switch","storage-report","test-connection","vault-password-delivery","ssh-certificates"]`, `"protocolVersion":15`} {
		if !strings.Contains(body, want) {
			t.Errorf("declared body lacks %s: %s", want, body)
		}
	}
}

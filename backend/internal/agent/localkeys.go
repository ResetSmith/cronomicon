package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/envref"
	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// Keys kept on this runner (2.5.7 RK-11): its -key-map, its -key-dir, and an
// environment variable holding a PEM. Cronomicon does not seal, record or
// revoke them. The agent reports them by fingerprint, and the server's setting
// "Allow keys kept on this runner" (PollSettingsValues.LocalKeys) can switch
// them off, after which a run is given only the keys Cronomicon delivers.

// errLocalKeysOff is a run that needed a key kept on this runner while the
// switch is off. Its status reason is ReasonLocalKeysOff.
var errLocalKeysOff = errors.New("keys kept on this runner are switched off")

// ReasonLocalKeysOff is the run's status reason (the envelope's) when a key it
// needed is kept on this runner and the runner may not use such keys.
const ReasonLocalKeysOff = "local_keys_disallowed"

// localKeyRefusal names the key, the setting and the two ways forward.
func localKeyRefusal(name string) error {
	return fmt.Errorf("%w: %q is a key kept on this runner (its key-map, key-dir or environment), and this runner's setting "+
		"\"Allow keys kept on this runner\" is off, so it uses only keys Cronomicon delivers. Assign a stored key to this runner "+
		"and bind it to the job, or turn the setting on", errLocalKeysOff, name)
}

// withoutLocalKeys is cfg for a run under the switch: no key-map, no key-dir.
// Delivered keys are overlaid later (mergeKeyMap), so they still resolve.
func withoutLocalKeys(cfg Config) Config {
	if cfg.localKeysOff {
		return cfg
	}
	cfg.offKeyMap, cfg.offKeyDir = cfg.KeyMap, cfg.KeyDir
	cfg.KeyMap, cfg.KeyDir = nil, ""
	cfg.localKeysOff = true
	return cfg
}

// refusedLocalKey reports whether name would have resolved to a key FILE kept
// on this runner, had the switch been on.
func (cfg Config) refusedLocalKey(name string) bool {
	if !cfg.localKeysOff {
		return false
	}
	_, _, ok := resolveKeyPath(cfg.offKeyMap, cfg.offKeyDir, name)
	return ok
}

// isPrivateKeyPEM is whether a value is a PEM private key (the agent's
// environment-held keys; loadSigner's step 2).
func isPrivateKeyPEM(v string) bool {
	return strings.Contains(v, "-----BEGIN") && strings.Contains(v, "PRIVATE KEY-----")
}

// declaredLocalKeys is the report's localKeys: every key this agent keeps,
// with the public half's fingerprint. It reads the files to derive it; only
// the name, the source and the fingerprint leave the host. environ is
// os.Environ() (injectable in tests). Sorted for a stable report; nil when the
// runner keeps none.
func declaredLocalKeys(cfg Config, environ []string) []runnerproto.LocalKey {
	var out []runnerproto.LocalKey
	seen := map[string]bool{}
	add := func(name, source, fp string) {
		if name == "" || seen[source+"\x00"+name] {
			return
		}
		seen[source+"\x00"+name] = true
		out = append(out, runnerproto.LocalKey{Name: name, Source: source, Fingerprint: fp})
	}
	for name, path := range cfg.KeyMap {
		add(name, "key-map", fileFingerprint(path))
	}
	if cfg.KeyDir != "" {
		if entries, err := os.ReadDir(cfg.KeyDir); err == nil {
			for _, e := range entries {
				if e.IsDir() || strings.HasSuffix(e.Name(), ".pub") {
					continue
				}
				add(keyNameFromFile(e.Name()), "key-dir", fileFingerprint(filepath.Join(cfg.KeyDir, e.Name())))
			}
		}
	}
	for _, kv := range environ {
		name, val, ok := strings.Cut(kv, "=")
		if !ok || envref.IsAgentConfig(name) || !isPrivateKeyPEM(val) {
			continue
		}
		add(name, "env", pemFingerprint([]byte(val)))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Source != out[j].Source {
			return out[i].Source < out[j].Source
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// fileFingerprint is a private key file's public fingerprint: from the key
// itself, from the public half an OpenSSH-format key carries even when it is
// passphrase-protected, or from a .pub beside it; else unreadable.
func fileFingerprint(path string) string {
	if b, err := os.ReadFile(path); err == nil {
		if fp := pemFingerprint(b); fp != runnerproto.LocalKeyUnreadable {
			return fp
		}
	}
	for _, pub := range []string{path + ".pub", strings.TrimSuffix(strings.TrimSuffix(path, ".pem"), ".key") + ".pub"} {
		if b, err := os.ReadFile(pub); err == nil {
			if k, _, _, _, err := ssh.ParseAuthorizedKey(b); err == nil {
				return ssh.FingerprintSHA256(k)
			}
		}
	}
	return runnerproto.LocalKeyUnreadable
}

func pemFingerprint(b []byte) string {
	signer, err := ssh.ParsePrivateKey(b)
	if err == nil {
		return ssh.FingerprintSHA256(signer.PublicKey())
	}
	var missing *ssh.PassphraseMissingError
	if errors.As(err, &missing) && missing.PublicKey != nil {
		return ssh.FingerprintSHA256(missing.PublicKey)
	}
	return runnerproto.LocalKeyUnreadable
}

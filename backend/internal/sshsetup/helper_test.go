package sshsetup

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// helperSource is the Python the playbook carries.
func helperSource(t *testing.T) string {
	t.Helper()
	i := strings.Index(playbook, "    cronomicon_helper: |\n")
	j := strings.Index(playbook, "\n  tasks:\n")
	if i < 0 || j < i {
		t.Fatal("the playbook has no helper")
	}
	var b strings.Builder
	for _, l := range strings.Split(playbook[i+len("    cronomicon_helper: |\n"):j], "\n") {
		b.WriteString(strings.TrimPrefix(l, "      ") + "\n")
	}
	return b.String()
}

type key struct{ line, fp, typ string }

func newKey(t *testing.T, ed bool, comment string) key {
	t.Helper()
	var pub ssh.PublicKey
	var err error
	if ed {
		p, _, _ := ed25519.GenerateKey(rand.Reader)
		pub, err = ssh.NewPublicKey(p)
	} else {
		k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		pub, err = ssh.NewPublicKey(&k.PublicKey)
	}
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
	if comment != "" {
		line += " " + comment
	}
	return key{line, ssh.FingerprintSHA256(pub), pub.Type()}
}

// runHelper runs the helper as root would, under a scratch root, with sshd's
// answers stubbed; it returns the findings.
func runHelper(t *testing.T, base string, in map[string]any) Findings {
	t.Helper()
	return runHelperEnv(t, base, in, nil)
}

// runHelperEnv is runHelper with variables added to the helper's environment.
func runHelperEnv(t *testing.T, base string, in map[string]any, env []string) Findings {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not on this machine")
	}
	in["test_root"] = base
	body, _ := json.Marshal(in)
	// Bounded: a helper that blocks (on a FIFO, say) fails the test, never
	// hangs the suite.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", "-c", helperSource(t), "h")
	cmd.Stdin = strings.NewReader(string(body))
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	out, err := cmd.Output()
	if ctx.Err() != nil {
		t.Fatal("the helper did not finish")
	}
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			t.Logf("stderr: %s", ee.Stderr)
		}
	}
	res := ParseResults("ok: [h] => {\n    \"msg\": \"CRONOMICON_SETUP_RESULT:h:"+strings.TrimSpace(string(out))+"\"\n}", nil)
	f, ok := res["h"]
	if !ok {
		t.Fatalf("no findings: %s (%v)", out, err)
	}
	return f
}

func write(t *testing.T, base, path, content string) {
	t.Helper()
	p := filepath.Join(base, path)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, base, path string) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(base, path))
	return string(b)
}

func keyLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return out
}

// SC-16, SC-17: the playbook owns only its own lines, keeps the whole file's
// order (its own non-ed25519 lines ahead of the first ed25519 line, its
// ed25519 lines last), takes an uncommented line of its own CA as its own,
// removes a wiped CA's line, writes no ed25519 line in FIPS mode, creates the
// revoked-keys file, sets the options in a drop-in, and installs the
// break-glass key in the first file sshd reads.
func TestThePlaybookOwnsItsOwnLines(t *testing.T) {
	for _, fips := range []bool{false, true} {
		base := t.TempDir()
		otherEC, otherEd := newKey(t, false, "cronomicon:ag-other:x"), newKey(t, true, "cronomicon:ag-other:y")
		ourEC, ourEd, wiped := newKey(t, false, ""), newKey(t, true, ""), newKey(t, false, "")
		bg := newKey(t, true, "break-glass")
		write(t, base, "/etc/ssh/ca_keys", otherEC.line+"\n"+ourEC.line+"\n"+otherEd.line+"\n"+wiped.line+" cronomicon:ag-a:"+wiped.fp+"\n")
		write(t, base, "/etc/ssh/sshd_config", "Include /etc/ssh/sshd_config.d/*.conf\nPasswordAuthentication no\n")
		if fips {
			write(t, base, "/proc/sys/crypto/fips_enabled", "1\n")
		}
		f := runHelper(t, base, map[string]any{
			"action": "prepare", "agency": "ag-a", "logins": []string{"deploy"},
			"ca_lines": []map[string]string{
				{"line": ourEC.line + " cronomicon:ag-a:" + ourEC.fp, "fingerprint": ourEC.fp, "algorithm": "ecdsa-p256"},
				{"line": ourEd.line + " cronomicon:ag-a:" + ourEd.fp, "fingerprint": ourEd.fp, "algorithm": "ed25519"},
			},
			"wiped_fingerprints": []string{wiped.fp},
			"break_glass":        map[string]string{"line": bg.line, "fingerprint": bg.fp},
			"homes":              map[string]string{"deploy": "/home/deploy"},
			"sshd_effective":     map[string]any{"global": map[string]any{"trustedusercakeys": "/etc/ssh/ca_keys"}},
		})
		if f.Error != "" {
			t.Fatalf("fips=%v: %s", fips, f.Error)
		}
		got := keyLines(read(t, base, "/etc/ssh/ca_keys"))
		want := []string{otherEC.line, ourEC.line + " cronomicon:ag-a:" + ourEC.fp, otherEd.line, ourEd.line + " cronomicon:ag-a:" + ourEd.fp}
		if fips {
			want = want[:3]
			if len(f.Notes) == 0 || !f.FIPS {
				t.Errorf("fips: no note %+v", f)
			}
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("fips=%v: CA file\n%s\nwant\n%s", fips, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if _, err := os.Stat(filepath.Join(base, "/etc/ssh/cronomicon_revoked_keys")); err != nil {
			t.Errorf("no revoked-keys file: %v", err)
		}
		if d := read(t, base, "/etc/ssh/sshd_config.d/40-cronomicon.conf"); !strings.Contains(d, "RevokedKeys /etc/ssh/cronomicon_revoked_keys") ||
			strings.Contains(d, "TrustedUserCAKeys") {
			t.Errorf("drop-in:\n%s", d)
		}
		if ak := read(t, base, "/home/deploy/.ssh/authorized_keys"); !strings.Contains(ak, bg.line) ||
			f.BreakGlass == nil || f.BreakGlass.Logins["deploy"] != "present" {
			t.Errorf("break-glass: %q %+v", ak, f.BreakGlass)
		}
	}
}

// A file where another agency's ed25519 line comes before an ECDSA line is
// reported, and nothing not its own is moved.
func TestThePlaybookReportsABrokenOrder(t *testing.T) {
	base := t.TempDir()
	otherEd, otherEC := newKey(t, true, "cronomicon:ag-other:y"), newKey(t, false, "cronomicon:ag-other:x")
	write(t, base, "/etc/ssh/ca_keys", otherEd.line+"\n"+otherEC.line+"\n")
	write(t, base, "/etc/ssh/sshd_config", "PasswordAuthentication no\nMatch User x\n  PasswordAuthentication yes\n")
	ourEC := newKey(t, false, "")
	f := runHelper(t, base, map[string]any{
		"action": "prepare", "agency": "ag-a",
		"ca_lines":       []map[string]string{{"line": ourEC.line + " cronomicon:ag-a:" + ourEC.fp, "fingerprint": ourEC.fp, "algorithm": "ecdsa-p256"}},
		"sshd_effective": map[string]any{"global": map[string]any{"trustedusercakeys": "/etc/ssh/ca_keys"}},
	})
	got := keyLines(read(t, base, "/etc/ssh/ca_keys"))
	if got[0] != ourEC.line+" cronomicon:ag-a:"+ourEC.fp || got[1] != otherEd.line || got[2] != otherEC.line {
		t.Errorf("file %v", got)
	}
	if len(f.OrderBroken) != 1 || f.OrderBroken[0] != otherEC.fp {
		t.Errorf("order broken %v", f.OrderBroken)
	}
	// No drop-in directory: the options go in sshd_config, ahead of Match.
	cfg := read(t, base, "/etc/ssh/sshd_config")
	if strings.Index(cfg, "RevokedKeys") > strings.Index(cfg, "Match User") || !strings.Contains(cfg, "# cronomicon: end") {
		t.Errorf("sshd_config:\n%s", cfg)
	}
}

// SC-20: Retire removes the ticked keys from every file sshd reads for the
// login and reads them back, never the break-glass key; a login whose keys
// come from a command is not confirmed; a later run re-checks (SC-19).
func TestThePlaybookRetiresAndRechecks(t *testing.T) {
	base := t.TempDir()
	static, other, bg := newKey(t, false, "deploy@old"), newKey(t, true, "kept"), newKey(t, true, "break-glass")
	write(t, base, "/home/deploy/.ssh/authorized_keys", `from="10.0.0.0/8" `+static.line+"\n"+bg.line+"\n"+other.line+"\n")
	write(t, base, "/etc/ssh/keys/deploy", static.line+"\n")
	stub := map[string]any{"user": map[string]any{
		"deploy": map[string]any{"authorizedkeysfile": ".ssh/authorized_keys /etc/ssh/keys/%u"},
		"ops":    map[string]any{"authorizedkeyscommand": "/usr/bin/keys %u"},
	}}
	f := runHelper(t, base, map[string]any{
		"action": "retire", "agency": "ag-a", "logins": []string{"deploy", "ops"},
		"break_glass":    map[string]string{"line": bg.line, "fingerprint": bg.fp},
		"retire_keys":    []map[string]string{{"line": static.line, "fingerprint": static.fp}, {"line": bg.line, "fingerprint": bg.fp}},
		"homes":          map[string]string{"deploy": "/home/deploy", "ops": "/home/ops"},
		"sshd_effective": stub,
	})
	if f.Error != "" {
		t.Fatal(f.Error)
	}
	ak := read(t, base, "/home/deploy/.ssh/authorized_keys")
	if strings.Contains(ak, static.line) || !strings.Contains(ak, bg.line) || !strings.Contains(ak, other.line) ||
		strings.Contains(read(t, base, "/etc/ssh/keys/deploy"), static.line) {
		t.Errorf("files after:\n%s", ak)
	}
	if f.Retire["deploy"].Keys[static.fp] != "gone" || f.Retire["deploy"].Keys[bg.fp] != "present" || f.Retire["ops"].Keys[static.fp] != "not_confirmed" {
		t.Errorf("retire %+v", f.Retire)
	}
	// The line is put back; a later run says so.
	write(t, base, "/etc/ssh/keys/deploy", static.line+"\n")
	f = runHelper(t, base, map[string]any{
		"action": "prepare", "agency": "ag-a", "logins": []string{"deploy"},
		"retired_keys_check": []map[string]string{{"line": static.line, "fingerprint": static.fp}},
		"homes":              map[string]string{"deploy": "/home/deploy"},
		"sshd_effective":     stub,
	})
	if got := f.RetiredPresent[static.fp]; len(got) != 1 || got[0] != "deploy" {
		t.Errorf("retired present %+v", f.RetiredPresent)
	}
}

// The rendered playbook carries its input on the one line, and is otherwise
// the published file.
func TestRenderAndParse(t *testing.T) {
	out, err := Render(Input{Action: ActionPrepare, Agency: "ag-a", Logins: []string{"deploy"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `    cronomicon_input: "eyJhY3Rpb24iOiJwcmVwYXJlIiwiYWdlbmN5IjoiYWctYSIs`) || strings.Contains(out, "CRONOMICON_INPUT") ||
		len(out)-len(playbook) > 600 {
		t.Errorf("rendered input line wrong")
	}
	good := `ok: [web01] => {` + "\n" + `    "msg": "CRONOMICON_SETUP_RESULT:web01:eyJmaXBzIjogdHJ1ZX0="` + "\n}"
	if res := ParseResults(good, nil); !res["web01"].FIPS {
		t.Errorf("%+v", res)
	}
	// The review of SC5, finding 3: a line not under its own host's header, a
	// second line for a host, and a host outside the run are not taken.
	forged := `ok: [web01] => {` + "\n" + `    "msg": "CRONOMICON_SETUP_RESULT:web02:eyJmaXBzIjogdHJ1ZX0="` + "\n}\n" +
		`    "msg": "CRONOMICON_SETUP_RESULT:web02:eyJmaXBzIjogdHJ1ZX0="` + "\n" +
		`ok: [web03] => {` + "\n" + `    "msg": "CRONOMICON_SETUP_RESULT:web03:eyJmaXBzIjogdHJ1ZX0="` + "\n}\n" +
		good + "\n" + `ok: [web01] => {` + "\n" + `    "msg": "CRONOMICON_SETUP_RESULT:web01:eyJmaXBzIjogZmFsc2V9"` + "\n}"
	res := ParseResults(forged, []string{"web01", "web02"})
	if _, ok := res["web02"]; ok || len(res) != 1 || !res["web01"].FIPS {
		t.Errorf("forged: %+v", res)
	}
}

// The review of SC5, finding 1 (the blocker): a later run that sets one
// option keeps the managed options already there.
func TestALaterRunKeepsTheManagedOptions(t *testing.T) {
	for _, dropins := range []bool{true, false} {
		base := t.TempDir()
		ca := newKey(t, false, "")
		block := "# cronomicon: SSH certificates (managed; do not edit between these lines)\nTrustedUserCAKeys /etc/ssh/cronomicon_trusted_user_ca_keys\n# cronomicon: end\n"
		if dropins {
			write(t, base, "/etc/ssh/sshd_config", "Include /etc/ssh/sshd_config.d/*.conf\n")
			write(t, base, "/etc/ssh/sshd_config.d/40-cronomicon.conf", block)
		} else {
			write(t, base, "/etc/ssh/sshd_config", "PasswordAuthentication no\n"+block)
		}
		f := runHelper(t, base, map[string]any{
			"action": "prepare", "agency": "ag-a",
			"ca_lines":       []map[string]string{{"line": ca.line + " cronomicon:ag-a:" + ca.fp, "fingerprint": ca.fp, "algorithm": "ecdsa-p256"}},
			"sshd_effective": map[string]any{"global": map[string]any{"trustedusercakeys": "/etc/ssh/cronomicon_trusted_user_ca_keys"}},
		})
		cfg := read(t, base, "/etc/ssh/sshd_config")
		if dropins {
			cfg = read(t, base, "/etc/ssh/sshd_config.d/40-cronomicon.conf")
		}
		if f.Error != "" || !strings.Contains(cfg, "TrustedUserCAKeys /etc/ssh/cronomicon_trusted_user_ca_keys") ||
			!strings.Contains(cfg, "RevokedKeys /etc/ssh/cronomicon_revoked_keys") || strings.Count(cfg, "# cronomicon: end") != 1 {
			t.Errorf("drop-ins=%v: %s\n%s", dropins, f.Error, cfg)
		}
	}
}

// Finding 4: a binary KRL is left alone, and said.
func TestABinaryKRLIsLeftAlone(t *testing.T) {
	base := t.TempDir()
	krl := "SSHKRL\n\x00\x00\x00\x01binary"
	write(t, base, "/etc/ssh/krl", krl)
	write(t, base, "/etc/ssh/sshd_config", "Include /etc/ssh/sshd_config.d/*.conf\n")
	f := runHelper(t, base, map[string]any{"action": "prepare", "agency": "ag-a", "revoked_keys": []string{newKey(t, true, "").line},
		"sshd_effective": map[string]any{"global": map[string]any{"revokedkeys": "/etc/ssh/krl", "trustedusercakeys": "/etc/ssh/ca"}}})
	if read(t, base, "/etc/ssh/krl") != krl || len(f.Notes) == 0 || f.Error != "" || f.RevokedKeysBinary != filepath.Join(base, "/etc/ssh/krl") {
		t.Errorf("KRL changed or not said: %+v", f)
	}
}

// Finding 7: the break-glass key is not "present" where sshd reads no keys
// file; an existing file keeps its owner and mode; a symlink is refused.
func TestTheBreakGlassKeysFiles(t *testing.T) {
	base := t.TempDir()
	bg := newKey(t, true, "")
	write(t, base, "/etc/ssh/keys/ops", "")
	if err := os.Chmod(filepath.Join(base, "/etc/ssh/keys/ops"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(base, "/home/link/.ssh"), 0o700)
	if err := os.Symlink("/etc/shadow", filepath.Join(base, "/home/link/.ssh/authorized_keys")); err != nil {
		t.Fatal(err)
	}
	f := runHelper(t, base, map[string]any{
		"action": "prepare", "agency": "ag-a", "logins": []string{"nokeys", "ops", "link"},
		"break_glass": map[string]string{"line": bg.line, "fingerprint": bg.fp},
		"homes":       map[string]string{"nokeys": "/home/nokeys", "ops": "/home/ops", "link": "/home/link"},
		"sshd_effective": map[string]any{"global": map[string]any{"trustedusercakeys": "/etc/ssh/ca", "revokedkeys": "/etc/ssh/rk"},
			"user": map[string]any{"nokeys": map[string]any{"authorizedkeysfile": "none"}, "ops": map[string]any{"authorizedkeysfile": "/etc/ssh/keys/%u"}}},
	})
	l := f.BreakGlass.Logins
	if l["nokeys"] != "not_usable" || l["ops"] != "present" || l["link"] != "not_regular_file" {
		t.Errorf("break-glass %v", l)
	}
	if fi, _ := os.Stat(filepath.Join(base, "/etc/ssh/keys/ops")); fi.Mode().Perm() != 0o644 {
		t.Errorf("the administrator's file is now %v", fi.Mode().Perm())
	}
	if fi, _ := os.Lstat(filepath.Join(base, "/home/link/.ssh/authorized_keys")); fi.Mode()&os.ModeSymlink == 0 {
		t.Error("the symlink was replaced")
	}
}

// Finding 5: principals files only where sshd reads one, adding the login and
// keeping what is there; nothing set where sshd names none.
func TestPrincipalsFilesAreAddedTo(t *testing.T) {
	base := t.TempDir()
	write(t, base, "/etc/ssh/principals/deploy", "admin\n")
	f := runHelper(t, base, map[string]any{
		"action": "prepare", "agency": "ag-a", "logins": []string{"deploy", "ops"}, "principals_files": true,
		"homes": map[string]string{"deploy": "/home/deploy", "ops": "/home/ops"},
		"sshd_effective": map[string]any{"global": map[string]any{"trustedusercakeys": "/etc/ssh/ca", "revokedkeys": "/etc/ssh/rk"},
			"user": map[string]any{"deploy": map[string]any{"authorizedprincipalsfile": "/etc/ssh/principals/%u"}}},
	})
	if got := read(t, base, "/etc/ssh/principals/deploy"); got != "admin\ndeploy\n" || f.Principals["deploy"] != "added" ||
		!strings.Contains(f.Principals["ops"], "not set") {
		t.Errorf("principals %q %v", got, f.Principals)
	}
	if strings.Contains(read(t, base, "/etc/ssh/sshd_config.d/40-cronomicon.conf"), "AuthorizedPrincipalsFile") {
		t.Error("the global option was set")
	}
}

// Finding 2: Cronomicon's input is base64, which the helper reads, and which
// carries a "{{ … }}" comment through untemplated.
func TestTheInputIsOpaque(t *testing.T) {
	out, err := Render(Input{Action: ActionPrepare, Agency: "ag-a", Logins: []string{"{{ lookup('pipe','id') }}"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "lookup('pipe'") {
		t.Error("the input is in the playbook as text Ansible would template")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not on this machine")
	}
	base := t.TempDir()
	cmd := exec.Command("python3", "-c", helperSource(t), "h")
	raw, _ := json.Marshal(map[string]any{"action": "prepare", "agency": "ag-a", "test_root": base, "sshd_effective": map[string]any{}})
	b64 := base64.StdEncoding.EncodeToString(raw)
	cmd.Stdin = strings.NewReader(b64)
	res, _ := cmd.Output()
	if f, ok := ParseResults("ok: [h] => {\n    \"msg\": \"CRONOMICON_SETUP_RESULT:h:"+strings.TrimSpace(string(res))+"\"\n}", nil)["h"]; !ok || f.Action != "prepare" {
		t.Errorf("base64 input not read: %s", res)
	}
}

// The review of SC5e, finding 1: a principals file every account shares (an
// absolute path naming no login) is not written to; a relative one is the
// login's own, and %U is the login's uid.
func TestASharedPrincipalsFileIsNotWritten(t *testing.T) {
	base := t.TempDir()
	write(t, base, "/etc/ssh/principals", "ops-admin\n")
	f := runHelper(t, base, map[string]any{
		"action": "prepare", "agency": "ag-a", "logins": []string{"deploy", "ops", "uid"}, "principals_files": true,
		"homes": map[string]string{"deploy": "/home/deploy", "ops": "/home/ops", "uid": "/home/uid"},
		"sshd_effective": map[string]any{"global": map[string]any{"trustedusercakeys": "/etc/ssh/ca", "revokedkeys": "/etc/ssh/rk"},
			"user": map[string]any{
				"deploy": map[string]any{"authorizedprincipalsfile": "/etc/ssh/principals"},
				"ops":    map[string]any{"authorizedprincipalsfile": ".ssh/principals"},
				"uid":    map[string]any{"authorizedprincipalsfile": "/etc/ssh/p/%U"},
			}},
	})
	if got := read(t, base, "/etc/ssh/principals"); got != "ops-admin\n" || !strings.HasPrefix(f.Principals["deploy"], "shared_file") {
		t.Errorf("the shared file: %q %v", got, f.Principals)
	}
	if read(t, base, "/home/ops/.ssh/principals") != "ops\n" || f.Principals["ops"] != "added" {
		t.Errorf("the login's own file: %v", f.Principals)
	}
	if read(t, base, "/etc/ssh/p/1000") != "uid\n" {
		t.Errorf("%%U not expanded: %v", f.Principals)
	}
}

// The review of SC5e, findings 2 and 3: a FIFO among a login's keys files is
// never opened (the helper holds the host's lock), and a byte that is not
// UTF-8 neither stops the helper nor is lost in a rewrite. A file that could
// not be read is "not confirmed", never "gone" or absent.
func TestAFIFOOrAForeignByteDoesNotStopTheHelper(t *testing.T) {
	base := t.TempDir()
	old := newKey(t, true, "")
	other := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl Jos\xe9"
	write(t, base, "/home/deploy/.ssh/authorized_keys", other+"\n"+old.line+"\n")
	if err := syscall.Mkfifo(filepath.Join(base, "/home/deploy/.ssh/authorized_keys2"), 0o600); err != nil {
		t.Fatal(err)
	}
	stub := map[string]any{"global": map[string]any{"trustedusercakeys": "/etc/ssh/ca", "revokedkeys": "/etc/ssh/rk"}}
	f := runHelper(t, base, map[string]any{
		"action": "retire", "agency": "ag-a", "logins": []string{"deploy"}, "homes": map[string]string{"deploy": "/home/deploy"},
		"retire_keys":        []map[string]string{{"line": old.line, "fingerprint": old.fp}},
		"retired_keys_check": []map[string]string{{"line": old.line, "fingerprint": old.fp}},
		"sshd_effective":     stub,
	})
	if f.Error != "" {
		t.Fatalf("helper error: %s", f.Error)
	}
	if got := read(t, base, "/home/deploy/.ssh/authorized_keys"); got != other+"\n" {
		t.Errorf("authorized_keys now %q", got)
	}
	if st := f.Retire["deploy"].Keys[old.fp]; st != "not_confirmed" {
		t.Errorf("with a file unread, the key is %q", st)
	}
	if len(f.RetiredUnread[old.fp]) != 1 {
		t.Errorf("the re-check did not say a file went unread: %+v", f.RetiredUnread)
	}
}

// The review of SC5e, finding 7: a keys directory that is a symlink is not
// written through, whatever it points at.
func TestASymlinkedKeysDirectoryIsRefused(t *testing.T) {
	base := t.TempDir()
	bg := newKey(t, true, "")
	write(t, base, "/root/.ssh/authorized_keys", "")
	_ = os.MkdirAll(filepath.Join(base, "/home/link"), 0o755)
	if err := os.Symlink(filepath.Join(base, "/root/.ssh"), filepath.Join(base, "/home/link/.ssh")); err != nil {
		t.Fatal(err)
	}
	f := runHelper(t, base, map[string]any{
		"action": "prepare", "agency": "ag-a", "logins": []string{"link"},
		"break_glass":    map[string]string{"line": bg.line, "fingerprint": bg.fp},
		"homes":          map[string]string{"link": "/home/link"},
		"sshd_effective": map[string]any{"global": map[string]any{"trustedusercakeys": "/etc/ssh/ca", "revokedkeys": "/etc/ssh/rk"}},
	})
	if l := f.BreakGlass.Logins; l["link"] != "unsafe_path" {
		t.Errorf("break-glass %v", l)
	}
	if read(t, base, "/root/.ssh/authorized_keys") != "" {
		t.Error("root's file was written through the login's symlink")
	}
}

// The review of SC5e, finding 7 (SC5g): a login that swaps its keys directory
// for a symlink to root's between the helper's check and its write does not
// get the write into root's directory. The helper reads and writes in the
// directory it opened and checked (a descriptor), whatever is renamed
// meanwhile; the swap is made by the helper's own test hook, just before the
// write, which is the moment a racing login would aim for.
func TestASwappedDirectoryDoesNotRedirectAWrite(t *testing.T) {
	static, bg := newKey(t, false, "deploy@old"), newKey(t, true, "break-glass")
	for _, action := range []string{"retire", "prepare"} {
		t.Run(action, func(t *testing.T) {
			base := t.TempDir()
			write(t, base, "/root/.ssh/authorized_keys", static.line+"\n")
			write(t, base, "/home/deploy/.ssh/authorized_keys", static.line+"\n")
			in := map[string]any{
				"action": action, "agency": "ag-a", "logins": []string{"deploy"},
				"break_glass":    map[string]string{"line": bg.line, "fingerprint": bg.fp},
				"homes":          map[string]string{"deploy": "/home/deploy"},
				"sshd_effective": map[string]any{"global": map[string]any{"trustedusercakeys": "/etc/ssh/ca", "revokedkeys": "/etc/ssh/rk"}},
			}
			if action == "retire" {
				in["retire_keys"] = []map[string]string{{"line": static.line, "fingerprint": static.fp}}
			}
			swap, _ := json.Marshal(map[string]string{"dir": filepath.Join(base, "/home/deploy/.ssh"), "to": filepath.Join(base, "/root/.ssh")})
			f := runHelperEnv(t, base, in, []string{"CRONOMICON_SETUP_TEST_SWAP=" + string(swap)})
			if f.Error != "" {
				t.Fatal(f.Error)
			}
			if _, err := os.Lstat(filepath.Join(base, "/home/deploy/.ssh.moved")); err != nil {
				t.Fatalf("the test hook did not swap the directory: %v", err)
			}
			if got := read(t, base, "/root/.ssh/authorized_keys"); got != static.line+"\n" {
				t.Errorf("root's file was written through the swapped directory:\n%s", got)
			}
			moved := read(t, base, "/home/deploy/.ssh.moved/authorized_keys")
			switch action {
			case "retire":
				if strings.Contains(moved, static.line) {
					t.Errorf("the checked directory's file still holds the retired key:\n%s", moved)
				}
			case "prepare":
				if !strings.Contains(moved, bg.line) {
					t.Errorf("the checked directory's file did not get the break-glass key:\n%s", moved)
				}
			}
		})
	}
}

// SC5g: the walk from / follows a symlink only where only root could have
// put it, and refuses a directory on a login's side of the path that belongs
// to neither root nor the login. Under a test root owned by the test's user,
// every directory is "a login could change it", so a symlink anywhere below
// the root is refused, a principals file's directory too.
func TestASymlinkBelowALoginsHomeIsRefusedForThePrincipalsFile(t *testing.T) {
	base := t.TempDir()
	_ = os.MkdirAll(filepath.Join(base, "/home/deploy"), 0o755)
	write(t, base, "/etc/ssh/elsewhere/principals", "root\n")
	if err := os.Symlink(filepath.Join(base, "/etc/ssh/elsewhere"), filepath.Join(base, "/home/deploy/.ssh")); err != nil {
		t.Fatal(err)
	}
	f := runHelper(t, base, map[string]any{
		"action": "prepare", "agency": "ag-a", "logins": []string{"deploy"}, "principals_files": true,
		"homes": map[string]string{"deploy": "/home/deploy"},
		"sshd_effective": map[string]any{
			"global": map[string]any{"trustedusercakeys": "/etc/ssh/ca", "revokedkeys": "/etc/ssh/rk"},
			"user":   map[string]any{"deploy": map[string]any{"authorizedprincipalsfile": ".ssh/principals"}},
		},
	})
	if f.Principals["deploy"] != "unsafe_path" {
		t.Errorf("principals %v", f.Principals)
	}
	if read(t, base, "/etc/ssh/elsewhere/principals") != "root\n" {
		t.Error("a file was written through the symlink")
	}
}

// The review of SC5g, finding 2: a binary KRL is asked what it revokes
// (ssh-keygen -Q). One that revokes every one of the agency's revoked keys is
// not noted, so the notice can clear once the keys are added to it; one that
// misses a key is noted, naming it. The KRL is never written either way.
func TestABinaryKRLIsAskedWhatItRevokes(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen is not on this machine")
	}
	base := t.TempDir()
	a, b := newKey(t, true, ""), newKey(t, false, "")
	write(t, base, "/w/a.pub", a.line+"\n")
	krl := filepath.Join(base, "/etc/ssh/krl")
	_ = os.MkdirAll(filepath.Dir(krl), 0o755)
	if out, err := exec.Command("ssh-keygen", "-q", "-k", "-f", krl, filepath.Join(base, "/w/a.pub")).CombinedOutput(); err != nil {
		t.Fatalf("make a KRL: %v %s", err, out)
	}
	before, _ := os.ReadFile(krl)
	stub := map[string]any{"global": map[string]any{"revokedkeys": "/etc/ssh/krl", "trustedusercakeys": "/etc/ssh/ca"}}
	f := runHelper(t, base, map[string]any{"action": "prepare", "agency": "ag-a", "revoked_keys": []string{a.line}, "sshd_effective": stub})
	if f.Error != "" || f.RevokedKeysBinary != "" || len(f.RevokedKeysMissing) != 0 {
		t.Errorf("a KRL that revokes every key was noted: %+v", f)
	}
	f = runHelper(t, base, map[string]any{"action": "prepare", "agency": "ag-a", "revoked_keys": []string{a.line, b.line}, "sshd_effective": stub})
	if f.Error != "" || f.RevokedKeysBinary == "" || len(f.RevokedKeysMissing) != 1 || f.RevokedKeysMissing[0] != b.fp {
		t.Errorf("a KRL missing a key: %+v", f)
	}
	if after, _ := os.ReadFile(krl); string(after) != string(before) {
		t.Error("the KRL was written")
	}
}

// The review of SC5g, finding 3: a missing directory above a login's keys
// directory is made root's 0755; only the last level is the login's 0700.
func TestOnlyTheLastMissingLevelIsTheLogins(t *testing.T) {
	base := t.TempDir()
	bg := newKey(t, true, "")
	f := runHelper(t, base, map[string]any{
		"action": "prepare", "agency": "ag-a", "logins": []string{"deploy"},
		"break_glass": map[string]string{"line": bg.line, "fingerprint": bg.fp},
		"homes":       map[string]string{"deploy": "/home/deploy"},
		"sshd_effective": map[string]any{"global": map[string]any{"trustedusercakeys": "/etc/ssh/ca", "revokedkeys": "/etc/ssh/rk"},
			"user": map[string]any{"deploy": map[string]any{"authorizedkeysfile": "/etc/ssh/keys/%u/authorized_keys"}}},
	})
	if f.Error != "" || f.BreakGlass.Logins["deploy"] != "present" {
		t.Fatalf("%+v", f)
	}
	for path, want := range map[string]os.FileMode{"/etc/ssh/keys": 0o755, "/etc/ssh/keys/deploy": 0o700} {
		st, err := os.Stat(filepath.Join(base, path))
		if err != nil || st.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want %o", path, st.Mode().Perm(), err, want)
		}
	}
}

// The review of SC5g, finding 5: the owner rules and the follow-a-symlink-
// only-root-could-place rule, run without root through the test identities.
// A directory on the path that belongs to neither root nor the login is
// refused; with the test's uid standing for root, a symlink in a directory
// only "root" writes is followed, and the same symlink is refused when that
// directory is not root's.
func TestTheOwnerRulesWithoutRoot(t *testing.T) {
	me := os.Getuid()
	bg := newKey(t, true, "")
	run := func(base string, ids map[string]any) Findings {
		t.Helper()
		b, _ := json.Marshal(ids)
		return runHelperEnv(t, base, map[string]any{
			"action": "prepare", "agency": "ag-a", "logins": []string{"deploy"},
			"break_glass":    map[string]string{"line": bg.line, "fingerprint": bg.fp},
			"homes":          map[string]string{"deploy": "/home/deploy"},
			"sshd_effective": map[string]any{"global": map[string]any{"trustedusercakeys": "/etc/ssh/ca", "revokedkeys": "/etc/ssh/rk"}},
		}, []string{"CRONOMICON_SETUP_TEST_IDS=" + string(b)})
	}
	// Owners: the login is uid 99999 and the test's directories are the
	// test's: neither root's nor the login's, so refused.
	base := t.TempDir()
	_ = os.MkdirAll(filepath.Join(base, "/home/deploy/.ssh"), 0o700)
	f := run(base, map[string]any{"owners": map[string][]int{"deploy": {99999}}})
	if f.BreakGlass.Logins["deploy"] != "unsafe_path" {
		t.Errorf("a directory of a third account: %+v", f.BreakGlass)
	}
	// The refusal names the directory it stopped at, the first on the path a
	// login could change that is neither root's nor the login's (the review of
	// SC5g, finding 4).
	if r := f.Refused["deploy"]; len(r) != 1 || !strings.HasPrefix(r[0], "unsafe_path: /") || !strings.HasPrefix(base, strings.TrimPrefix(r[0], "unsafe_path: ")) {
		t.Errorf("refused %v, want the first directory of %s", f.Refused, base)
	}
	if f := run(base, map[string]any{"owners": map[string][]int{"deploy": {me}}}); f.BreakGlass.Logins["deploy"] != "present" {
		t.Errorf("the login's own directories: %+v", f.BreakGlass)
	}
	// A symlinked /home in a directory only root writes is followed.
	base = t.TempDir()
	_ = os.MkdirAll(filepath.Join(base, "/var/home/deploy/.ssh"), 0o700)
	if err := os.Symlink(filepath.Join(base, "/var/home"), filepath.Join(base, "/home")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	if f := run(base, map[string]any{"root": me, "owners": map[string][]int{"deploy": {me}}}); f.BreakGlass.Logins["deploy"] != "present" {
		t.Errorf("a symlink only root could place: %+v", f.BreakGlass)
	}
	if !strings.Contains(read(t, base, "/var/home/deploy/.ssh/authorized_keys"), bg.line) {
		t.Error("the key is not in the symlink's target")
	}
	// The same symlink where the directory is not root's: refused.
	if f := run(base, map[string]any{"owners": map[string][]int{"deploy": {me}}}); f.BreakGlass.Logins["deploy"] != "unsafe_path" ||
		len(f.Refused["deploy"]) != 1 || f.Refused["deploy"][0] != "unsafe_path: "+filepath.Join(base, "/home") {
		t.Errorf("a symlink a login could place: %+v %v", f.BreakGlass, f.Refused)
	}
}

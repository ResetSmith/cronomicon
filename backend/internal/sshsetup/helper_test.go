package sshsetup

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not on this machine")
	}
	in["test_root"] = base
	body, _ := json.Marshal(in)
	cmd := exec.Command("python3", "-c", helperSource(t))
	cmd.Stdin = strings.NewReader(string(body))
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			t.Logf("stderr: %s", ee.Stderr)
		}
	}
	res := ParseResults("CRONOMICON_SETUP_RESULT:h:" + strings.TrimSpace(string(out)))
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
	if !strings.Contains(out, `    cronomicon: {"action":"prepare","agency":"ag-a"`) || strings.Contains(out, "CRONOMICON_INPUT") ||
		len(out)-len(playbook) > 400 {
		t.Errorf("rendered input line wrong")
	}
	res := ParseResults(`ok: [web01] => {` + "\n" + `    "msg": "CRONOMICON_SETUP_RESULT:web01:eyJmaXBzIjogdHJ1ZX0="` + "\n}")
	if !res["web01"].FIPS {
		t.Errorf("%+v", res)
	}
}

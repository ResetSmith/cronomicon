package agent

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// TestAFileBoundSecretReachesAnAnsibleRunAsAPath: 2.5.7 RK-12. The run's
// environment holds the PATH of a 0600 file, never the value; the play reads
// the value from the file; the child's /proc/<pid>/environ has no value
// either; and the file is gone when the run ends.
func TestAFileBoundSecretReachesAnAnsibleRunAsAPath(t *testing.T) {
	const value = "S3CRET-FILE-DELIVERED-VALUE"
	// The fake ansible-playbook prints its environment, the file's contents,
	// its own /proc environ, and where the file was.
	fakeToolchain(t, `env
echo "CONTENT=$(cat "$CRONOMICON_SECRET_DBPASS")"
tr '\0' '\n' < /proc/$$/environ | sed 's/^/PROC:/'
echo "PATH_WAS=$CRONOMICON_SECRET_DBPASS"
`)
	stateDir := t.TempDir()
	e := &executor{ssh: &sshRunner{}, cfg: Config{StateDir: stateDir, NoSandbox: true}, settings: &settingsStore{}}
	buf := &logBuffer{}
	m := &runnerproto.ManifestResponse{
		TraceID: "t-file", RunType: "ansible", Body: "- hosts: all\n",
		SecretFiles:    []runnerproto.ManifestSecretFile{{Name: "DBPASS", Reference: "CRONOMICON_SECRET_DBPASS", Value: value}},
		EnvPassthrough: []string{},
	}
	if code := e.run(context.Background(), m, buf); code != 0 {
		t.Fatalf("exit %d:\n%s", code, buf.pending())
	}
	out := string(buf.pending())
	if !strings.Contains(out, "CONTENT="+value) {
		t.Fatalf("the play could not read the file:\n%s", out)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "CONTENT=") {
			continue
		}
		if strings.Contains(l, value) {
			t.Errorf("the value is in the run's environment or log: %q", l)
		}
	}
	var path string
	for _, l := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(l, "PATH_WAS="); ok {
			path = p
		}
	}
	if path == "" || !strings.HasPrefix(path, "/") {
		t.Fatalf("the reference is not a path: %q", path)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the file outlived the run: %v", err)
	}
}

package agent

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// A setup run's Ansible output is pinned to the shape its findings are read
// from, over a job's env and the agent's own (the review of SC5e, finding 4);
// any other Ansible run's is left as its host configures it.
func TestASetupRunPinsAnsiblesOutput(t *testing.T) {
	stateDir, err := os.MkdirTemp("", "crn-st-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	t.Setenv("ANSIBLE_STDOUT_CALLBACK", "yaml")
	emit, lines := fakeToolchain(t, `echo "cb=$ANSIBLE_STDOUT_CALLBACK fmt=$ANSIBLE_CALLBACK_RESULT_FORMAT color=$ANSIBLE_FORCE_COLOR"`+"\n")
	for _, setup := range []bool{true, false} {
		m := &runnerproto.ManifestResponse{
			RunType:        "ansible",
			Body:           "- hosts: all\n",
			Env:            map[string]string{"ANSIBLE_STDOUT_CALLBACK": "yaml", "ANSIBLE_FORCE_COLOR": "1"},
			EnvPassthrough: []string{"ANSIBLE_STDOUT_CALLBACK"},
			SetupRun:       setup,
		}
		if code := runLocalToolchain(context.Background(), m, Config{StateDir: stateDir}, emit); code != 0 {
			t.Fatalf("exit = %d; lines: %v", code, lines())
		}
	}
	var got []string
	for _, l := range lines() {
		if strings.HasPrefix(l, "cb=") {
			got = append(got, l)
		}
	}
	want := []string{"cb=ansible.builtin.default fmt=json color=0", "cb=yaml fmt= color=1"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q, want %q", got, want)
	}
}

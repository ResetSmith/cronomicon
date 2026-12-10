package runner

import (
	"testing"

	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// The review of SC5e, finding 11: a target whose name or address an INI line
// (or the findings' parser) would misread is left out, never reached by its
// name instead of its recorded address.
func TestTheSetupInventoryLeavesOutWhatItCannotSay(t *testing.T) {
	got := setupInventory([]runnerproto.ManifestTarget{
		{Name: "web1", Address: "10.0.0.5", Port: 2222},
		{Name: "v6", Address: "fe80::1"},
		{Name: "web[1:3]"},
		{Name: "odd", Address: "10.0.0.6 ansible_user=root"},
		{Name: "bare"},
	})
	want := "[all]\nweb1 ansible_host=10.0.0.5 ansible_port=2222\nv6 ansible_host=fe80::1\nbare\n"
	if got != want {
		t.Errorf("inventory\n%s\nwant\n%s", got, want)
	}
}

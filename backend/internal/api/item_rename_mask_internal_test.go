package api

import (
	"testing"

	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/rename"
)

// The review of 2.7.1: what a key's preview finds in agencies the caller may
// not read is counted by what happens to it. A Git job file there is
// othersGitJobs (the word covers it), never `others` (what moves); an
// inventory or a name already in use is othersUnchanged.
func TestSR_MaskKeyReportSplitsWhatItHides(t *testing.T) {
	fin := auth.Identity{Email: "fin@test", Grants: []auth.RoleGrant{{Role: "admin", Agency: "ag-fin", Scopes: []string{"fin-hosts"}}}}
	rep := &rename.KeyReport{
		Bindings:        []rename.BindingRef{{Agency: "ag-fin"}, {Agency: "ag-tax"}},
		LoginJobs:       []rename.Ref{{Agency: "ag-tax"}},
		HostRecords:     []rename.Ref{{Agency: "ag-tax"}},
		GitJobs:         []rename.Ref{{Agency: "ag-fin", Name: "fin-git"}, {Agency: "ag-tax", Name: "tax-git"}, {Agency: "ag-tax", Name: "tax-git-2"}},
		Inventories:     []rename.Ref{{Agency: "ag-tax"}},
		AlreadyBindings: []rename.BindingRef{{Agency: "ag-tax"}},
		AlreadyJobs:     []rename.Ref{{Agency: "ag-fin"}},
	}
	if !rep.NeedsAck() {
		t.Fatal("the unmasked report needs the word")
	}
	h := maskKeyReport(fin, rep)
	if h.Others != 3 || h.OthersGitJobs != 2 || h.OthersUnchanged != 2 {
		t.Errorf("hidden: others %d, othersGitJobs %d, othersUnchanged %d; want 3, 2, 2", h.Others, h.OthersGitJobs, h.OthersUnchanged)
	}
	if len(rep.GitJobs) != 1 || rep.GitJobs[0].Name != "fin-git" || len(rep.Bindings) != 1 || len(rep.AlreadyJobs) != 1 {
		t.Errorf("kept: %+v", rep)
	}
	for _, r := range rep.GitJobs {
		if r.Agency != "ag-fin" {
			t.Errorf("a Git job of another agency is named: %+v", r)
		}
	}
}

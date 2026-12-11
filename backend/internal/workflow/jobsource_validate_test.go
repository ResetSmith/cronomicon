package workflow_test

import (
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/workflow"
)

// The review of DS3, finding 4: a jobSource is a statement that must hold
// (question 276), so one that names no source is refused by the step
// vocabulary check (an error in the composer, a warning at sync), on a step
// and on a parallel arm alike. Empty, git and cronomicon are accepted.
func TestAJobSourceThatNamesNoSourceIsRefused(t *testing.T) {
	for _, c := range []struct {
		steps []workflow.Step
		bad   bool
	}{
		{[]workflow.Step{{Type: "job", Name: "a"}}, false},
		{[]workflow.Step{{Type: "job", Name: "a", Source: "git"}}, false},
		{[]workflow.Step{{Type: "job", Name: "a", Source: "cronomicon"}}, false},
		{[]workflow.Step{{Type: "job", Name: "a", Source: "Cronomicon"}}, true},
		{[]workflow.Step{{Type: "parallel", Name: "p", Jobs: []workflow.Step{{Name: "a", Source: "app"}}}}, true},
	} {
		errs := workflow.ValidateSteps(c.steps)
		got := false
		for _, e := range errs {
			if e.Field == "jobSource" && strings.Contains(e.Message, "names no source") {
				got = true
			}
		}
		if got != c.bad {
			t.Errorf("%+v: refused %v, want %v (%v)", c.steps, got, c.bad, errs)
		}
	}
}

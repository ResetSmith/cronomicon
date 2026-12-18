package rename

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/workflow"
)

// A workflow built in the app pins each job step by the job's uid and keeps
// the job's name beside it (2.6.0 DS-10). The name is a copy, but it is also
// the step's key: a later step's input names it (inputs.*.fromStep), a branch
// tests it (condition.jobRef), and a child run is recorded under it. So a
// renamed job's pinned steps are given the new name, and every reference to
// the old key is given it too, in one rewrite (NM-3).
//
// A sub-workflow step names what it runs in a field of its own (workflow,
// pinned by workflowUid); its key (name) is the parent's and is not touched.

// errStepClash refuses a rename that would change what a graph's references
// mean: another step of the graph has the old name or the new one as its key.
type errStepClash struct{ step string }

func (e errStepClash) Error() string {
	return "another step of the workflow is keyed " + e.step
}

// rewriteJobSteps gives the steps of raw pinned to uid the name newName, and
// every reference to their key (oldName) the new key. It reports whether it
// changed anything. The result is read back as the engine reads it and must be
// raw with exactly that change; if it is not (a key spelled in another letter
// case, which the engine reads and this walk does not), it is an error and the
// rename does not happen.
func rewriteJobSteps(raw []byte, uid, oldName, newName string) ([]byte, bool, error) {
	before, err := workflow.ParseSteps(string(bytes.TrimSpace(raw)))
	if err != nil {
		return nil, false, err
	}
	mine := 0
	var clash string
	walkTyped(before, func(s workflow.Step) {
		kind := stepKind(s)
		if kind == "job" && s.JobUID == uid {
			mine++
			if s.Name != oldName {
				clash = s.Name
			}
			return
		}
		if s.Name == oldName || s.Name == newName {
			clash = s.Name
		}
	})
	if mine == 0 {
		return raw, false, nil
	}
	if clash != "" {
		return nil, false, errStepClash{step: clash}
	}

	var steps []any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&steps); err != nil {
		return nil, false, fmt.Errorf("parse workflow steps: %w", err)
	}
	walkMaps(steps, func(m map[string]any) {
		if k, _ := m["type"].(string); (k == "" || k == "job") && str(m, "jobUid") == uid {
			m["name"] = newName
		}
		if in, ok := m["inputs"].(map[string]any); ok {
			for _, v := range in {
				if ref, ok := v.(map[string]any); ok && str(ref, "fromStep") == oldName {
					ref["fromStep"] = newName
				}
			}
		}
		if c, ok := m["condition"].(map[string]any); ok && str(c, "jobRef") == oldName {
			c["jobRef"] = newName
		}
	})
	out, err := encode(steps)
	if err != nil {
		return nil, false, err
	}
	after, err := workflow.ParseSteps(string(out))
	if err != nil {
		return nil, false, err
	}
	want := flatten(before, func(s *workflow.Step) {
		if stepKind(*s) == "job" && s.JobUID == uid {
			s.Name = newName
		}
		for k, in := range s.Inputs {
			if in.FromStep == oldName {
				in.FromStep = newName
				s.Inputs[k] = in
			}
		}
		if s.Condition != nil && s.Condition.JobRef == oldName {
			s.Condition.JobRef = newName
		}
	})
	if got := flatten(after, nil); !equal(got, want) {
		return nil, false, fmt.Errorf("its steps spell a key in another letter case than a rename writes; open it in the editor and save it, then rename again")
	}
	return out, true, nil
}

// rewriteWorkflowSteps gives the sub-workflow steps of raw pinned to uid the
// name newName in the field that says what they run.
func rewriteWorkflowSteps(raw []byte, uid, newName string) ([]byte, bool, error) {
	before, err := workflow.ParseSteps(string(bytes.TrimSpace(raw)))
	if err != nil {
		return nil, false, err
	}
	mine := 0
	walkTyped(before, func(s workflow.Step) {
		if stepKind(s) == "workflow" && s.WorkflowUID == uid {
			mine++
		}
	})
	if mine == 0 {
		return raw, false, nil
	}
	var steps []any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&steps); err != nil {
		return nil, false, fmt.Errorf("parse workflow steps: %w", err)
	}
	walkMaps(steps, func(m map[string]any) {
		if k, _ := m["type"].(string); k == "workflow" && str(m, "workflowUid") == uid {
			m["workflow"] = newName
		}
	})
	out, err := encode(steps)
	if err != nil {
		return nil, false, err
	}
	after, err := workflow.ParseSteps(string(out))
	if err != nil {
		return nil, false, err
	}
	want := flatten(before, func(s *workflow.Step) {
		if stepKind(*s) == "workflow" && s.WorkflowUID == uid {
			s.Workflow = newName
		}
	})
	if got := flatten(after, nil); !equal(got, want) {
		return nil, false, fmt.Errorf("its steps spell a key in another letter case than a rename writes; open it in the editor and save it, then rename again")
	}
	return out, true, nil
}

func stepKind(s workflow.Step) string {
	if s.Type == "" {
		return "job"
	}
	return s.Type
}

// walkTyped visits every step the engine's walk reaches: a parallel's arms, a
// sequence's steps, a branch's two arms, and the branch itself.
func walkTyped(steps []workflow.Step, f func(workflow.Step)) {
	for _, s := range steps {
		f(s)
		walkTyped(s.Jobs, f)
		walkTyped(s.Steps, f)
		if s.Pass != nil {
			walkTyped(s.Pass.Steps, f)
		}
		if s.Fail != nil {
			walkTyped(s.Fail.Steps, f)
		}
	}
}

// walkMaps visits the same steps in the JSON, as written.
func walkMaps(steps []any, f func(map[string]any)) {
	for _, x := range steps {
		m, ok := x.(map[string]any)
		if !ok {
			continue
		}
		f(m)
		for _, key := range []string{"jobs", "steps"} {
			if l, ok := m[key].([]any); ok {
				walkMaps(l, f)
			}
		}
		for _, key := range []string{"pass", "fail"} {
			if arm, ok := m[key].(map[string]any); ok {
				if l, ok := arm["steps"].([]any); ok {
					walkMaps(l, f)
				}
			}
		}
	}
}

func str(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

func encode(steps []any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(steps); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// flatten writes a graph as the engine reads it, one line per step in its
// walk, after change (when given) has been applied to a copy of each step.
func flatten(steps []workflow.Step, change func(*workflow.Step)) []string {
	var out []string
	var walk func([]workflow.Step, string)
	walk = func(ss []workflow.Step, at string) {
		for i, s := range ss {
			c := s
			c.Jobs, c.Steps, c.Pass, c.Fail = nil, nil, nil, nil
			if s.Inputs != nil {
				c.Inputs = make(map[string]workflow.InputRef, len(s.Inputs))
				for k, v := range s.Inputs {
					c.Inputs[k] = v
				}
			}
			if s.Condition != nil {
				cond := *s.Condition
				c.Condition = &cond
			}
			if change != nil {
				change(&c)
			}
			var keys []string
			for k, v := range c.Inputs {
				keys = append(keys, k+"<"+v.FromStep+"."+v.FromOutput)
			}
			sort.Strings(keys)
			cond := ""
			if c.Condition != nil {
				cond = fmt.Sprintf("%+v", *c.Condition)
			}
			pos := fmt.Sprintf("%s/%d", at, i)
			out = append(out, fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%s|%s",
				pos, c.Type, c.Name, c.JobUID, c.Source, c.Workflow, c.WorkflowUID, strings.Join(keys, ","), cond))
			walk(s.Jobs, pos+"j")
			walk(s.Steps, pos+"s")
			if s.Pass != nil {
				walk(s.Pass.Steps, pos+"p")
			}
			if s.Fail != nil {
				walk(s.Fail.Steps, pos+"f")
			}
		}
	}
	walk(steps, "")
	return out
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

type stepT = workflow.Step

func parse(raw string) ([]workflow.Step, error) {
	return workflow.ParseSteps(strings.TrimSpace(raw))
}

// Querier is *sql.DB and *sql.Tx alike.
type Querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// CurrentNames gives every pinned step of raw the name its definition has
// now: a job step's name (and every reference to its old key), a sub-workflow
// step's "workflow". A revision of a workflow saved before one of its jobs or
// children was renamed is restored through it (the editors refuse a pinned
// step whose name is not its definition's). A step it cannot bring up to date
// (its definition gone, a key clash) is left as it was, for the save's own
// checks to answer.
func CurrentNames(ctx context.Context, q Querier, raw []byte) []byte {
	steps, err := parse(string(raw))
	if err != nil {
		return raw
	}
	jobs := map[string]string{}
	children := map[string]string{}
	walkTyped(steps, func(s workflow.Step) {
		switch {
		case stepKind(s) == "job" && s.JobUID != "":
			jobs[s.JobUID] = s.Name
		case stepKind(s) == "workflow" && s.WorkflowUID != "":
			children[s.WorkflowUID] = s.Workflow
		}
	})
	current := func(table, uid string) string {
		var n string
		if err := q.QueryRowContext(ctx, `SELECT name FROM `+table+` WHERE uid = ?`, uid).Scan(&n); err != nil {
			return ""
		}
		return n
	}
	out := raw
	for uid, had := range jobs {
		if now := current("jobs", uid); now != "" && now != had {
			if next, changed, err := rewriteJobSteps(out, uid, had, now); err == nil && changed {
				out = next
			}
		}
	}
	for uid, had := range children {
		if now := current("workflows", uid); now != "" && now != had {
			if next, changed, err := rewriteWorkflowSteps(out, uid, now); err == nil && changed {
				out = next
			}
		}
	}
	return out
}

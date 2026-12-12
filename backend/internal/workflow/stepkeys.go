package workflow

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// A step's keys (2.6.0 DS-8). A workflow built in the app and a workflow file
// store the same steps: the JSON of Step. ParseSteps is not strict, so a key it
// does not know is stored and ignored when the workflow runs: a file's
// `backoff_seconds` (the spelling a JOB's file uses) or `job_source` reads as
// written and does nothing. UnknownStepKeys names them, for sync and
// `cronomicon validate` to warn about; the keys are read from the types
// themselves, so a field added to Step is known here the day it is added.

// jsonKeys are the JSON names of a struct's fields.
func jsonKeys(v any) map[string]bool {
	out := map[string]bool{}
	t := reflect.TypeOf(v)
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if name != "" && name != "-" {
			out[name] = true
		}
	}
	return out
}

var (
	stepKeys      = jsonKeys(Step{})
	branchKeys    = jsonKeys(Branch{})
	conditionKeys = jsonKeys(Condition{})
	inputRefKeys  = jsonKeys(InputRef{})
)

// StepKeys are the keys a step may carry, sorted.
func StepKeys() []string {
	out := make([]string, 0, len(stepKeys))
	for k := range stepKeys {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// UnknownStepKeys walks a raw step graph (as a workflow file or a request
// carries it) and returns the keys no reader knows, each with where it is:
// "steps[1].jobs[0].backoff_seconds". Nil when every key is known.
func UnknownStepKeys(steps []any) []string {
	var out []string
	unknown := func(m map[string]any, known map[string]bool, at string) {
		var keys []string
		for k := range m {
			if !known[k] {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			out = append(out, at+"."+k)
		}
	}
	var walk func(list []any, at string)
	walk = func(list []any, at string) {
		for i, raw := range list {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			here := fmt.Sprintf("%s[%d]", at, i)
			unknown(m, stepKeys, here)
			for _, key := range []string{"jobs", "steps"} {
				if nested, ok := m[key].([]any); ok {
					walk(nested, here+"."+key)
				}
			}
			for _, key := range []string{"pass", "fail"} {
				if arm, ok := m[key].(map[string]any); ok {
					unknown(arm, branchKeys, here+"."+key)
					if nested, ok := arm["steps"].([]any); ok {
						walk(nested, here+"."+key+".steps")
					}
				}
			}
			if c, ok := m["condition"].(map[string]any); ok {
				unknown(c, conditionKeys, here+".condition")
			}
			if inputs, ok := m["inputs"].(map[string]any); ok {
				var names []string
				for name := range inputs {
					names = append(names, name)
				}
				sort.Strings(names)
				for _, name := range names {
					if ref, ok := inputs[name].(map[string]any); ok {
						unknown(ref, inputRefKeys, here+".inputs."+name)
					}
				}
			}
		}
	}
	walk(steps, "steps")
	return out
}

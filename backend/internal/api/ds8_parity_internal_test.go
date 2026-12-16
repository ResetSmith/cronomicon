package api

import (
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/gitlab"
	"github.com/ResetSmith/cronomicon/internal/workflow"
)

// 2.6.0 DS-8, the standing half: a Git-owned definition can say what an
// app-owned one can, and this is what keeps that true.
//
// A job, a workflow and a schedule each have two shapes: what the app's editor
// sends (the compose input) and what a file of a repository says (the YAML).
// Three keys had drifted apart with nothing to catch it: a job's env,
// backoffSeconds and continueOnError had no key in a file. This test fails on
// a field added to one shape and not the other, as TestEveryWriteRouteIsClassified
// fails on a route nobody classified: a new field of a compose input must name
// the key a file says it with, or say why it is app data; a new key of a file
// must be something the editor can say too, or say why it is a file's alone.

// appData marks a compose field no file carries, with the reason.
const appData = "app data: "

type shapeParity struct {
	// compose: every JSON field of the compose input → the YAML key that says
	// it ("metadata.name", or a key under spec), or appData + why.
	compose map[string]string
	// fileOnly: every YAML key no compose field maps to → why.
	fileOnly map[string]string
}

var jobParity = shapeParity{
	compose: map[string]string{
		"name":                 "metadata.name",
		"scriptRef":            "script_ref",
		"scope":                "scope",
		"ownerAgency":          appData + "whose a file is, is its repository's agency",
		"targetHost":           "target_host",
		"targetGroups":         "target_groups",
		"env":                  "env", // DS-8
		"scheduleRefs":         "scheduleRefs",
		"schedules":            "schedules",
		"enabled":              "enabled",
		"requestable":          "requestable",
		"warnAfterSeconds":     "warn_after_seconds",
		"mustFinishBy":         "must_finish_by",
		"watch":                "watch",
		"timeoutSeconds":       "timeout_seconds",
		"retries":              "retries",
		"backoffSeconds":       "backoff_seconds",   // DS-8
		"continueOnError":      "continue_on_error", // DS-8
		"concurrencyPolicy":    "concurrency_policy",
		"concurrencyKey":       "concurrency_key",
		"promptEnforcement":    "prompt_enforcement",
		"description":          "description",
		"tags":                 appData + "tags are operator-owned and kept in the app; sync preserves them and does not read a file's",
		"prompts":              "prompts",
		"requires":             "requires",
		"sshUser":              "ssh_user",
		"sshCredential":        "ssh_credential",
		"becomePasswordSecret": "become_password_secret",
		"vaultPasswordSecret":  "vault_password_secret",
		"vaultPasswords":       "vault_passwords",
		"envPassthrough":       "env_passthrough",
		"forbidCalendars":      "forbidCalendars",
		"allowCalendars":       "allowCalendars",
	},
	fileOnly: map[string]string{
		"schedule":        "the legacy single cron; the editor writes schedules",
		"reactions":       "a file's own reactions; the app's are made in the reactions editor, which refuses a Git-owned definition",
		"run_type":        "the legacy inline body: a job built in the app names a script (scriptRef)",
		"command":         "the legacy inline body",
		"script":          "the legacy inline body",
		"scriptPath":      "the legacy inline body",
		"executor":        "retired (2.3.0): recognised so that sync can warn",
		"runner_tag":      "retired (2.2.0): recognised so that sync can warn",
		"tags":            "parsed and not read: tags are app data (above)",
		"backoffSeconds":  "a workflow step's spelling of backoff_seconds: recognised so that sync can warn",
		"continueOnError": "a workflow step's spelling of continue_on_error: recognised so that sync can warn",
	},
}

var workflowParity = shapeParity{
	compose: map[string]string{
		"name":            "metadata.name",
		"description":     "description",
		"enabled":         "enabled",
		"steps":           "steps",
		"scheduleRefs":    "scheduleRefs",
		"schedules":       "schedules",
		"layout":          appData + "the canvas positions; a Git-owned workflow is laid out automatically",
		"ownerAgency":     appData + "whose a file is, is its repository's agency",
		"forbidCalendars": "forbidCalendars",
		"allowCalendars":  "allowCalendars",
	},
	fileOnly: map[string]string{
		"schedule":  "the legacy single cron; the editor writes schedules",
		"reactions": "a file's own reactions; the app's are made in the reactions editor",
	},
}

var scheduleParity = shapeParity{
	compose: map[string]string{
		"name":          "metadata.name",
		"ownerAgency":   appData + "whose a file is, is its repository's agency",
		"cron":          "cron",
		"env":           "env",
		"description":   "description",
		"startAt":       "startAt",
		"endAt":         "endAt",
		"interval":      "interval",
		"skipCalendars": "skipCalendars",
		"onlyCalendars": "onlyCalendars",
	},
	fileOnly: map[string]string{},
}

// What neither shape carries is app data by decision, and is not a field of
// either: a definition's reference bindings, annotations (notes, contact,
// critical), tags on a Git-owned definition, its pause state and its identity
// (uid). They are named here so the list of what a file cannot say is in one
// place; nothing below can check an absence.

// tagNames are the names a struct's fields carry under the tag key, "-" and
// untagged fields left out.
func tagNames(t reflect.Type, key string) []string {
	var out []string
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous {
			out = append(out, tagNames(f.Type, key)...)
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get(key), ",")
		if name != "" && name != "-" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// fileKeys are a YAML definition's keys: "metadata.name" and those under spec.
func fileKeys(t *testing.T, def any) []string {
	t.Helper()
	spec, ok := reflect.TypeOf(def).FieldByName("Spec")
	if !ok {
		t.Fatalf("%T has no Spec", def)
	}
	return append([]string{"metadata.name"}, tagNames(spec.Type, "yaml")...)
}

func TestDS8_AFileCanSayWhatTheEditorCan(t *testing.T) {
	for _, c := range []struct {
		kind    string
		compose any
		file    any
		parity  shapeParity
	}{
		{"job", jobComposeInput{}, gitlab.JobYAML{}, jobParity},
		{"workflow", workflowComposeInput{}, gitlab.WorkflowYAML{}, workflowParity},
		{"schedule", scheduleInput{}, gitlab.ScheduleYAML{}, scheduleParity},
	} {
		keys := fileKeys(t, c.file)
		inFile := map[string]bool{}
		for _, k := range keys {
			inFile[k] = true
		}
		said := map[string]bool{"metadata.name": false}
		fields := tagNames(reflect.TypeOf(c.compose), "json")
		isField := map[string]bool{}
		for _, f := range fields {
			isField[f] = true
			to, ok := c.parity.compose[f]
			switch {
			case !ok:
				t.Errorf("a %s's compose input takes %q, and this test does not say which key a file says it with: "+
					"add the key to the YAML (sync, validate, the manual) and to %sParity, or mark it app data with its reason", c.kind, f, c.kind)
			case strings.HasPrefix(to, appData):
				if strings.TrimSpace(strings.TrimPrefix(to, appData)) == "" {
					t.Errorf("%s %q is app data with no reason", c.kind, f)
				}
			case !inFile[to]:
				t.Errorf("a %s's %q is said in a file by %q, which the YAML does not read", c.kind, f, to)
			default:
				said[to] = true
			}
		}
		for f := range c.parity.compose {
			if !isField[f] {
				t.Errorf("%sParity names %q, which the compose input does not take any more", c.kind, f)
			}
		}
		for _, k := range keys {
			_, only := c.parity.fileOnly[k]
			switch {
			case said[k] && only:
				// A key the editor's field maps to AND that is listed as a
				// file's alone would be a contradiction, but for `tags`,
				// which is app data on the one side and unread on the other.
				if c.parity.compose[k] == k {
					t.Errorf("a %s's file key %q is both the editor's and a file's alone", c.kind, k)
				}
			case !said[k] && !only:
				t.Errorf("a %s's file says %q, which no field of the editor's input says: "+
					"give the compose input the field, or list the key in %sParity.fileOnly with its reason", c.kind, k, c.kind)
			}
		}
		for k, why := range c.parity.fileOnly {
			if !inFile[k] {
				t.Errorf("%sParity.fileOnly names %q, which the YAML does not read any more", c.kind, k)
			}
			if strings.TrimSpace(why) == "" {
				t.Errorf("%s file key %q has no reason", c.kind, k)
			}
		}
	}

	// What a key holds, beneath the top level, is one Go type on both sides
	// (a job's prompts, watches and Vault passwords), so its fields cannot
	// drift: this fails if either side stops using the shared type.
	job, file := reflect.TypeOf(jobComposeInput{}), reflect.TypeOf(gitlab.JobYAML{}.Spec)
	for composeField, fileField := range map[string]string{"Prompts": "Prompts", "Watch": "Watch", "VaultPasswords": "VaultPasswords"} {
		a, okA := job.FieldByName(composeField)
		b, okB := file.FieldByName(fileField)
		if !okA || !okB || a.Type != b.Type {
			t.Errorf("a job's %s: the editor's is %v, a file's %v; want one type", composeField, a.Type, b.Type)
		}
	}
	// An inline schedule entry is one shape said twice.
	if a, b := tagNames(reflect.TypeOf(composeScheduleEntry{}), "json"), tagNames(reflect.TypeOf(gitlab.ScheduleEntry{}), "yaml"); !reflect.DeepEqual(a, b) {
		t.Errorf("an inline schedule entry: the editor says %v, a file %v", a, b)
	}
	// A workflow's steps are one type on both sides (workflow.Step: the JSON
	// the editor sends is what a file's steps are stored as), so they cannot
	// drift; a key no reader knows is warned about at sync and by validate.
	if got := workflow.UnknownStepKeys([]any{map[string]any{"type": "job", "name": "x", "jobSource": "git", "retries": 1, "backoff_seconds": 5}}); len(got) != 1 || got[0] != "steps[0].backoff_seconds" {
		t.Errorf("the unknown keys of a step: %v", got)
	}
}

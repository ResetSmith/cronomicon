package gitlab

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/calendar"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/watchspec"
)

// The renderer (2.6.1, HO-6): a job, a workflow or a schedule built in the app,
// written as the file a repository would hold.
//
// Until 2.6.1 no server code turned a definition built in the app into YAML
// (the publish screen built its own text in the browser, and went in 2.6.0).
// Download files needs it for a definition built in the app (HO-7), and the
// handover (HO-2) is a person committing this file to the definition's own
// agency's repository.
//
// Three rules, each with its reason:
//
//   - It reads the STORED ROWS (the definition, its definition_schedules, its
//     reactions), never a detail response or a compose input. The detail was
//     found lossy by the survey for this release (it did not return a job's
//     become password or an entry's calendars), and what sync must reproduce
//     is the row.
//   - It states no source: no `onSource` on a reaction and no `jobSource` on a
//     step. A source in a file is a statement that must hold (2.6.0, question
//     276), and it stops holding the moment the definition, or the one it
//     names, changes owner. With none, a reaction is the agency's definition
//     of the name whichever owns it (2.6.1 HO4, question 287), and a step one
//     lookup in the agency: both go on resolving across a move. A step is
//     written by name with no identity, as every Git workflow's is (2.6.0
//     DS-10).
//   - It writes a reference, never a copy: `script_ref`, not the script's body
//     that the row carries for the engine; `scheduleRefs`, not the entries
//     expanded from them.
//
// What is app data by decision is not in the file and stays on the row: tags,
// the owner, a workflow's layout, reference bindings, annotations, pause
// (api.TestDS8_AFileCanSayWhatTheEditorCan lists them with their reasons).
//
// Every rendering is passed through validateYAMLBytes before it leaves: a file
// this code writes that `cronomicon validate` would refuse is a defect here,
// and it is reported as one rather than handed to a person to commit.

// RenderError is a definition that cannot be written as a file, with the
// reason a person can act on.
type RenderError struct{ Message string }

func (e *RenderError) Error() string { return e.Message }

func noRender(format string, a ...any) *RenderError {
	return &RenderError{Message: fmt.Sprintf(format, a...)}
}

// RenderQuerier is *sql.DB or *sql.Tx. A caller that renders several
// definitions for one answer passes one read transaction, so that they are
// read at one moment.
type RenderQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Rendered is one definition as a file.
type Rendered struct {
	Kind    string // job | workflow | schedule
	Name    string
	Content []byte
}

// renderAPIVersion is the apiVersion every definition file carries.
const renderAPIVersion = "cronomicon.io/v1"

// yamlMap is a mapping whose keys keep the order they were put in. A file a
// person will read and keep is written in one order, the same every time.
type yamlMap struct{ n *yaml.Node }

func newYAMLMap() *yamlMap { return &yamlMap{n: &yaml.Node{Kind: yaml.MappingNode}} }

// put adds a key. The value is encoded by the YAML library, so a string that
// would read back as something else (null, true, 8080, an empty string) is
// quoted, and a map's keys are sorted.
func (m *yamlMap) put(key string, v any) {
	var vn *yaml.Node
	if sub, ok := v.(*yamlMap); ok {
		vn = sub.n
	} else {
		vn = &yaml.Node{}
		if err := vn.Encode(v); err != nil {
			// Encode fails only for a value the library cannot represent
			// (a channel, a function): none is passed here.
			panic(fmt.Sprintf("render: encode %s: %v", key, err))
		}
	}
	m.n.Content = append(m.n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, vn)
}

func (m *yamlMap) putStr(key, v string) {
	if v != "" {
		m.put(key, v)
	}
}

func (m *yamlMap) putInt(key string, v int64) {
	if v != 0 {
		m.put(key, v)
	}
}

func (m *yamlMap) putTrue(key string, v bool) {
	if v {
		m.put(key, true)
	}
}

func (m *yamlMap) putList(key string, v []string) {
	if len(v) > 0 {
		m.put(key, v)
	}
}

func (m *yamlMap) empty() bool { return len(m.n.Content) == 0 }

// renderDocument writes a definition's document and holds it to the file
// validation.
func renderDocument(kind, name string, spec *yamlMap) ([]byte, error) {
	meta := newYAMLMap()
	meta.put("name", name)
	doc := newYAMLMap()
	doc.put("apiVersion", renderAPIVersion)
	doc.put("kind", kind)
	doc.put("metadata", meta)
	doc.put("spec", spec)
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc.n); err != nil {
		return nil, fmt.Errorf("render the %s %s: %w", strings.ToLower(kind), name, err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("render the %s %s: %w", strings.ToLower(kind), name, err)
	}
	out := buf.Bytes()
	errs, err := validateYAMLBytes(strings.ToLower(kind)+"s/"+name+".yaml", out)
	if err != nil {
		return nil, fmt.Errorf("the rendering of the %s %s does not read back: %w", strings.ToLower(kind), name, err)
	}
	if len(errs) > 0 {
		msgs := make([]string, 0, len(errs))
		for _, e := range errs {
			msgs = append(msgs, e.Error())
		}
		return nil, noRender("the %s %s cannot be written as a file a repository would accept: %s",
			strings.ToLower(kind), name, strings.Join(msgs, "; "))
	}
	return out, nil
}

// builtInTheApp refuses a definition the renderer is not for.
func builtInTheApp(kind, name, source string) error {
	if source != "cronomicon" {
		return noRender("the %s %s is managed in Git: its file is in its repository", kind, name)
	}
	return nil
}

// RenderJob writes a job built in the app as its file.
func RenderJob(ctx context.Context, q RenderQuerier, uid string) (*Rendered, error) {
	return renderJob(ctx, q, uid, false)
}

// renderJob, renderWorkflow and renderSchedule are the three renderers. With
// asStored they render the row whatever its source: the handover compares the
// app's last state with the row the file made of it, after the sync has taken
// the row over (compareTakeovers). Nothing hands a person a rendering of a
// definition managed in Git: its file is in its repository.
func renderJob(ctx context.Context, q RenderQuerier, uid string, asStored bool) (*Rendered, error) {
	var (
		name, source, runType                              string
		description, scope, targetHost                     string
		command, script, scriptPath, scriptRef             string
		concPolicy, concKey                                string
		promptsJSON, envPassthrough, requiresJSON          string
		promptEnforcement, sshUser, sshCred, becomeSecret  string
		mustFinishBy, watchJSON, forbidCals, allowCals     string
		vaultPasswordsJSON, envJSON                        string
		enabled, requestable, continueOnError              int
		timeoutSeconds, retries, backoffSeconds, warnAfter int64
		targetGroupsJSON                                   string
	)
	err := q.QueryRowContext(ctx, `
		SELECT name, source, run_type,
		       COALESCE(description, ''), COALESCE(scope, ''), COALESCE(target_host, ''),
		       COALESCE(command, ''), COALESCE(script, ''), COALESCE(script_path, ''), COALESCE(script_ref, ''),
		       COALESCE(concurrency_policy, ''), COALESCE(concurrency_key, ''),
		       COALESCE(prompts_json, ''), COALESCE(env_passthrough, ''), COALESCE(requires_json, ''),
		       COALESCE(prompt_enforcement, ''), COALESCE(ssh_user, ''), COALESCE(ssh_credential, ''),
		       COALESCE(become_password_secret, ''),
		       COALESCE(must_finish_by, ''), COALESCE(watch_json, ''),
		       COALESCE(forbid_calendars, ''), COALESCE(allow_calendars, ''),
		       COALESCE(vault_passwords_json, ''), COALESCE(env_json, ''),
		       enabled, COALESCE(requestable, 0), COALESCE(continue_on_error, 0),
		       COALESCE(timeout_seconds, 0), COALESCE(retries, 0), COALESCE(backoff_seconds, 0),
		       COALESCE(warn_after_seconds, 0), COALESCE(target_groups, '')
		  FROM jobs WHERE uid = ?`, uid).Scan(
		&name, &source, &runType,
		&description, &scope, &targetHost,
		&command, &script, &scriptPath, &scriptRef,
		&concPolicy, &concKey,
		&promptsJSON, &envPassthrough, &requiresJSON,
		&promptEnforcement, &sshUser, &sshCred,
		&becomeSecret,
		&mustFinishBy, &watchJSON,
		&forbidCals, &allowCals,
		&vaultPasswordsJSON, &envJSON,
		&enabled, &requestable, &continueOnError,
		&timeoutSeconds, &retries, &backoffSeconds,
		&warnAfter, &targetGroupsJSON)
	if err != nil {
		return nil, err
	}
	if err := builtInTheApp("job", name, source); err != nil && !asStored {
		return nil, err
	}

	spec := newYAMLMap()
	spec.putStr("description", description)
	spec.putStr("scope", scope)
	spec.putStr("target_host", targetHost)
	// 2.6.3. A stored value that cannot be read is an error, never an omitted
	// key: the file would say "the whole scope".
	targetGroups, gerr := execspec.ParseTargetGroups(targetGroupsJSON)
	if gerr != nil {
		return nil, fmt.Errorf("the job %s's target groups: %w", name, gerr)
	}
	spec.putList("target_groups", targetGroups)
	if scriptRef != "" {
		// The reference. The run type, the body and the project directory on
		// the row are the script's, copied for the engine; sync copies them
		// again from the script the file names.
		spec.put("script_ref", scriptRef)
	} else {
		// A job from before a job was built on a script holds its own body,
		// and a file can still say one.
		spec.put("run_type", runType)
		spec.putStr("command", command)
		spec.putStr("script", script)
		spec.putStr("scriptPath", scriptPath)
	}
	if enabled == 0 {
		spec.put("enabled", false)
	}
	spec.putInt("timeout_seconds", timeoutSeconds)
	spec.putInt("retries", retries)
	spec.putTrue("requestable", requestable == 1)
	if concPolicy != "" && concPolicy != "Allow" {
		spec.put("concurrency_policy", concPolicy)
	}
	spec.putStr("concurrency_key", concKey)

	env, err := renderEnv(envJSON)
	if err != nil {
		return nil, fmt.Errorf("the job %s's env: %w", name, err)
	}
	if len(env) > 0 {
		spec.put("env", env)
	}
	spec.putInt("backoff_seconds", backoffSeconds)
	spec.putTrue("continue_on_error", continueOnError == 1)

	var prompts []PromptSpec
	if err := renderJSON(promptsJSON, &prompts); err != nil {
		return nil, fmt.Errorf("the job %s's prompts: %w", name, err)
	}
	if len(prompts) > 0 {
		spec.put("prompts", prompts)
	}
	if pe := NormalizePromptEnforcement(promptEnforcement); pe != "warn" {
		spec.put("prompt_enforcement", pe)
	}
	var requires, passthrough []string
	if err := renderJSON(requiresJSON, &requires); err != nil {
		return nil, fmt.Errorf("the job %s's requires: %w", name, err)
	}
	if err := renderJSON(envPassthrough, &passthrough); err != nil {
		return nil, fmt.Errorf("the job %s's env_passthrough: %w", name, err)
	}
	spec.putList("requires", requires)
	spec.putList("env_passthrough", passthrough)
	spec.putStr("ssh_user", sshUser)
	spec.putStr("ssh_credential", sshCred)
	spec.putStr("become_password_secret", becomeSecret)
	switch vps := UnmarshalVaultPasswords(vaultPasswordsJSON); {
	case len(vps) == 1 && vps[0].ID == "":
		// The one-entry form, as it was written.
		spec.put("vault_password_secret", vps[0].Secret)
	case len(vps) > 0:
		spec.put("vault_passwords", vps)
	}
	spec.putInt("warn_after_seconds", warnAfter)
	spec.putStr("must_finish_by", mustFinishBy)
	if watches, werr := watchspec.Parse(watchJSON); werr != nil {
		return nil, fmt.Errorf("the job %s's watch: %w", name, werr)
	} else if len(watches) > 0 {
		spec.put("watch", watches)
	}
	spec.putList("forbidCalendars", calendar.ParseNames(forbidCals))
	spec.putList("allowCalendars", calendar.ParseNames(allowCals))

	if err := renderSchedulesAndReactions(ctx, q, spec, "job", uid); err != nil {
		return nil, fmt.Errorf("the job %s: %w", name, err)
	}
	out, err := renderDocument("Job", name, spec)
	if err != nil {
		return nil, err
	}
	return &Rendered{Kind: "job", Name: name, Content: out}, nil
}

// RenderWorkflow writes a workflow built in the app as its file.
func RenderWorkflow(ctx context.Context, q RenderQuerier, uid string) (*Rendered, error) {
	return renderWorkflow(ctx, q, uid, false)
}

func renderWorkflow(ctx context.Context, q RenderQuerier, uid string, asStored bool) (*Rendered, error) {
	var name, source, description, stepsJSON, forbidCals, allowCals, owner string
	var enabled int
	err := q.QueryRowContext(ctx, `
		SELECT name, source, COALESCE(description, ''), COALESCE(steps, ''), enabled,
		       COALESCE(forbid_calendars, ''), COALESCE(allow_calendars, ''), COALESCE(owner_agency, '')
		  FROM workflows WHERE uid = ?`, uid).Scan(
		&name, &source, &description, &stepsJSON, &enabled, &forbidCals, &allowCals, &owner)
	if err != nil {
		return nil, err
	}
	if err := builtInTheApp("workflow", name, source); err != nil && !asStored {
		return nil, err
	}

	var steps []any
	if err := renderJSON(stepsJSON, &steps); err != nil {
		return nil, fmt.Errorf("the workflow %s's steps: %w", name, err)
	}
	if owner == "" || owner == "global" {
		owner = agencyid.Global // a row with no owner is the built-in agency's
	}
	if err := stepsByName(ctx, q, name, owner, steps); err != nil {
		return nil, err
	}

	spec := newYAMLMap()
	spec.putStr("description", description)
	if enabled == 0 {
		spec.put("enabled", false)
	}
	spec.putList("forbidCalendars", calendar.ParseNames(forbidCals))
	spec.putList("allowCalendars", calendar.ParseNames(allowCals))
	if err := renderSchedulesAndReactions(ctx, q, spec, "workflow", uid); err != nil {
		return nil, fmt.Errorf("the workflow %s: %w", name, err)
	}
	if steps == nil {
		steps = []any{}
	}
	spec.put("steps", steps)
	out, err := renderDocument("Workflow", name, spec)
	if err != nil {
		return nil, err
	}
	return &Rendered{Kind: "workflow", Name: name, Content: out}, nil
}

// RenderSchedule writes a schedule built in the app as its file.
func RenderSchedule(ctx context.Context, q RenderQuerier, uid string) (*Rendered, error) {
	return renderSchedule(ctx, q, uid, false)
}

func renderSchedule(ctx context.Context, q RenderQuerier, uid string, asStored bool) (*Rendered, error) {
	var name, source, description, cron, envJSON, startAt, endAt, interval, skipCals, onlyCals string
	err := q.QueryRowContext(ctx, `
		SELECT name, source, COALESCE(description, ''), COALESCE(cron, ''), COALESCE(env, ''),
		       COALESCE(start_at, ''), COALESCE(end_at, ''), COALESCE(interval, ''),
		       COALESCE(skip_calendars, ''), COALESCE(only_calendars, '')
		  FROM schedules WHERE uid = ?`, uid).Scan(
		&name, &source, &description, &cron, &envJSON, &startAt, &endAt, &interval, &skipCals, &onlyCals)
	if err != nil {
		return nil, err
	}
	if err := builtInTheApp("schedule", name, source); err != nil && !asStored {
		return nil, err
	}
	spec := newYAMLMap()
	spec.putStr("description", description)
	spec.putStr("cron", cron)
	spec.putStr("interval", interval)
	spec.putStr("startAt", startAt)
	spec.putStr("endAt", endAt)
	env, err := renderEnv(envJSON)
	if err != nil {
		return nil, fmt.Errorf("the schedule %s's env: %w", name, err)
	}
	if len(env) > 0 {
		spec.put("env", env)
	}
	spec.putList("skipCalendars", calendar.ParseNames(skipCals))
	spec.putList("onlyCalendars", calendar.ParseNames(onlyCals))
	out, err := renderDocument("Schedule", name, spec)
	if err != nil {
		return nil, err
	}
	return &Rendered{Kind: "schedule", Name: name, Content: out}, nil
}

// renderJSON reads a JSON column. An empty one, or `null`, is nothing.
func renderJSON(raw string, into any) error {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return nil
	}
	return json.Unmarshal([]byte(raw), into)
}

// renderEnv reads an env column. Its values are text whatever they look like
// (PORT: "8080"), and the YAML library quotes one that would read back as
// anything else.
func renderEnv(raw string) (map[string]string, error) {
	var env map[string]string
	if err := renderJSON(raw, &env); err != nil {
		return nil, err
	}
	return env, nil
}

// renderSchedulesAndReactions writes what hangs off a job or a workflow: its
// own schedule entries, the schedules it names, and the reactions it owns.
//
// An entry expanded from a schedule (source_ref) is written as the reference,
// once, in the order the entries are stored; its timing is the schedule's and
// sync copies it again. The others are the definition's own entries.
func renderSchedulesAndReactions(ctx context.Context, q RenderQuerier, spec *yamlMap, ownerKind, ownerUID string) error {
	rows, err := q.QueryContext(ctx, `
		SELECT name, COALESCE(cron, ''), COALESCE(env, ''), COALESCE(source_ref, ''),
		       COALESCE(start_at, ''), COALESCE(end_at, ''), COALESCE(interval, ''),
		       COALESCE(skip_calendars, ''), COALESCE(only_calendars, '')
		  FROM definition_schedules
		 WHERE owner_kind = ? AND owner_uid = ?
		 ORDER BY position, name`, ownerKind, ownerUID)
	if err != nil {
		return err
	}
	var entries []ScheduleEntry
	var refs []string
	seenRef := map[string]bool{}
	for rows.Next() {
		var e ScheduleEntry
		var envJSON, ref, skip, only string
		if err := rows.Scan(&e.Name, &e.Cron, &envJSON, &ref, &e.StartAt, &e.EndAt, &e.Interval, &skip, &only); err != nil {
			rows.Close()
			return err
		}
		if ref != "" {
			if !seenRef[ref] {
				seenRef[ref] = true
				refs = append(refs, ref)
			}
			continue
		}
		if e.Env, err = renderEnv(envJSON); err != nil {
			rows.Close()
			return fmt.Errorf("the schedule entry %s's env: %w", e.Name, err)
		}
		e.SkipCalendars, e.OnlyCalendars = calendar.ParseNames(skip), calendar.ParseNames(only)
		entries = append(entries, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(entries) > 0 {
		spec.put("schedules", entries)
	}
	spec.putList("scheduleRefs", refs)

	rows, err = q.QueryContext(ctx, `
		SELECT name, on_kind, on_name, on_outcome, delay_seconds, min_interval_seconds,
		       include_workflow_children, enabled
		  FROM reactions
		 WHERE owner_kind = ? AND owner_uid = ?
		 ORDER BY position, name`, ownerKind, ownerUID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var reactions []ReactionEntry
	for rows.Next() {
		var r ReactionEntry
		var children, enabled int
		if err := rows.Scan(&r.Name, &r.OnKind, &r.OnName, &r.OnOutcome, &r.DelaySeconds, &r.MinIntervalSeconds,
			&children, &enabled); err != nil {
			return err
		}
		r.IncludeWorkflowChildren = children == 1
		if enabled == 0 {
			off := false
			r.Enabled = &off
		}
		// No onSource: see the note at the top of this file.
		reactions = append(reactions, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(reactions) > 0 {
		spec.put("reactions", reactions)
	}
	return nil
}

// stepsByName makes a stored step graph the one a file holds: each step names
// its job or its sub-workflow, and carries no identity and no source.
//
// A step of a workflow built in the app is pinned to its job by identity
// (2.6.0 DS-10), and a file's step is found by name in the workflow's own
// agency. So a pinned step is written with the name its job has NOW (the
// identity is what the step means; the name beside it is a copy), and only
// when that name, looked for as the engine looks for a file's step, finds the
// same definition: a job of the workflow's own agency. One that does not is
// refused here, with the step, rather than written as a step that would run
// something else or nothing.
func stepsByName(ctx context.Context, q RenderQuerier, workflow, agency string, steps []any) error {
	for _, raw := range steps {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		str := func(k string) string {
			s, _ := m[k].(string)
			return strings.TrimSpace(s)
		}
		if uid := str("jobUid"); uid != "" {
			var name, owner string
			err := q.QueryRowContext(ctx, `
				SELECT j.name, `+agencyid.Owner(agencyid.JobSQL("j"))+`
				  FROM jobs j WHERE j.uid = ? AND j.deleted_at IS NULL`, uid).Scan(&name, &owner)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				return noRender("a step of the workflow %s runs a job that no longer exists (%s): open the workflow in the editor and choose the step's job again",
					workflow, str("name"))
			case err != nil:
				return err
			case owner != agency:
				// The step's own copy of the name, not the other agency's
				// row's: what is printed of another agency's definition is
				// what the caller already has (question 283).
				return noRender("the step %s of the workflow %s runs a job of another agency: a file's step runs its own agency's job of that name, so this step has no file form",
					str("name"), workflow)
			}
			m["name"] = name
		}
		if uid := str("workflowUid"); uid != "" {
			var name, owner string
			err := q.QueryRowContext(ctx, `
				SELECT w.name, `+agencyid.Owner(agencyid.WorkflowSQL)+`
				  FROM workflows w WHERE w.uid = ? AND w.deleted_at IS NULL`, uid).Scan(&name, &owner)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				return noRender("a step of the workflow %s runs a workflow that no longer exists (%s): open the workflow in the editor and choose the step's workflow again",
					workflow, str("workflow"))
			case err != nil:
				return err
			case owner != agency:
				return noRender("the step of the workflow %s that runs the workflow %s runs another agency's: a file's step runs its own agency's workflow of that name, so this step has no file form",
					workflow, str("workflow"))
			}
			m["workflow"] = name
		}
		delete(m, "jobUid")
		delete(m, "workflowUid")
		delete(m, "jobSource")
		for k, v := range m {
			m[k] = wholeNumbers(v)
		}
		for _, key := range []string{"jobs", "steps"} {
			if nested, ok := m[key].([]any); ok {
				if err := stepsByName(ctx, q, workflow, agency, nested); err != nil {
					return err
				}
			}
		}
		for _, key := range []string{"pass", "fail"} {
			arm, ok := m[key].(map[string]any)
			if !ok {
				continue
			}
			if nested, ok := arm["steps"].([]any); ok {
				if err := stepsByName(ctx, q, workflow, agency, nested); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// wholeNumbers gives a number read from JSON its plain form. JSON has one
// number type and Go reads it as a float, which YAML would write as 30.0 or
// 3e+01 for a step's `retries: 30`; a whole number is written as one.
func wholeNumbers(v any) any {
	switch x := v.(type) {
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1<<53 {
			return int64(x)
		}
		return x
	case map[string]any:
		for k, e := range x {
			x[k] = wholeNumbers(e)
		}
		return x
	case []any:
		for i, e := range x {
			x[i] = wholeNumbers(e)
		}
		return x
	default:
		return v
	}
}

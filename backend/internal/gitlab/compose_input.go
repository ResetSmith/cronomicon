package gitlab

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/calendar"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/watchspec"
)

// ComposeInputOf is a definition's stored row as the app's editor's input:
// the body a save of it, unchanged, would send (the JobComposeInput,
// WorkflowComposeInput and schedule input of the API, by their JSON keys).
//
// The return (2.6.1 HO-9, HO3) needs it twice. The mark to keep a definition
// in the app asks the editor whether it would accept the definition as its
// file says it (question 295), by running the editor's own checks on this
// input, so that the list of what the app cannot hold cannot drift from the
// editor. And the sync that keeps it in the app records this input as the
// definition's revision `returned`, the shape a revision is restored from.
//
// Every key is written, its zero value included, so that two rows that say
// the same thing give the same bytes (ReturnDigest). What is app data
// and not the definition's is left out: a job's and a workflow's owner (an
// edit keeps it), a schedule's owner. Tags are written, as a save writes them;
// a restore puts the live ones back.
//
// refusal is set, and the input nil, when the row says something no editor
// input can: a job that holds its own body with no script.
func ComposeInputOf(ctx context.Context, q RenderQuerier, kind, uid string) (input map[string]any, refusal string, err error) {
	switch kind {
	case "job":
		return jobComposeInputOf(ctx, q, uid)
	case "workflow":
		in, err := workflowComposeInputOf(ctx, q, uid)
		return in, "", err
	case "schedule":
		in, err := scheduleComposeInputOf(ctx, q, uid)
		return in, "", err
	}
	return nil, "", fmt.Errorf("compose input: unknown kind %q", kind)
}

// ReturnDigest is what a return's mark is judged on (2.6.1 HO-9): the
// definition's editor input, and for a job the run type of the script it
// names, hashed. encoding/json writes a map's keys in order, so the same
// input gives the same digest.
//
// Tags are left out: they are operator-owned and anyone signed in may change
// them on a Git definition (PUT /job-tags), and no check of the editor reads
// them, so a tag changed after the mark is not a change of what was judged
// (the review of HO3, finding 2). The script's run type is put in: it is not
// the definition's row but the editor judges by it (a become or Vault
// password, envPassthrough, an SSH identity are each refused on some types),
// and a file can change it after the mark (the review of HO3, finding 3).
// What else the editor's checks read outside the row (a secret, a key, a
// scope's hosts, a calendar) can change after the mark for a definition built
// in the app too, and is not covered.
func ReturnDigest(in map[string]any, scriptRunType string) (string, error) {
	judged := make(map[string]any, len(in)+1)
	for k, v := range in {
		if k != "tags" {
			judged[k] = v
		}
	}
	if scriptRunType != "" {
		judged["~scriptRunType"] = scriptRunType
	}
	b, err := json.Marshal(judged)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// ScriptRunTypeOf is the run type of the script a Git job names, in its own
// repository, as the editor reads it ("" when it names none that is there).
func ScriptRunTypeOf(ctx context.Context, q RenderQuerier, jobUID string) (string, error) {
	var rt string
	err := q.QueryRowContext(ctx, `
		SELECT COALESCE((SELECT sc.run_type FROM scripts sc WHERE sc.name = j.script_ref AND sc.repo_id = j.repo_id), '')
		  FROM jobs j WHERE j.uid = ?`, jobUID).Scan(&rt)
	return rt, err
}

func jobComposeInputOf(ctx context.Context, q RenderQuerier, uid string) (map[string]any, string, error) {
	var (
		name, scriptRef, description, scope, targetHost string
		command, script, scriptPath                     string
		concPolicy, concKey, tagsJSON                   string
		promptsJSON, envPassthrough, requiresJSON       string
		promptEnforcement, sshUser, sshCred, become     string
		mustFinishBy, watchJSON, forbidCals, allowCals  string
		vaultPasswordsJSON, envJSON                     string
		enabled, requestable, continueOnError           int
		timeoutSeconds, retries, backoff, warnAfter     int64
		targetGroupsJSON                                string
	)
	err := q.QueryRowContext(ctx, `
		SELECT name, COALESCE(script_ref, ''), COALESCE(description, ''), COALESCE(scope, ''), COALESCE(target_host, ''),
		       COALESCE(command, ''), COALESCE(script, ''), COALESCE(script_path, ''),
		       COALESCE(concurrency_policy, ''), COALESCE(concurrency_key, ''), COALESCE(tags, ''),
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
		&name, &scriptRef, &description, &scope, &targetHost,
		&command, &script, &scriptPath,
		&concPolicy, &concKey, &tagsJSON,
		&promptsJSON, &envPassthrough, &requiresJSON,
		&promptEnforcement, &sshUser, &sshCred,
		&become,
		&mustFinishBy, &watchJSON,
		&forbidCals, &allowCals,
		&vaultPasswordsJSON, &envJSON,
		&enabled, &requestable, &continueOnError,
		&timeoutSeconds, &retries, &backoff,
		&warnAfter, &targetGroupsJSON)
	if err != nil {
		return nil, "", err
	}
	if strings.TrimSpace(scriptRef) == "" {
		// HO0's list for question 295: a job from before a job was built on a
		// script holds its own body, which no editor takes.
		what := "spec.command"
		switch {
		case script != "":
			what = "spec.script"
		case scriptPath != "":
			what = "spec.scriptPath"
		}
		return nil, fmt.Sprintf("its file gives the job its own body (%s) and names no script: a job built in the app runs "+
			"a script of its agency's repository, so give the file a script_ref (and take the body out) first", what), nil
	}

	in := map[string]any{
		"name": name, "scriptRef": scriptRef, "scope": scope, "targetHost": targetHost,
		"description": description, "enabled": enabled == 1, "requestable": requestable == 1,
		"timeoutSeconds": timeoutSeconds, "retries": retries, "backoffSeconds": backoff,
		"continueOnError": continueOnError == 1, "warnAfterSeconds": warnAfter, "mustFinishBy": mustFinishBy,
		"concurrencyPolicy": concPolicy, "concurrencyKey": concKey,
		"promptEnforcement": NormalizePromptEnforcement(promptEnforcement),
		"sshUser":           sshUser, "sshCredential": sshCred, "becomePasswordSecret": become,
		"forbidCalendars": nonNil(calendar.ParseNames(forbidCals)), "allowCalendars": nonNil(calendar.ParseNames(allowCals)),
	}
	// 2.7.0: written only when the job names groups. Every other key is
	// written with its zero value, but this one is new: written empty, it would
	// change the digest of every definition a return mark was judged on before
	// the upgrade (ReturnDigest), and each would read as changed since.
	targetGroups, gerr := execspec.ParseTargetGroups(targetGroupsJSON)
	if gerr != nil {
		return nil, "", fmt.Errorf("the job %s's target groups: %w", name, gerr)
	}
	if len(targetGroups) > 0 {
		in["targetGroups"] = targetGroups
	}
	if in["env"], err = renderEnv(envJSON); err != nil {
		return nil, "", fmt.Errorf("the job %s's env: %w", name, err)
	}
	if in["env"] == nil {
		in["env"] = map[string]string{}
	}
	var tags, requires, passthrough []string
	var prompts []PromptSpec
	for _, f := range []struct {
		what, raw string
		into      any
	}{{"tags", tagsJSON, &tags}, {"requires", requiresJSON, &requires}, {"env_passthrough", envPassthrough, &passthrough},
		{"prompts", promptsJSON, &prompts}} {
		if err := renderJSON(f.raw, f.into); err != nil {
			return nil, "", fmt.Errorf("the job %s's %s: %w", name, f.what, err)
		}
	}
	in["tags"], in["requires"], in["envPassthrough"] = nonNil(tags), nonNil(requires), nonNil(passthrough)
	if prompts == nil {
		prompts = []PromptSpec{}
	}
	in["prompts"] = prompts
	watches, werr := watchspec.Parse(watchJSON)
	if werr != nil {
		return nil, "", fmt.Errorf("the job %s's watch: %w", name, werr)
	}
	if watches == nil {
		watches = []watchspec.Watch{}
	}
	in["watch"] = watches
	// The one-entry form as the editor sends it, as the renderer writes it.
	in["vaultPasswordSecret"], in["vaultPasswords"] = "", []VaultPassword{}
	switch vps := UnmarshalVaultPasswords(vaultPasswordsJSON); {
	case len(vps) == 1 && vps[0].ID == "":
		in["vaultPasswordSecret"] = vps[0].Secret
	case len(vps) > 0:
		in["vaultPasswords"] = vps
	}
	if err := composeSchedulesOf(ctx, q, in, "job", uid); err != nil {
		return nil, "", fmt.Errorf("the job %s: %w", name, err)
	}
	return in, "", nil
}

func workflowComposeInputOf(ctx context.Context, q RenderQuerier, uid string) (map[string]any, error) {
	var name, description, steps, layout, forbidCals, allowCals string
	var enabled int
	err := q.QueryRowContext(ctx, `
		SELECT name, COALESCE(description, ''), COALESCE(steps, ''), COALESCE(layout_json, ''), enabled,
		       COALESCE(forbid_calendars, ''), COALESCE(allow_calendars, '')
		  FROM workflows WHERE uid = ?`, uid).Scan(&name, &description, &steps, &layout, &enabled, &forbidCals, &allowCals)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(steps) == "" {
		steps = "[]"
	}
	if !json.Valid([]byte(steps)) {
		return nil, fmt.Errorf("the workflow %s's steps do not read as JSON", name)
	}
	in := map[string]any{
		"name": name, "description": description, "enabled": enabled == 1, "steps": json.RawMessage(steps),
		"forbidCalendars": nonNil(calendar.ParseNames(forbidCals)), "allowCalendars": nonNil(calendar.ParseNames(allowCals)),
		"layout": nil,
	}
	if strings.TrimSpace(layout) != "" && json.Valid([]byte(layout)) {
		in["layout"] = json.RawMessage(layout)
	}
	if err := composeSchedulesOf(ctx, q, in, "workflow", uid); err != nil {
		return nil, fmt.Errorf("the workflow %s: %w", name, err)
	}
	return in, nil
}

func scheduleComposeInputOf(ctx context.Context, q RenderQuerier, uid string) (map[string]any, error) {
	var name, description, cron, envJSON, startAt, endAt, interval, skip, only string
	err := q.QueryRowContext(ctx, `
		SELECT name, COALESCE(description, ''), COALESCE(cron, ''), COALESCE(env, ''),
		       COALESCE(start_at, ''), COALESCE(end_at, ''), COALESCE(interval, ''),
		       COALESCE(skip_calendars, ''), COALESCE(only_calendars, '')
		  FROM schedules WHERE uid = ?`, uid).Scan(&name, &description, &cron, &envJSON, &startAt, &endAt, &interval, &skip, &only)
	if err != nil {
		return nil, err
	}
	env, err := renderEnv(envJSON)
	if err != nil {
		return nil, fmt.Errorf("the schedule %s's env: %w", name, err)
	}
	if env == nil {
		env = map[string]string{}
	}
	return map[string]any{
		"name": name, "description": description, "cron": cron, "env": env,
		"startAt": strOrNil(startAt), "endAt": strOrNil(endAt), "interval": strOrNil(interval),
		"skipCalendars": nonNil(calendar.ParseNames(skip)), "onlyCalendars": nonNil(calendar.ParseNames(only)),
	}, nil
}

// composeSchedulesOf writes a definition's entries as the editor sends them:
// an entry expanded from a schedule is its reference (scheduleRefs, once, in
// order), and the others are its own entries (schedules).
func composeSchedulesOf(ctx context.Context, q RenderQuerier, in map[string]any, ownerKind, ownerUID string) error {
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
	defer rows.Close()
	refs, entries := []string{}, []map[string]any{}
	seen := map[string]bool{}
	for rows.Next() {
		var name, cron, envJSON, ref, startAt, endAt, interval, skip, only string
		if err := rows.Scan(&name, &cron, &envJSON, &ref, &startAt, &endAt, &interval, &skip, &only); err != nil {
			return err
		}
		if ref != "" {
			if !seen[ref] {
				seen[ref] = true
				refs = append(refs, ref)
			}
			continue
		}
		e := map[string]any{"name": name, "cron": cron}
		env, err := renderEnv(envJSON)
		if err != nil {
			return fmt.Errorf("the schedule entry %s's env: %w", name, err)
		}
		if len(env) > 0 {
			e["env"] = env
		}
		for k, v := range map[string]string{"startAt": startAt, "endAt": endAt, "interval": interval} {
			if v != "" {
				e[k] = v
			}
		}
		if names := calendar.ParseNames(skip); len(names) > 0 {
			e["skipCalendars"] = names
		}
		if names := calendar.ParseNames(only); len(names) > 0 {
			e["onlyCalendars"] = names
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	in["scheduleRefs"], in["schedules"] = refs, entries
	return nil
}

func nonNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func strOrNil(v string) any {
	if v == "" {
		return nil
	}
	return v
}

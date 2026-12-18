package runref

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/ResetSmith/cronomicon/internal/execspec"
)

// KeyBindingsNeedAgent returns the declared SSH-key bindings (KindKey) of a
// shell run that no registered agent could take, and nil otherwise (LR-47;
// the KB band's refusal, narrowed).
//
// A bound key is delivered as a file on the machine that runs the job. An agent
// can do that; the local runner connects FROM the server TO the target, so it
// would have to place the key on the target host — a different problem, dropped
// in KB and not rebuilt (it needs a per-host trust flag, a cleanup path for a
// killed session and a Windows story). The claim therefore keeps the local
// runner away from a run that binds a key (execspec.RunBindsKeySQL), and such a
// run waits for an agent.
//
// Waiting is only safe when there is an agent to wait FOR. A queued row nothing
// will ever claim counts against the fleet cap, holds its Forbid key, fills a
// Queue and suppresses the missed-run alert. So when no registered agent serves
// the run's agency and passes its scope's binding — whether or not one is
// online, which is the ordinary wait every agent-bound run already has — the
// run is refused here instead, the way every producer refused a key-bound run
// on the SSH executor until 2.3.0.
//
// Shell run types only: an ansible or terraform run was never the server's to
// take, and one that binds a key waits for a capable agent as it always has.
//
// Every run producer calls this beside UnboundRunBlocked, with the scope the
// run will carry ("" for a run with no scope, which is Global's).
//
// perRun are the references added to this one run (the manual trigger's
// `references`); the automatic producers have none and pass nil. A key among
// them counts like a declared one, as it does in the claim.
//
// agency is whose the run would be: its scope is looked for there (I2).
//
// Since 2.5.7 (RK-7) the agent waited for must also be assigned every
// RESTRICTED key the run binds (the agency's own key of that label: keys are
// unique per label and owner). When agents exist and none holds them, the
// refused keys come back marked NotAssigned, and KeyBindingRefusal and
// KeyBindingReason say so.
//
// Since 2.5.7 (RK-12) it is also where a shell run that would be handed a
// secret FILE is refused, at every producer: the file is written on the runner,
// and a shell run's script runs on the target, where that path means nothing.
// Those come back first, marked FileOnShell; KeyBindingReason, KeyBindingCode
// and KeyBindingRefusal say so. The binding was refused when it was saved, but a
// job's run type can change after (Git sync), and a run's own references are
// judged only here.
//
// Since 2.5.7 (RK-22) it is also where a job that names a password it cannot be
// given is refused: a become password or an Ansible Vault password while the
// installation hands no secret to any runner (the injection kill switch off).
// Such a run would start without the password it names; it is refused instead,
// marked InjectionOff, before anything else is asked.
func KeyBindingsNeedAgent(ctx context.Context, database *sql.DB, owners []Owner, perRun []Binding, runType, agency, scope string) ([]Binding, error) {
	if !execspec.InjectionGateArmed() {
		named, err := jobNamedPasswords(ctx, database, owners)
		if err != nil || len(named) > 0 {
			return named, err
		}
	}
	if !execspec.SupportedRunType(runType) {
		return nil, nil
	}
	var files []Binding
	for _, b := range perRun {
		if b.File {
			b.FileOnShell = true
			files = append(files, b)
		}
	}
	for _, o := range owners {
		bs, err := ListBindings(ctx, database, o)
		if err != nil {
			return nil, err
		}
		for _, b := range bs {
			if b.File {
				b.FileOnShell = true
				files = append(files, b)
			}
		}
	}
	if len(files) > 0 {
		return files, nil
	}
	var keys []Binding
	for _, b := range perRun {
		if b.Kind == KindKey {
			keys = append(keys, b)
		}
	}
	// 2.5.8 SC-23: on a scope that logs in with certificates a declared key
	// binding is not delivered, so it needs no agent to carry it.
	cert, err := execspec.ScopeIsCertificate(ctx, database, agency, scope)
	if err != nil {
		return nil, err
	}
	for _, o := range owners {
		if cert {
			break
		}
		bs, err := ListBindings(ctx, database, o)
		if err != nil {
			return nil, err
		}
		for _, b := range bs {
			if b.Kind == KindKey {
				keys = append(keys, b)
			}
		}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	// An agent that serves one of the scope's agencies and is named by the
	// scope's binding, if it has one — the claim's agency and binding rules,
	// asked of every registered agent. A run with no scope is its agency's, and
	// so is one whose scope names no scope row (execspec.ScopeAgencies stamps it
	// so since 2.5.3, CA-5; Global's before): this must agree, or a run its own
	// agency's agent would take is refused.
	//
	// Capability and the secret-injection flag are deliberately not asked. An
	// agent that lacks one is an agent an operator can fix, and the run that
	// waits for it carries the reason; what is refused here is a run with
	// nobody to wait for at all.
	labels := make([]string, 0, len(keys))
	for _, k := range keys {
		labels = append(labels, k.Name)
	}
	labelsJSON, err := json.Marshal(labels)
	if err != nil {
		return nil, err
	}
	agentWith := func(assigned bool) (bool, error) {
		clause := `
			   AND ?3 IS NOT NULL` // binds the labels either way: the driver counts parameters
		if assigned {
			// Every restricted key of these labels the agency owns is assigned
			// to the agent (the claim's assignment rule, asked before the run
			// exists; execspec.AssignmentRuleSQL once it does).
			clause = `
			   AND NOT EXISTS (SELECT 1 FROM json_each(?3) l JOIN ssh_credentials c ON c.label = l.value
			                    WHERE c.owner_agency = ?2 AND c.runner_restricted = 1
			                      AND NOT EXISTS (SELECT 1 FROM runner_keys rk WHERE rk.credential_id = c.id AND rk.runner_id = rn.id))`
		}
		var agent bool
		err := database.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM runners rn
			 WHERE rn.kind <> 'server'
			   AND EXISTS (
			       SELECT 1 FROM runner_agencies ra
			        WHERE ra.runner_id = rn.id AND ra.agency_id = rn.owner_agency -- its owner's work only (§0a, question 29)
			          AND ((NOT EXISTS (SELECT 1 FROM scopes sc WHERE sc.name = ?1 AND sc.owner_agency = ?2) AND ra.agency_id = ?2)
			               OR ra.agency_id IN (SELECT sa.agency_id FROM scope_agencies sa
			                                     JOIN scopes sc ON sc.id = sa.scope_id
			                                    WHERE sc.name = ?1 AND sc.owner_agency = ?2)))
			   AND (NOT EXISTS (SELECT 1 FROM scope_runners sr JOIN scopes sc ON sc.id = sr.scope_id
			                     WHERE sc.name = ?1 AND sc.owner_agency = ?2)
			        OR EXISTS (SELECT 1 FROM scope_runners sr JOIN scopes sc ON sc.id = sr.scope_id
			                    WHERE sc.name = ?1 AND sc.owner_agency = ?2 AND sr.runner_id = rn.id))`+clause+`)`,
			scope, scopeAgencyOr(agency), string(labelsJSON)).Scan(&agent)
		return agent, err
	}
	// With the kill switch off an agent is handed no key, and the claim asks
	// nothing of it (execspec.DeliveryRuleSQL): neither does this.
	armed := execspec.InjectionGateArmed()
	ok, err := agentWith(armed)
	if err != nil || ok {
		return nil, err
	}
	if !armed {
		return keys, nil // no agent at all
	}
	some, err := agentWith(false)
	if err != nil {
		return nil, err
	}
	if !some {
		return keys, nil
	}
	// Agents there are; none is assigned the restricted keys. Return those.
	rows, err := database.QueryContext(ctx, `
		SELECT c.label FROM json_each(?1) l JOIN ssh_credentials c ON c.label = l.value
		 WHERE c.owner_agency = ?2 AND c.runner_restricted = 1`, string(labelsJSON), scopeAgencyOr(agency))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	restricted := map[string]bool{}
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			return nil, err
		}
		restricted[l] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []Binding
	for _, k := range keys {
		if restricted[k.Name] {
			k.NotAssigned = true
			out = append(out, k)
		}
	}
	return out, nil
}

// ReasonKeyBindingNeedsAgent is the stored queued_reason for a fire refused by
// KeyBindingsNeedAgent. A SENTENCE, per the scheduler's convention
// (reasonJobPaused, reasonConcurrencyCap): History shows queued_reason
// verbatim, there is no token→text map on the frontend.
const ReasonKeyBindingNeedsAgent = "Skipped: this job binds an SSH key, which only an agent can deliver, and no agent serves this job's scope"

// ReasonKeyNotAssigned is ReasonKeyBindingNeedsAgent for RK-7's case: agents
// serve the scope, and none is assigned the restricted key the job binds.
const ReasonKeyNotAssigned = "Skipped: this job binds an SSH key that is restricted to the runners it is assigned to, and no agent that serves this job's scope is assigned it"

// jobNamedPasswords is the become password and the Ansible Vault passwords the
// owners' job names (RK-22), each as a file-delivered secret binding marked
// InjectionOff; found as the manifest finds them (by uid, else by source and
// name; the Vault passwords an Ansible job's only).
func jobNamedPasswords(ctx context.Context, database *sql.DB, owners []Owner) ([]Binding, error) {
	for _, o := range owners {
		if o.Kind != "job" {
			continue
		}
		src := o.Source
		if src == "" {
			src = "git"
		}
		var become, vault sql.NullString
		var runType string
		err := database.QueryRowContext(ctx, `
			SELECT become_password_secret, vault_passwords_json, run_type FROM jobs
			 WHERE CASE WHEN ? != '' THEN uid = ? ELSE source = ? AND name = ? END`,
			o.UID, o.UID, src, o.Name).Scan(&become, &vault, &runType)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		var out []Binding
		if become.String != "" {
			out = append(out, Binding{Kind: KindSecret, Name: become.String, File: true, Origin: OriginBecome, InjectionOff: true})
		}
		if runType == "ansible" && vault.String != "" {
			var vps []struct {
				Secret string `json:"secret"`
			}
			_ = json.Unmarshal([]byte(vault.String), &vps)
			for _, vp := range vps {
				if vp.Secret != "" {
					out = append(out, Binding{Kind: KindSecret, Name: vp.Secret, File: true, Origin: OriginVaultPassword, InjectionOff: true})
				}
			}
		}
		return out, nil
	}
	return nil, nil
}

// JobNamedPasswords is jobNamedPasswords for a reader outside dispatch: the
// runs list asks whether a run was handed a secret held outside Cronomicon,
// and a job's become and Ansible Vault passwords are among what it was handed
// (the runner's collect pass adds them, runner/manifest.go). The bindings are file-delivered secrets, marked
// InjectionOff as KeyBindingsNeedAgent reads them.
func JobNamedPasswords(ctx context.Context, database *sql.DB, owners []Owner) ([]Binding, error) {
	return jobNamedPasswords(ctx, database, owners)
}

// ReasonSecretsInjectionOff is the stored reason for RK-22's refusal.
const ReasonSecretsInjectionOff = "Skipped: this job names a become or Ansible Vault password, and this installation hands no secret to any runner (CRONOMICON_SECRETS_INJECTION is off), so the run would start without it"

// CodeSecretsInjectionOff is the API error code (422 at the triggers; 409 at
// the manifest, the backstop) for the same refusal.
const CodeSecretsInjectionOff = "secrets_injection_disabled"

// ReasonFileDeliveryLocalOnly is the stored reason for RK-12's refusal: a
// shell run bound to a secret delivered as a file.
const ReasonFileDeliveryLocalOnly = "Skipped: this job binds a secret delivered as a file, which only an Ansible or Terraform run can use (a shell job's script runs on its target, not on the runner where the file is written)"

// CodeFileDeliveryLocalOnly is the API error code (422) for the same refusal,
// at the trigger and when such a binding is saved for a shell job or script.
const CodeFileDeliveryLocalOnly = "file_delivery_local_only"

// KeyBindingCode is the API error code for a KeyBindingsNeedAgent refusal.
func KeyBindingCode(keys []Binding) string {
	if len(keys) > 0 && keys[0].InjectionOff {
		return CodeSecretsInjectionOff
	}
	if len(keys) > 0 && keys[0].FileOnShell {
		return CodeFileDeliveryLocalOnly
	}
	return CodeKeyBindingNeedsAgent
}

// FileDeliveryRefusal is the message for a secret bound as a file on a shell
// job or run.
func FileDeliveryRefusal(b Binding) string {
	return "the secret " + b.Name + " is bound to be delivered as a file, which only an Ansible or Terraform run can use: " +
		"a shell job's script runs on its target, not on the runner where the file is written. Bind it as a value instead"
}

// KeyBindingReason is the stored reason for a KeyBindingsNeedAgent refusal.
func KeyBindingReason(keys []Binding) string {
	if len(keys) > 0 && keys[0].InjectionOff {
		return ReasonSecretsInjectionOff
	}
	if len(keys) > 0 && keys[0].FileOnShell {
		return ReasonFileDeliveryLocalOnly
	}
	if len(keys) > 0 && keys[0].NotAssigned {
		return ReasonKeyNotAssigned
	}
	return ReasonKeyBindingNeedsAgent
}

// CodeKeyBindingNeedsAgent is the API error code (422) the manual and token
// triggers return for the same refusal. The value predates 2.3.0, when the
// refusal was about the SSH executor; callers match on it, so it is kept.
const CodeKeyBindingNeedsAgent = "key_binding_requires_runner"

// KeyBindingRefusal is the message for a KeyBindingsNeedAgent refusal: it names
// the first key by its REFERENCE (the alias when one was declared — RA-5 —
// since that is the name the job body reads) and says what to do instead.
func KeyBindingRefusal(keys []Binding) string {
	if len(keys) == 0 {
		return ""
	}
	more := ""
	if len(keys) > 1 {
		more = " (and " + strconv.Itoa(len(keys)-1) + " more)"
	}
	if keys[0].InjectionOff {
		what := "become password"
		if keys[0].Origin == OriginVaultPassword {
			what = "Ansible Vault password"
		}
		return "this job names its " + what + " (the secret " + keys[0].Name + "), and this installation hands no secret to any runner " +
			"(CRONOMICON_SECRETS_INJECTION is off): the run would start without it. Turn secret delivery on, or remove the password from the job"
	}
	if keys[0].FileOnShell {
		return FileDeliveryRefusal(keys[0])
	}
	if keys[0].NotAssigned {
		return "this job binds SSH key " + keys[0].InjectReference() + more +
			", which is restricted to the runners it is assigned to, and no agent that serves this job's scope is assigned it — " +
			"assign the key to one of them (Env Vars → SSH Keys)"
	}
	return "this job binds SSH key " + keys[0].InjectReference() + more +
		", which only an agent can deliver as a file, and no agent serves this job's scope " +
		"(the local runner connects from the server and cannot place a key on the target) — " +
		"enrol an agent for the scope's agency, or bind the key as a Secret and write the file in the job body"
}

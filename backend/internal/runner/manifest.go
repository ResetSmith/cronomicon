package runner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/envref"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/gitlab"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/inventory"
	"github.com/ResetSmith/cronomicon/internal/repoid"
	"github.com/ResetSmith/cronomicon/internal/runnerproto"
	"github.com/ResetSmith/cronomicon/internal/runref"
	"github.com/ResetSmith/cronomicon/internal/settings"
)

// HandleGetManifest returns the execution manifest for a claimed run (R1.1/R1.2,
// D2). GET /api/v1/runs/{traceId}/manifest  (runner bearer auth)
//
// The runner fetches this right after it claims a run via /poll. The manifest
// carries everything the agent needs to execute — resolved command + env +
// host references — resolved through internal/execspec, the same source of
// truth the in-app SSH executor uses (§3), so the two paths can't drift.
//
// Credential model b (D1): host references ONLY for SSH key material —
// AuthKeyEnvVar is the NAME of the env var the agent looks up locally; the
// manifest never carries KEK-decrypted private-key bytes for host auth.
//
// EXCEPTION (P1.4, D1 = 1C): declared reference bindings (Secrets/Variables) ARE
// resolved here and shipped as VALUES in the sensitive Secrets block — the runner
// path deliberately relaxes the "never ship secret bytes" invariant. This is
// gated three ways: the operator's per-runner allow_secret_injection flag (only
// such a runner claims a binding-bearing run), a defense-in-depth refusal to ship
// secrets to a non-flagged runner, and a protocol v6 minimum. Injected values
// never touch the run tree (the agent injects them into the process env).
//
// Authorization (R1.4): the caller must own the run (run.runner_id ==
// caller.runnerId); otherwise 404 (do not leak the run's existence).
func (s *Service) HandleGetManifest(w http.ResponseWriter, r *http.Request) {
	traceID := r.PathValue("traceId")

	// Look up the run. 404 if absent.
	var jobName, runType, status, executor string
	var scope, targetHost, envJSON, runnerID, jobSource, overrideJSON sql.NullString
	var checkoutSHA, checkoutEntry, requiresJSON, scriptRef, triggeredBy, sshUser, sshCred, jobUID, checkoutRepo, setupAction, targetGroups sql.NullString
	err := s.db.QueryRowContext(r.Context(), `
		SELECT job_name, run_type, status, executor,
		       scope, target_host, env_json, runner_id, job_source, override_json,
		       checkout_sha, checkout_entry, requires_json, script_ref, triggered_by,
		       ssh_user, ssh_credential, job_uid, checkout_repo, setup_action, target_groups
		FROM runs WHERE id = ?`, traceID).
		Scan(&jobName, &runType, &status, &executor,
			&scope, &targetHost, &envJSON, &runnerID, &jobSource, &overrideJSON,
			&checkoutSHA, &checkoutEntry, &requiresJSON, &scriptRef, &triggeredBy, &sshUser, &sshCred, &jobUID, &checkoutRepo, &setupAction, &targetGroups)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "run not found")
		return
	}

	// Must be a claimed runner run. Mirror HandleIngestLog's 409 for status.
	if executor != "runner" {
		httpx.Fail(w, http.StatusConflict, "conflict",
			fmt.Sprintf("run executor is %q, not runner", executor))
		return
	}
	if status != "running" {
		httpx.Fail(w, http.StatusConflict, "conflict",
			fmt.Sprintf("run is in status %q, not running", status))
		return
	}

	// Ownership (R1.4): the calling runner must own this run. Respond 404 (not
	// 403) so a non-owning runner cannot probe for the existence of others'
	// runs, consistent with treating cross-run access as "not found for you".
	callerRunnerID, ok := auth.RunnerIDFrom(r.Context())
	if !ok || callerRunnerID != runnerID.String {
		httpx.Fail(w, http.StatusNotFound, "not_found", "run not found")
		return
	}

	// May this run go ahead? Every producer of a run asks when the run is made;
	// its scope, its job's script and its repository can each change while it
	// waits, so what such a change can turn is asked again for the run that is
	// about to be handed out, in one place that the local runner asks too
	// (runref.RefuseDispatch has the list). Before anything of the run is
	// resolved: no command, target or secret of a refused run is read. The
	// agent ends the run as failed, with this answer in its log, as for every
	// refusal of the manifest.
	if refusal, derr := runref.RefuseDispatch(r.Context(), s.db, traceID); derr != nil {
		s.log.Error("manifest dispatch check", "trace_id", traceID, "error", derr)
		httpx.Fail(w, http.StatusInternalServerError, "internal", "dispatch check failed")
		return
	} else if refusal != nil {
		httpx.Fail(w, http.StatusConflict, refusal.Code, refusal.Reason)
		return
	}

	// Resolve the command via the shared execspec path (same as sshexec). A
	// body kept as a file is read from the objects of its repository's clone
	// (gitlab.CloneDirFor): at the last synced commit, or, for a checkout run,
	// at the commit, repository and entry the run was pinned to when it was
	// queued. What a later sync did to the entry file does not reach a run
	// that is already pinned (present defect 23).
	var interp []string
	var body string
	if setupAction.Valid {
		// 2.5.8 SC-19: a setup run runs the setup playbook, its input read now
		// (the CA lines, the break-glass key and the retired keys as they are
		// at the handover), never a job's body.
		body, err = s.setupPlaybookFor(r.Context(), traceID, setupAction.String, scope.String, sshUser.String, overrideJSON.String)
		if err != nil {
			s.log.Error("manifest: the setup playbook", "trace_id", traceID, "error", err)
			httpx.Fail(w, http.StatusInternalServerError, "internal", "the setup playbook could not be prepared")
			return
		}
	} else {
		interp, body, err = execspec.ResolveCommand(
			r.Context(), s.db, gitlab.CloneDirFor,
			execspec.JobRef{UID: jobUID.String, Name: jobName, Source: jobSource.String},
			execspec.Pin{Repo: checkoutRepo.String, SHA: checkoutSHA.String, Entry: checkoutEntry.String}, runType)
	}
	if err != nil {
		// Two refusals that are the run's and not the server's, each with its
		// reason: the agent ends the run failed with the answer in its log.
		// Until 2.4.0 both were a 500 that said only "command resolution
		// failed".
		var unread *execspec.CommitReadError
		var ambiguous *execspec.AmbiguousJobError
		switch {
		case errors.As(err, &ambiguous):
			// The refusal to pick between two jobs of one name, for a run that
			// records neither: said, as the local runner says it.
			httpx.Fail(w, http.StatusConflict, "job_ambiguous", ambiguous.Error())
			return
		case errors.Is(err, execspec.ErrScriptGone):
			// Asked above; here for a job that lost its script in between.
			httpx.Fail(w, http.StatusConflict, runref.CodeScriptGone, runref.ReasonScriptGone)
			return
		case errors.Is(err, execspec.ErrJobGone):
			httpx.Fail(w, http.StatusConflict, "job_gone",
				"the job this run is of no longer exists: it was removed after the run was queued")
			return
		case errors.As(err, &unread):
			httpx.Fail(w, http.StatusConflict, "script_unreadable",
				"the script of this run could not be read from its repository: "+unread.Error())
			return
		}
		s.log.Error("manifest resolve command", "trace_id", traceID, "error", err)
		httpx.Fail(w, http.StatusInternalServerError, "internal", "command resolution failed")
		return
	}

	// Look up the owning runner's inventory mode (D8) and injection flag.
	inventoryMode := "cronomicon"
	var allowSecretInjection bool
	if err := s.db.QueryRowContext(r.Context(),
		`SELECT inventory, allow_secret_injection FROM runners WHERE id = ?`, runnerID.String).
		Scan(&inventoryMode, &allowSecretInjection); err != nil {
		s.log.Error("manifest read runner inventory", "runner_id", runnerID.String, "error", err)
		httpx.Fail(w, http.StatusInternalServerError, "internal", "inventory lookup failed")
		return
	}

	// M3 — the ansible `--limit` is computed for BOTH inventory modes: it carries
	// only host/group NAMES (no secret, no server-side projection dependency in
	// local mode — it derives solely from operator trigger input), so it is
	// PATH-A-safe even for local-mode runners. A raw ansibleLimit passthrough
	// (OD-15) takes precedence over the structured host∪group limit.
	//
	// This site stays standalone rather than reading ResolveRun's returned limit:
	// local-mode runners never call ResolveRun, and for them --limit is the ONLY
	// targeting mechanism shipped. Both routes go through execspec.RunLimit so the
	// two cannot disagree (TG-3).
	// 2.7.0: the groups this run targets, the ones picked for it or its job's
	// own (execspec.RunGroups, the one rule the target set below reads too).
	runGroups := execspec.RunGroups(overrideJSON.String, targetHost.String, targetGroups.String)
	limit := execspec.RunLimit(overrideJSON.String, targetHost.String, targetGroups.String)

	// TG-4 — a pin that fails ValidName is silently DROPPED by AnsibleLimit, which
	// would leave this run with no --limit at all: a pinned job running the entire
	// inventory. Unlike the trigger-boundary host subset (422'd at
	// execution_mount.go), jobs.target_host has no authoring boundary on the Git
	// path, so this is the backstop for git-synced and pre-existing rows. Refuse in
	// the tone of the no_inventory refusal below: not running beats running
	// wide.
	//
	// Scoped to the branch where the pin is actually USED: with a raw ansibleLimit
	// passthrough the operator has taken manual control and RunLimit never folds the
	// pin in, so there is no widening to prevent and refusing would break the
	// documented escape hatch.
	if runType == "ansible" && targetHost.String != "" && !execspec.ValidName(targetHost.String) &&
		execspec.OverrideAnsibleLimit(overrideJSON.String) == "" {
		httpx.Fail(w, http.StatusConflict, "invalid_target_host",
			fmt.Sprintf("job target host %q contains an ansible pattern character, so it cannot be expressed as a --limit; the run would target the full inventory instead of the pinned host. Fix the job's target host (use a plain name), or use ansibleLimit for raw --limit patterns", targetHost.String))
		return
	}

	// CA (the ssh-user plan) — a run carrying a "connect as" identity
	// override cannot reach a LOCAL-inventory runner's targets: the agent resolves
	// hosts (user + key) from its own inventory, so the override would be silently
	// ignored — running as the wrong identity. Refuse in the tone of the
	// no_inventory refusal: not running beats running wrong.
	if inventoryMode != "cronomicon" && (sshUser.String != "" || sshCred.String != "") {
		httpx.Fail(w, http.StatusConflict, "conflict",
			"this run carries a per-run SSH identity override, which a local-inventory runner cannot honor (the agent resolves users/keys from its own inventory); re-run without the override or route to an cronomicon-inventory runner")
		return
	}

	// RP-8/RP-Q3 — an ansible run's identity override travels in the explicit
	// manifest fields below (protocol v7), because the agent builds an argv
	// rather than dialing the targets itself; ssh-family overrides ride
	// ManifestTarget.User. (The v7 agent_too_old gate that once sat here went
	// with the protocol floor — every registered agent speaks v12+.)

	// Phase 3 (RP-17) — the per-run advanced ansible options, read from the run's
	// envelope (there are no columns; these are trigger-time only).
	ansOpts := execspec.AnsibleOptions(overrideJSON.String)
	if ansOpts.Any() {
		if runType != "ansible" {
			// Defence in depth: the trigger boundary 422s this, so reaching here
			// means an envelope was written by something else. Refuse rather than
			// ship options no toolchain will read.
			httpx.Fail(w, http.StatusConflict, "conflict",
				"this run carries advanced ansible options but is not an ansible run")
			return
		}
	}

	// Resolve targets only in 'cronomicon' mode. In 'local' mode the agent resolves
	// hosts against its own inventory (T-b), so we ship only the scope name.
	var targets []runnerproto.ManifestTarget
	// RP-8 — the ansible identity carriage (set below, shipped on the response).
	var manifestSSHUser, manifestSSHKeyRef string
	// The agency the run's scope is looked for in (I2: a scope's name is unique
	// within an agency only), from the run's snapshot.
	manifestAgencies, aerr := runref.RunAgencies(r.Context(), s.db, traceID)
	if aerr != nil {
		httpx.Fail500(w, s.log, "db_error", aerr)
		return
	}
	scopeOwner, aerr := execspec.RunScopeOwner(r.Context(), s.db, manifestAgencies)
	if aerr != nil {
		httpx.Fail500(w, s.log, "db_error", aerr)
		return
	}
	// 2.5.8 SC-8, SC-23: read ONCE per manifest and used throughout (the
	// targets, the identity override, the references), so one manifest cannot
	// say both (the review of SC3d, finding 4).
	certScope, cerr := execspec.RunScopeIsCertificate(r.Context(), s.db, traceID)
	if cerr != nil {
		httpx.Fail500(w, s.log, "db_error", cerr)
		return
	}
	// 2.7.0: a shell run cannot be narrowed by an agent on its own inventory:
	// it resolves the scope to every host it lists and reads no --limit, a
	// target host or a host subset for a shell run (an Ansible run gets them
	// as --limit, so it is not refused). A run that names a host, hosts or
	// groups is refused, in the tone above: it never widens to the scope.
	if inventoryMode != "cronomicon" && runType != "ansible" && runType != "terraform" {
		var named string
		if hosts := execspec.OverrideHosts(overrideJSON.String); len(hosts) > 0 {
			named = "the hosts " + strings.Join(hosts, ", ")
		} else if len(runGroups) > 0 {
			named = "the inventory groups " + strings.Join(runGroups, ", ")
		} else if targetHost.String != "" {
			named = "the host " + targetHost.String
		}
		if named != "" {
			httpx.Fail(w, http.StatusConflict, "target_local_inventory",
				fmt.Sprintf("this run targets %s, which a runner using its own inventory cannot apply to a %s run: it would run on every host of the scope; run it on a runner that uses Cronomicon's inventory, or remove the target", named, runType))
			return
		}
	}
	// SC-13: the per-run key's type, the active CA's. An agency with no
	// issuer leaves it empty: the certificate route then says why.
	certKeyType := ""
	if certScope {
		if t, kerr := settings.SSHPerRunKeyType(r.Context(), s.db, scopeOwner, "active"); kerr == nil {
			certKeyType = t
		} else if !errors.Is(kerr, settings.ErrNoSSHIssuer) {
			s.log.Error("manifest: the CA's per-run key type", "trace_id", traceID, "error", kerr)
		}
	}
	// 2.7.0, the same refusal for a group: a name AnsibleLimit cannot express is
	// dropped from the --limit, and a run whose only group was dropped has no
	// limit at all. The composer and sync refuse such a name; this holds a row
	// written some other way.
	if runType == "ansible" && execspec.OverrideAnsibleLimit(overrideJSON.String) == "" {
		for _, g := range runGroups {
			if !execspec.ValidName(g) {
				httpx.Fail(w, http.StatusConflict, "invalid_target_group",
					fmt.Sprintf("target group %q contains an ansible pattern character, so it cannot be expressed as a --limit; the run would target more than the group. Fix the job's target groups (use plain group names)", g))
				return
			}
		}
	}
	if inventoryMode == "cronomicon" {
		// F2 host subset + M3 group expansion (override_json.hosts/groups): enforced
		// here for cronomicon-inventory runners since the server resolves their targets.
		// Local-inventory runners resolve hosts agent-side and honor --limit instead.
		resolved, _, err := execspec.ResolveRun(r.Context(), s.db, scopeOwner, scope.String, targetHost.String,
			execspec.OverrideHosts(overrideJSON.String), runGroups)
		if err != nil {
			s.log.Error("manifest resolve targets", "trace_id", traceID, "error", err)
			httpx.Fail(w, http.StatusInternalServerError, "internal", "target resolution failed")
			return
		}
		// CA-3b/RP-8 — apply the run's frozen identity. The credential rides as the
		// derived CRONOMICON_KEY_<label> reference (names only, D1): the same label's
		// material is delivered through the D8 key channel (the implicit KindKey
		// binding in collectReferenceBindings), and the agent's resolveKeyPath
		// prefers a delivered key file for exactly this name.
		//
		// RP-8 makes the branch EXPLICIT per run type. It used to be un-gated and
		// merely unreachable for ansible because every producer zeroed the columns
		// — defence-in-depth by luck, which stops holding the moment the producers
		// admit ansible (RP-7). The channel differs because the consumer differs:
		//
		//   ssh-family — the agent dials the targets with its own SSH client, so
		//                rewriting the resolved targets IS the override.
		//   ansible    — ansible-playbook dials, and the agent never reads
		//                Target.User. The override must be named as an override in
		//                its own fields so the agent can emit it as extra-vars
		//                (RP-Q1), which beat inventory-authored identity. Targets
		//                are deliberately left ALONE: overlaying AuthKeyEnvVar here
		//                would make privateKeyArgs auto-wire --private-key, a
		//                LOWER-precedence channel that the inventory would then
		//                beat per host — the silent half-application RP-Q1 rejected.
		//   terraform  — never; it authenticates through its providers, and the
		//                producers never freeze identity onto it (RP-7).
		// 2.5.8 SC-23: on a certificate scope connect-as names a login, never a
		// key: a key frozen from the job is not delivered.
		if sshUser.String != "" || sshCred.String != "" {
			keyRef := ""
			if sshCred.String != "" && !certScope {
				keyRef = envref.KeyReference(sshCred.String)
			}
			switch {
			case execspec.SupportedRunType(runType):
				resolved = execspec.ApplyIdentityOverride(resolved, sshUser.String, "", keyRef)
			case runType == "ansible":
				manifestSSHUser, manifestSSHKeyRef = sshUser.String, keyRef
			}
		}
		// 2.5.8 SC-8, SC-22 (b): every host of a certificate scope logs in
		// with the run's certificate and names no key (certScope, above).
		targets = make([]runnerproto.ManifestTarget, 0, len(resolved))
		for _, t := range resolved {
			// References only (D1): carry AuthKeyEnvVar as the var NAME, never
			// resolve it to key bytes.
			mt := runnerproto.ManifestTarget{
				Name:          t.Name,
				Address:       t.Address,
				Port:          t.Port,
				User:          t.User,
				AuthKeyEnvVar: t.AuthKeyEnvVar,
				ResolveErr:    t.ResolveErr,
			}
			if certScope {
				mt.Auth, mt.AuthKeyEnvVar = "certificate", ""
			}
			targets = append(targets, mt)
		}
	}

	// Ansible inventory attach (§7.3, M1). Only for cronomicon-mode ANSIBLE runs:
	// terraform runner runs never carry inventory, and local-mode runners hold
	// their own inventory (we must never ship them the host list — the no-leak
	// property). The Raw shipped here is secret-free because secret-bearing
	// inventory is rejected at ingest (internal/inventory.ValidateSecrets); the
	// manifest path never calls secrets.Reveal (D1).
	var inv *runnerproto.ManifestInventory
	if setupAction.Valid && inventoryMode == "cronomicon" {
		// 2.5.8 SC-19: a setup run reaches the hosts the scope lists as
		// Cronomicon resolves them (their host records' addresses), which are
		// the hosts its readiness table shows, whatever inventory the scope
		// has or lacks. A host that did not resolve is left out.
		inv = &runnerproto.ManifestInventory{Raw: setupInventory(targets), Format: "ini"}
	} else if inventoryMode == "cronomicon" && runType == "ansible" && scope.String != "" {
		var raw, format sql.NullString
		// Sequential query (not nested inside an open rows cursor) — safe under the
		// SQLite pool rule.
		qerr := s.db.QueryRowContext(r.Context(),
			`SELECT raw_inventory, inventory_format FROM scopes WHERE name = ? AND owner_agency = ?`, scope.String, scopeOwner).
			Scan(&raw, &format)
		hasInventory := qerr == nil && raw.Valid && raw.String != ""
		if !hasInventory {
			// No managed inventory for this scope. Running ansible-playbook with no
			// -i targets implicit-localhost — i.e. silently UNSCOPED — which is the
			// §7.2 safety hazard, not just a missing feature. It is reachable when a
			// scope predates this feature (raw NULL until re-synced) or was rejected
			// at ingest for carrying a secret (raw stays NULL). Hard-fail rather than
			// run unscoped (§7.3/§15, OD-7).
			httpx.Fail(w, http.StatusConflict, "no_inventory",
				fmt.Sprintf("ansible run references scope %q which has no managed inventory; it cannot run unscoped — sync an inventory/*.ini for the scope (or fix one rejected for carrying a secret)", scope.String))
			return
		}
		inv = &runnerproto.ManifestInventory{Raw: raw.String, Format: format.String}
	}

	// Job-level execution knobs (jobs.timeout_seconds, jobs.env_passthrough),
	// source-qualified (A9) so an cronomicon job's knobs aren't read off a
	// same-named git job.
	js := jobSource.String
	if js == "" {
		js = "git"
	}
	var timeoutSeconds sql.NullInt64
	var envPassthroughJSON, projectRoot sql.NullString
	// The run's own job, by its uid: by source and name, a run of one of two
	// jobs of a name was handed the other's timeout and passthrough list
	// (present defect 4's family). By name only for a run that records no uid.
	// A setup run has no job: none is asked by its name (SC-19); its own
	// timeout is set below, and it has no passthrough and no project.
	if !setupAction.Valid {
		if err := s.db.QueryRowContext(r.Context(),
			`SELECT timeout_seconds, env_passthrough, project_root FROM jobs
			  WHERE CASE WHEN ? != '' THEN uid = ? ELSE source = ? AND name = ? END`,
			jobUID.String, jobUID.String, js, jobName).
			Scan(&timeoutSeconds, &envPassthroughJSON, &projectRoot); err != nil && !errors.Is(err, sql.ErrNoRows) {
			s.log.Error("manifest read job knobs", "job", jobName, "error", err)
		}
	}
	if setupAction.Valid {
		// A setup run has no job, and so no job's timeout: its own.
		timeoutSeconds = sql.NullInt64{Int64: setupRunTimeoutSeconds, Valid: true}
	}

	// RX.9 (ansible-update.md, Phase 1) — env-passthrough allowlist for
	// local-toolchain run-types (ansible/terraform execute ON the runner host
	// with a child environment; SSH run-types build their env from the manifest
	// alone). NAMES only, never values (D1): the union of the job's declared
	// env_passthrough list, every {{ lookup('env', NAME) }} the shipped
	// inventory references, and each target's authKeyEnvVar. Always non-nil for
	// local-toolchain runs — even an empty list must ship, because its PRESENCE
	// is what flips a current agent from legacy full-env inheritance to the
	// scoped child env. A local-mode runner's own inventory is invisible here;
	// names it needs beyond this list are the operator's -env-base-extra.
	var envPassthrough []string
	if runType == "ansible" || runType == "terraform" {
		seen := map[string]bool{}
		if envPassthroughJSON.Valid && envPassthroughJSON.String != "" {
			var jobNames []string
			_ = json.Unmarshal([]byte(envPassthroughJSON.String), &jobNames)
			for _, n := range jobNames {
				if n != "" {
					seen[n] = true
				}
			}
		}
		if inv != nil {
			// 2.5.8 SC-7: on a certificate scope a name the inventory gives
			// Ansible's key file variable is not passed: its value is a key,
			// and the run logs in with its certificate alone (the review of
			// SC4, finding 1). The agent also empties the variable.
			keyNames := map[string]bool{}
			if certScope {
				for _, n := range inventory.KeyFileLookupNames(inv.Raw) {
					keyNames[n] = true
				}
			}
			for _, n := range inventory.EnvLookupNames(inv.Raw) {
				if !keyNames[n] {
					seen[n] = true
				}
			}
		}
		for _, t := range targets {
			if t.AuthKeyEnvVar != "" {
				seen[t.AuthKeyEnvVar] = true
			}
		}
		envPassthrough = make([]string, 0, len(seen))
		for n := range seen {
			envPassthrough = append(envPassthrough, n)
		}
		sort.Strings(envPassthrough)
	}

	// Checkout mode (§7, RX.1/RX.2): a run whose job is a project (project_root
	// set) was pinned at enqueue to a commit SHA + entry playbook. Ship a
	// ManifestCheckout instead of relying on the body-only /dev/stdin path. Body
	// stays populated (the entry file's content, resolved above) for display
	// parity; the agent ignores it in checkout mode.
	var checkout *runnerproto.ManifestCheckout
	if checkoutSHA.Valid && checkoutSHA.String != "" {
		// Defense-in-depth (RX.2): the pinned value must be a full commit SHA,
		// never a ref. It is snapshotted from the repository's last synced SHA
		// (git_repos.last_sha), so this only fires on a corrupt/never-synced state.
		if !isFullCommitSHA(checkoutSHA.String) {
			httpx.Fail(w, http.StatusConflict, "no_checkout_sha",
				"checkout run has no valid pinned commit SHA (the repo may not have synced yet)")
			return
		}
		// The repository the run was pinned to at enqueue (runs.checkout_repo,
		// GR-22): the commit is that repository's, so the URL the agent is sent
		// to must be its URL. A run from before 2.4.0 records none, and there
		// was then one repository: Global's. The built-in agency has none since
		// 2.5.3 (CA-6), so neither such a run nor one pinned to it is sent
		// anywhere: a leftover connection of its would otherwise still be one.
		repo := checkoutRepo.String
		if repo == "" || repo == repoid.Global {
			httpx.Fail(w, http.StatusConflict, "no_checkout_repo",
				"checkout run names no agency's repository: it records none, or the built-in agency's, which has none")
			return
		}
		repoURL, _, rerr := settings.ResolveRepoRuntime(r.Context(), s.db, s.cfg, repo)
		if rerr != nil {
			// Not "no repository": the row could not be read.
			httpx.Fail500(w, s.log, "db_error", rerr)
			return
		}
		if repoURL == "" {
			httpx.Fail(w, http.StatusConflict, "no_checkout_repo",
				"checkout run cannot resolve the source repository URL; configure the GitLab integration")
			return
		}
		checkout = &runnerproto.ManifestCheckout{
			Repo:  repoURL,
			SHA:   checkoutSHA.String,
			Entry: checkoutEntry.String,
		}
		// ReqPath is a CANDIDATE (<project_root>/requirements.yml); the agent
		// installs it only if it exists in the pinned tree (RX.4). Derived from
		// the job's denormalized project_root.
		if projectRoot.Valid && projectRoot.String != "" {
			checkout.ReqPath = projectRoot.String + "/requirements.yml"
		}
	}

	// 2.5.7 RK-20/RK-21: the Ansible Vault password is a secret the job names,
	// delivered as a file (collectReferenceBindings adds it as a binding, so
	// it is resolved, recorded and masked as any secret is). A runner keeps no
	// password of its own any more, so a run that requires `vault` (the token
	// is retired) and names none cannot decrypt: it ends here, with the reason,
	// which also covers runs queued across the upgrade. And with the
	// installation's injection switch off nothing is delivered, so a run that
	// names one cannot be given it.
	vaultPasswords := vaultPasswordsFor(r.Context(), s.db, traceID, jobName, jobSourceOrGit(jobSource.String), jobUID.String)
	if runType == "ansible" && len(vaultPasswords) == 0 && requiresContains(requiresJSON.String, "vault") {
		httpx.Fail(w, http.StatusConflict, "vault_password_required",
			"this job uses Ansible Vault and names no password: from 2.5.7 a runner keeps no Vault password of its own; "+
				"name the Cronomicon secret that holds it on the job (spec.vault_password_secret, or the composer)")
		return
	}
	if len(vaultPasswords) > 0 && !s.cfg.SecretsInjectionEnabled {
		httpx.Fail(w, http.StatusConflict, runref.CodeSecretsInjectionOff,
			"this job names its Ansible Vault password, and this installation hands no secret to any runner (CRONOMICON_SECRETS_INJECTION)")
		return
	}
	// 2.5.7 RK-22: the become password the same way. Until 2.5.7 the run
	// started without it (no becomePasswordRef), and `become: true` then hung on
	// a sudo prompt or escalated by whatever rule the target had, while the
	// run's record said it used the job's password. Every producer refuses
	// such a run (runref.KeyBindingsNeedAgent); this is the backstop for a run
	// queued before the switch was turned off.
	if bs := becomeSecretFor(r.Context(), s.db, traceID, jobName, jobSourceOrGit(jobSource.String), jobUID.String); bs != "" && !s.cfg.SecretsInjectionEnabled {
		httpx.Fail(w, http.StatusConflict, runref.CodeSecretsInjectionOff,
			"this job names its become password, and this installation hands no secret to any runner (CRONOMICON_SECRETS_INJECTION)")
		return
	}

	// Dispatch-time reference injection (P1.4, D1 = 1C). Resolve the run's declared
	// Secrets + Variables bindings and ship their VALUES in the sensitive Secrets
	// block — the runner path deliberately relaxes the "never ship secret bytes"
	// invariant, gated below. CRONOMICON_RUN_* run context (log-safe) merges into the
	// plaintext Env. Gated by the injection kill-switch.
	resolved := &runref.Resolved{Env: map[string]string{}}
	if s.cfg.SecretsInjectionEnabled {
		var rerr error
		resolved, rerr = s.resolveManifestReferences(r.Context(), traceID, jobName, jobSource.String, scriptRef.String, scope.String, certScope)
		if rerr != nil {
			// Fail-closed: a missing / out-of-scope / un-revealable binding must not
			// yield a run executed without the secret it declared. The error names
			// references only (never values).
			s.log.Error("manifest resolve references", "trace_id", traceID, "error", rerr)
			httpx.Fail(w, http.StatusConflict, "reference_injection_failed",
				// M2: the precise error (server log above) distinguishes out-of-scope
				// from missing; the operator-facing 409 body must NOT — a cross-scope
				// existence oracle. runref.OperatorMessage collapses both.
				"reference injection failed: "+runref.OperatorMessage(rerr))
			return
		}
	}
	// 2.5.7 RK-5 — keys by runner. Delivery is the authoritative check: every
	// SSH key this run would be handed (a declared binding, a per-run reference,
	// connect-as), resolved to its row, must be one THIS runner may hold. A
	// restricted key not assigned to it ends the run here, before the injection
	// audit and secret_uses are written and before anything is sent. The claim
	// narrows towards this from RK2; until then a restricted key's run may be
	// claimed by the wrong agent and fail here, which is the safe direction.
	for _, ref := range resolved.Refs {
		if ref.Kind != runref.KindKey || ref.RowID == "" {
			continue
		}
		ok, kerr := execspec.RunnerMayHoldKey(r.Context(), s.db, runnerID.String, ref.RowID)
		if kerr != nil {
			s.log.Error("manifest key assignment check", "trace_id", traceID, "error", kerr)
			httpx.Fail500(w, s.log, "db_error", kerr)
			return
		}
		if !ok {
			s.log.Warn("manifest refused: key not assigned to this runner",
				"trace_id", traceID, "runner_id", runnerID.String, "key", ref.Name)
			httpx.Fail(w, http.StatusConflict, "key_not_assigned",
				"the SSH key "+ref.Name+" is restricted to the runners it is assigned to, and this runner is not one of them: "+
					"assign it to this runner under Env Vars → SSH Keys, or bind the job's scope to a runner it is assigned to")
			return
		}
	}

	// D8: key MATERIAL is as sensitive as a secret value, so the same gates cover it —
	// a run that ships secret values OR key material must go only to a flagged, v6+
	// runner.
	hasSecrets := len(resolved.Env) > 0 || len(resolved.Keys) > 0 || len(resolved.Files) > 0

	// 2.5.7 RK-12, the backstop: a shell run handed a secret FILE. Every
	// producer refuses one (runref.KeyBindingsNeedAgent) and the binding was
	// refused when it was saved; this is for a run queued before either could
	// see it. The file would be written on the runner, and the script runs on
	// its target. Nothing is sent; the run ends with the code as its reason.
	if execspec.SupportedRunType(runType) && len(resolved.Files) > 0 {
		httpx.Fail(w, http.StatusConflict, runref.CodeFileDeliveryLocalOnly,
			"this shell run binds a secret delivered as a file, which only an Ansible or Terraform run can use")
		return
	}

	// Defense-in-depth: never ship resolved secret values / key material to a runner
	// the operator has NOT flagged for secret injection. The claim gate (poll.go)
	// should already keep a binding-bearing run away from such a runner; this refuses
	// to leak even if that gate were somehow bypassed.
	if hasSecrets && !allowSecretInjection {
		s.log.Error("manifest secret injection refused: runner not flagged",
			"trace_id", traceID, "runner_id", runnerID.String)
		httpx.Fail(w, http.StatusConflict, "secret_injection_not_allowed",
			"this run injects secrets but the assigned runner is not permitted to receive them")
		return
	}
	// RK-10: the run's agency, or the installation, refuses runners without
	// memory-backed storage. The claim gave the run to a runner that reported
	// memory when it delivers files; the agent is told too, so a report gone
	// stale since does not put a key on disk. Fail closed: an unreadable
	// answer withholds the manifest.
	var requireMemory bool
	if hasSecrets {
		if err := s.db.QueryRowContext(r.Context(),
			`SELECT `+execspec.RunRefusesDiskSQL("runs")+` FROM runs WHERE id = ?`, traceID).Scan(&requireMemory); err != nil {
			s.log.Error("manifest: read the storage refusal — withholding manifest", "trace_id", traceID, "error", err)
			httpx.Fail(w, http.StatusInternalServerError, "internal", "could not read the run's storage rule; manifest withheld")
			return
		}
	}
	// (The v6/v9 agent_too_old backstops — an old agent dropping Secrets/Keys or
	// SecretFiles/BecomePasswordRef — went with the protocol floor; the
	// `become-file` requirement token (RA-20a) remains the claim-time control.)

	// Dispatch audit (P1.6): record WHICH references this run received — names +
	// source, never values — to change_log, exactly once per run. Fail-closed: a
	// manifest that injects references is withheld if the audit cannot be recorded,
	// mirroring the reveal handler (never hand out secret material with no trail).
	if len(resolved.Refs) > 0 {
		if err := s.auditInjection(r.Context(), traceID, triggeredBy.String, scope.String, resolved); err != nil {
			s.log.Error("manifest injection audit failed — withholding manifest", "trace_id", traceID, "error", err)
			httpx.Fail(w, http.StatusInternalServerError, "audit_failed",
				"could not record the reference injection; manifest withheld")
			return
		}
	}

	// M5: persist the dispatch-time "this run injected a secret VALUE" decision so
	// the log-ingest fail-closed rule is authoritative to DISPATCH, not to live
	// bindings (which drift when a binding is deleted/edited or its job is pruned
	// mid-run — a clean-empty enumeration that previously flipped a secret-bearing
	// run to the lenient path). resolved.Redact holds exactly the sensitive values
	// (secret/vault; key material once delivered) — var/context values are log-safe
	// and excluded. Set-once. Fail-closed on error: never ship secret values without
	// the flag that arms the ingest redactor's fail-closed guard for the run's life.
	if len(resolved.Redact) > 0 {
		if _, err := s.db.ExecContext(r.Context(),
			`UPDATE runs SET injects_secret = 1 WHERE id = ? AND injects_secret = 0`, traceID); err != nil {
			s.log.Error("mark run injects_secret — withholding manifest", "trace_id", traceID, "error", err)
			httpx.Fail(w, http.StatusInternalServerError, "internal",
				"could not arm the run's redaction guard; manifest withheld")
			return
		}
	}

	// Env = the plaintext env_json snapshot overlaid with the log-safe CRONOMICON_RUN_*
	// run context (never redacted). Reference VALUES go in Secrets, not here.
	runEnv := parseEnvSnapshot(envJSON.String)
	if runEnv == nil {
		runEnv = map[string]string{}
	}
	maps.Copy(runEnv, (runref.RunContext{
		ID:          traceID,
		Job:         jobName,
		JobSource:   jobSource.String,
		Scope:       scope.String,
		Type:        runType,
		TriggeredBy: triggeredBy.String,
		Executor:    "runner",
	}).Env())

	// RA-12 — the derived reference whose materialized file path the agent passes to
	// --become-password-file. A reference rather than a path because the server has
	// no idea where the agent will write it (the same names-only discipline as
	// SSHKeyRef); the agent resolves it against the files it just materialized and
	// fails the run if it cannot.
	becomePasswordRef := ""
	if bs := becomeSecretFor(r.Context(), s.db, traceID, jobName, jobSourceOrGit(jobSource.String), jobUID.String); bs != "" && s.cfg.SecretsInjectionEnabled {
		becomePasswordRef = envref.SecretReference(bs)
	}

	manifest := runnerproto.ManifestResponse{
		TraceID:           traceID,
		JobName:           jobName,
		RunType:           runType,
		Executor:          executor,
		Interp:            interp,
		Body:              body,
		Env:               runEnv,
		Secrets:           resolved.Env,
		Keys:              manifestKeys(resolved.Keys),         // D8: delivered SSH-key material
		SecretFiles:       manifestSecretFiles(resolved.Files), // RA-12: file-delivered secrets
		BecomePasswordRef: becomePasswordRef,
		InventoryMode:     inventoryMode,
		Scope:             scope.String,
		Targets:           targets,
		TimeoutSeconds:    int(timeoutSeconds.Int64),
		Inventory:         inv,
		SSHUser:           manifestSSHUser,                 // RP-8 — ansible identity override (names only)
		SSHKeyRef:         manifestSSHKeyRef,               // RP-8 — derived CRONOMICON_KEY_<label>, resolved agent-side
		SSHAuth:           sshAuthOf(certScope),            // 2.5.8 SC-8: every host logs in with the run's certificate
		SSHKeyType:        certKeyType,                     // 2.5.8 SC-13: the per-run key the active CA signs
		SetupRun:          setupAction.Valid,               // 2.5.8 SC-19: Ansible's output pinned to the shape the findings are read from
		AnsibleOptions:    manifestAnsibleOptions(ansOpts), // RP-17 — advanced ansible flags (nil when none)
		Limit:             limit,
		EnvPassthrough:    envPassthrough,
		Checkout:          checkout,

		RequireMemoryStorage: requireMemory,
		VaultPasswords:       manifestVaultPasswords(vaultPasswords),
	}
	httpx.JSON(w, http.StatusOK, manifest)
}

// resolveManifestReferences resolves the run's declared reference bindings (from
// its job and, when it references one, its script) into injectable values for the
// runner manifest (P1.4). It injects Secrets + Variables; an CRONOMICON_KEY_
// reference is warned and skipped here — runner key-MATERIAL delivery (D8) is a
// follow-up, mirroring the SSH executor's remote-key deferral. Fails closed on the
// first out-of-scope / missing / un-revealable binding.
func sshAuthOf(certScope bool) string {
	if certScope {
		return "certificate"
	}
	return ""
}

func (s *Service) resolveManifestReferences(ctx context.Context, runID, jobName, jobSource, scriptRef, scope string, certScope bool) (*runref.Resolved, error) {
	resolved, _, err := s.resolveInjectableReferences(ctx, runID, jobName, jobSource, scriptRef, scope, true, certScope)
	return resolved, err
}

// manifestSecretFiles maps the resolver's file-delivered secrets to the wire shape
// (RA-12). nil when there are none, keeping a file-free manifest wire-identical to
// a pre-v9 one.
func manifestSecretFiles(files []runref.FileMaterial) []runnerproto.ManifestSecretFile {
	if len(files) == 0 {
		return nil
	}
	out := make([]runnerproto.ManifestSecretFile, 0, len(files))
	for _, f := range files {
		out = append(out, runnerproto.ManifestSecretFile{Name: f.Name, Reference: f.Reference, Value: f.Value})
	}
	return out
}

// manifestKeys maps the resolver's key materials to the wire ManifestKey shape
// (D8). nil when there are none, keeping a no-keys manifest wire-identical to v6.
func manifestKeys(keys []runref.KeyMaterial) []runnerproto.ManifestKey {
	if len(keys) == 0 {
		return nil
	}
	out := make([]runnerproto.ManifestKey, 0, len(keys))
	for _, k := range keys {
		out = append(out, runnerproto.ManifestKey{Name: k.Name, Reference: k.Reference, Material: k.Material})
	}
	return out
}

// resolveInjectableReferences is the shared resolve pass behind both manifest
// injection (P1.4/D8) and ingest-log redaction (P1.5). It collects the run's
// declared bindings and resolves them. D8: CRONOMICON_KEY_ references are NO LONGER
// dropped — their material is resolved into resolved.Keys (delivered to the runner)
// and resolved.Redact (masked in logs), in lockstep so delivered key bytes cannot
// land in logs un-masked. It reports whether the run injects any SENSITIVE value
// (secret OR key), which arms the M5 dispatch flag / ingest fail-closed rule.
// actorScopes is nil: the run's scope was validated at enqueue and the resolver
// still enforces per-row scope against it. Fails closed on the first out-of-scope /
// missing / un-revealable binding. (warnKeys is retained for signature stability;
// keys are no longer warn-skipped.)
func (s *Service) resolveInjectableReferences(ctx context.Context, runID, jobName, jobSource, scriptRef, scope string, warnKeys, certScope bool) (resolved *runref.Resolved, injectsSecret bool, err error) {
	bindings, err := s.collectReferenceBindings(ctx, runID, jobName, jobSource, scriptRef, certScope)
	if err != nil {
		return nil, false, err
	}
	for _, b := range bindings {
		if b.Kind == runref.KindSecret || b.Kind == runref.KindKey {
			injectsSecret = true // secret VALUES and key MATERIAL both need fail-closed masking
		}
	}
	// AG-Q8 — the run's FROZEN agency snapshot, never live membership.
	runAgencies, err := runref.RunAgencies(ctx, s.db, runID)
	if err != nil {
		return nil, injectsSecret, err
	}
	resolved, err = s.resolver.Resolve(ctx, nil, scope, runAgencies, bindings)
	return resolved, injectsSecret, err
}

// auditInjection records a run's dispatch-time reference injection to change_log
// (P1.6), exactly once per run (guarded by runs.injection_audited so an agent's
// manifest re-fetch does not duplicate the row). It records reference names + source
// only, NEVER values. Returns the WriteChangeLog error unmasked so the caller can
// fail closed. actor is the run's triggered_by (→ "system" when unattributed).
func (s *Service) auditInjection(ctx context.Context, traceID, actor, scope string, resolved *runref.Resolved) error {
	return runref.AuditInjectionOnce(ctx, s.db, s.log, traceID, actor, scope, resolved)
}

// collectReferenceBindings loads and de-duplicates (by kind+name) the reference
// bindings declared by a run's job and, when it references one, its script — plus
// the operator's per-run additions from the run's override envelope (V2-11;
// manual runs only, every other trigger writes no "references" entry). Additions
// go through the same resolve/redact path as declared bindings, so a per-run
// secret or key arms the fail-closed masking exactly like a declared one.
//
// certScope (2.5.8 SC-23) leaves out every SSH key the run names, by any way:
// the manifest passes its own reading, so what it delivers and what the claim
// asked agree. The log masker passes false and masks everything the run could
// have been handed, so a key delivered before a switch stays masked after it
// (the review of SC3d, finding 4).
func (s *Service) collectReferenceBindings(ctx context.Context, runID, jobName, jobSource, scriptRef string, certScope bool) ([]runref.Binding, error) {
	js := jobSource
	if js == "" {
		js = "git"
	}
	// The run row is read FIRST because it carries job_uid (R2-1) — the identity
	// the owner set below is keyed on (R2F-1). Read after building the owners, the
	// bindings would be the union of every same-named job's, and a run would be
	// injected with a sibling department's credentials. ErrNoRows is tolerated
	// (callers pass an empty runID on the pure-enumeration paths): the uid is then
	// empty and the legacy name arm applies, exactly as before this band.
	//
	// script_uid is read here for the same reason (1290): the caller's scriptRef
	// is a NAME, and a name is a script in every repository that has one. The
	// run froze which one it meant when it was queued.
	var overrideJSON, sshCred, jobUID, scriptUID, setupAction sql.NullString
	if err := s.db.QueryRowContext(ctx,
		`SELECT override_json, ssh_credential, job_uid, script_uid, setup_action FROM runs WHERE id = ?`, runID).
		Scan(&overrideJSON, &sshCred, &jobUID, &scriptUID, &setupAction); err != nil && !errors.Is(err, sql.ErrNoRows) {
		// Fail like a binding read: the caller cannot prove the run is secret-free
		// without knowing whether additions exist.
		return nil, fmt.Errorf("load run overrides: %w", err)
	}
	owners := []runref.Owner{{Kind: "job", Source: js, Name: jobName, UID: jobUID.String}}
	if setupAction.Valid {
		owners = nil // 2.5.8 SC-19: a setup run has no job, whatever its name
	}
	if scriptUID.String != "" {
		owners = append(owners, runref.Owner{Kind: "script", Name: scriptRef, UID: scriptUID.String})
	}
	sets := make([][]runref.Binding, 0, len(owners)+1)
	for _, o := range owners {
		bs, err := runref.ListBindings(ctx, s.db, o)
		if err != nil {
			return nil, fmt.Errorf("load bindings: %w", err)
		}
		if certScope {
			kept := bs[:0:0]
			for _, b := range bs {
				if b.Kind != runref.KindKey {
					kept = append(kept, b)
				}
			}
			bs = kept
		}
		sets = append(sets, bs)
	}
	// RA-12 — a job's become password is an implicit FILE-delivered secret binding.
	// Going through the normal binding path is what buys it everything: the agency
	// and scope predicate, the fail-closed missing/ambiguous errors, injectsSecret
	// arming (M5) and — because this is the SHARED collect pass used by the log
	// redactor too — lockstep masking of the value if a playbook ever echoes it.
	// Exactly the CA-3b reasoning for the connect-as key.
	if bs := becomeSecretFor(ctx, s.db, runID, jobName, js, jobUID.String); bs != "" {
		sets = append(sets, []runref.Binding{{Kind: runref.KindSecret, Name: bs, File: true, Origin: runref.OriginBecome}})
	}
	// 2.5.7 RK-20 — the job's Ansible Vault passwords, the same way: implicit
	// FILE-delivered secret bindings, so each is resolved under the run's
	// agency and scope, recorded (via vault_password) and masked in the log.
	for _, vp := range vaultPasswordsFor(ctx, s.db, runID, jobName, js, jobUID.String) {
		sets = append(sets, []runref.Binding{{Kind: runref.KindSecret, Name: vp.Secret, File: true, Origin: runref.OriginVaultPassword}})
	}
	perRun := runref.OverrideBindings(overrideJSON.String)
	if certScope {
		kept := perRun[:0:0]
		for _, b := range perRun {
			if b.Kind != runref.KindKey {
				kept = append(kept, b)
			}
		}
		perRun = kept
	}
	sets = append(sets, perRun)
	// CA-3b — a per-run "connect as" credential is an implicit key binding: going
	// through the normal binding path buys the agency check, the fail-closed
	// missing-label error, injectsSecret arming (M5) and lockstep redaction. This
	// is the SHARED collect pass (manifest injection + ingest redaction), so the
	// redactor sees the delivered material too.
	if sshCred.String != "" && !certScope {
		sets = append(sets, []runref.Binding{{Kind: runref.KindKey, Name: sshCred.String, Origin: runref.OriginConnectAs}})
	}
	seen := map[string]bool{}
	var bindings []runref.Binding
	for _, bs := range sets {
		for _, b := range bs {
			// RA-4: kind+name+ALIAS. Deduping on kind+name alone would silently drop
			// a second destination for the same row — the job's own binding would
			// swallow the operator's differently-aliased per-run addition, and the run
			// would come up missing a key it was told it would get.
			key := runref.DedupeKey(b)
			if seen[key] {
				continue
			}
			seen[key] = true
			bindings = append(bindings, b)
		}
	}
	return bindings, nil
}

// requiresContains reports whether the run's requires_json snapshot (a JSON
// array of tokens) contains token. A NULL/blank/'[]' snapshot contains nothing.
func requiresContains(requiresJSON, token string) bool {
	if requiresJSON == "" || requiresJSON == "[]" {
		return false
	}
	var tokens []string
	if err := json.Unmarshal([]byte(requiresJSON), &tokens); err != nil {
		return false
	}
	return slices.Contains(tokens, token)
}

// isFullCommitSHA reports whether s is a full git commit SHA (40 hex chars for
// sha1, 64 for sha256) — never a ref/branch/tag (RX.2: a ref must never travel).
func isFullCommitSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'f':
		case c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}

// parseEnvSnapshot unmarshals the run's env_json snapshot into a map. These are
// plain config values (the scheduler env snapshot), not secrets — the same
// snapshot the SSH executor injects (sshexec parseEnv). Returns nil on
// blank/invalid input. Crucially this is NOT a secret-decryption path (D1).
func parseEnvSnapshot(envJSON string) map[string]string {
	if envJSON == "" {
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(envJSON), &m); err != nil {
		return nil
	}
	return m
}

// manifestAnsibleOptions converts the envelope-read option set to its wire form,
// returning nil when the operator set none — so a plain run's manifest stays
// byte-identical to a pre-v8 one rather than growing an empty object.
func manifestAnsibleOptions(o execspec.AnsibleOpts) *runnerproto.ManifestAnsibleOptions {
	if !o.Any() {
		return nil
	}
	return &runnerproto.ManifestAnsibleOptions{
		Check:      o.Check,
		Diff:       o.Diff,
		Tags:       o.Tags,
		SkipTags:   o.SkipTags,
		Verbosity:  o.Verbosity,
		Become:     o.Become,
		BecomeUser: o.BecomeUser,
		ExtraVars:  o.ExtraVars,
	}
}

// becomeSecretFor reads a job's declared become-password secret name (RA-12), or ""
// when it declares none — which is every job that predates Phase B.
//
// Read from the JOB rather than from a run snapshot, matching how the run's body and
// interpreter are resolved (execspec.ResolveCommand): the run carries WHAT to run by
// reference, not by copy, and the become secret is part of that same job definition.
// R2F-1: jobUID identifies WHICH job when a name belongs to more than one. The
// become password is an implicit secret binding, so picking the wrong twin here
// injects the wrong department's credential — read by identity when the run
// carries one, by name only when it does not.
//
// A setup run (2.5.8 SC-19) has no job: its become password is the one frozen
// on the run, and no job is asked, whatever the run's name.
func becomeSecretFor(ctx context.Context, database *sql.DB, runID, jobName, jobSource, jobUID string) string {
	if _, become, ok := runSetup(ctx, database, runID); ok {
		return become
	}
	var name sql.NullString
	if err := database.QueryRowContext(ctx,
		`SELECT become_password_secret FROM jobs
		  WHERE CASE WHEN ? != '' THEN uid = ? ELSE source = ? AND name = ? END`,
		jobUID, jobUID, jobSource, jobName).Scan(&name); err != nil {
		return ""
	}
	return name.String
}

// vaultPassword is one entry of jobs.vault_passwords_json (2.5.6 VP-1).
type vaultPassword struct {
	ID     string `json:"id"`
	Secret string `json:"secret"`
}

// vaultPasswordsFor is the Ansible Vault passwords an Ansible job names
// (2.5.7 RK-20), found as becomeSecretFor finds the become password: by the
// run's frozen uid, else by source and name. None for another run type (the
// names are an Ansible job's only) or a list that does not parse.
func vaultPasswordsFor(ctx context.Context, database *sql.DB, runID, jobName, jobSource, jobUID string) []vaultPassword {
	if _, _, ok := runSetup(ctx, database, runID); ok {
		return nil // a setup run names none (2.5.8 SC-19)
	}
	var raw sql.NullString
	if err := database.QueryRowContext(ctx,
		`SELECT vault_passwords_json FROM jobs
		  WHERE run_type = 'ansible' AND CASE WHEN ? != '' THEN uid = ? ELSE source = ? AND name = ? END`,
		jobUID, jobUID, jobSource, jobName).Scan(&raw); err != nil || raw.String == "" {
		return nil
	}
	var out []vaultPassword
	if json.Unmarshal([]byte(raw.String), &out) != nil {
		return nil
	}
	kept := out[:0]
	for _, vp := range out {
		if vp.Secret != "" {
			kept = append(kept, vp)
		}
	}
	return kept
}

// manifestVaultPasswords is the wire form: each id with its secret's derived
// reference, whose delivered file the agent passes by path.
func manifestVaultPasswords(vps []vaultPassword) []runnerproto.ManifestVaultPassword {
	if len(vps) == 0 {
		return nil
	}
	out := make([]runnerproto.ManifestVaultPassword, 0, len(vps))
	for _, vp := range vps {
		out = append(out, runnerproto.ManifestVaultPassword{ID: vp.ID, Reference: envref.SecretReference(vp.Secret)})
	}
	return out
}

// jobSourceOrGit normalizes a run's job_source the way every owner lookup in this
// file does — an empty source means the git catalog.
func jobSourceOrGit(src string) string {
	if src == "" {
		return "git"
	}
	return src
}

// runSetup is a setup run's action and become password (2.5.8 SC-19); ok is
// false for any other run, and for a run that cannot be read (whose job
// lookups then go on as before).
func runSetup(ctx context.Context, database *sql.DB, runID string) (action, become string, ok bool) {
	if runID == "" {
		return "", "", false
	}
	var a, b sql.NullString
	if err := database.QueryRowContext(ctx, `SELECT setup_action, become_secret FROM runs WHERE id = ?`, runID).Scan(&a, &b); err != nil || !a.Valid {
		return "", "", false
	}
	return a.String, b.String, true
}

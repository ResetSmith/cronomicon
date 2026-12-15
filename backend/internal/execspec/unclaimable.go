package execspec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/runcap"
	"strings"
)

// RA-20(b) — name the missing runner property at ENQUEUE.
//
// Every claim gate that saves correctness presents to an operator as the same
// symptom: the run sits queued and nothing happens. With a fleet of one that was
// survivable, because there was only one runner to inspect. As the fleet grows —
// and it is growing — "queued" stops being a diagnosis and becomes a mystery, and
// under the ops model (§13) the person who must diagnose it is the one furthest
// from the fleet: the agency user only knows their job did not run.
//
// Computed at enqueue and STORED rather than derived on read, because the question
// is usually asked in the past tense. "Why didn't it run last night?" cannot be
// answered by a probe of today's fleet — the runner that was missing may be online
// now. A stored reason survives into run history with the run it explains.
//
// The reason is advisory: it never blocks the enqueue and never affects claiming.
// A run whose runner appears a minute later is claimed normally, and the stale
// reason is cleared by the claim.

// UnclaimableReason returns a human sentence naming WHY no online runner can claim
// the run, or "" when one can. It narrows through claimRun's gates in the order an
// operator would check them, so the sentence names the FIRST thing that is wrong
// rather than the last — "no runner is online" is more useful than "no runner
// advertises become-file" when both are true.
//
// Fleet-capability information is deliberately included. The audience holds
// triggerJobs on the run's scope, the facts are about infrastructure rather than
// credentials, and a reason vague enough to leak nothing is a reason nobody can act
// on — which is the entire failure being fixed.
func UnclaimableReason(ctx context.Context, database *sql.DB, runID string) (string, error) {
	var agenciesJSON, runType, requiresJSON, scope, executor sql.NullString
	err := database.QueryRowContext(ctx, `
		SELECT COALESCE(agencies_json,'[]'), run_type, requires_json, scope, executor
		FROM runs WHERE id = ?`, runID).
		Scan(&agenciesJSON, &runType, &requiresJSON, &scope, &executor)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	// Nothing claims a row frozen onto the SSH executor any more (2.3.0, LR-42):
	// every run is written for the runner executor and the server takes its
	// share as the local runner. Migration 1590 (2.5.0 C11) closes the rows a
	// 2.2.x installation left waiting (the 2.3.0 upgrade pass that converted
	// them is retired); one that is still here was written around the one
	// writer of runs.
	if executor.String == "ssh" {
		return ReasonQueuedForSSHExecutor, nil
	}
	ok, _, err := EligibleOnlineRunnerForRun(ctx, database, runID)
	if err != nil || ok {
		return "", err
	}
	// 2.5.9 FO-13: a freeze in force stops it, whatever the runners: asked
	// first, or a frozen run is blamed on the local runner or "no single
	// online runner". A read that fails is no freeze (fail-open, as the claim).
	if f, ferr := FreezesNowForClaim(ctx, database); ferr == nil {
		if frozen, why, rerr := RunFrozen(ctx, database, runID, f); rerr != nil {
			return "", rerr
		} else if frozen {
			return why, nil
		}
	}
	ag := agenciesJSON.String
	// The agency the run's scope is looked for in (I2: a scope's name is unique
	// within an agency only), from the run's snapshot.
	var runNames []string
	_ = json.Unmarshal([]byte(ag), &runNames)
	scopeOwner, oerr := RunScopeOwner(ctx, database, runNames)
	if oerr != nil {
		return "", oerr
	}
	if ag == "" || ag == "null" {
		ag = "[]"
	}
	bindsKey, err := runBindsKey(ctx, database, runID)
	if err != nil {
		return "", err
	}

	// 0. The local runner would take this run and is not running. Asked first,
	// because it is the one cause with a single switch behind it, and because
	// every line below counts ONLINE runners and would say "no runner is
	// online" about a server that is merely turned off. Type, requirements,
	// agency, binding and the key rule, as the claim applies them; secret
	// injection is always on for it (LR-46).
	reqJSON := requiresJSON.String
	if reqJSON == "" {
		reqJSON = "[]"
	}
	lcaps := EffectiveCapsSQL("rn")
	var localOff bool
	if err := database.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM runners rn
			 WHERE rn.kind = 'server' AND rn.status <> 'online'
			   AND ? IN `+lcaps+`
			   AND NOT EXISTS (SELECT 1 FROM json_each(?) je WHERE je.value NOT IN `+lcaps+` AND `+RequirementCountsSQL("je.value")+`)
			   AND EXISTS (SELECT 1 FROM runner_agencies ra JOIN agencies a ON a.id = ra.agency_id
			                WHERE ra.runner_id = rn.id AND ra.agency_id = rn.owner_agency AND a.name IN (SELECT value FROM json_each(?)))
			   AND (NOT EXISTS (SELECT 1 FROM scope_runners sr JOIN scopes sc ON sc.id = sr.scope_id WHERE sc.name = ? AND sc.owner_agency = ?)
			        OR EXISTS (SELECT 1 FROM scope_runners sr JOIN scopes sc ON sc.id = sr.scope_id
			                    WHERE sc.name = ? AND sc.owner_agency = ? AND sr.runner_id = rn.id))
			   AND EXISTS (SELECT 1 FROM runs dr WHERE dr.id = ? AND `+DeliveryRuleSQL("dr", "rn.id", injectionGateArmed.Load())+`)
			   AND ? = 0)`,
		runType.String, reqJSON, ag, scope.String, scopeOwner, scope.String, scopeOwner, runID, bindsKey).Scan(&localOff); err != nil {
		return "", err
	}
	if localOff {
		return ReasonLocalRunnerOff, nil
	}

	count := func(where string, args ...any) (int, error) {
		var n int
		e := database.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM runners rn WHERE rn.status = 'online' AND `+where, args...).Scan(&n)
		return n, e
	}

	// 1. Is anything online at all?
	n, err := count(`1 = 1`)
	if err != nil {
		return "", err
	}
	if n == 0 {
		return "no runner is online", nil
	}

	// 2. Can anything online run this TYPE? Against the runner's EFFECTIVE
	// capabilities — what it declared minus what the operator masked off — as the
	// claim does: a runner whose mask lists this type will never take the run.
	caps := EffectiveCapsSQL("rn")
	typeClause := `? IN ` + caps
	n, err = count(typeClause, runType.String)
	if err != nil {
		return "", err
	}
	if n == 0 {
		return "no online runner can run " + runType.String + " jobs", nil
	}

	// 3. Agency eligibility — claimRun's disjoint split (AG-Q3a), reproduced exactly.
	// A run needs a runner that SERVES one of its agencies. A run with no scope
	// is Global's (migration 1220) and needs a runner that serves Global — the
	// half that surprises people: it is not claimable by "anything", so a fleet in
	// which every runner belongs to a department cannot take it at all.
	agencyClause := typeClause + ` AND EXISTS (
		SELECT 1 FROM runner_agencies ra JOIN agencies a ON a.id = ra.agency_id
		 WHERE ra.runner_id = rn.id AND ra.agency_id = rn.owner_agency AND a.name IN (SELECT value FROM json_each(?)))`
	n, err = count(agencyClause, runType.String, ag)
	if err != nil {
		return "", err
	}
	if n == 0 {
		var names []string
		_ = json.Unmarshal([]byte(ag), &names)
		switch {
		case len(names) == 0:
			// Not reachable through the one writer of runs or the birth trigger; a
			// row in this state was written around both.
			return "this run carries no agency at all, so no runner can claim it (an internal error: " +
				"every run belongs to its job's agency)", nil
		case len(names) == 1 && names[0] == agencyid.CurrentGlobalName(ctx, database):
			// The built-in agency, by its name now (2.5.2 GR). Since 2.5.3 (CA-1)
			// it runs nothing: no runner serves it and none can be given it, so
			// the only remedy is the definition's agency. A run of it is one
			// queued before the upgrade.
			g := names[0]
			return "this run belongs to " + g + ", which runs nothing since 2.5.3, so no runner takes it — " +
				"cancel it and run the job in the agency whose work it is (Notices lists what " + g + " still holds)", nil
		}
		return "no online runner serves " + strings.Join(names, ", "), nil
	}

	// 3.4. The SB-1 scope binding (mig. 1180). Checked right after agency because
	// it is the same question asked more narrowly — "which runners in this
	// department can reach these hosts" — and before injection, which only
	// matters among runners that can. An unrestricted scope passes on the NOT
	// EXISTS arm. The arguments are kept in a slice so every later clause extends one
	// list instead of re-spelling it.
	bindClause := agencyClause + ` AND (
		NOT EXISTS (SELECT 1 FROM scope_runners sr JOIN scopes sc ON sc.id = sr.scope_id WHERE sc.name = ? AND sc.owner_agency = ?)
		OR EXISTS (SELECT 1 FROM scope_runners sr JOIN scopes sc ON sc.id = sr.scope_id
		            WHERE sc.name = ? AND sc.owner_agency = ? AND sr.runner_id = rn.id))`
	bindArgs := []any{runType.String, ag, scope.String, scopeOwner, scope.String, scopeOwner}
	n, err = count(bindClause, bindArgs...)
	if err != nil {
		return "", err
	}
	if n == 0 {
		bound, berr := BoundRunnersByScopeName(ctx, database, scopeOwner, scope.String)
		if berr != nil {
			return "", berr
		}
		return scopeBindingReason(scope.String, bound), nil
	}

	// 3.6. An SSH key binding (LR-47). The runners that passed so far may be the
	// local runner alone, and it does not take a run that binds a key: an agent
	// is handed the key as a file on its own disk, the server would have to
	// place one on the target.
	keyClause := bindClause + ` AND ` + localRunnerCannotSQL("rn")
	keyArgs := append(append([]any{}, bindArgs...), bindsKey)
	n, err = count(keyClause, keyArgs...)
	if err != nil {
		return "", err
	}
	if n == 0 {
		return ReasonKeyNeedsAgent, nil
	}

	// 4. Secret injection (P1.4): a run whose job/script declares bindings needs an
	// injection-flagged runner. This is the gate most likely to be hit by a NEW
	// runner — enrolling it in the agency is the obvious step, ticking the
	// injection flag is the one people forget.
	// The question is claimrule.go's, shared with the claim's other mirror: keyed
	// on the run's frozen job identity, counting a per-run SSH credential, and
	// disarmed with the injection kill switch.
	bindsSecrets, err := runNeedsInjectionRunner(ctx, database, runID)
	if err != nil {
		return "", err
	}
	injectionClause := keyClause + ` AND (? = 0 OR rn.allow_secret_injection = 1)`
	injectionArgs := append(append([]any{}, keyArgs...), bindsSecrets)
	n, err = count(injectionClause, injectionArgs...)
	if err != nil {
		return "", err
	}
	if n == 0 {
		return "this run carries credentials, and no eligible runner is flagged for secret injection", nil
	}

	// 2.5.7 RK-6: every restricted SSH key the run names is assigned to the
	// runner (with the kill switch off, asked of the local runner only).
	armed := injectionGateArmed.Load()
	assignPart := DeliveryCoreSQL("dr", "rn.id", false)
	if armed {
		assignPart = AssignmentRuleSQL("dr", "rn.id")
	}
	assignClause := injectionClause + ` AND EXISTS (SELECT 1 FROM runs dr WHERE dr.id = ? AND ` + assignPart + `)`
	assignArgs := append(append([]any{}, injectionArgs...), runID)
	n, err = count(assignClause, assignArgs...)
	if err != nil {
		return "", err
	}
	if n == 0 {
		return unassignedKeysReason(ctx, database, runID)
	}
	// 2.5.8 SC-12: a run of a certificate scope goes to an agent that declares
	// ssh-certificates and holds a grant for the scope (for the run's login
	// where it is known).
	certClause := assignClause + ` AND EXISTS (SELECT 1 FROM runs dr WHERE dr.id = ? AND ` + CertificateRuleSQL("dr", "rn.id") + `)`
	certArgs := append(append([]any{}, assignArgs...), runID)
	n, err = count(certClause, certArgs...)
	if err != nil {
		return "", err
	}
	if n == 0 {
		var on bool
		if err := database.QueryRowContext(ctx, `SELECT `+SSHCertificatesOnSQL).Scan(&on); err != nil {
			return "", err
		}
		if !on {
			return ReasonCertificatesOff, nil
		}
		return ReasonNoCertificateRunner, nil
	}
	// 2.5.8 SC5g: a setup run goes to an agent that takes Cronomicon's
	// inventory, never to one on its own.
	setupClause := certClause + ` AND EXISTS (SELECT 1 FROM runs dr WHERE dr.id = ? AND ` + SetupRunRuleSQL("dr", "rn.id") + `)`
	n, err = count(setupClause, append(append([]any{}, certArgs...), runID)...)
	if err != nil {
		return "", err
	}
	if n == 0 {
		return ReasonSetupRunNeedsCronomiconInventory, nil
	}
	// 2.5.7 RK-10: the run's files go to memory-backed storage when its agency
	// or the installation refuses disk.
	deliveryClause := injectionClause + ` AND EXISTS (SELECT 1 FROM runs dr WHERE dr.id = ? AND ` + DeliveryRuleSQL("dr", "rn.id", armed) + `)`
	deliveryArgs := append(append([]any{}, injectionArgs...), runID)
	n, err = count(deliveryClause, deliveryArgs...)
	if err != nil {
		return "", err
	}
	if n == 0 {
		return ReasonStorageRefused, nil
	}

	// 5. Requirement tokens — whatever is left. Named individually, because
	// "requirements unmet" sends an operator to read JSON.
	var requires []string
	if requiresJSON.Valid && requiresJSON.String != "" {
		_ = json.Unmarshal([]byte(requiresJSON.String), &requires)
	}
	var missing []string
	for _, tok := range requires {
		if !RequirementCounts(tok) {
			continue // retired (RK-21): asked of nobody
		}
		n, err = count(deliveryClause+` AND ? IN `+caps,
			append(append([]any{}, deliveryArgs...), tok)...)
		if err != nil {
			return "", err
		}
		if n == 0 {
			missing = append(missing, tok)
		}
	}
	if len(missing) > 0 {
		reason := "no eligible runner advertises " + strings.Join(missing, ", ")
		for _, tok := range missing {
			if tok == "checkout" {
				// The one token an operator did not write (it is on every
				// project job's run since 2.4.0), so what it means is said.
				reason += " — this is a project's run, which only an agent started with -allow-checkout takes"
				break
			}
		}
		return reason, nil
	}

	// Every gate above passed individually but the combined predicate did not — the
	// tokens are satisfiable only by DIFFERENT runners. Rare, and worth saying
	// plainly rather than guessing.
	return "no single online runner satisfies all of this run's requirements", nil
}

// unassignedKeysReason names the restricted keys the run names and the runners
// each is assigned to (RK-17): selected by the claim's own fragments
// (keyCandidateSQL, the one-row rule of keyMissingSQL), not re-derived.
func unassignedKeysReason(ctx context.Context, database *sql.DB, runID string) (string, error) {
	rows, err := database.QueryContext(ctx, `
		SELECT kc.label,
		       COALESCE((SELECT group_concat(COALESCE(rn.name, rk.runner_name), ', ')
		                   FROM runner_keys rk LEFT JOIN runners rn ON rn.id = rk.runner_id
		                  WHERE rk.credential_id = kc.id), '')
		  FROM runs r JOIN ssh_credentials kc
		 WHERE r.id = ? AND kc.runner_restricted = 1 AND NOT `+RunScopeIsCertificateSQL("r")+`
		   AND kc.label IN (`+runBindingNamesSQL("ab", "r", "ab.ref_kind = 'key'")+`
		                    UNION SELECT json_extract(ar.value, '$.name') FROM `+runReferencesSQL("r")+` ar WHERE json_extract(ar.value, '$.kind') = 'key'
		                    UNION SELECT r.ssh_credential WHERE COALESCE(r.ssh_credential, '') <> '')
		   AND `+keyCandidateSQL("kc", "r")+`
		   AND (SELECT COUNT(*) FROM ssh_credentials k2 WHERE k2.label = kc.label AND `+keyCandidateSQL("k2", "r")+`) = 1
		 ORDER BY kc.label`, runID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var parts []string
	for rows.Next() {
		var label, holders string
		if err := rows.Scan(&label, &holders); err != nil {
			return "", err
		}
		if holders == "" {
			parts = append(parts, label+" (assigned to no runner)")
		} else {
			parts = append(parts, label+" (assigned to "+holders+")")
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return "this run hands over the SSH key " + strings.Join(parts, "; ") +
		", which is restricted to the runners it is assigned to, and none of them can take this run — " +
		"assign the key to a runner that serves the scope (Env Vars → SSH Keys)", nil
}

// ReasonStorageRefused is RK-10's gate, as a sentence.
const ReasonStorageRefused = "this run writes key or secret files on its runner, its agency (or the installation) " +
	"refuses runners without memory-backed storage, and no runner that could take it reports any"

// The three reasons 2.3.0 added with the local runner. Sentences, shown
// verbatim (there is no token-to-text map on the frontend).
const (
	// ReasonLocalRunnerOff: the local runner serves this run and is not running.
	ReasonLocalRunnerOff = "the local runner would take this run and is not running — it is turned off, or " +
		"forbidden on this host (a global administrator: Settings → Local runner)"
	// ReasonKeyNeedsAgent: only the local runner is in reach, and the job binds a key.
	ReasonKeyNeedsAgent = "this job binds an SSH key, which the local runner cannot deliver, and no agent " +
		"that could take the run is online"
	// ReasonQueuedForSSHExecutor: a row no claim reads any more.
	ReasonQueuedForSSHExecutor = "this run was queued for the SSH executor, which the local runner replaced in " +
		"2.3.0, so nothing will claim it — cancel it and run the job again"
)

// StampUnclaimableReason writes UnclaimableReason onto a queued run, if any. Never
// fails the caller: an advisory hint that errors must not take an enqueue down with
// it, so the error is returned for logging and the run stands either way.
//
// Only ever writes to a run still in 'queued' — by the time this runs, a fast
// runner may already have claimed it, and overwriting a live run's reason column
// with a stale "nobody can claim this" would be worse than saying nothing.
func StampUnclaimableReason(ctx context.Context, database *sql.DB, runID string) (string, error) {
	reason, err := UnclaimableReason(ctx, database, runID)
	if err != nil {
		return "", err
	}
	// 2.5.0 C6: a run a runner could take may still wait for a slot, held by
	// the concurrency cap at the claim (runcap). Said here, not in
	// UnclaimableReason, whose "" means "no runner gate holds it" to its
	// other readers (ScopeBindingBlock, the stuck-run hint).
	if reason == "" {
		var agency sql.NullString
		_ = database.QueryRowContext(ctx, `SELECT owner_agency FROM runs WHERE id = ?`, runID).Scan(&agency)
		if agency.Valid {
			reason = runcap.HeldAtClaim(ctx, database, agency.String)
		}
	}
	if reason == "" {
		return "", nil
	}
	_, err = database.ExecContext(ctx,
		`UPDATE runs SET queued_reason = ? WHERE id = ? AND status = 'queued'`, reason, runID)
	return reason, err
}

// ReasonCertificatesOff is why a run of a certificate scope waits while the
// installation has SSH certificates off ("Answers" row 28).
const ReasonCertificatesOff = "this run's scope logs in with SSH certificates, and SSH certificates are off for this " +
	"installation, so nothing is signed: a global administrator turns them on in Settings → General"

// ReasonNoCertificateRunner is why a run of a scope that logs in with SSH
// certificates waits (2.5.8 SC-12).
const ReasonNoCertificateRunner = "this run's scope logs in with SSH certificates, and no eligible agent both declares the " +
	"ssh-certificates feature and holds a certificate grant for the scope (for the run's login, where it names one): " +
	"grant one on its row in Runners, or upgrade the agent"

// ReasonSetupRunNeedsCronomiconInventory is why a setup run waits when the
// agents that could take it each resolve hosts from their own inventory
// (2.5.8 SC5g).
const ReasonSetupRunNeedsCronomiconInventory = "this is a setup run, which reaches the hosts through the inventory " +
	"Cronomicon builds from the scope's host records, and every eligible agent uses its own inventory (-inventory local): " +
	"start an agent that takes Cronomicon's inventory, or set the hosts up with the published playbook"

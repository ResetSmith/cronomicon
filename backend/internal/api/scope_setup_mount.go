package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/auditlog"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/calendar"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/hostkeys"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/runner"
	"github.com/ResetSmith/cronomicon/internal/runref"
	"github.com/ResetSmith/cronomicon/internal/scheduler"
	"github.com/ResetSmith/cronomicon/internal/settings"
	"github.com/ResetSmith/cronomicon/internal/sshsetup"
)

// A scope's setup runs (2.5.8 SC-19 to SC-21): Prepare hosts, Prepare new
// hosts, Retire the static key, the break-glass key, publishing a next CA.
// Each is a run of the scope with no job behind it, through the gate and the
// claim like any run, with its log in History.
//
//	POST /api/v1/scopes/{scopeId}/setup-runs
func (s *Server) mountScopeSetup(mux *http.ServeMux) {
	mux.Handle("POST /api/v1/scopes/{scopeId}/setup-runs",
		s.requirePerm("configureApp", permConfigureApp)(s.requireScopeAgency("scopeId", http.HandlerFunc(s.handleStartSetupRun))))
	// 2.5.9 FOa: a setup run has no job, so the job's Stop never reached it;
	// it is stopped from its scope, by whoever may start one there.
	mux.Handle("POST /api/v1/scopes/{scopeId}/setup-runs/{traceId}/stop",
		s.requirePerm("configureApp", permConfigureApp)(s.requireScopeAgency("scopeId", http.HandlerFunc(s.handleStopSetupRun))))
}

// handleStopSetupRun stops a scope's waiting or running setup run as a
// person's Stop of a run does (stopRun: the guarded write, the kill queued for
// its runner, the run-end activity, the change-log row), recorded `killed`.
// A run a runner had taken leaves its hosts the note that their readings may
// be out of date, and its final upload is still read (the review of 2.5.8,
// item 11). A run that is not this scope's setup run is 404; one that has
// ended is 409 run_not_active.
func (s *Server) handleStopSetupRun(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, _ := auth.IdentityFrom(ctx)
	scopeID, traceID := r.PathValue("scopeId"), r.PathValue("traceId")
	var name, owner string
	if err := s.db.QueryRowContext(ctx, `SELECT name, owner_agency FROM scopes WHERE id = ?`, scopeID).Scan(&name, &owner); err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "scope not found")
		return
	}
	ok, run, err := settings.SetupRunOfScope(ctx, s.db, traceID, scopeID, name, owner)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if !ok {
		httpx.Fail(w, http.StatusNotFound, "not_found", "no setup run of this scope by that id")
		return
	}
	if run.Status != "queued" && run.Status != "running" {
		httpx.Fail(w, http.StatusConflict, "run_not_active", "the setup run has already ended ("+run.Status+")")
		return
	}
	stopped, err := s.stopRun(ctx, runStop{
		TraceID: traceID, StartedAt: run.StartedAt, RunnerName: run.RunnerName,
		JobName: scheduler.SetupJobName(run.Action), Scope: name, Agency: owner,
		Actor: id.Email, Disposition: "killed", Why: "a setup run stopped from its scope",
	})
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if !stopped {
		httpx.Fail(w, http.StatusConflict, "run_not_active", "the setup run ended as it was stopped")
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"traceId": traceID, "stopped": true, "wasRunning": run.Status == "running"})
}

type setupRunBody struct {
	Action string `json:"action"`
	// Login is the login the run connects as: before the switch (and for
	// Prepare new hosts) with SSHCredential, a key; after it, a login name a
	// runner's grant covers, with a certificate (question 254).
	Login         string `json:"login"`
	SSHCredential string `json:"sshCredential"`
	// Logins are the login users whose files the run edits (the break-glass
	// key, Retire); Login alone when empty.
	Logins []string `json:"logins"`
	// BecomeSecret is how the run becomes root: none (the login is root or
	// has passwordless sudo) or a secret of the agency (question 258).
	BecomeSecret    string `json:"becomeSecret"`
	PrincipalsFiles bool   `json:"principalsFiles"`
	// RetireKeys are the stored keys Retire removes, by label (question 255).
	RetireKeys []string `json:"retireKeys"`
	// FreezeOverride (2.5.9 FO-3, FO-4): start the run through the freeze in
	// force, with a reason (configureApp and Manage freezes from one grant).
	FreezeOverride *freezeOverrideIn `json:"freezeOverride"`
}

// setupActionWords are the setup actions as the screens say them, for the
// override's record and alert.
var setupActionWords = map[string]string{
	sshsetup.ActionPrepare: "Prepare hosts", sshsetup.ActionPrepareNew: "Prepare new hosts", sshsetup.ActionRetire: "Retire the static key",
	sshsetup.ActionBreakGlass: "the break-glass key", sshsetup.ActionPublishNext: "Publish the next CA",
}

func (s *Server) handleStartSetupRun(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, _ := auth.IdentityFrom(ctx)
	var in setupRunBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid request body")
		return
	}
	if !slices.Contains(sshsetup.Actions, in.Action) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "action is one of "+strings.Join(sshsetup.Actions, ", "))
		return
	}
	overrideReason := ""
	if in.FreezeOverride != nil {
		var msg string
		if overrideReason, msg = freezeOverrideReason(in.FreezeOverride); msg != "" {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", msg)
			return
		}
	}
	scopeID := r.PathValue("scopeId")
	var name, owner, sshAuth string
	if err := s.db.QueryRowContext(ctx, `SELECT name, owner_agency, ssh_auth FROM scopes WHERE id = ?`, scopeID).Scan(&name, &owner, &sshAuth); err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "scope not found")
		return
	}
	if owner == agencyid.Global || owner == "" {
		failCentralRunsNothing(w, "setup run")
		return
	}
	cert := sshAuth == settings.SSHAuthCertificate

	// Where the scope stands decides how the run connects (question 254).
	switch in.Action {
	case sshsetup.ActionPrepareNew, sshsetup.ActionRetire:
		if !cert {
			httpx.Fail(w, http.StatusConflict, "scope_not_certificate", "this action is for a scope that logs in with certificates")
			return
		}
	}
	keyed := !cert || in.Action == sshsetup.ActionPrepareNew
	// A run that logs in with a certificate is refused while certificates are
	// off ("Answers" row 32), rather than accepted to wait for them: a waiting
	// setup run never expires, and would start unannounced when they came back
	// on. Prepare new hosts and a key scope's runs log in with a key.
	if !keyed {
		on, err := settings.SSHCertificatesEnabled(ctx, s.db)
		if err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		if !on {
			httpx.Fail(w, http.StatusConflict, "ssh_certificates_off",
				"SSH certificates are turned off for this installation (Settings → General), so a setup run that logs in with a certificate cannot be started: "+
					"a global administrator turns them on again. Prepare new hosts, which logs in with a key, is not stopped")
			return
		}
	}
	if in.Login == "" || settings.ValidLoginName(in.Login) != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "login: a plain login name")
		return
	}
	for _, l := range in.Logins {
		if settings.ValidLoginName(l) != nil {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "logins: plain login names")
			return
		}
	}
	if keyed && in.SSHCredential == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed",
			"sshCredential: a key the run connects with (the scope's hosts do not trust a certificate for this run)")
		return
	}
	if !keyed && in.SSHCredential != "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed",
			"sshCredential: none: the scope logs in with certificates, and the run connects as a login a runner's grant covers")
		return
	}

	// The agency's CA: every setup run writes its lines. With none active (an
	// emergency retirement of the only one), a run over keys that removes
	// lines (Prepare hosts, the break-glass key) may still go, so a wiped
	// CA's line and the revocations reach the hosts (the review of SC5,
	// finding 8); nothing that needs a CA does.
	var activeFP, activeAlg string
	if err := s.db.QueryRowContext(ctx, `SELECT c.fingerprint, c.algorithm FROM agency_ssh_issuers i JOIN agency_ssh_cas c ON c.id = i.ca_id
		WHERE i.agency_id = ? AND i.slot = 'active'`, owner).Scan(&activeFP, &activeAlg); err != nil {
		var cas int
		_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agency_ssh_cas WHERE agency_id = ?`, owner).Scan(&cas)
		if !(keyed && cas > 0 && (in.Action == sshsetup.ActionPrepare || in.Action == sshsetup.ActionBreakGlass)) {
			httpx.Fail(w, http.StatusConflict, "no_ssh_issuer", "the scope's agency has no SSH certificate issuer: make one in Settings → SSH certificates")
			return
		}
	}
	if in.Action == sshsetup.ActionPublishNext {
		var n int
		_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agency_ssh_issuers WHERE agency_id = ? AND slot = 'next'`, owner).Scan(&n)
		if n == 0 {
			httpx.Fail(w, http.StatusConflict, "no_next_issuer", "the agency has no next CA to publish")
			return
		}
	}

	// One setup run at a time per scope.
	var ownerName string
	_ = s.db.QueryRowContext(ctx, `SELECT name FROM agencies WHERE id = ?`, owner).Scan(&ownerName)
	if busy, err := settings.ScopeSetupRunBusy(ctx, s.db, name, owner); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	} else if busy {
		httpx.Fail(w, http.StatusConflict, "setup_run_busy", "the scope has a setup run waiting or running: one at a time")
		return
	}

	// The hosts: never one behind a bastion (SC-22); Prepare new hosts only
	// the hosts not ready; Retire not one another key scope reaches.
	hosts, err := execspec.ScopeHosts(ctx, s.db, owner, name)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if len(hosts) == 0 {
		httpx.Fail(w, http.StatusUnprocessableEntity, "scope_lists_no_hosts", "the scope lists no hosts")
		return
	}
	readiness, err := settings.ScopeReadiness(ctx, s.db, scopeID, activeFP, activeAlg)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	var limit []string
	var skipped []runner.SetupSkippedHost
	otherKeyScopes := map[string]string{}
	if in.Action == sshsetup.ActionRetire {
		if otherKeyScopes, err = s.patternsOfOtherKeyScopes(r, owner, scopeID); err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
	}
	bg, _, err := settings.ScopeBreakGlass(ctx, s.db, scopeID)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	for _, h := range readiness {
		switch {
		case h.State == settings.ReadyBehindBastion:
			skipped = append(skipped, runner.SetupSkippedHost{Host: h.Host, Reason: "reached through a bastion, which a setup run does not use"})
			continue
		case in.Action == sshsetup.ActionPrepareNew && h.State == settings.ReadyReady:
			continue
		case in.Action == sshsetup.ActionRetire:
			if h.State != settings.ReadyReady {
				httpx.JSON(w, http.StatusConflict, map[string]any{"code": "hosts_not_ready",
					"message": "Retire needs every host ready for the agency's CA: " + h.Host + " is " + h.State})
				return
			}
			if bg == nil || h.BreakGlass != "present" {
				httpx.JSON(w, http.StatusConflict, map[string]any{"code": "break_glass_not_present",
					"message": "Retire needs the scope's break-glass key present on every host (SC-21): " + h.Host + " has no reading of it; run Prepare hosts"})
				return
			}
			t, terr := execspec.HostByName(ctx, s.db, owner, name, h.Host)
			if terr != nil {
				// Fail closed: a host whose record cannot be read is not
				// known to be one no key scope reaches.
				httpx.Fail500(w, s.log, "db_error", terr)
				return
			}
			if t == nil {
				t = &execspec.Target{Name: h.Host} // no record: reached by its name
			}
			if other, ok := otherKeyScopes[hostkeys.Pattern(hostkeys.Target(*t))]; ok {
				skipped = append(skipped, runner.SetupSkippedHost{Host: h.Host, Reason: "still used by another scope: " + other})
				continue
			}
		}
		limit = append(limit, h.Host)
	}
	if len(limit) == 0 {
		httpx.JSON(w, http.StatusConflict, map[string]any{"code": "no_host_to_set_up", "message": "no host of the scope is left for this action", "skipped": skipped})
		return
	}

	// The keys Retire removes: stored keys of the agency, never the
	// break-glass key.
	var retire []runner.SetupRetiredKey
	runAgencies := []string{ownerName}
	if in.Action == sshsetup.ActionRetire {
		if len(in.RetireKeys) == 0 {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "retireKeys: the keys to remove")
			return
		}
		for _, label := range in.RetireKeys {
			credID, found, lerr := runref.LookupEntityID(ctx, s.db, runref.KindKey, label, name, runAgencies)
			if lerr != nil || !found {
				httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "no SSH key "+label+" is usable by the scope's agency")
				return
			}
			var pubLine string
			if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(public_key, '') FROM ssh_credentials WHERE id = ?`, credID).Scan(&pubLine); err != nil || pubLine == "" {
				httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "the SSH key "+label+" has no public key recorded")
				return
			}
			pub, _, _, _, perr := ssh.ParseAuthorizedKey([]byte(pubLine))
			if perr != nil {
				httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "the SSH key "+label+"'s public key cannot be read")
				return
			}
			fp := ssh.FingerprintSHA256(pub)
			if bg != nil && fp == bg.Fingerprint {
				httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "Retire never removes the break-glass key")
				return
			}
			// The run revokes a key it took off every host (RK-14) as the
			// person who started it: only one POST …/revoke would let them
			// revoke (the review of 2.5.8, item 5). Another's key is still
			// taken off the scope's own hosts, and kept.
			notRevoked := ""
			if can, cerr := s.canAssignKey(ctx, id, credID); cerr != nil {
				httpx.Fail500(w, s.log, "db_error", cerr)
				return
			} else if !can {
				notRevoked = "shared with an agency, or held by one, whose keys the person who started the run does not administer"
			}
			retire = append(retire, runner.SetupRetiredKey{Line: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))), Fingerprint: fp,
				CredentialID: credID, CredentialLabel: label, NotRevoked: notRevoked})
		}
	}

	// The key the run connects with, as a person's Run picks one (CA-Q1,
	// LR-73), and assigned to a runner when it is restricted (RK).
	if keyed {
		if !id.CanAnywhere(auth.PermManageEnvVars) {
			httpx.Fail(w, http.StatusForbidden, "forbidden", "selecting an SSH key for a run requires the Manage Env Vars permission")
			return
		}
		credID, found, lerr := runref.LookupEntityID(ctx, s.db, runref.KindKey, in.SSHCredential, name, runAgencies)
		if lerr != nil && !errors.Is(lerr, runref.ErrAmbiguousReference) {
			httpx.Fail500(w, s.log, "db_error", lerr)
			return
		}
		if lerr != nil || !found {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "no SSH key "+in.SSHCredential+" is usable by the scope's agency")
			return
		}
		if !s.requireEntityAgency(w, r, id, auth.PermManageEnvVars, "ssh_credential_agencies", "credential_id", credID, "SSH key") {
			return
		}
		var restricted, assigned int
		_ = s.db.QueryRowContext(ctx, `SELECT runner_restricted, EXISTS (SELECT 1 FROM runner_keys WHERE credential_id = ?) FROM ssh_credentials WHERE id = ?`,
			credID, credID).Scan(&restricted, &assigned)
		if restricted == 1 && assigned == 0 {
			httpx.Fail(w, http.StatusUnprocessableEntity, "key_not_assigned", "the key "+in.SSHCredential+" is restricted to runners and assigned to none")
			return
		}
	} else {
		var granted int
		_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM runner_cert_grants WHERE agency_id = ? AND (scope_id = ? OR scope_id = '') AND principal = ?`,
			owner, scopeID, in.Login).Scan(&granted)
		if granted == 0 {
			httpx.Fail(w, http.StatusUnprocessableEntity, "login_not_granted", "no runner holds a certificate grant for "+in.Login+" on this scope")
			return
		}
	}

	// How the run becomes root (question 258): a secret of the agency, with
	// injection on (RK-22), or none.
	if in.BecomeSecret != "" {
		if !s.cfg.SecretsInjectionEnabled {
			httpx.Fail(w, http.StatusConflict, "secret_injection_off", "a become password is a secret, and secret injection is off for this installation")
			return
		}
		if !id.CanAnywhere(auth.PermManageEnvVars) {
			httpx.Fail(w, http.StatusForbidden, "forbidden", "naming a secret for a run requires the Manage Env Vars permission")
			return
		}
		secretID, found, lerr := runref.LookupEntityID(ctx, s.db, runref.KindSecret, in.BecomeSecret, name, runAgencies)
		if lerr != nil || !found {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "no secret "+in.BecomeSecret+" is usable by the scope's agency")
			return
		}
		// The person's authority over the secret's own agency, as for the key.
		if !s.requireEntityAgency(w, r, id, auth.PermManageEnvVars, "secret_agencies", "secret_id", secretID, "secret") {
			return
		}
	}

	// An Ansible-capable agent that may serve the scope (question 256).
	var capable int
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM runners rn
		 WHERE rn.kind <> 'server' AND rn.owner_agency = ?
		   AND COALESCE(rn.inventory, '') <> 'local' -- its own inventory: the manifest refuses a setup run's login there
		   AND EXISTS (SELECT 1 FROM json_each(CASE WHEN json_valid(rn.capabilities) THEN rn.capabilities ELSE '[]' END) WHERE value = 'ansible')
		   AND (NOT EXISTS (SELECT 1 FROM scope_runners sr WHERE sr.scope_id = ?)
		        OR EXISTS (SELECT 1 FROM scope_runners sr WHERE sr.scope_id = ? AND sr.runner_id = rn.id))`, owner, scopeID, scopeID).Scan(&capable); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if capable == 0 {
		httpx.Fail(w, http.StatusUnprocessableEntity, "no_ansible_runner",
			"no agent of the agency that runs Ansible may serve this scope: use the published playbook with your own configuration management")
		return
	}

	// The hosts are always written: the run is of the hosts judged here,
	// never of hosts a sync adds while it waits (the review of SC5, finding 6).
	override := map[string]any{"hosts": limit,
		"setup": runner.SetupEnvelope{ScopeID: scopeID, Logins: in.Logins, PrincipalsFiles: in.PrincipalsFiles, RetireKeys: retire, Skipped: skipped}}
	ov, _ := json.Marshal(override)
	sshCred := ""
	if keyed {
		sshCred = in.SSHCredential
	}
	agenciesJSON := execspec.MarshalAgencies(runAgencies)

	// One runner that could take the run, by the claim's own rule over the run
	// about to be written (the review of 2.5.8, item 6): the checks above ask
	// each condition of ANY runner (Ansible, a grant for the login, a key
	// assigned to some runner), so one runner may hold the grant and another
	// the feature, and the run would wait for good, holding the scope's one
	// setup slot. Offline is an ordinary wait: every registered runner counts.
	if could, err := execspec.RegisteredRunnerCouldClaim(ctx, s.db, execspec.ProspectiveRun{
		Scope: name, AgenciesJSON: agenciesJSON, OwnerAgency: owner, RunType: "ansible",
		RequiresJSON: scheduler.SetupRequires(in.BecomeSecret), SetupAction: in.Action,
		SSHCredential: sshCred, SSHUser: in.Login, BecomeSecret: in.BecomeSecret, OverrideJSON: string(ov),
		JobName: scheduler.SetupJobName(in.Action), JobSource: "cronomicon",
	}); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	} else if !could {
		httpx.Fail(w, http.StatusUnprocessableEntity, "no_runner_for_setup_run", noRunnerForSetupRunMessage(keyed, in))
		return
	}

	// FO-2 for a setup run: configureApp and Manage freezes from one grant,
	// on the scope's agency (every agency for the installation freeze); read
	// before the gate so the 403 names the freeze the caller lacks.
	overrideSt := overrideStart{perm: auth.PermConfigureApp, agency: owner, setup: true}
	overriding := false
	var judged []calendar.FreezeInForce
	if overrideReason != "" {
		if fs := s.freezesFor(ctx, owner); len(fs) > 0 {
			views, all := freezeViews(id, fs, overrideSt, true)
			if !all {
				failOverrideNotAllowed(w, views)
				return
			}
			overriding, judged = true, fs
		}
	}
	// The gate, with the scope's agency (a freeze stops it).
	var overrode []calendar.FreezeInForce
	if g := scheduler.Evaluate(ctx, s.db, s.log, scheduler.GateRequest{
		Origin: scheduler.OriginSetup, Source: "cronomicon", OwnerKind: "job", Name: scheduler.SetupJobName(in.Action), Agency: owner,
		OverrideFreeze: overriding,
	}, s.appLocation()); !g.Allowed {
		// The job route's codes (2.5.9's question 265): one code per refusal
		// for every screen and client. The setup origin's pause finds nothing
		// to pause, its policy skips the disabled check, and Central was
		// refused above, so no gate reaches run_refused today: it is the
		// default for a gate added later, deliberately untested (SC7f's
		// review).
		switch g.Gate {
		case "calendar":
			// FO-4: the freezes in force, and whether this caller may start
			// the setup run through them.
			views, all := freezeViews(id, g.Freezes, overrideSt, true)
			failFrozen(w, g.Reason, views, all, "")
		case "cap":
			httpx.Fail(w, http.StatusConflict, "concurrency_cap", capMessage(g.CapAgency))
		default:
			httpx.Fail(w, http.StatusConflict, "run_refused", g.Reason)
		}
		return
	} else if overriding {
		// As the job route (the review of FO1, finding 1).
		overrode = g.Overrode
		if g.FreezesUnread {
			overrode = judged
		}
		if !scheduler.FreezesCovered(judged, overrode) {
			views, all := freezeViews(id, overrode, overrideSt, true)
			failFrozen(w, "a freeze came into force as the setup run was started: start it again", views, all, "")
			return
		}
	}
	var freezeOverride scheduler.FreezeOverride
	if len(overrode) > 0 {
		freezeOverride = newFreezeOverride(ctx, id, overrideReason, owner, overrode)
	}

	traceID, err := scheduler.EnqueueRowWithID(ctx, s.db, scheduler.RunRow{
		EnqueueParams: scheduler.EnqueueParams{
			JobName: scheduler.SetupJobName(in.Action), JobSource: "cronomicon", RunType: "ansible", Scope: name,
			TriggeredBy: id.Email, TriggerKind: "manual", OverrideJSON: string(ov),
			SSHUser: in.Login, SSHCredential: sshCred, AgenciesJSON: agenciesJSON,
			FreezeOverride: overrideJSONOrEmpty(overrode, freezeOverride),
		},
		NoDefinition: true, SetupAction: in.Action, BecomeSecret: in.BecomeSecret,
	})
	if err != nil {
		httpx.Fail500(w, s.log, "enqueue_failed", err)
		return
	}
	// Certificates turned off between the check above and this enqueue: the
	// cancellation that turning them off runs may have looked before this run
	// was written, so the run stops itself (the review of SC7f, finding 1).
	// The setting is written before the cancellation reads, so one side
	// always sees the other.
	if !keyed {
		if on, err := settings.SSHCertificatesEnabled(ctx, s.db); err != nil || !on {
			if _, serr := s.stopRun(context.WithoutCancel(ctx), runStop{
				TraceID: traceID, JobName: scheduler.SetupJobName(in.Action), Scope: name, Agency: owner,
				Actor: id.Email, Disposition: "killed", Why: "SSH certificates were turned off as it was started", OnlyQueued: true,
			}); serr != nil {
				s.log.Error("setup run: stop one started as certificates were turned off", "trace_id", traceID, "error", serr)
			}
			if err != nil {
				httpx.Fail500(w, s.log, "db_error", err)
				return
			}
			httpx.Fail(w, http.StatusConflict, "ssh_certificates_off",
				"SSH certificates were turned off as this setup run was started, so it was not left waiting for them: start it again once they are on")
			return
		}
	}
	_ = auditlog.WriteChangeLog(ctx, s.db, owner, id.Email, "Scopes", "setup-run", name, "action="+in.Action+" trace="+traceID)
	// The override's record is on the run row since the insert; its
	// change-log row, activity and alert wait for the run to stand (after the
	// certificates-off self-stop above, FO0).
	if len(overrode) > 0 {
		s.announceFreezeOverride(ctx, scheduler.FreezeOverrideNotice{
			TraceID: traceID, Agency: owner, JobName: scheduler.SetupJobName(in.Action), Scope: name,
			What: "the setup run " + setupActionWords[in.Action], Override: freezeOverride,
		})
	}
	httpx.JSON(w, http.StatusAccepted, map[string]any{"traceId": traceID, "hosts": limit, "skipped": skipped})
}

// noRunnerForSetupRunMessage says what one runner must have for the run, so
// the person can tell which is missing (the review of 2.5.8, item 6).
func noRunnerForSetupRunMessage(keyed bool, in setupRunBody) string {
	need := []string{"runs Ansible", "serves this scope (its agency, and the scope's runners when it names any)"}
	if keyed {
		need = append(need, "may be handed the key "+in.SSHCredential+" (assigned to it when the key is restricted to runners; one that accepts secrets, and keeps them in memory where the agency or the installation asks)")
	} else {
		need = append(need, "declares SSH certificates (an agent of 2.5.8 or later)", "holds a certificate grant for "+in.Login+" on this scope")
	}
	if in.BecomeSecret != "" {
		need = append(need, "can be handed the become password "+in.BecomeSecret)
	}
	return "no runner of the agency could take this setup run: one runner must do all of this at once: " + strings.Join(need, "; ") +
		". Nothing was started"
}

// patternsOfOtherKeyScopes is, for every host another scope of the agency
// still set to keys reaches, its host-key pattern (the address the ledger
// uses, never the inventory name) and that scope's name (SC-20).
func (s *Server) patternsOfOtherKeyScopes(r *http.Request, owner, scopeID string) (map[string]string, error) {
	ctx := r.Context()
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM scopes WHERE owner_agency = ? AND ssh_auth = 'key' AND id <> ?`, owner, scopeID)
	if err != nil {
		return nil, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return nil, err
		}
		names = append(names, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, n := range names {
		hosts, err := execspec.ScopeHosts(ctx, s.db, owner, n)
		if err != nil {
			return nil, err
		}
		for _, h := range hosts {
			t, err := execspec.HostByName(ctx, s.db, owner, n, h)
			if err != nil {
				// Fail closed (the review of SC5e, finding 8): a host of
				// another scope whose record cannot be read might be one
				// Retire would take the key from.
				return nil, err
			}
			if t == nil {
				t = &execspec.Target{Name: h} // no record: reached by its name, as the retiring side reads it
			}
			out[hostkeys.Pattern(hostkeys.Target(*t))] = n
		}
	}
	return out, nil
}

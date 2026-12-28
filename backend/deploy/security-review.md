# Security review

As of 2.6.2. Each control, how it's enforced, and how it's verified. "Automated" = a Go test
that fails `make test` if the control regresses. "Operator" = a check you run
against your live deployment from outside the trust boundary; the probes are in
the administrator manual, section 8.4 ("Health, persistence & verification").

| # | Control | Enforced by | Verification |
|---|---|---|---|
| D.1.1 | **Trusted-proxy enforcement** — Remote-* honored only from an allowlisted peer; spoofed headers from elsewhere are stripped ⇒ unauthenticated | `auth.StripUntrustedHeaders` (global middleware) + `CRONOMICON_TRUSTED_PROXIES`; default-deny boot if unset | **Automated:** `TestSpoofedHeaderRejectedAtServer`, `auth.TestTrustedProxyStripsSpoofedHeaders`. **Operator:** manual §8.4 check 2 — send spoofed `Remote-User`/`Remote-Groups` headers straight to the app port; expect 401/403, never 200. |
| D.1.2 | **CSRF** double-submit on state-changing operator routes; runner bearer routes excluded | `auth.RequireCSRF` on POST/PUT/PATCH/DELETE; runner routes use `RequireRunner` (no CSRF) | **Automated:** `auth.TestRequireCSRF`, `auth.TestRequireRunner`. |
| D.1.3 | **Cookies** — CSRF cookie attrs; `CRONOMICON_COOKIE_SECURE=true` behind TLS; (OIDC mode) session cookie HttpOnly/Secure/SameSite | `auth.issueCSRF`, `session.go` codec; `CRONOMICON_COOKIE_SECURE` | **Automated:** session round-trip tests. **Operator:** inspect `Set-Cookie` on a live response. |
| D.1.4 | **Secrets at rest** — stored-secret values, SSH keys, every sealed setting (`secrets.EncryptedSettingsColumns`) and, since 2.5.8, the private keys of Cronomicon-managed SSH CAs (`agency_ssh_cas`) envelope-encrypted (AES-256-GCM) under a KEK; KEK mounted, backed up separately from the DB. **2.5.1:** each value is bound to its row (SG-a below) | `secrets` envelope scheme; `CRONOMICON_KEK_FILE` | **Automated:** `secrets` round-trip + `TestEncryptDecryptStringRoundTrip`, `TestProductionSealsAreBound`. **Operator:** confirm KEK not in image/repo/S3 backup bucket. |
| D.1.5 | **Dev bypass off** — `/api/v1/auth/dev-login` not mounted unless `CRONOMICON_DEV_AUTH` | route mounted conditionally in `auth_mount.go` | **Automated:** `TestDevLoginMountedOnlyWhenEnabled`. **Operator:** `curl -s -o /dev/null -w '%{http_code}' https://<public-host>/api/v1/auth/dev-login` returns 404. |
| D.1.6 | **Surface check** — only `/healthz`, `/readyz`, `/version`, `/metrics`, `/auth/providers` (+ OIDC `/login`,`/callback` in oidc mode; token-gated `/webhooks/gitlab/{repoId}` (from 2.4.0), checked against its own repository's secret; signature-gated `/webhooks/github/{repoId}` (from 2.6.1), its body checked against the same secret, HO-e below; the id-less `/webhooks/gitlab`, which addressed the built-in agency's repository, answers 401 as an unknown repository from 2.5.3) are unauthenticated | per-route middleware in the mount files | **Automated:** `TestUnauthenticatedSurface`. |
| D.1.7 | **`/metrics` not public** | your reverse proxy does not route `/metrics`; scrape it on the internal network only | **Operator:** manual §8.4 check 3 — `/metrics` through the public hostname returns 404. |
| D.1.8 | **Bootstrap admin removed** — `CRONOMICON_BOOTSTRAP_ADMIN_GROUP` unset after seeding access grants | env; loud warning logged while active | **Operator:** confirm the var is unset and the warning no longer logs (the lockout recovery, `cronomicon grant-admin` or a temporary re-enable, is in the administrator manual, §8.7). |

## Running the automated security suite

```sh
cd backend
go test ./internal/api/ ./internal/auth/ ./internal/secrets/ -run \
  'Spoofed|Surface|DevLogin|CSRF|Runner|Trusted|EncryptDecrypt|Session|CA1|CA2|CA3|DS3a|Q283|Download|HO' -v
go test ./internal/gitlab/ -run 'HO2|HO3|HO6' -v
```

## Residual risks / notes

- **Trusted-proxy IP must be exact.** Give your reverse proxy a stable address
  and trust only that address (a `/32`). If the proxy IP changes, update
  `CRONOMICON_TRUSTED_PROXIES` — a too-wide CIDR weakens D.1.1. The administrator
  manual, §8.5, covers finding the address the app actually sees.
- **Header stripping happens in-app too.** Configure your proxy to strip client
  `Remote-*` headers at the edge (defense in depth); the app independently strips
  them from any untrusted peer — both layers must hold.
- **KEK loss = unrecoverable stored secrets.** Back it up separately from the S3
  DB backup; a single bucket compromise must not yield both.
- **Token-in-URL install endpoint** (`GET /install/{token}`). Serves `runner-install.sh` with the server URL + token
  baked in for a one-click `curl … | sudo bash`. A DUMB endpoint: it does not
  read the DB, so it is not a token-validity oracle — a used/expired token still
  gets a script, which then fails cleanly at registration (the sole enforcement
  point: single-use, atomic, audited). Only the token SYNTAX is checked
  (`crn_reg_` + 64 hex), which also makes shell-meta injection into the baked
  assignment impossible; the reconstructed server URL is constrained to
  URL-safe chars for the same reason. The one exposure is that tokens
  appear in request **URLs → access logs**: treat reverse-proxy logs
  accordingly (the token is single-use + 24h-expiry, so a logged token's window
  is already bounded, and its exposure is equivalent to the token leaking —
  which the single-use design already contains). Response is `Cache-Control:
  no-store`. Same unauthenticated-at-root posture as `/agents/*` and
  `/runner-install.sh` below. **Proxy note:** behind a browser-SSO forward-auth
  (for example Authelia behind Traefik), this path — like the runner bearer-authed API
  (`/api/v1/runners/register|{id}/poll|{id}/redeclare|{id}/hostkeys`,
  `/api/v1/runs/{id}/manifest|log`), `/agents/*`, and `/runner-install.sh` —
  must be on the proxy's auth-bypass allowlist, or a runner (no SSO session)
  gets a 302-to-login HTML page instead of the script. The app still enforces
  the runner bearer on the `/api` paths, so the bypass skips only the SSO.
  The path list is in the administrator manual, section 8.3.
- **Host-key trust is an operator's approval, never automatic — for every
  runner, the server included.** A runner connects only to a host whose key an
  operator has approved for it, and refuses an unknown or changed key (no
  fall-open). Nothing is trusted on first connect.

  Until 2.3.0 that held for agents only. The server kept a key on each host
  and bastion record and captured it the first time it connected, in a run or
  in **Test connection**. Those columns are gone (migration `1270`). The
  **local runner** — the server running shell jobs itself — verifies every host
  against the keys in force for it in `host_key_ledger` (approved and not
  superseded). The ledger is its whole trust store: there is no `known_hosts`
  file on the server, and an approval for the local runner is in force the
  moment it is written. A host with no approved key is not connected to
  (`host_key_unverified`), whether or not the run injects secrets; a different
  key is refused as a mismatch; an unreadable ledger refuses; and the client
  asks a host only for the key algorithms approved for it, so a host cannot be
  made to present a key of another type. **Test connection** on a host with no
  approved key reports `unverified` and writes nothing. Enforced by
  `sshexec/hostkey.go` (`verifyHostKey`, `hostTrust`);
  **Automated:** `sshexec.TestARunConnectsOnlyToAHostWithAnApprovedKey`,
  `TestSSHExecutorDoesNotConnectToAnUnapprovedHost`,
  `TestProbeHost_UnknownKeyIsReportedNotCaptured`. (From 2.3.0 to 2.5.9 the
  local runner also connected through a bastion record, verified the same way
  under the address the record was dialled at. Bastions are removed in 2.6.0:
  the local runner dials every host directly. See *The local runner's
  host-key guard* below.)

  The keys the server had captured before 2.3.0 are parked by migration `1270`
  and carried into the local runner's ledger at the first start
  (`runner.CarryServerHostKeys`), so a host it was connecting to goes on
  working. A carried key is recorded as what it is — source `carried`, actor
  the upgrade — not as a reviewed approval, and it never replaces a key an
  operator has approved since. Where two records for one address held
  different keys, one is in force and a `host_key_conflict` notice names the
  other. **Residual:** a carried key was captured on a first connection nobody
  reviewed; the upgrade preserves that trust rather than re-examining it.
  Remove or replace it in the Host keys dialog if it was never verified.
  From 2.6.0 the pass does not carry a parked key of a bastion
  (`noteBastionRemoved`): nothing dials a bastion any more.

  The scan → review → approve flow lets an
  operator trust a key without hand-assembling `known_hosts`: the runner scans
  hosts (a typed list, or a whole scope expanded on the server) from its own
  vantage — an agent on its host, the local runner in the server process — and
  the presented keys become candidates; an operator may instead paste lines
  they already hold, or copy the keys another runner trusts. Every source ends
  on one review screen (the UI shows the full SHA256 of every key for
  out-of-band comparison, and classifies each as new, already trusted or
  CHANGED, noting where it matches the key the local runner trusts for that
  host); for an agent the
  next poll delivers a `trust-hosts` op and the agent appends it. The trust
  decision is ALWAYS a human approval — the server never auto-trusts a scanned
  key, and the scan carries no credential (it reads only the public host
  key). Approving a fingerprint without checking it out of band trusts whatever
  the host presented to the scan, and the docs
  say so plainly (review screen + security guide §5). Every registered agent
  understands the host-key ops (the server's protocol floor tracks
  the current protocol version, 14 since 2.2.0, so an older agent is refused at
  registration, at redeclare and on every poll);
  the upload endpoints are runner-key-authed + ownership-guarded. The scanned key
  never bypasses
  verification — it only becomes a candidate for a human to approve.
  Since 2.2.0 (SB band) the flow is also hardened in five ways. (1) **The server
  does not take a runner's or an operator's word for a key**: uploaded and
  pasted lines are parsed server-side, the fingerprint is computed from the key,
  and the line delivered to a runner is rendered by the server for one validated
  host — wildcard, negated and marker (`@cert-authority`/`@revoked`) lines are
  refused, as is any host the runner's verifier could not load, and a paste is
  accepted whole or not at all. (2) **A commit is bound to the review**: it names
  the reviewed rows by host, key type, fingerprint and shown status, and a key
  that would replace a trusted one must be acknowledged as changed or the whole
  commit is refused (409 `review_stale`). (3) **Trust is revocable**: approving a
  changed key supersedes the old approval and an `untrust-hosts` op deletes the
  old line from the runner's file; an operator can remove a key outright. Before
  protocol 14 the file only ever grew. (4) **The record is a ledger, not a
  change-log line**: `host_key_ledger` is append-only for decisions and keeps
  runner (id and name, no FK — it outlives the runner), scope, host, source,
  previous fingerprint, actor and batch; a row is never pruned while its key is
  in force, and rejected/removed/replaced rows age out on the `hostKeyLedger`
  retention knob (365 days by default). Each batch also writes one change-log
  row naming the runner, and the audit export carries one row per key.
  (5) **Delivery is confirmed, not assumed**: the agent reports what its
  `known_hosts` holds (per line: host patterns, hashed flag, marker, key type,
  fingerprint — never the file, never a hostname hash) at startup, after every
  change and on request; the report is believed over the ledger's own stamps,
  and lines the app did not approve are shown, separately, as such. (The local
  runner has no file: its ledger rows are what it verifies against, so there
  is nothing to deliver or to report.) Every
  per-runner host-key route, reads included, needs `configureApp` on the agency
  that **owns** the runner (`requireRunnerOwner`); a runner of the built-in
  agency, **Administration** (an installation made before 2.5.3 keeps its
  earlier name, Global or Central, until a global administrator renames it), is a global
  administrator's: an agent enrolled for it before 2.5.3, a legacy placement,
  the local runner while it is unassigned. From 2.5.3 the local runner belongs to one
  agency (below), and that agency's administrators scan with it and decide
  its keys (question 204). There is one narrow exception (LR-63,
  `requireRunnerOwnerOrHostKeyGuest`), for a runner whose serve list names an
  agency which does not own it: an administrator of that agency may queue a
  scan of their own agency's scopes on it, see what that scan found, and
  approve the **first** key for a host — never a key that replaces one, never
  a second key type for a host that already has one, never typed hosts, a
  paste, a removal or the ledger (403 `owner_required`). Since 2.4.0 only a
  legacy placement can be such a runner: the local runner's serve list is
  its owner alone (below), so the exception no longer reaches it.
  **Automated:** `TestG3_EveryRunnerRouteIsTheOwners`,
  `TestG3_TheHostKeyExceptionIsPerScope`,
  `TestG3_AHostKeyGuestAddsAKeyAndNeverReplacesOne`,
  `TestHostKeyGuest_ASecondKeyOfAnotherTypeIsNotAFirstKey`,
  `TestLocalRunner_ItsHostKeysAreAGlobalAdministratorsToDecide` (unassigned),
  `api.TestCA3TheLocalRunnersAgencyReviewsItsHostKeys`.
  Residual: a line present in an
  agent's file that Cronomicon did not approve is still trusted by that agent
  — it is made visible, not governed; a scan dials each host directly from
  the runner, so a host the runner cannot reach is not scanned and its key is
  operator-supplied (pasted, or copied from a runner that trusts it); and
  the local runner holds one key per address and key type: trust is by
  address, so a record whose address reaches another machine is verified
  against that machine's key (2.6.0, DS-m below).
  And (2.5.3, documented,
  not engineered) the server's ledger and its pins (`serverPin`,
  `trustedKeySQL`) were a global administrator's to write; now the local
  runner's agency's administrators write them, and a key they approve for no
  scope is shown to other agencies' reviewers as the key the server trusts.
  Using that to reach another agency needs an administrator acting in bad
  faith, which the separation model (cooperating departments) documents
  rather than engineers against. A change of the local runner's agency
  deletes its ledger, pending keys and scan requests (below), so one agency's
  approvals never stand for another's hosts.
- **Runner placement within an agency is operator-set on the scope, and fails
  closed** (SB band, 2.2.0). A scope may name the runners allowed to serve it
  (`scope_runners`); a bound scope's runs are claimable only by those runners,
  ANDed with the agency, capability and secret-injection rules — the binding
  narrows and never widens. It replaced the runner-tag pin, which was free text
  set by the job's author and enforced on the manual/token trigger only; a
  leftover `runner_tag:` in Git YAML is ignored with a warning, and no dispatch,
  gate or warning reads any tag (`runner/dispatch_reads_no_tags_test.go`). The
  binding is keyed on the runner **id**, never the name (a name is
  self-declared by the agent at registration), is never parsed from Git, and
  needs `configureApp` on the scope's own agency (`requireScopeAgency`) and a
  runner that already serves that agency (422 `runner_not_eligible`). Since
  2.3.0 it does **not** need authority over the runner (LR-62): a runner's
  placement is made once, by whoever owns it, and a binding only narrows which
  of the runners already serving the agency the scope uses. It
  has **no foreign key to `runners`**: deleting or reaping a bound runner leaves
  the scope bound and its runs waiting with a stated reason, rather than
  reopening the scope to its whole agency; only an operator unbinds, replaces,
  or restores the placement. An unreadable binding stops the producer rather
  than reading as unbound.
  A bound scope with runs waiting cannot be renamed or deleted (409
  `scope_bound_busy`), because a run carries its scope by name.

  Since 2.3.0 the binding is also the **only** control over where a scope's
  jobs run, and nothing goes round it. There is one claim statement
  (`runner.Claim`), used by an agent's poll and by the local runner alike, and
  the binding is a clause of it; before 2.3.0 the server's SSH pool claimed
  with a query of its own that knew nothing of agencies, bindings or
  requirements, and a job, a script, a global default or a run request could
  choose that executor. None of those is read any more (`spec.executor` is
  ignored with a warning, and the refusal `scope_requires_runner` is gone
  because nothing can ask for the server by name). The local runner is bound
  like any other runner. A run left queued for the SSH executor by a release
  before 2.3.0 is claimed by nothing and says so; it is cancelled and run
  again. **Automated:** `runner.TestClaimRuleMirrorsAgreeWithTheClaim`,
  `TestG3_BindingTakesTheScopeNotTheRunner`.

  Residual: an unbound scope's jobs are taken by **whichever** eligible
  runner of its agency asks first — for the shell jobs of a scope of the local
  runner's agency, the local runner or one of that agency's agents (from 2.5.3
  the local runner serves the one agency it belongs to, so every other
  agency's scope is taken by its own agents alone). The 2.3.0 upgrade pass
  that recorded where each scope's shell jobs had run, and raised
  `may_run_on_agent`, `may_run_on_server` and `mixed_scope` from it, is
  retired in 2.5.0: an installation upgrading from 2.2.x gets no such notice.
  Any administrator of a scope's agency may unbind it; and a
  binding governs a **scope**, not a host — a run on no scope, or on another
  scope, that reaches the same machine through its own host record is not
  confined by it.
- **A runner serves the agency that owns it, and the agent never says which**
  (2.3.0, migration `1250`). An agent's owner is the agency its registration
  token was minted for (`registration_tokens.agency_id`), written with its one
  serve row in the registration transaction; nothing in the register or
  redeclare body is read for it. Minting a token takes `configureApp` on that
  agency. **2.5.3:** no token is minted for Administration (422
  `central_runs_nothing`, CA-a below), and one minted for it before enrols
  nothing and is not consumed (401 `token_for_central`). A token whose
  agency has been deleted enrols nothing (`agency_gone`) rather than falling
  back to Administration. The environment bootstrap token
  (`CRONOMICON_RUNNER_BOOTSTRAP_TOKEN`) had no row and so named no agency: it
  enrolled agents as the built-in agency's. **Retired in 2.5.3:** it is
  refused (401 `bootstrap_token_retired`), enrols nothing, and while it is
  still set the server warns at start and files the
  `environment_settings_ignored` notice. Every writer of an
  owner or a serve list goes through one invariant
  (`settings.CheckRunnerPlacement`): after a write an agent's serve list is
  exactly its owner, or a non-empty subset of what it was — never wider, never
  empty. So there are no shared agents, and a claim (`runner.Claim`) takes
  only a run whose agency the runner serves; a run's agency is its scope's,
  and from 2.5.3 a job with no scope runs as its own agency's (CA-5; until
  then such a run was the built-in agency's). **Automated:**
  `runner.TestRegistrationSetsTheOwnerAndTheOneServeRow`,
  `TestRegistrationRefusesADeletedAgencyAndConsumesNothing`,
  `settings.TestNoWriterWidensOrEmptiesAnAgentsServeList`,
  `TestG3_MintingATokenTakesAuthorityOverItsAgency`, `TestG3_NobodyWidensAServeList`,
  `runner.TestBootstrapTokenUnchanged` (the refusal), `runner.TestRegistrationToken`
  (`token_for_central`), `runref.TestCheckoutNeedsAgentForAnAgencysScopelessRun`.
  Since 2.4.0 the claim joins on the runner's **owner** as well as its serve
  row, so every runner takes its owner's runs only.
  Residual: a runner that served several agencies before 2.3.0 is a **legacy
  placement** — owned by the built-in agency, its serve list unchanged. Since
  2.4.0 it claims its owner's runs only, and since 2.5.3 its owner, Administration,
  runs nothing, so it takes no work; the other agencies on its list wait for
  agents of their own (`runner.TestALegacyPlacementClaimsOnlyItsOwnersRuns`); its list
  still opens the host-key exception above to those agencies' administrators.
  It can be narrowed and never widened, is a global administrator's to manage,
  and is listed by a `legacy_placement` notice until it is narrowed to one
  agency and handed to it, or replaced by agents each agency owns. An agent
  of Administration's left from before 2.5.3 (one enrolled with the bootstrap token,
  for instance) takes no work and is listed by the `central_holds_work`
  notice: it is deregistered and enrolled again with a token minted in its
  agency. Until 2.5.3 the bootstrap token was a standing, multi-use
  credential that enrolled an agent of the agency of every run with no scope;
  that residual is closed. After a database restore, an agent enrolled since
  the backup is enrolled again with a token minted in its agency
  (`backup-restore.md`).
- **The server runs jobs itself only when a global administrator says so, and
  never with a bound SSH key.** The **local runner** is the server executing
  shell jobs (`bash`, `perl`, `powershell`, `python`) over SSH from its own
  process. It is a row in the runner list, off on a new installation, and
  given an agency and turned on or off under **Settings → Local runner**
  (`PUT /local-runner`, `requireGlobal(configureApp)`, audited). Turned on, the
  server process holds SSH private keys in memory and opens outbound SSH to job
  targets, and logs a warning saying so each time it starts; that is
  a larger blast radius than a server that only hands work to agents.
  `CRONOMICON_LOCAL_RUNNER=forbid` keeps it off whatever the setting says, and
  any value other than `allow` or `forbid` refuses to start. From 2.4.0 to
  2.5.2 it served the built-in agency only (migration `1380`). **From 2.5.3**
  (CA-8 to CA-10) it belongs to one ordinary agency, chosen by a global
  administrator (`settings.SetLocalRunnerOwner`, `PUT /local-runner`
  `ownerAgency`), or to none, and serves exactly its owner: no other write
  can widen it (`settings.CheckRunnerPlacement`, 422
  `local_runner_serves_owner`; `SetRunnerOwner` refuses the local runner).
  With none it is off whatever the stored switch says
  (`settings.LocalRunnerEnabled`), and turning it on is 422
  `local_runner_unassigned`; a new installation's is born so, and the upgrade
  leaves an existing one so, with the `local_runner_unassigned` notice if it
  was on. A change of its agency is one transaction, refused while it runs a
  run (409 `local_runner_busy`) or while scopes are bound to it (409
  `local_runner_bound`, naming them: deleting the bindings would open those
  scopes to every runner of their agency); it deletes the host-key ledger,
  the pending keys and the scan requests, turns the switch off, and is
  recorded for the installation and for both agencies. The route judges a
  request whole before writing anything. The `local_runner_served` notice is
  retired. It
  claims through the same statement as an agent,
  under the same agency, binding, capability and requirement clauses, plus one
  of its own (`execspec.RunBindsKeySQL`): it **never takes a run that binds an
  SSH key**, declared on the job or script or added to the one run. A bound key
  is delivered as a file on the machine that runs the job, which only an agent
  does. Such a shell run waits for an agent, and is refused at enqueue when no
  registered agent serves its scope (`runref.KeyBindingsNeedAgent`: 422
  `key_binding_requires_runner` on a manual or token trigger, a `skipped` row
  for a scheduled fire, a failed workflow step). The identity a run connects
  as (`ssh_credential`) is not a key binding and does work on the local
  runner; it is loaded under the run's agencies (GC-21 below). **Automated:**
  `TestLocalRunner_TheRowExistsAndTheSwitchIsAGlobalAdministrators`,
  `TestLocalRunner_TheHostCanForbidIt`,
  `settings.TestCA3TheLocalRunnerIsGivenToOneAgencyOrNone`,
  `settings.TestAnUnassignedLocalRunnerServesItsOwnerOnly`,
  `api.TestCA3AChangeOfTheLocalRunnersAgencyIsJudgedWhole`,
  `sshexec.TestTheLocalRunnerTakesGlobalsRunsOnly`,
  `db.TestMigrate1380LocalRunnerGlobalOnly`,
  `runner.TestClaimRuleMirrorsAgreeWithTheClaim`, `runref.TestKeyBindingsNeedAgent`,
  `api.TestRunOfKeyBoundJobWithNoAgentIsRefused`. Residuals: the local runner
  resolves its agency's secret references on the server and loads that
  agency's SSH keys into its process, so giving it an agency and turning it
  on is a decision to trust the server host with that agency's targets (it
  reaches no other agency's); between a committed change of agency and the
  engine being told of it there is a window of one claim (the claim loop does
  not re-read the switch); and
  `forbid` is about running jobs — **Test connection** on an SSH target still
  dials from the server with the record's key.
- **Server manages a runner's operational settings — but never its secrets.**
  The operator can push
  `maxConcurrent`, the sandbox caps, the checkout policy (`allowCheckout` +
  `checkoutRepos` allowlist), and a subtract-only capability mask to a runner
  from the UI; they ride the poll channel and apply in-memory. This follows the
  server→runner authority direction resync already has: the
  server decides *which jobs* a runner receives, so naming *which repos*
  it may clone is not a materially larger grant — and the credential that makes
  checkout dangerous (the deploy token) remains **runner-local custody**
  (installed via the installer's file / stdin flags, below), never server-managed,
  so a compromised server still cannot exfiltrate it. (Since 2.5.7 the Ansible
  Vault password is no longer runner-local: a job names it and each run is
  handed it as a secret, under the delivery gates of *Keys by runner (2.5.7)*
  below.) A
  checkout run's manifest names the repository its run was pinned to at
  enqueue (`runs.checkout_repo`; since 2.4.0 the job's own agency's
  repository, and an agent serves only its own agency), and the agent refuses
  a URL its allowlist does not hold exactly as written
  (`agent.materializeCheckout`). The
  capability mask is subtract-only (it can only *narrow* a runner's claimed set,
  never widen it) and is enforced server-side at claim. Managed settings are
  excluded from the config digest, so they cannot be used to force a
  re-registration loop. An operator without `configureApp` on the agency that
  owns the runner cannot reach the PATCH
  endpoint (session → CSRF → perm gate → `requireRunnerOwner`, activity-audited). A defense-in-depth
  alternative, the agent intersecting the server allowlist with a runner-local
  one, is deferred; it can be added without a protocol change if a review
  insists.
- **Runner secrets are never accepted as installer flag VALUES.**
  `runner-install.sh` can place the checkout deploy
  token, but only via a file path (`--checkout-token-file`) or a hidden stdin
  prompt (`--checkout-token -`, echo off) — passing the secret as a
  flag value is explicitly refused, because it would leak via `ps(1)` and shell
  history. The installed files get `0640 root:<the install's group>` — `cronomicon-runner`, or
  `cronomicon-runner-<name>` for an agent installed with `--instance` — (same custody as
  `runner.env`); the bytes never transit the Cronomicon server. A stdin prompt requires a TTY, so a piped
  `curl … | sudo bash` install (script on stdin) is rejected with a pointer to
  the file flag rather than silently reading the wrong stream. The Vault
  password flags (`--vault-pass-file`, `--vault-pass`) were removed in 2.5.7 and
  are refused by name ("removed in 2.5.7"), echoing nothing after them.
- **Unauthenticated agent/installer serving is by design.** `GET /agents/{filename}` (allowlisted: the two linux
  `cronomicon-runner` binaries + `SHA256SUMS`, from `CRONOMICON_AGENT_DIR`) and
  `/runner-install.sh` are served without auth: neither artifact is a secret
  (both are buildable from source), the install flow runs before any credential
  exists on the host, and registration itself still requires a token — serving
  these grants no access. The handler serves only exact allowlisted names (no
  directory listing / traversal), and `runner-install.sh --download` verifies
  the binary against `SHA256SUMS` fetched over the same TLS channel (integrity
  against corruption; TLS provides the authenticity — the panel's one-liner
  itself is the curl-pipe trust decision, with a download-inspect-run variant
  offered for shops that reject it).
- **Resync cannot reconfigure a runner from the server side** (automatic
  drift detection: the agent polls with a canonical digest of its declared config and the
  server requests a re-declare on mismatch; the digest is a hash of what the
  agent already declares, never a channel for new config, and delivery is
  flap-guarded so a disagreeing agent cannot be driven into a re-register
  loop). The `re-register` poll control op carries no
  configuration: the agent re-reads its OWN local config and re-declares it via
  `POST /runners/{id}/redeclare`, authenticated with its existing `crn_run_*`
  key. A compromised server (or operator session) therefore cannot use resync
  to grant itself capabilities on a runner — the declared set is always derived
  from the runner host's local files. Redeclare is ownership-guarded (a runner
  key can only redeclare its own row, 404 otherwise, mirroring the poll guard)
  and never touches key material, the runner's owner or the agency it serves;
  registration tokens stay
  first-contact-only credentials (single-use per install: each
  minted token is consumed atomically by its first successful registration —
  two hosts cannot register from one token — and its row records which runner
  consumed it, an audit trail the shared token could not give; a leaked unused
  token is revocable and expires in 24h, and a leaked used token is worthless).
  The runner→server direction is the accepted
  tradeoff: a compromised `crn_run_*` key can re-declare its OWN row
  (widen advertised capabilities, rename, flip inventory mode) without operator
  action. It still cannot
  change its owner or the agency it serves (set by its registration token,
  never declared by the agent) or touch other rows, and claim
  eligibility stays bounded by that agency; the remedy for a compromised key
  is Deregister, which revokes it immediately.
- **Capability auto-detection broadens by default.** With `CRONOMICON_RUNNER_CAPABILITIES` unset, the agent claims the
  four shell run-types (`bash`, `perl`, `powershell`, `python`) whatever its
  own host holds, and probes its PATH at startup only for the toolchains it
  runs locally (`ansible-playbook` among them). A shell job is executed on
  the TARGET, over SSH, with the target's interpreter, so the agent's host
  never bounded those types: what bounds them is the hosts the agent can reach
  and the keys it holds. (Before 2.3.0 the agent probed its own PATH for the
  shell interpreters too, which made a missing local `pwsh` look like a
  narrowing control; it never was one, and an agent that relied on it now
  claims the type.) Installing a local toolchain such as ansible on a runner host still
  silently widens what that runner will execute after its next restart
  (surfaced in the registry via the drift resync, but not gated on approval).
  This is deliberate: the declared set is still derived exclusively from the
  runner host's local state (never from the server), and job routing remains
  bounded by agencies and scopes. The narrowing lever is the explicit override:
  set `-capabilities` / `CRONOMICON_RUNNER_CAPABILITIES` on an agent that must
  not take a run-type. The server-side subtract-only capability mask (above)
  is the operator-controlled narrowing lever that survives host changes.
- **Of the two durable log artifacts, `cronomicon.log` is NOT redacted and
  `audit.log` IS.** They are assessed together here because they share the
  property that makes either one a risk — **durability**: each is a persistent
  on-disk file beside the run logs, so its contents land in backups and host
  snapshots of the data volume, rather than expiring on whatever schedule
  journald/docker was configured with.

    - **The process log has no redactor.** `internal/logsink` is a plain tee, so
      whatever a caller puts in a log line is written verbatim. The most
      plausible leak is not a deliberate log of a secret but a credential inside
      an *error string* a library formatted from a URL, a DSN, or an auth header.
      A masking writer for this file over the process-wide dictionary (the one
      the audit stream uses) is a bounded piece of work and is deferred; until
      it lands the exposure stands as written.
    - **The audit stream is masked by the process-wide dictionary**
      (`internal/redactdict`, installed at boot by `redactdict.Install`): every
      stored secret, stored SSH credential, encrypted settings column and
      multi-line env_var the server can decrypt — regardless of scope — applied
      to each caller-supplied text column (`target`, `summary`, `details`,
      `reason`) on all three writers, BEFORE the row is stored, so the row, the
      streamed line and the CSV export carry the same text. The dictionary
      rebuilds after every write to those sources (`secrets.RedactionSourceChanged`,
      pinned by a source scan) with a 5-minute TTL backstop. It **fails open in
      exactly one shape**: whatever was last built — complete, partial, or the
      previous good build — is always applied; only a process in which no build
      has yet produced anything writes unmasked. A degraded build (a KEK version
      not configured, undecryptable rows) is itself audited, once per outage, as
      `system / Audit / redactor-unavailable`. **Residuals:** Vault-sourced
      values (dispatch-time only, never in a global set) and the dictionary's
      deliberate edges (values under 5 chars or equal to a common literal are
      never added).

  Mitigations that apply to both: each file is created `0640` in a `0750`
  directory — the same custody as the run logs beside them, so no new reader gains
  access — and each has an off switch that costs nothing else.
  `CRONOMICON_LOG_FILE_ENABLED=false` leaves stdout exactly as it was;
  `CRONOMICON_AUDIT_LOG_ENABLED=false` costs the shipper-friendly export, not the
  audit trail, because **the database is authoritative and the file is an export of
  it**. Deployments that treat the data volume as a lower-trust artifact than their
  log collector should set both to `false`.

  Growth is bounded, but only one of the two bounds is short. The process log
  cannot become an unbounded credential archive: it is capped at
  `(CRONOMICON_LOG_FILE_KEEP + 1) × CRONOMICON_LOG_FILE_MAX_MB`, 384 MiB at the defaults.
  The audit stream bounds each *record* rather than the tail — `details` is
  length-bounded on all three paths (`auditlog.TrimForAudit`, 4096 bytes), the
  activity `summary` alongside it, and the caller-controlled `User-Agent` is capped
  at 512 bytes (`httpx.UserAgent`), so one hostile value cannot decide how large a
  record is — while its **retention window
  is deliberately long** (`auditLogFiles`, 730 days). Anything that does leak into
  `details` therefore persists for two years by default.
- **Client-IP attribution cannot be poisoned by a forwarded header** — *a
  control that exists, recorded here so a reviewer does not have to rediscover
  it.* Auth events record two addresses: `remote_addr` (the
  immediate peer verbatim) and `client_ip`. The derivation of `client_ip`
  (`httpx.ClientIP`) walks `X-Forwarded-For` **right-to-left**, discarding hops
  that fall inside `CRONOMICON_TRUSTED_PROXIES` and stopping at the first address
  that is not ours — and the walk **only begins when the immediate peer is itself
  a trusted proxy**. Taking `XFF[0]`, which is the common implementation, would
  record an entirely attacker-chosen value into the audit trail, which is strictly
  worse than recording nothing: it invites an investigator to trust an address the
  attacker wrote. A malformed entry ends the walk rather than being skipped, so an
  attacker cannot hide a hop behind garbage and shift which entry is believed.
  `CRONOMICON_TRUSTED_PROXIES` therefore carries a second job beyond the
  `Remote-*` identity headers, and a too-wide CIDR weakens both.
  **Residual:** with **no** trusted proxies configured (or a peer outside the
  list), there is nothing to strip and the peer address is used **verbatim** — so
  a deployment fronted by an untrusted or unlisted proxy records the proxy on
  every auth event, and the real client address is not recovered from the
  forwarding header. That is the intended fail-safe (record what we can prove, not
  what we were told), but it means an unset `CRONOMICON_TRUSTED_PROXIES` yields an
  auth trail with no client attribution rather than a wrong one.
- **Git-sourced job/workflow names are entirely unvalidated.** Repository sync inserts the YAML's `metadata.name` **verbatim** —
  no regex, no allowlist, no length limit, not even a trim — so a definition
  named `../../etc/cron.d/x` is reachable by anyone with merge rights on any
  agency's synced repository (every agency has one since 2.4.0), and an empty name falls back to a value that resolves to `.`.
  Run-log folders are therefore named by an **opaque server-assigned code**
  (8 hex characters from the `entity_codes` registry, `_system` for runs owned
  by no definition) rather than by the entity itself, and both `runner.LogPath`
  and `runner.EnsureLogDir` reject any folder name that fails
  `entitycode.Valid` — the same posture as `runner.ValidTraceID`. That is a
  deliberate choice **not** to make log storage the enforcement point for a
  problem it does not own: a path built from the code cannot traverse,
  regardless of what the repo names things. **Residual:** the names themselves
  are still unchecked everywhere else — they flow into the DB, out through the
  API and into the UI as-is. Nothing above depends on that being fixed, but it
  deserves its own validation pass (a syntactic allowlist + length bound at the
  sync boundary, applied to both sources).
- **The validation image is a CI tool, not a server** (2.5.0).
  `ghcr.io/resetsmith/cronomicon-validate:<version>` (`backend/Dockerfile`,
  `--target validate`) is Debian 12 with a shell, `curl`, CA certificates and
  the `cronomicon` binary, so that `deploy/ci-validate-template.yml` can run
  `cronomicon validate` in a CI job's shell; the distroless server image has
  none. It is the same binary as the server's, but a CI job runs only
  `validate` over its checkout: no database, KEK or server credential is in
  the image. The template's optional merge-request comment needs a masked
  `GITLAB_MR_TOKEN` with the `api` scope; that token is the CI project's to
  hold and scope, not Cronomicon's.

## Output-marker secret leak guard

| # | Control | Enforced by | Verification |
|---|---|---|---|
| SU-1 | **Both kinds of runner fail closed on an `::cronomicon-output::` value that leaks an injected secret** — an `echo "::cronomicon-output name=X::$CRONOMICON_SECRET_*"` idiom drops the outputs and fails the run (`output_secret_leak`) rather than persisting the secret into `outputs_json` / a child step's `env_json` / the runs API. The local runner and the agent log-ingest path share one check | shared `execspec.FirstOutputLeakingSecret`; `sshexec.execute` guard + `finalizeReason`; `runner` ingest | **Automated:** `sshexec.TestSSHExecutorRefusesOutputLeakingSecret`, `execspec.TestFirstOutputLeakingSecret`, `runner.TestIngestRefusesOutputLeakingSecret`. |

## Scope-filtered reads

| # | Control | Enforced by | Verification |
|---|---|---|---|
| SU-2 | **Job/schedule read endpoints are scope-filtered** — a restricted actor cannot read an out-of-scope job's detail (script body + plaintext env) or list out-of-scope jobs / workflow-runs / schedules. Out-of-scope DETAIL returns **404** (no existence oracle); lists filter rows | `getJob` + `pauseJob`/`resumeJob` gate (they return the same detail) + `scopeWhereFragment` (listJobs, listWorkflowRuns); `drainScheduleRows` owner→`jobs.scope` resolution + `scheduleOwnerReadable` (listSchedules, listUpcomingSchedules) | **Automated:** `api.TestIDORScopeGates` (getJob/pause-resume/listJobs/listWorkflowRuns/listSchedules subtests). |

Accepted notes:

- **Out-of-scope job/schedule DETAIL returns 404, while run/log/binding detail
  (`getRun`, `getWorkflowRun`, `getJobBindings`) returns 403.** This asymmetry is
  deliberate: job/schedule detail follows the no-existence-oracle convention
  `putJobBindings` uses, while the run-path guards keep the plain 403.
- **Status changed in 2.4.0 and 2.5.0.** First-class schedule-defs
  (`GET /api/v1/schedule-defs`, the `schedules` table) and the scripts catalog
  were unscoped by design until then. A schedule, a calendar and a script are
  now an agency's (2.4.0), and from 2.5.0 they, like every list, are read by
  the reading rule (CF-1, "Install-wide and cross-agency gates" below), not by
  scope.
- **Workflow runs are read by their agency** (2.5.0, migration `1520`):
  `workflow_runs.agency_id` is filled from the workflow by the trigger
  `workflow_runs_agency_stamped` (a refused child takes its parent's), and the
  list applies the reading rule. Until then `workflow_runs.scope` was NULL for
  engine-created rows and those rows were visible to every session.

## Per-run log-ingest byte cap

| # | Control | Enforced by | Verification |
|---|---|---|---|
| SU-9 | **Per-run log-ingest byte cap** — the log-ingest endpoint (exempt from the 2 MiB body cap) is bounded by `CRONOMICON_MAX_RUN_LOG_BYTES` (default 512 MiB); a rogue runner streaming past the cap gets `413` and nothing further is persisted | `runner.HandleIngestLog` ceiling check + `MaxRunLogBytes` config | **Automated:** `runner.TestIngestCapsRunLogSize`. |

Accepted note: **the cap returns 413 without finalizing the run**, so a capped run
stays `running` until the orphan reaper reconciles it — an accepted tradeoff for
a LOW-severity disk-fill guard with a 512 MiB default.

## Session key validation

| # | Control | Enforced by | Verification |
|---|---|---|---|
| SU-6 | **Session hash-key length validated; raw-key fallback disabled in prod** — a `<32`-byte `CRONOMICON_SESSION_HASH_KEY` is substituted with a random key (ephemeral, warned) instead of weakening HMAC; a non-base64 value is rejected in a production auth mode rather than used as raw bytes | `auth.newSessionCodec` (`len<32`); `auth.decodeKey(allowRaw=cfg.DevAuth)` | **Automated:** `auth.TestNewSessionCodecSubstitutesWeakKeys`, `auth.TestDecodeKeyRejectsRawInProd`. |

## Credentialed outbound clients

| # | Control | Enforced by | Verification |
|---|---|---|---|
| SU-8 | **Credentialed outbound clients refuse redirects** — the Vault (`X-Vault-Token`) and GitLab REST (`Private-Token`) clients set `CheckRedirect = ErrUseLastResponse`, since Go's stdlib does NOT strip custom headers on a cross-host redirect. The guarded go-git client refuses redirects too | `secrets/vault_http.go`, `settings/gitlab.go`, `gitlab/sync.go` | **Automated:** `secrets.TestVaultClientDoesNotFollowRedirectWithToken`, `settings.TestRotateWebhookDoesNotFollowRedirectWithPAT`. |
| SU-7 | **SSRF guard on operator-configured outbound targets** — cloud-metadata/loopback/link-local blocked (RFC-1918 allowed by default); the resolved IP is checked and dialed directly (closes DNS-rebind). Wired into all 7 server clients + Apprise; the S3 IAM-role/IMDS provider is exempt | `httpx.GuardedDialContext`/`SafeTransport`; wired in `secrets/vault_http.go`, `settings/vault.go`, `settings/gitlab.go`, `gitlab/sync.go` (go-git `InstallProtocol`), `backup/s3.go`, `auth/service.go`+`handlers.go`, `notify/notify.go` | **Automated:** `httpx.TestEgressBlocked`, `httpx.TestGuardedDialContextRefusesMetadata`, `settings.TestRotateWebhookRefusesMetadataTarget`. |

Accepted notes:

- **RFC-1918 is allowed by default** (`CRONOMICON_OUTBOUND_ALLOW_PRIVATE=true`) —
  required because Vault/GitLab are internal hosts. The residual SSRF surface is
  therefore reach to other internal RFC-1918 services from an admin-controlled
  target URL; the admin-config write is already the trust boundary. `false` blocks
  private ranges.
- **Loopback is blocked by default**; a Vault-agent loopback sidecar needs
  `CRONOMICON_OUTBOUND_ALLOW_LOOPBACK=true`, which weakens the guard for every client.
- **Because go-git's guarded client refuses redirects**, a legitimate http→https
  redirect fails; configure GitLab as `https://` directly.

## Checkout deploy-token custody on the runner

| # | Control | Enforced by | Verification |
|---|---|---|---|
| SU-3 | **Checkout deploy token kept out of git argv** — the credential is delivered via `GIT_ASKPASS` (password from the helper's env, not argv → `/proc/cmdline`/auditd); only the non-secret username rides in the URL. Git stderr is scrubbed of `://user:pass@` (the runner-local token is not in the server redactor) | `agent.ensureMirror` (askpass helper + username-only URL); `agent.scrubURLCreds` on `runGit`/`gitArchiveInto` | **Automated:** `agent.TestEnsureMirrorKeepsTokenOutOfArgv`, `agent.TestScrubURLCreds`, `agent.TestSplitCheckoutCredential`. |

Accepted note: **the `GIT_CONFIG_*` env-var alternative is NOT used** (it needs
git ≥ 2.31); `GIT_ASKPASS` is version-agnostic for RHEL8 runner hosts.

## The local runner's host-key guard (the bastion hop until 2.6.0)

| # | Control | Enforced by | Verification |
|---|---|---|---|
| SU-4 | **The local runner connects to no host without an approved key, and builds no hop** — it dials every host directly, and only when a key is in force for the host's address in its ledger; a different key aborts, nothing is captured on first connect, and a run that injects a secret sends nothing to a host it has no approved key for. **2.6.0:** bastions are removed, so there is no hop to verify: until then the same rule held for the bastion hop, under the address the bastion's record was dialled at | `sshexec.hostTrust` / `verifyHostKey` (hostkey.go; used by conn.go and probe.go); migrations `1270`, `1880` | **Automated:** `sshexec.TestSSHExecutorDoesNotConnectToAnUnapprovedHost`, `sshexec.TestARunConnectsOnlyToAHostWithAnApprovedKey`, `db.TestMigrate1270ParksTheServersHostKeys`, `db.TestMigrate1880RemovesBastions`, `api.TestBastionsAreGone`. |

**Status changed in 2.3.0.** Before it, the bastion's key was stored on its
record (`bastions.host_key`, migration `640`) and, when empty, captured on the
first connection — the accepted residual being that a first-connect MITM could
seed a key. An interim guard closed the worst case by refusing to inject
secrets over a bastion to a target whose key had not been captured yet
(`unpinned_bastion_target`). Both are gone: the column was dropped by
migration `1270`, so no connection captures a key any more, and the guard was removed
because the condition it guarded cannot arise — a hop with no approved key was
not connected to at all, with or without secrets (`host_key_unverified`). From
2.3.0 to 2.5.9 a bastion's key was approved on the same review screen as any
host's, and a host behind a bastion was not scanned (the scan dials directly),
so its key was pasted or copied.

**Status changed in 2.6.0: bastions are removed** (announced in 2.5.8, when
the notice `bastion_in_use` listed what used one). Migration `1880` deletes
the bastion records and each host record's bastion; the local runner's hop,
a bastion's host-key scan and trust (`bastionTrust`, `bastionHostKeyCallback`,
`execspec.BastionByRef`) and the routes `/ssh/bastions*` are gone, and a host
record written with `via` is refused (422). The guard's test is the same
guarantee for a host dialled directly:
`TestSSHExecutorDoesNotConnectToAnUnapprovedHost` runs a secret-injecting job
against a real SSH server whose key is not approved, and asserts
`host_key_unverified`, no command sent, and the secret nowhere in the log.
What the removal leaves open is in *One owner per definition, and Cronomicon
read-only to Git (2.6.0)* below (DS-m and *A former bastion host, dialled
directly*).

Accepted notes:

- **A host a runner cannot reach is not scanned.** The scan dials directly
  from the runner, so the key of such a host is supplied by an operator
  (pasted, or copied from a runner that already trusts it) and reviewed like
  any other.
- **A key carried by the upgrade was captured, not reviewed** (see the
  host-key note above).

## Sessions, grants and revocation

| # | Control | Enforced by | Verification |
|---|---|---|---|
| SU-5 | **Grants are resolved per request; the cookie carries no authority** (2.3.0) — a session cookie (`cronomicon_session_v4`) holds who the user is and which groups the identity provider asserted at login, and nothing about what those groups may do. Session, trusted-header and service-token requests all resolve their grants from one in-memory snapshot of `access_grants`, scope membership and agency names. Every writer of those tables calls `auth.GrantsChanged()` after its commit, so the request that follows a grant change is authorized on it; a 30-second TTL is the backstop for a writer this process cannot see (`cronomicon grant-admin`, a row edited by hand). Session TTL 8h | `auth/snapshot.go` (`grantSnapshotTTL`, `GrantsChanged`, `loadGrantSnapshot`); `auth/session.go` (`sessionPayload`) | **Automated:** `auth.TestTheCookieCarriesNoGrants`, `TestAGrantChangeReachesALiveSessionOnItsNextRequest`, `TestAScopeChangeReachesALiveSessionOnItsNextRequest`, `TestTheTTLFindsAChangeNobodyAnnounced`, `TestAFailedRebuildKeepsTheLastGoodSnapshotForABoundedTime`, `TestACancelledRequestDoesNotKeepARevokedGrantAlive`, `api.TestEveryGrantWriterIsInForceOnTheNextRequest`. |
| SU-5b | **Sessions can be revoked on purpose** — `POST /api/v1/auth/sessions/revoke` (a global administrator, `requireGlobal(manageRoles)`) advances a global session epoch; every cookie stamped below it is rejected on its next request. The caller's own cookie is re-issued. A revocation that could not be recorded answers 500 and is audited as a failure | `auth.Service.RevokeSessions` / `BumpSessionEpoch` / `readSession`; migration `641` | **Automated:** `auth.TestSessionEpochRevocation`, `TestRevokeSessionsSignsOutEveryoneButTheCaller`, `TestRevokeSessionsReportsAFailedRevocation`, `db.TestMigrate641RoundTrip`. |

**Status changed in 2.3.0.** Until then a user's grants were expanded to scope
names at login and frozen into the cookie, and every RBAC write bumped the
global epoch to keep a frozen grant from outliving a change: an edit in one
agency signed out every user of every other, and an administrator who
de-privileged themselves kept their old grants until the TTL. Both are gone.
No RBAC write signs anyone out; a grant, a scope's agency or a scope's name is
in force on the next request, for the acting administrator too. The cookie's
name changed (`_v3` → `_v4`) because its contents did, so **upgrading to 2.3.0
signs everyone out once**.

Accepted notes:

- **Group membership is as old as the session.** A cookie carries the groups
  the identity provider asserted at login, for up to eight hours. Changing
  what a group may do reaches a live session at once; removing a *person* from
  a group at the identity provider does not, until they sign in again. The
  revoke route is the lever for that case, and it is global: it signs out
  every other cookie session, not one user's. (In trusted-header mode the
  proxy asserts the groups on every request and there is no cookie to go
  stale.)
- **A failed rebuild serves the last good snapshot, for a bounded time.** A
  database that cannot be read must not turn every signed-in user into one
  with no access, so the previous snapshot stays in force while rebuilds fail
  — for at most two minutes (`grantSnapshotMaxStale`), after which resolution
  fails and requests are refused. With no snapshot at all it fails at once.
  Within that window a revocation written just before the outage may not yet
  be in force.
- **The rebuild does not run on the request that triggered it.** A rebuild
  cancelled with an aborted request would leave the stale snapshot in force
  for everyone, a way to keep a revoked grant alive.
- **The epoch assumes a single server instance** (SQLite): it is mirrored in
  memory. The grant snapshot is per process for the same reason.

## Key zeroization

| # | Control | Enforced by | Verification |
|---|---|---|---|
| SU-10 | **Best-effort key zeroization** — the unwrapped DEK and loaded KEK are wiped on return from each envelope op | `secrets.zero`; `defer zero(...)` in `kek.go`/`seal.go`/`blob.go` | **Automated:** existing `secrets` round-trip suite. |

Accepted note: **zeroization is best-effort** — Go offers no guaranteed secure
erase (GC copies, heap growth); the wipes narrow, not eliminate, the exposure
window. No `mlock`.

## Audit-stream masking

The compliance audit stream (`audit.log` and the `change_log` / `activity` /
`auth_events` tables it exports) is masked by the process-wide redaction
dictionary. The process log is not (see the durable-log note above).

| # | Control | Enforced by | Verification |
|---|---|---|---|
| AM-1 | **Mask before trim** — the masker runs before the 4096-byte length bound on every audit writer, so a secret straddling the cut cannot survive as a prefix | `auditlog.WriteChangeLogAt` / `WriteActivity` / `WriteAuthEvent` | **Automated:** `auditlog.TestMaskRunsBeforeTrim`. |
| AM-2 | **Every caller-supplied text column is masked** — `target` on all three writers and `reason` on auth events, not only `details`/`summary`; before the INSERT, so row, stream line and CSV export agree | same writers | **Automated:** `auditlog.TestRedactorMasksTheDatabaseRowAndNotOnlyTheStream` (eight columns). |
| AM-3 | **One writer per audit table** — no raw `INSERT INTO activity/change_log/auth_events` outside `internal/auditlog` (including the break-glass `grant-admin` CLI) | source scan | **Automated:** `auditlog.TestAuditWriterConformance_OnlyThisPackageInserts`. |
| AM-4 | **Process-wide redaction dictionary** — stored secrets + SSH credentials + the encrypted settings entries (ONE table, `secrets.EncryptedSettingsColumns`, shared with `rewrap-secrets`; since 2.4.0 three of them — a repository's token, its webhook secret and its previous webhook secret — cover every row of `git_repos`, one per agency; since 2.5.1 a push target's URL covers every row of `alert_targets` and an agency's Vault role and secret ids every row of `agency_vaults`; since 2.5.5 an agency's store credential, a JSON object masked one value at a time) + multi-line env_vars, every scope; rebuilt lazily after each source write, 5-minute TTL backstop, last-good kept on a failed rebuild, partial-with-error on undecryptable rows | `internal/redactdict`; `secrets.RedactionReport`; `secrets.RedactionSourceChanged` at every source write site | **Automated:** `redactdict.TestBuildUnionsEverySourceAndKeepsVariablesVisible`, `TestBuildReportsUndecryptableAsPartial`, `TestStoreLifecycle`, `TestStoreConcurrentReadersNeverBlockOnRebuild` (`-race`), `TestEveryRedactionSourceWriterNotifies`, `secrets.TestRedactionReportCoversEverySettingsColumn`. |
| AM-5 | **Installed at boot, degraded builds audited** — `redactdict.Install` after migrate and before the first audit write; the healthy→degraded transition writes one `system / Audit / redactor-unavailable` row (+ WARN), recovery one `redactor-restored` row; unconditional, no knob | `cmd/cronomicon/main.go`; `redactdict.Install` | **Automated:** `redactdict.TestInstallMasksAuditRowsEndToEnd`, `TestInstallReportsAnOutageOnceAndItsRecoveryOnce`. |

Accepted notes:

- **Vault-sourced values are not in the global dictionary** — they exist only at
  dispatch time, per run. A Vault value echoed into an audit `details` field
  (there is no writer that does so today) would not be masked.
- **The dictionary's edges apply**: a genuine secret under 5 characters or equal
  to a common literal is never added, on purpose.
- **Fail-open before the first build.** An audit row written between boot and
  the first successful or partial build is unmasked. `Install` runs before every
  boot-time writer, so in practice that window is the first `Get`, which blocks.
- **Run logs and the audit stream mask the same settings columns, but not the
  same agencies' values** (2.5.1). Both consumers read the one
  `secrets.EncryptedSettingsColumns` table. The audit stream is masked with
  every agency's values; a run's log with its own agency's and Administration's
  secrets and keys, the installation's settings, and of the per-agency
  settings only its own agency's (SG-c below).
- **The process log is not masked** (deferred; see the durable-log note above).

## Secrets guarded (2.5.1)

An agency can review what happens to its secrets, and the stored values are
harder to take or move. The decisions are SG-1 to SG-40 in the plan.

| # | Control | Enforced by | Verification |
|---|---|---|---|
| SG-a | **Each sealed value is bound to its row** — a secret's and an SSH key's row (table and id), a sealed setting's row (table and key) are the AES-GCM additional data of both envelope operations, so a value copied into another row (another agency's secret, another repository's token) does not open there, even with the KEK. Values from before are re-sealed at the first start; once every one is bound, unbound values are refused. **This makes 2.5.1 one-way** (no earlier release, 2.2.3 or a build of 2.5.0, can open a bound value) | `secrets.Binding`, `RowBinding`, `SettingsBinding`; `secrets.BindSeals` (marker `upgrade.2.5.1.bindSeals`), `RefuseUnboundSeals`; `rewrap-secrets` honours the marker | **Automated:** `TestProductionSealsAreBound` (no unbound seal or open in production code), `secrets.TestBindSeals` (a copied value does not open; an unbound one is refused after the pass), `TestBindSealsCountsAnUnreadableColumn`, `TestBindSealsLeavesWhatItCannotOpen`, `TestRewrapRefusesUnboundAfterTheMarker` |
| SG-b | **Backups can be encrypted to keys the server never holds** — optional; age X25519 public keys in Settings → Backups; the plaintext snapshot lives only in a 0700 staging directory and is removed on every path; a failed encryption keeps and uploads nothing; turning it on needs the custody acknowledgement | `internal/backup/seal.go`; `db.writeSnapshot`; `settings.SetBackupRecipients`; `cronomicon restore --identity` | **Automated:** `TestSnapshotSealedWhenAKeyIsSet`, `TestSnapshotSealFailureKeepsNothing`, `TestSnapshotUploadFailureLeavesNoPlaintext`, `TestStagingClearedAtStart`, `TestDecryptWrongKeyRefusedWritesNothing`, `TestParseRecipientRefusals`, `TestInstallEncryptedSnapshot`, `TestBackupSettingsRoutes`. **Operator:** after the first encrypted backup, confirm the bucket object ends in `.db.age` and delete the unencrypted ones from before |
| SG-c | **A run's log is masked with its own agency's secrets** — and Administration's and the installation's settings; not another agency's, which a run could otherwise probe by printing a guess | `secrets.RedactionNamedFor`; `runner.NewRedactor` with the run's agencies | **Automated:** `secrets.TestRedactionNamedForKeepsOtherAgenciesOut`, `runner.TestRedactMasksRealSecrets` |
| SG-d | **Push-target URLs are sealed** — the URL is the push service's credential | `settings.SealAlertTargetURLs`, the `alert_targets` entry of `EncryptedSettingsColumns`; migration 1610 empties the unread plaintext list | **Automated:** `settings.TestPushTargetURLsAreSealed`, `TestRedactionReportCoversEverySettingsColumn` |
| SG-e | **Every use of a stored secret or SSH key is recorded** — written with the injection audit under the same one-time slot (a failure writes neither and the run does not start); the local runner records the key it connects each host with (`host_auth`; a bastion's, `bastion_auth`, until 2.6.0 removed bastions: those rows stay readable); read by the row's agency as its Usage and its secrets report | `runref.RecordUses`; `sshexec` `withKeyUse`; `secret_uses` (migration 1600, retention knob `secretUses`) | **Automated:** `runref.TestAuditInjectionRecordsUses`, `TestAuditInjectionFailsClosedWhenUsesCannotBeRecorded`, `sshexec.TestTheLocalRunnerRecordsTheKeysARunConnectsWith`, `api.TestSecretUsage`, `TestSecretsReport` |
| SG-f | **Who acted is recorded against the agency** — every change-log row says whether the actor was a member of the row's agency, a global administrator with no grant there, someone outside it, or the system; alerts on a secret revealed or changed go to its own agency's rules | `auth.Identity.RelationTo`, `auditlog.WithActorRelation`; `notify` secret triggers | **Automated:** `auth.TestRelationTo`, `TestSecretAlertRulesAreRefusedWhenTheyCouldNeverFire`, `notify.TestSecretAlertsReachTheirAgency` |
| SG-g | **A secret can be made unrevealable** — one way; nobody may reveal it afterwards, global administrators included, before anything is decrypted; runs still use it | `POST /env-secrets/{secretId}/lock-reveal`; `secrets.Service.Reveal` (409 `reveal_locked`) | **Automated:** `api.TestUnrevealableSecrets` |
| SG-h | **An agency's own Vault, and no fallback** — a Vault-backed secret or key resolves in its OWNER's Vault; an agency whose own connection cannot be read or used fails, and is never given the installation's Vault, where its paths could name another agency's secret. The address must be `https` and on the installation's allowed Vault hosts (on save, test and every client build; an empty list allows none). Disconnecting is refused while the agency has Vault-backed rows. A preview reads each reference and returns no value | `secrets.VaultForOwner`; `settings.dynamicVaultClient.resolve`, `CheckVaultURL`; `api/agency_vault_mount.go` (configureApp on the agency) | **Automated:** `settings.TestSG3_ARowResolvesInItsOwnersVault`, `TestSG3_AKeyResolvesInItsOwnersVault`, `TestSG3_AnUnreadableConnectionNeverFallsBack`, `TestSG3_AllowedHostsOnSaveAndOnUse`, `TestSG3_DisconnectRefusedWhileInUse`, `api.TestSG3_AgencyVaultRoutes` (the two-agency cast; no value or credential in any answer) |
| SM-a | **An agency's store may be AWS Secrets Manager, read with the agency's own credential only** (2.5.5) — a static access key, sealed and bound to the agency, masked one value at a time; nothing is read from the server's environment, an instance role or the metadata service, and the HTTP client is the guarded one (metadata, link-local and loopback addresses refused; redirects refused). Requests are signed with a hand-written SigV4 held to AWS's published test vectors. Health is a TLS handshake, no request | `internal/secretstore/aws` (`sign`, `client`), `secretstore.Provider.NewClient`; `secrets.SettingsColumn.JSON` (`agency_vaults.credential_enc`, label `agencyStore.credential`) | **Automated:** `aws.TestSigV4PublishedVectors`, `TestTheMetadataAddressIsRefused`, `TestAWrongCredentialIsErrCredential`, `TestHealthIsAHandshake`, `settings.TestSM3_AnAgencyReadsItsAWSStore` (the credential's values each in the redaction dictionary), `secrets.TestSettingsValuesMasksEachStringOfAJSONColumn` |
| SM-b | **A reference is judged by its owner's kind of store** — one judgement (`settings.JudgeStoreRef`) for the save and the form's check: the store's grammar and the agency's prefixes, whole segments; an ARN by its secret name. The kind of store does not change while rows name it (409 `vault_in_use`), and an external row does not move to an agency on another kind (422 `provider_mismatch`); a provider this build lacks is a failing client, never the installation's Vault | `settings.StoreProviderOf`, `JudgeStoreRef`, `ErrStoreProviderInUse`, `ProviderMismatchError`; `api.requireVaultPathKeeping`, `requireVaultRowFits`, `POST /agencies/{agencyId}/vault/validate-ref` | **Automated:** `secretstore.TestProviderTable` (every provider: inside, sibling, malformed), `settings.TestSM3_AMoveAcrossProvidersIsRefused`, `api.TestSM3_AMoveAcrossProvidersIsRefusedAtTheAPI`, `TestSM4_TheKindOfStoreDoesNotChangeUnderItsRows`, `TestSM4_AnAgencyConnectsAWS`, `notices.TestSM3_ThePrefixNoticeUsesTheOwnersProvider` |
| SM-c | **Cronomicon never writes to a store** (2.5.5) — migrate-to-Vault is removed; the client interface has no write. **One exception since 2.5.8:** a Vault / OpenBao SSH certificate issuer signs (`POST <mount>/sign/<role>`), on an optional interface beside the reads; its login and those signs are the only non-GET requests the client makes (*SSH certificates (2.5.8)*, SC-f) | `secrets.VaultClient` (Fetch only); `SignSSH` | **Automated:** the route is absent from `writeRouteGates` (`TestEveryWriteRouteIsClassified`); `secrets.TestTheStoreClientsWritesAreTheLoginAndTheSigns` |

Accepted notes:

- **The bind marker is a database row.** Whoever can write the database can
  delete it; the next start then accepts unbound values until it has bound
  them again. Such a writer can already do worse.
- **Encryption of backups is not retroactive.** Snapshots written before keys
  were added stay unencrypted, locally and in the bucket, until deleted.
- **A killed restore** can leave its decrypted copy (`<db>.restore-decrypted`)
  beside the database.
- **An agency's own Vault is reached from the server.** Its AppRole
  credentials are sealed like any other setting, and the allowed-hosts list is
  what keeps an agency's administrator from pointing the server at an
  arbitrary address. Runners still receive the value from the server; they do
  not reach the agency's Vault themselves (declined in the plan, option 1).
- **Two agencies on one AWS account are kept apart by their credentials.**
  Cronomicon reads each agency's references with that agency's own key; what
  that key may read is IAM's. An administrator who gives an agency a key that
  reads every secret in the account has given it every secret in the account.
  Host identity (an instance role) was declined in 2.5.5 for this reason.
- **A long-lived AWS access key is stored.** Sealed like every setting and
  rotated by saving a new one; a session token is accepted for temporary
  credentials but nothing renews it.
- **An AWS read failure is remembered in memory** to raise the agency's notice
  (the handshake cannot see the credential); a restart forgets it until the
  next failing read.

## Install-wide and cross-agency gates

An administrator of one agency cannot change the installation or another
agency (GC band, v2.2.2). Before it, most write routes asked only whether the
caller held the permission on *some* agency. 2.3.0 keeps every gate below and
changes what several of them ask, because the objects changed: the built-in
agency, **Administration**, is a real agency (what was "no
agency" is Administration's, and a row in it was, until 2.4.0, every agency's to use
and a global administrator's to change), every scope, secret,
variable, SSH key, host record and runner belongs to exactly one
agency, and an agency administers more of its own (its host records, its
Vault-backed secrets inside its own path prefixes, its agents). (Bastion
records were among these from 2.3.0 until 2.6.0 removed them.)

**As of 2.5.0 agencies are independent** (§0a of the plan, built in 2.4.0 and
2.5.0). Administration is not a library: nothing Administration owns is another agency's
to use, and nothing an agency runs depends on another agency or on Administration.
**From 2.5.3 Administration runs nothing** (the section below). Every ordinary
agency has its own repository, and Administration none; names are
unique within an agency and every reference resolves within it; a move
between agencies is a global administrator's repair; and an agency's rows are
**read** by its own people and by those whose access reaches every agency,
and by nobody else (CF-1). A global administrator owns the installation's
settings. **From 2.6.0 Cronomicon writes to no repository**: an agency's
repository is read, never pushed to, and a definition reaches another agency
as files its own people commit (Download files; the section *One owner per
definition, and Cronomicon read-only to Git (2.6.0)* below). Rows marked
2.3.0, 2.4.0, 2.5.0, 2.5.3 or 2.6.0 say what changed.

| # | Control | Enforced by | Verification |
|---|---|---|---|
| GC-1 | **Install-wide writes need a global administrator** — an unrestricted grant that itself carries the permission: every install-wide setting, the agency catalog, role templates and, from 2.3.0, an agency's Vault path prefixes, the local runner's setting and signing every session out; from 2.4.0 the installation-wide freeze (from 2.5.9 the permission is Manage freezes, not configureApp: FO-a below); from 2.5.0 an agency's group list (GA-1), its concurrency cap (QT-1); from 2.5.0 to 2.5.9 also giving a definition to an agency (IN-12, `POST /agencies/{agencyId}/assign`, removed in 2.6.0). (Bastions and hand-written host records left this list in 2.3.0: they have an owner, GC-7; bastions are removed in 2.6.0. **2.4.0:** Git sync and scope resync left it: each works on one repository, `configureApp` on its agency (the built-in agency's a global administrator's until 2.5.3, when it lost its repository). **2.5.0:** alert rules left it (AL-3, below), and so did the audit export, now any `configureApp` holder's, filtered to the agencies they administer) | `api.requireGlobal` (`Identity.GlobalAdmin(perm)`) | **Automated:** `TestInstallWideRoutesRefuseAnAdminOfOneAgency` probes every route the table classes as global |
| GC-3 | **"Unrestricted" is never checked without the permission** — a viewer on all scopes who administers one agency is not a global administrator | `requireRoleTemplateAdmin`, `requireGrantWritable`, the references of a script of the built-in agency's repository (another script's are its agency's since 2.7.2), placement | **Automated:** `TestGC_UnrestrictedViewerWhoAdministersOneAgencyIsNotAGlobalAdmin`, `TestAViewerOfEveryScopeCanChangeNothing` |
| GC-4 | **No route decides on a role's name.** **2.4.0 and 2.5.0:** there are no shared authoring surfaces any more. A reusable schedule and a calendar are compose on their owner agency (2.4.0); a definition's reactions compose on its agency (2.4.2); the recycle bin and a definition's revisions compose on the definition's agency, a name resolving among the definitions the caller composes on and a purge by uid (2.5.0, SO-2). Until then they needed compose and configureApp on one unrestricted grant (`requireComposeAdmin`, removed in 2.5.0) | the routes' owner gates (`writeRouteGates`) | **Automated:** `TestGC_SharedAuthoringNeedsComposeAndConfigureOnEveryAgency`, `TestC3_AnAgencyRestoresItsOwnBinnedJobAndSeesNoOther` |
| GC-5 | **A service account is a grant** — mint and revoke obey own-agency, no-all-scopes and no-amplification; the list is filtered | `requireGrantWritable` in `createServiceAccount` / `revokeServiceAccount` | **Automated:** `TestGC_ServiceAccountsFollowTheDelegationRules` |
| GC-6 | **A scope is administered by its own agency** — edit, inventory, delete, tags and runner binding; a new scope is born in its creator's agency, never in Administration (2.5.3); a scope left in Administration is a global administrator's; a runner replace needs every bound scope. **2.3.0:** a scope has one agency, and moving it is a two-sided act — `configureApp` on the agency it is in (on *every* one, for a scope still shared from before 2.3.0) and on the agency it is going to, with the built-in agency on either side taking a global administrator (from 2.5.3 nothing moves into it, CA-a). Until 2.3.0 any move was a global administrator's. The same rule moves a secret, a variable and an SSH key, and the move carries the row's owner in the same transaction (409 `owner_conflict` on a name the target already owns). **2.4.0:** there are no moves between agencies (IN-7). Any change of an object's agency, a workflow's included, is a global administrator's **repair**, with `repair: true` and a reason, audited; another agency gets an object by a copy (a scope by its clone; a definition by assignment until 2.6.0, and since then by its files, which that agency commits itself: Download files, DS-j). A scope of a repository is fixed to that repository's agency (409 `scope_agency_fixed`; for the built-in agency's repository from 2.4.3) | `requireScopeAgency`, `requireMove` / `requireRepair`, `requireCreationAgencies`; `settings.SetAgencyMembership` | **Automated:** `TestGC_ScopesAreAdministeredByTheirOwnAgency`, `TestGC_ANewScopeLandsInItsCreatorsAgency`, `TestGC_ReplacingARunnerNeedsEveryBoundScope`, `TestGlobalAgency_OnlyAGlobalAdministratorMovesARowInOrOut`, `TestOneAgency_ASecretMovesWithItsOwner`, `TestI4_AMoveIsAGlobalAdministratorsRepairWithAReason`, `TestI4_AWorkflowChangesAgencyOnlyByARepair`, `TestRV_AScopeOfGlobalsRepositoryIsClonedNotRepaired` |
| GC-7 | **A host record has an owner** — a record imported for a scope follows that scope. **2.3.0:** a hand-written host record belongs to one agency (`owner_agency`, migration `1230`): its administrators change it, a global administrator changes Administration's, and a new one is born in an agency its author administers (never Administration, from 2.5.3). Until 2.3.0 it belonged to nobody, applied to every scope and was a global administrator's alone. **2.4.0:** a scope resolves only its own agency's records; the built-in agency's were its runs' only (until then every agency's scopes and records fell back to them), and from 2.5.3 they serve no run. **2.6.0:** bastion records, which had the same owner rule from 2.3.0 (`requireBastionOwner`, `execspec.BastionByRef`, a host's `via` naming only its own agency's bastion), are removed: `/ssh/bastions*` are gone and a host record written with `via` is refused (422) | `requireHostOwner`, `requireRecordOwnerChoice`; `execspec.HostRecordForScopeSQL` | **Automated:** `TestGC_HostRecords`, `TestBastionsAreGone`, `execspec.TestAScopeResolvesItsOwnAgencysHostRecordsAndGlobalsOnly` |
| GC-8 | **A Vault path is named only inside the owner agency's prefixes** — create, edit and move of a Vault-backed secret or SSH key (migrate-to-Vault is gone in 2.5.5; since 2.5.5 the grammar is the owner's kind of store's, SM-b); the gate asks the store's question (a secret: anything not exactly `stored`, or any path; a key: exactly `vault`, or any reference). **2.3.0:** in 2.2.2 every Vault path was a global administrator's to name. Now a row that is an agency's may name a path inside a prefix a global administrator assigned to that agency (`PUT /agencies/{agencyId}/vault-prefixes`), judged by whole path segments with no `..`, `.`, empty segment or character a URL could decode into one; an agency with no prefix can name none (422 `vault_path_not_allowed`); the rule binds a global administrator too; and the caller needs the permission on the row's *owner* agency, not on any agency a legacy shared row is in. A row that is Administration's is still a global administrator's, any path; from 2.5.3 none is created, so a global administrator creates a Vault-backed row in an agency, inside that agency's prefixes | `requireVaultPath`, `internal/vaultpath`; `secretNamesVault`, `credentialNamesVault` | **Automated:** `TestGC_VaultPathsAreAGlobalAdministrators`, `TestGC_VaultGateCannotBeSidesteppedBySourceSpelling`, `TestGC_AVaultBackedSSHKeyIsAGlobalAdministrators`, `TestVaultPrefixes_AnAgencyNamesPathsInsideItsOwnAndNoOthers`, `TestVaultPrefixes_OnlyTheOwnerNamesASharedRowsPath`, `TestVaultPrefixes_AreJudgedAsWrittenAndReplacedOnlyOnPurpose`, `vaultpath.TestUnderMatchesWholeSegments`, `TestMalformedPathsAreRefusedNotRepaired`, `settings.TestNarrowingASharedVaultRowDoesNotGiveAwayAPathItsNewOwnerMayNotName` |
| GC-9 | **Publish is removed** (2.6.0) — `POST /schedules/publish`, its screen and the permission `publishSchedule` are gone, and with them the check of the base commit that refused a publish when the branch had moved: Cronomicon makes no commit and no push (DS-h below). From 2.2.2 to 2.5.9 a publish was authorized per file (`Server.authorizePublish`: the scope in the incoming content, the scope of the file it replaced, and any Git job already using the name), named a repository and took `publishSchedule` on that repository's agency (2.4.0, GR-24), fetched first and never forced | the route is not registered (`api/git_mount.go`); absent from `writeRouteGates` | **Automated:** `api.TestDownloadFilesIsARead` (the route answers as one that is not there), `TestEveryWriteRouteIsClassified` |
| GC-10 | **Workflow authorization follows sub-workflows** — compose, trigger, pause and cancel are checked against every job the tree runs, resolved by the function the engine itself uses. **2.4.0:** a workflow's steps are its own agency's (a save that would span agencies is refused for everyone), and a step resolves within that agency only (2.4.2). **2.6.0:** every check that asks whose a workflow is reads its stored steps in its own agency, and a step of a workflow built in the app names its job by identity (DS-e to DS-g below) | `workflow.Engine.JobAgencyScopesAt` / `SubWorkflowJobAgencyScopesAt` / `DescendantRunAgencyScopes` | **Automated:** `TestGC_WorkflowAuthorizationFollowsSubWorkflows`, `TestGC_AnotherAgencysSameNamedWorkflowIsNotAVeto`, `workflow.TestSubWorkflowJobScopesReWalksAtAShallowerDepth` |
| GC-11 | **Cancelling a pending run needs a run verb** on every scope it would touch | `cancelPendingRun` | **Automated:** `TestGC_CancellingAPendingRunNeedsARunVerb` |
| GC-12 | **Tags and annotations need a readable row** | `requireJobVisible`, `requireWorkflowVisible` | **Automated:** `TestGC_TagsAndNotesNeedAReadableRow` |
| GC-13 | **A reaction matches its upstream by identity**, not by a name another agency may share; the name is a fallback only while it is unambiguous. **2.4.0:** a reaction's upstream is its own agency's; a reaction to another agency's definition does not fire and is listed by `reaction_other_agency` | `Scheduler.deliverEvent` | **Automated:** `scheduler.TestReactionMatchesTheUpstreamByIdentityNotName`, `TestReactionNameFallbackNeedsAnUnambiguousName`, `scheduler.TestI1_AReactionToAnotherAgencysDefinitionDoesNotFire`, `api.TestI2_AReactionsUpstreamIsLookedForInItsOwnersAgency` |
| GC-20 | **A notice is read and dismissed by the agency it is about** — a scope-binding notice by its own scope's administrator; **2.3.0:** every kind in the Notices inbox by `configureApp` on the notice's agency, with an install-wide notice filed under Administration and so a global administrator's. A dismissal that mixes the caller's own notices with another agency's is refused whole | `handleDismissScopeBindingNotices`; `handleListNotices`, `handleDismissNotices` | **Automated:** `TestGC_DismissingANoticeNeedsItsScope`, `TestNotices_AreReadAndDismissedByTheirAgency` |
| GC-14 | **A push target's URL is read only by those who may change it** — **2.5.0:** a target is one agency's (`/alert-targets`), and its URL, which is its credential, is returned only to `configureApp` on that agency; the relay's settings (`/settings/notifications`) carry no targets at all, and the gateway's address stays a global administrator's. Until 2.5.0 every target was install-wide and its URL a global administrator's | `/alert-targets` handlers; `handleGetNotifications` | **Automated:** `TestGC_NotificationTargetURLsAreMasked`, `TestPushTargetsBelongToAnAgency` |
| GC-21 | **A host uses only a key its agency may use** (v2.2.3) — a host record may name only a key of its scope's agency (until 2.4.0, or one that was the built-in agency's: since then such a key is its own agency's records' and runs' only, `runref.ownerInRunSQL`, and from 2.5.3 Administration's serve no run), and the local runner loads every key a run connects with, by id and by name, with the run's agency snapshot, as an agent's manifest does; one refusal for another agency's key and for a missing one. **2.3.0:** the rule covers hand-written host records too (and covered bastions until 2.6.0 removed them), against their owner agency, and binds a global administrator (a record of Administration's may not name an agency's key); a record's own key, a host's under Test connection, is loaded under its owner, so no key is loaded unchecked any more. A record that already names a key its owner may not use is a `record_key_outside_owner` notice | `requireKeyUsableBy`, `sshexec.keyGuard` / `ownerKeyGuard` / `loadSignerChecked`, `runref.KeyIDUsable` | **Automated:** `TestGC_AHostRecordMayNotNameAnotherAgencysKey`, `TestGC_ARecordNamesOnlyAKeyItsOwnerMayUse`, `sshexec.TestKeyGuardChecksAKeyNamedByID`, `TestKeyGuardChecksAKeyNamedByName`, `TestHostKeyGuardFollowsTheRecordsScope`, `TestARunDoesNotConnectWithAnotherAgencysKey` |
| GC-22 | **A run's single target host must be in its scope** — v2.2.3 held only a restricted actor's per-run override to the scope's host list. **2.3.0:** the rule covers the host the job itself declares as well, for every caller, a global administrator included, and on every producer: the run fails that host when its targets are resolved, and a manual or token trigger gets the same answer early (422 `scope_membership`). A job with no scope, or one whose scope lists no hosts (they live in a runner's own inventory), has no membership to ask about; a job already authored against a host outside its scope is a `target_host_outside_scope` notice | `execspec.HostInScope`, in `execspec.ResolveTargets` and `runJobWithKind` | **Automated:** `TestGC_ARunsTargetHostMustBeInTheScope`, `execspec.TestAFixedTargetHostMustBeAMemberOfTheScope` |
| GC-23 | **Reference bindings need the permission on the job's own scope** (v2.2.3), from one grant; an unscoped job's are a global administrator's | `putJobBindings` | **Automated:** `TestGC_ReferenceBindingsNeedThePermissionOnTheJobsScope` |
| GC-24 | **Pausing or resuming a job with no scope needs the verb unbound** (v2.2.3) — a job with no scope is its agency's (and from 2.5.3 so is its run), but pausing it still takes `killJobs` unbound: `killJobs` on one agency is not authority over it; a job in a scope is unchanged | `requirePauseAuthority` | **Automated:** `TestGC_PausingAJobWithNoScopeNeedsTheVerbUnbound` |
| GC-18 | **Every write route is classified** — a route that is not a GET cannot be registered without an entry saying who may call it | `writeRouteGates` | **Automated:** `TestEveryWriteRouteIsClassified` |
| CF-1 | **The reading rule** (2.5.0) — an agency's rows are read by its own people and by those whose access reaches every agency (a global administrator, a viewer of every agency); Administration's by the latter only. Every list adds it to its own filter, the Activity and change logs included (each row is its object's agency's, migration `1520`); a single object the caller may not read answers **404**, not 403; a schedule or calendar named by a reference resolves among readable agencies only. Until 2.5.0 the built-in agency's rows were every session's, and several lists answered every agency's rows to anyone signed in | `agencyReadFilter`, `notReadable` (`api/audit_agency.go`, `api/authz.go`) | **Automated:** `TestEveryGetRouteIsClassified` (fails on a GET route with no class), `TestC2_OneObjectOfAnotherAgencyReadsAsAbsent`, `TestC2_TheListsOutsideTheSwitcherPinAnswerByAgency`, `TestC2_TheSettledRoutesAnswerTheirClass` |
| CF-5 | **The audit export is per agency** (2.5.0) — any `configureApp` holder may export, and gets the rows of the agencies they administer, without sign-in events; a global administrator's export holds every row. Rows and stream lines carry `agency` | `/audit/export` handler | **Automated:** `TestC1_AnAgencyAdministratorExportsTheirAgencysRows` |
| AL-4 | **An agency's push target names no generic webhook or relay** (2.5.0 C12, defect 95, questions 112 and 117) — an agency's administrator could aim a target at Apprise's `json`/`xml`/`form` webhooks or its `apprise` relay, which the installation's gateway sends to any address it reaches, with `+Header=` values of the URL's choosing (a cloud metadata service, Vault on the loopback): the server's egress guard never sees it, as the gateway makes the request. Refused (422 `target_scheme_not_allowed`) unless a global administrator writes it; Administration's targets are not limited. The scheme is found where Apprise finds it, not by splitting the URL. **Residual, documented:** schemes of self-hosted services (`ntfy`, `gotify`, `mmost`, `rocket`, `nextcloud`, `nextcloudtalk`, `synology`, `signal_api`, `enigma2`, `notica`, `evolution`, …) still take the host an agency names, and several accept `+` headers; under the cooperating-departments model that is an administrator's deliberate act. Narrow the gateway's own egress where it matters (an allowlist of schemes is a 2.5.1 option) | `pushTargetSchemeAllowed`, `genericPushScheme` | **Automated:** `TestC12_AnAgencysPushTargetNamesNoGenericWebhook` |
| AL-3 | **Alert rules and push targets are an agency's** (2.5.0, migrations `1530`, `1540`) — written with `configureApp` on their owner; an agency's rule matches only its own agency's runs and names only its own agency's job and targets (422 `unknown_job`, `unknown_target`); a rule of Administration's matches every agency's (from 2.5.3 an alert rule and a push target are the only creations Administration may still own); a push goes to the targets the matched rule names, no longer to every target; the relay's default recipients are on Administration's rules' mail only. Until 2.5.0 every rule was install-wide and a global administrator's | `requireRecordOwnerChoice`; `notify.Dispatcher.resolveEventAgency` | **Automated:** `TestAlertRulesBelongToAnAgency`, `TestPushTargetsBelongToAnAgency` |
| GA-1 | **An agency's delegates grant only to listed groups** (2.5.0, migration `1550`) — a global administrator lists the directory groups each agency's grants may name (`PUT /agencies/{agencyId}/groups`); an agency's administrator of access grants only to a listed group, matched exactly (403 `group_not_listed`); a global administrator is not bound. The lists start empty. A grant made before, or naming a group since unlisted, keeps working, may be deleted but not changed by a delegate, and is listed by `grant_group_unlisted` | `requireGroupListed` | **Automated:** `TestADelegateGrantsOnlyToListedGroups`, `TestAnAgencysGroupList` |
| GR-10 | **An agency's repository is on a host a global administrator allowed** (2.4.0) — the URL an agency's administrator gives for its repository is held to the installation's list of allowed Git hosts on connect, test and sync (and on publish, until 2.6.0 removed it), so an agency administrator cannot aim the server's Git client at an arbitrary internal service; the refusal names Settings → Repositories and the built-in agency to work in (2.5.6). **2.5.6:** the list can be switched off (`gitAllowedHostsEnforced`, absent = on, on for new and upgraded installations; a global administrator's, a change-log row). Off, only the host test is skipped: the URL is still http(s) with no user or password, and every clone and fetch still goes through `httpx.SafeTransport` (SU-7; there is no push since 2.6.0). **What off gives up:** an agency administrator may point the server's Git client at any internal http(s) service the egress guard lets through (RFC-1918 included by default) and learn from the answer whether it is there and what its errors say. Under the cooperating-departments model that takes a deliberate act; leave the list on unless every agency administrator is trusted with it. Turning it on names the repositories the list would stop before it is saved (`GET /settings/git-allowed-hosts/outside`) | `settings.CheckRepoURL` (`hostAllowed`), `settings.GitAllowedHostsEnforced`, `settings.ReposOutsideHosts` | **Automated:** `settings.TestAnAgencysRepositoryURLIsHeldToTheAllowedHosts`, `TestTheAllowedHostsListCanBeSwitchedOff`, `TestTheAllowedHostsRefusalNamesTheScreenAndTheAgency`, `TestTheReposOutsideAListAreNamed`; `gitlab.TestASyncIsHeldToTheAllowedHosts`, `TestASyncWithTheAllowedHostsSwitchedOff`; `api.TestON3_TheAllowedHostsSwitchIsAGlobalAdministrators` |
| IN-12 | **Assignment by commit is removed** (2.6.0) — from 2.5.0 to 2.5.9 a global administrator's `POST /agencies/{agencyId}/assign` wrote a job or workflow, and what it needed that the agency lacked, as one commit into the agency's repository (`gitlab.Registry.Assign`, `gitlab.CommitFiles`). The route, its code, the tables `assignments` and `assignment_files` (migration `1910`) and the notice `assignment_update_available` are gone. A definition now reaches another agency as a zip its reader downloads and that agency's people commit themselves (DS-j below). The files earlier assignments committed stay in the agencies' repositories; sync still accepts a `metadata.origin` stamp and ignores it | the route is not registered; absent from `writeRouteGates` | **Automated:** `api.TestDownloadFilesIsARead` (the route answers as one that is not there), `gitlab.TestSyncGoesOnAcceptingAnOriginStamp`, `preflight.TestThe260SectionCountsThePastAssignments` |
| — | **`/settings/gitlab` is gone** (2.5.0) — `GET`/`PUT /settings/gitlab` and `POST /settings/gitlab/webhook-secret/rotate`, which addressed the built-in agency's repository, are removed; its repository became `/agencies/global/git-repo` like every other agency's, under the same gate. **2.5.3:** Administration has no repository: `GET` shows only a leftover (`leftover: true`, else 404 `not_connected`), `PUT` is 422 `central_runs_nothing`, and `DELETE` removes a leftover as a global administrator's repair with a reason | `api/settings_mount.go` | **Automated:** `TestTheSettingsGitlabRoutesAreGone` |

Accepted notes:

- **Vault paths are divided by prefix, and the division is enforced on write
  only** (2.3.0; they were closed to every agency in 2.2.2). The installation
  still has one Vault connection with one credential, so the prefix rule is
  the whole of the separation between agencies there. It is applied when a
  path is written and when a row is moved, **never when a run resolves it**:
  a row written before the rule, or whose agency later lost a prefix, keeps
  resolving. Removing a prefix revokes nothing
  (`TestVaultPrefixes_RemovingOneRaisesANoticeAndRevokesNothing`); what falls
  outside is listed by a `vault_path_outside_prefix` notice for someone to
  correct.
- **A row in no agency is damage, never a meaning** (2.3.0, migration `1220`).
  Triggers give every new scope, secret, variable and key a row in the
  built-in agency until an agency is named (a runner is born serving its
  owner) and refuse the built-in agency beside a named one; the setters refuse to leave a row in neither
  (422 `agency_required`) or in both (422 `global_mixed`). Where a row is
  nevertheless found with no agency, the per-object gate answers 500, dispatch
  matches nothing and the producer refuses, rather than reading it as
  "everyone's"; a global administrator re-homes it. No grant or service
  account may name Administration — the way to be a global administrator is an
  all-agencies grant. **Automated:**
  `TestGlobalAgency_ARowIsInGlobalOrADepartmentNeverBothNeverNeither`,
  `TestGlobalAgency_ARowInNoAgencyIsAFaultNotGlobal`,
  `TestGlobalAgency_CannotBeGranted`,
  `execspec.TestAScopeWithNoAgencyIsAnErrorNotGlobal`.
- **Rows shared by several agencies before 2.3.0 stay shared until someone
  settles them.** One agency per row is a writer rule, not a constraint on old
  data: such a row keeps its memberships, settling it is a global
  administrator's repair (since 2.4.0), and a `scope_several_agencies` notice
  lists the scopes. Since 2.4.0 a credential, a key and a record are usable by
  their **owner's** runs only (`runref.ownerInRunSQL`), whatever memberships
  they kept; what agencies shared before 2.4.0 stays the built-in agency's
  (and from 2.5.3 runs nothing) and is listed in the Notices inbox for an administrator to copy into each agency that needs
  it (IN-14), not migrated.
- **No object is shared any more** (2.4.0 and 2.5.0). A schedule and a
  calendar are their agency's, and so are an alert rule and a push target
  (2.5.0). What still acts on every agency is an alert rule of Administration's,
  which matches every agency's runs, and the installation's settings (the freeze,
  the concurrency ceiling, retention, sign-in, the relay); both are a global
  administrator's to write (the freeze, since 2.5.9, one holding Manage
  freezes).
- **A sub-workflow is authorized as it resolves at that moment.** A child that
  is disabled when its parent is triggered and enabled before its step is
  reached runs on an authorization that did not see it.
- **Reads follow the reading rule** (CF-1, 2.5.0). Until 2.5.0 activity, the
  change log, workflow definitions, schedules and script bodies were
  readable by any session. What is still readable by any session is what the
  route classification marks `any-session`: the caller's own context, the
  agency catalog, role templates, and five installation settings (general,
  the freeze, audit and compliance, the local runner, the relay) —
  `TestEveryGetRouteIsClassified` holds the list.
- **Nobody is told when an original changes** (2.6.0). From 2.5.0 to 2.5.9 a
  global administrator's assignment was a commit into the agency's
  repository, an update at the origin was announced to the agency
  (`assignment_update_available`), and giving the definition again was
  refused where the agency had changed its copy. Assignment is removed and
  its record with it: the files an agency took, by assignment or by Download
  files, are its own from then on, and nothing compares them with where they
  came from.
- **A workflow has no token opt-in.** A service account can trigger any
  workflow its grant covers; only jobs have `requestable`.

## The built-in agency administers, agencies run (2.5.3)

The built-in agency, Administration, keeps the installation and runs
nothing (CA-1 to CA-11 in the plan). It keeps the installation settings, the
agency catalog, global administrators, the installation's change log,
Activity and notices, the installation freeze, its alert rules (which match
every agency's runs) and push targets, and the calendar catalogue, which no
run reads. It owns no scope, runner, registration token, schedule, script,
job, workflow, reaction, secret, variable, SSH key, host record or
repository connection. Nothing moves automatically at the upgrade: what
Administration owned stays, does not run, and is listed by the `central_holds_work`
notice with the way out for each kind.

| # | Control | Enforced by | Verification |
|---|---|---|---|
| CA-a | **Nothing that runs is created in Administration, or moved into it** — every creation that chooses an owner refuses Administration whether it is named, defaulted, or the caller works in Administration (ids de-duplicated first, so naming it twice is one id), except an alert rule and a push target; a job with no scope, or on a scope no agency of the caller's holds, is refused as Administration's; a new workflow, or an edit that would make one Administration's; the schedule composer; a move, a repair or a scope clone into Administration. The refusal comes before the permission check: an agency administrator who names Administration gets 422 where it was 403, and nothing is disclosed. A registration token is a creation like the others | `api.failCentralRunsNothing` (422 `central_runs_nothing`), `requireCreationAgencies` with `centralMayOwn`, `composeOwnerFor`, `workflowSaveOwner`, `requireMove` | **Automated:** `api.TestCA1NothingThatRunsIsCreatedInCentral`, `TestCA1NothingMovesIntoCentral`, `TestCA7AScopelessJobIsRefusedEvenForAGlobalAdministrator`, `TestCA1ARestrictedComposerStillCannotAuthorAScopelessJob`. **Operator:** as a global administrator, `POST /api/v1/runners/registration-tokens` with `{"agencyId":"global"}` answers 422 `central_runs_nothing` |
| CA-b | **What Administration owns does not run** — a definition whose owner is Administration is refused on every origin: the gate (`Gate central`; a person's Run and a token trigger 409 `run_refused`, a promotion holds the parked row), the cron fire of a job and of a workflow (a skipped run recorded with the reason), a reaction (`suppressed_disabled` with its own detail) and the manual workflow trigger, deferred or not. Missed-run detection leaves Administration's definitions out | `scheduler.DefinitionIsCentral` (true only when the definition exists and its owner is `global`; a live definition before a binned one) in `Evaluate`, `fire`, `fireWorkflow`, the reaction path; `scheduleEntriesForDetection` | **Automated:** `api.TestCA1ALeftoverOfCentralsIsRefusedWhenRun`, `scheduler.TestCA1ADefinitionOfCentralsIsNotWatchedForMissedFires` |
| CA-c | **A run's agency comes from its definition** — a run with no scope, or a scope its agency does not hold, is stamped with its job's agency; the claim mirrors ask for that agency's agent, a scopeless workflow step is inside its workflow's agency, and an unbound run's credentials resolve in that agency only (422 `scope_required`: "this job consumes credentials its run cannot use … create it in the job's agency, or bind the job to the scope it belongs to") | `execspec.ScopeAgencies` (`runAgencyName`), `runref.CheckoutNeedsAgent`, `runref.KeyBindingsNeedAgent`, `runref.StepOutsideWorkflowRepository`, `runref.UnboundRefusal` | **Automated:** `runref.TestCheckoutNeedsAgentForAnAgencysScopelessRun`, `TestRefuseDispatchAScopelessStepOfAnAgencysWorkflow`, `TestUnboundRefusalNamesTheReference` |
| CA-d | **The database refuses to make a row Administration's** — migration `1670`: `*_not_made_central` triggers, BEFORE UPDATE OF `owner_agency` on secrets, variables, SSH keys, host records, runners (not the local runner), schedules, workflows and jobs (and on bastions, until migration `1880` dropped the table), abort when the new owner is `global` and the old one a real agency. Deliberately the narrow half (the owner's choice): the app's refusals (CA-a, CA-b) are the control, this is a backstop | `db/migrations/1670_central_runs_nothing.up.sql` | **Automated:** `db.TestMigrate1670CentralRunsNothing` (up, down, up) |
| CA-e | **Administration has no repository, and the environment configures none** — the registry starts no Service for `global`; Administration's repository row is kept as an inert record; `CRONOMICON_GITLAB_*` are not read, and a set one raises a start-up warning and the `environment_settings_ignored` notice; the id-less webhook answers 401; a checkout run that records no repository, or Administration's, is refused (409 `no_checkout_repo`); a leftover is removed only by a global administrator's repair, with a reason, and refused while one of its scopes has work queued. (Until 2.6.0 a definition in the leftover was not assigned from; since 2.6.0 its files can be downloaded by whoever reads the definition: DS-j and its notes) | `gitlab.Registry` (`restart`, `repoIDs`), `settings.RepoOfAgency`, `PutAgencyRepo` (`ErrCentralHasNoRepository`), `settings.EnvSettingsIgnored`, `gitlab.RemoveCentralLeftover` | **Automated:** `api.TestCA2CentralHasNoRepository`, `TestCA2CentralsLeftoverRepositoryIsRemovedByARepair`, `TestCA2ALeftoverIsNotRemovedWhileItsScopeHasWorkQueued`, `settings.TestGR2_TheEnvironmentOverridesAreReadByNoRepository`, `gitlab.TestWebhookSecretsOfTheEnvironmentOpenNoRepository` |
| CA-f | **Administration enrols no agent** — the environment bootstrap token is refused (401 `bootstrap_token_retired`); a registration token minted for Administration before 2.5.3 enrols nothing and is not consumed (401 `token_for_central`); the API mints none for it (CA-a). An agent serving Administration alone takes no work, since a runner claims its owner's runs only | `runner.checkRegistrationToken` (`runner/token.go`); the claim's owner join (`runner/poll.go`) | **Automated:** `runner.TestBootstrapTokenUnchanged`, `runner.TestRegistrationToken`, `runner.TestALegacyPlacementClaimsOnlyItsOwnersRuns`. **Operator:** an agent started with the old environment token logs `register: server returned 401 …` naming `bootstrap_token_retired`; unset the variable on the server |
| CA-g | **The local runner belongs to one agency, or to none and is off** — a global administrator gives it an agency; unassigned it is off and cannot be turned on; a change of agency is refused while it runs a run or while scopes are bound to it, deletes its host-key ledger, pending keys and scan requests, turns it off, and is recorded for the installation and both agencies; that agency's administrators then approve the keys of its hosts. `CRONOMICON_LOCAL_RUNNER=forbid` still wins | `settings.SetLocalRunnerOwner`, `settings.LocalRunnerEnabled`, `PUT /local-runner` (`requireGlobal(configureApp)`), `requireRunnerOwner` | **Automated:** `settings.TestCA3TheLocalRunnerIsGivenToOneAgencyOrNone`, `api.TestCA3TheLocalRunnersAgencyReviewsItsHostKeys`, `api.TestCA3AChangeOfTheLocalRunnersAgencyIsJudgedWhole`. **Operator:** after the upgrade, `GET /api/v1/local-runner` shows `owner` null and the runner off until a global administrator gives it an agency |
| CA-h | **What Administration still holds is listed until it is gone** — one finding per kind (jobs, workflows and schedules built in the app, in-app scopes, secrets, variables, SSH keys, hand-written host records, agents serving Administration alone, the leftover repository; since 2.6.0 the jobs and workflows listed include those in the recycle bin, which hold their names against every agency, and bastions are no longer a kind), each with the rows and the way out; each clears when Administration holds none of its kind. Moving a secret, variable or key out is a global administrator's repair with a reason | `notices.checkCentralHoldsWork` (`central_holds_work`) | **Automated:** `notices.TestCA4WhatCentralHoldsIsListedAndClearsWhenItIsGone`, `TestCA4RetiredNoticesClear` |

Accepted notes:

- **The database backstop is narrow on purpose** (CA-4, the owner's choice).
  Migration `1670` refuses a change of owner to Administration; it does not refuse a
  row **born** with no owner and filled in as Administration's by the birth
  triggers of `1220` and `1400`/`1420`. The app never writes such a row
  (CA-a), and one written past the app (raw SQL, some 1,150 test inserts) is
  refused when it would run (CA-b). Nor does it cover scopes (their owner
  follows `scope_agencies` through transit triggers, and the app refuses the
  move), calendars (Administration's are the catalogue, which no run reads), the
  local runner (Administration's while unassigned, and then off), or a row that is
  Administration's already (a leftover may be edited, deleted and moved out).
- **A Git job whose repository is gone has no owner.** The definition check
  neither refuses it nor stamps it Administration's; its run is stamped the
  built-in agency's by the old fallbacks, and only an agent of Administration's
  left from before 2.5.3 could take it (left as found in CA1; CA2 removed Administration's repository,
  and `central_holds_work` lists leftovers).
- **Runs already queued, and steps of an Administration workflow already running, at
  the upgrade go on.** The refusals act on new starts.
- **The local runner's approvals are an agency's to write** (class B,
  documented, not engineered): see the host-key bullet under *Residual risks*.
  Between a committed change of the local runner's agency and the engine
  being told there is a window of one claim.

## Keys by runner (2.5.7)

What a runner is handed for a run, which runners may be handed a key, and what
a runner keeps of its own (RK-1 to RK-22 in the plan). Protocol 15: every agent
is upgraded with the server.

**The local-keys switch has a limit, stated first.** Turning off a runner's
**Allow keys kept on this runner** does not stop an Ansible or Terraform run's
`ssh` from offering the agent account's own default keys in `~/.ssh`, which
`ssh` tries when nothing names a key. For an installed agent that directory is
its state directory, `/var/lib/cronomicon-runner/.ssh` (or
`/var/lib/cronomicon-runner-<instance>/.ssh`); in a container, the image user's
home. A runner is covered by the switch only when that directory holds no
private key. Check each agent: `sudo ls -la /var/lib/cronomicon-runner/.ssh`,
and the same for each instance; `runner-isolation-check.sh` warns when it finds
a private key there (and about a Vault password file left from before 2.5.7).
The agent cannot block these files without also taking the key files an
inventory names on purpose.

**What is promised: what Cronomicon itself does, and no more.**

- On a runner that reports memory-backed storage, Cronomicon writes the keys and
  secret files it delivers for a run (a bound key, a connect-as key, a become
  password, a named Ansible Vault password, a secret bound for file delivery)
  to that storage only, `0600`, off the run tree, and overwrites and removes
  them when the run ends.
- With **Refuse runners without memory-backed storage** on (an agency's, or the
  installation's for every agency), it delivers such material to no other
  runner: the claim passes such a runner over, and the agent itself writes
  nothing to disk for the run (`storage_refused`) if its report has gone stale.
- A restricted key is delivered only to the runners it is assigned to, checked
  where the material leaves the server, by the key's row. The claim is a
  narrowing that keeps such a run waiting for an assigned runner; it is not the
  check.
- With the switch off (and the limit above), the agent itself uses no key kept
  on its host: no key-map, no key-dir, no PEM in its environment, no ssh-agent
  socket for an Ansible run.

| # | Control | Enforced by | Verification |
|---|---|---|---|
| RK-a | **A restricted key reaches its assigned runners only** — a key created from 2.5.7 is restricted (one created with no runner reaches nobody); a key from before stays unrestricted until its first assignment, which is one-way; assignments are to runners of the key's own agency, by `configureApp` on it (on every agency of a key shared since before 2.3.0), and a key move or a runner's change of owner deletes them (triggers). The manifest refuses a restricted key the claiming runner is not assigned (409 `key_not_assigned`, nothing sent, the run's reason); the local runner asks the same before it loads a key, in a run and in Test connection | `execspec.RunnerMayHoldKey`, `runner/manifest.go`, `sshexec` (`localRunnerMayHold`), `settings.SetKeyRunners`/`CheckKeyRunners`, triggers `ssh_credentials_moved_drops_runner_keys`, `runners_owner_changed_drops_runner_keys` | **Automated:** `runner.TestManifestRefusesARestrictedKeyNotAssignedToTheRunner`, `sshexec.TestTheLocalRunnerLoadsARestrictedKeyOnlyWhenAssigned`, `sshexec.TestTestConnectionRefusesARestrictedKeyTheServerIsNotAssigned`, `api.TestAssigningAKeysRunners`, `api.TestAKeyIsBornRestricted`, `api.TestAKeySharedSinceBefore230NeedsEveryAgency` |
| RK-b | **The claim and its mirrors narrow to it** — one statement of "this run delivers material" (declared bindings, per-run references, connect-as, a become password, Vault password names) for the injection, assignment and storage parts, in the claim and both mirrors; a label the claim cannot resolve to one key passes it and fails at the manifest | `execspec/claimrule.go` (`RunDeliversMaterialSQL`, `AssignmentRuleSQL`, `StorageRuleSQL`, `DeliveryRuleSQL`) | **Automated:** `runner.TestDeliveryRuleMirrorsAgreeWithTheClaim`, `runner.TestClaimResolvesKeysAsTheResolverDoes`, `runner.TestTheClaimStatementSeeksEveryTable` |
| RK-c | **Storage is reported and refusable** — the agent reports `memory` or `disk` for the directory it would write to (statfs: tmpfs or ramfs), at every start and when it changes; not reported counts as disk (`runner_storage_on_disk`); the refusal is the run's agency's switch OR the installation's, sent per run in the manifest | `agent/storage*.go`, `runner/report.go`, `execspec.RunRefusesDiskSQL`, `settings/runner_storage.go` | **Automated:** `agent.TestDevShmIsMemory`, `agent.TestAnAgentToldToRequireMemoryStorageRefusesToWriteWhenItHasNone`, `runner.TestTheManifestCarriesTheRunsStorageRule`, `runner.TestRunnerAgentE2ETheReportIsCurrentFromTheStart` |
| RK-d | **Keys kept on a runner are reported and switchable** — reported by fingerprint (`runner_local_keys`, matched to the agency's stored keys); with **Allow keys kept on this runner** off, the agent refuses key-map, key-dir, an environment PEM and an env-passthrough PEM, gives an Ansible run no `SSH_AUTH_SOCK`, and ends a run that needed one (`local_keys_disallowed`). Not covered: `~/.ssh` (above), a key file an inventory or play names by path | `agent/localkeys.go`, `withoutLocalKeys`, `errLocalKeysOff` | **Automated:** `agent.TestTheReportListsKeptKeysByFingerprint`, `agent.TestLocalKeysOffRefusesAKeyKeptOnTheRunner`, `agent.TestAnExecutorToldToRefuseLocalKeysFailsARunThatNeedsOne`, `runner.TestLocalKeysOffIsAnOpinionOfItsOwn`. **Operator:** the `~/.ssh` check above |
| RK-e | **A connection test hands over an id, then the key once** — the poll carries the test's id only; the agent fetches the material once with its runner key, every check asked again at the handover (assignment, the key's owner, the flag, the kill switch), and the handover, a `secret_uses` row (`via = test`) and a change-log row are one transaction; the agent keeps the key in memory, runs nothing, and answers one of five results; one in flight per runner; a minute from delivery | `runner/connection_tests.go`, `agent/conntest.go`, `runref.RecordTestUse` | **Automated:** `runner.TestConnectionTestRefusesAKeyTheRunnerMayNotHold`, `runner.TestAConnectionTestsMaterialIsHandedOverOnce`, `runner.TestAConnectionTestIsAskedForOnlyWhenItCanBeHandedOver`, `api.TestAConnectionTestIsTheRunnersManagers` |
| RK-f | **Revoke closes a key and says what it cannot do** — restricted for good, every assignment deleted, change log and the secret-changed alert; the answer lists the runs in flight that were handed it (stopped only when asked, where the caller holds killJobs), the scopes its recorded uses name, and its public key to remove from targets | `settings.RevokeKey`, `api` `stopRun` | **Automated:** `api.TestRevokingAKey`, `api.TestARevokeStopsTheRunsThatWereHandedTheKey` |
| RK-g | **Placement carries assignments within an agency** — a restore re-points the previous runner's assignments of keys its own agency owns; Replace this runner hands them over behind `configureApp` on the replacement's owner | `restorableKeysSQL`, `settings.ReplaceScopeRunner` | **Automated:** `runner.TestARestoreCarriesTheAgencysKeyAssignments`, `runner.TestARunnerThatHeldOnlyKeysIsOfferedAndReplaced`, `api.TestReplacingARunnerThatHoldsKeysIsItsAgencysAct` |
| RK-h | **The Ansible Vault password is a delivered secret; the runner keeps none** — a job's named password rides as a file-delivered secret (`secret_uses.via = vault_password`), passed as `--vault-password-file` / `--vault-id`; the agent ignores a configured password file (error log, `runner_vault_file_ignored`); a run requiring the retired `vault` token with no password ends `vault_password_required` | `runner/manifest.go` (`vaultPasswordsFor`), `agent/exec_local.go` | **Automated:** `runner.TestTheVaultPasswordIsDeliveredAsASecretFile`, `runner.TestAVaultRunThatNamesNoPasswordIsRefused` |
| RK-i | **No run starts without a password it names** — while `CRONOMICON_SECRETS_INJECTION_ENABLED` is off, a run of a job that names a become password or a Vault password is refused at every producer (422 `secrets_injection_disabled` at a trigger, a recorded skip elsewhere) and at the manifest; before 2.5.7 the become password's run went ahead without it | `runref.KeyBindingsNeedAgent` (`InjectionOff`), `runner/manifest.go` | **Automated:** `runref.TestANamedPasswordIsRefusedWhileSecretsAreNotDelivered`, `runner.TestABecomeRunIsRefusedWhileSecretsAreNotDelivered`, `api.TestARunThatWouldStartWithoutItsPasswordIsRefusedAtTheTrigger` |
| RK-j | **No core dumps; the agent undumpable** — `LimitCORE=0` in the installer's unit, the reference unit and the upgrade command's drop-in `40-no-coredump.conf` (the docker-run helper: `--ulimit core=0`); the agent calls `prctl(PR_SET_DUMPABLE, 0)` at start, which closes its `/proc/<pid>/environ` and memory to processes of its own user and stops its core (a warning if refused) | `deploy/runner-install.sh`, `deploy/cronomicon-runner.service`, `agent.MakeUndumpable` (`cmd/cronomicon-runner`) | **Automated:** `runner-install-check.sh` (in `make verify`), `agent.TestMakeUndumpable`. **Operator:** `systemctl show -p LimitCORE <unit>` is `0` |

**Not promised, and why:**

- **Files Ansible, Terraform or the job write** — temporary files, a plan, a
  state file, a checkout tree (under the state directory, on disk). Cronomicon
  removes what it wrote; it cannot know what a tool wrote.
- **Swap.** The unit sets no `MemorySwapMax` (systemd applies it on cgroup v2
  only, not on cgroup v1, RHEL 8's default): on a host with swap, the agent and what it holds for a run
  can be paged out to disk. Turn swap off, or encrypt it, where that matters.
- **A runner that misreports its storage.** The report is the agent's own word;
  a compromised agent can say `memory`.
- **The undumpable flag does not reach children.** The kernel makes Ansible,
  `ssh` and a job's own processes dumpable again when they are executed;
  `LimitCORE=0` still stops their cores, but a process of the agent's user can
  read their environment and memory.
- **A person who can write a job that uses a key can take the key.** A play
  runs on the agent and can read the key file while the run lasts; redaction
  stops accidents, not intent. The reveal lock is a control on the screens.
- **A key may linger in the agent's memory** after the run (Go does not promise
  to clear it).
- **A revoke stops delivery; it does not take back a copy** a run already holds,
  and it cannot remove the public key from the targets. Rotating the key (or
  removing its public half) is what ends access.
- **The revoke screen's scope list is not every host.** It names the scopes
  the key's recorded uses carry: a use records its scope only since 2.5.7, older
  records are deleted after the retention window, and for an agent the server
  knows the scope, not the hosts a play or script reached.
- **The switch and `~/.ssh`** (above).

## SSH certificates (2.5.8)

A scope may log its runs in with an SSH certificate instead of a key (SC-1 to
SC-25 in the plan). For such a run the agent makes a key pair in memory, sends
the public half for the run it holds, and gets back a certificate signed by its
agency's CA: Cronomicon's own (a "Cronomicon-managed" CA, sealed in the
database) or the agency's own Vault / OpenBao. The hosts trust the CA, not a
key. No private key reaches the runner, a revoke is "stop signing", and the
target's own log names the run by the certificate's key id. Each agency has its
own CA; there is no installation-wide CA. Protocol 15 is unchanged: an agent
declares the feature `ssh-certificates`.

**Two limits, stated first.**

- **The agent account's `~/.ssh`.** As with the local-keys switch (*Keys by
  runner (2.5.7)*, above), an Ansible run's `ssh` still offers the agent
  account's own default keys (`~/.ssh/id_*`; for an installed agent, its state
  directory) when the certificate is not accepted. A certificate run is
  certificates only where that directory holds no private key. The agent
  empties `ansible_ssh_private_key_file` last, at extra-vars precedence, on
  every certificate Ansible run, and the server leaves the variables an
  inventory gives that name out of the run's passthrough; a key an inventory or
  `ansible.cfg` names by other SSH arguments (`-o IdentityFile` in
  `ansible_ssh_common_args`) is not something the agent can tell apart.
  Since 2.5.8 a runner enrolled from then on starts with **Allow keys kept on
  this runner** off; that switch has the same `~/.ssh` limit.
- **The run's socket.** An Ansible certificate run is given an ssh-agent socket
  the Cronomicon agent serves for that run. Any process of the agent's OS user
  can use it while the run lives, and the certificate it holds logs in to any
  host that trusts the agency's CA, as any of its principals (below, *A job's
  author within a run's window*).

**What is promised.**

- On a certificate scope no SSH key is handed to a run: not a key the job or
  script binds, not a connect-as key frozen from the job (the claim, both
  mirrors and the manifest leave them out; the notice `key_binding_unused`
  lists such jobs), and a per-run key reference or connect-as key is refused
  (422 `certificate_scope_takes_no_key`). The one exception is the setup action
  *Prepare new hosts*, which logs in with the key the operator picks, for hosts
  that do not trust the CA yet.
- The per-run key is made in the agent's memory, of the type the signing CA
  needs (ed25519, ECDSA P-256, or RSA 3072), and is never written to disk. A
  shell run's Go client signs with it directly; an Ansible run reaches it only
  through the run's socket.
- A certificate is signed only for a run that is the asking runner's and
  running, on a scope set to `certificate` (or a renewal of a run that started
  so), when the runner holds a grant for the scope (and for the run's login,
  where the server knows it); the grant is read again after the signature, and
  a certificate a removal overtook is stamped revoked and not handed out. Its
  principals are the grant's logins, narrowed to the run's login where known;
  its validity runs to the run's timeout plus two minutes (from a minute before
  the signature on a Cronomicon-managed CA; a Vault / OpenBao role sets its own
  start, held to at most five minutes back),
  capped by the agency's maximum validity (5 minutes to 24 hours, one hour by
  default), and the agent renews it while the run lasts; its extensions are
  none for a shell run and `permit-pty` for an Ansible run, never forwarding;
  its `source-address` is the runner's list; its key id is
  `crn:<trace>:<runner>:<job uid>` (`crn:<trace>:<runner>:setup:<action>` for a
  setup run, `crn:test:<test id>:<runner>` for a connection test).
- Whatever an issuer returns is checked before it is used: principals,
  validity, critical options and extensions no wider than asked (an empty
  principal list counts as the widest), the end no later than asked and the
  start at most five minutes back, no SHA-1 (`ssh-rsa`) signature, an RSA CA of
  3072 bits or more, the signing key the slot's recorded CA, and the key id the
  one asked for (a Vault / OpenBao role that will not set it is refused at Test
  signing). Anything else is discarded, the run fails, and
  `agency_ssh_issuer_failing` is raised.
- Every certificate handed out is first written to the issuance ledger
  (`ssh_cert_issuances`: serial as `sshd` logs it, key id, certified key,
  principals, extensions, source addresses, validity, runner, job, scope,
  purpose), which has no foreign keys and is never pruned while a certificate
  in it is unexpired (the fourteenth retention knob, `certIssuances`); it is an
  audit export type (`sshCertificates`).
- **No fallback** (SC-7): an agency whose issuer cannot sign gets a failing
  issuer, never another CA and never a key.
- **One installation switch stops signing**: `sshCertificatesEnabled`
  (Settings → General, a global administrator's) off signs nothing for anyone to
  use (a run's, a renewal, a connection test's; Test signing still signs
  throwaway certificates for a key it discards), and certificate runs wait with
  the reason. `CRONOMICON_SECRETS_INJECTION_ENABLED` does not cover certificates:
  no secret leaves the server, the runner makes its key. Certificates already
  signed stay valid until they expire.
- A certificate scope stays where it is: a move to another agency is refused
  (409 `certificate_scope_fixed`, and a trigger), a rename or delete while runs
  wait under its name is refused, and a Git prune of it is deferred.
- No hop is built under a certificate run: the server names no hop for any
  target, and the agent refuses a target that names one before any dial.
  (Until 2.6.0 removed bastions, a scope with a host behind one could not
  switch, 422 `bastion_host_needs_key`, and the manifest failed such a target
  with the reason.)
- The local runner takes no certificate run in this release.

| # | Control | Enforced by | Verification |
|---|---|---|---|
| SC-a | **The claim and its mirrors** — a run of a certificate scope goes only to an agent (never the local runner) that declares `ssh-certificates` and holds a grant on the scope, or every scope, of the scope's current agency, for the run's login where known; while `sshCertificatesEnabled` is off it waits (armed or disarmed injection switch alike); a setup run is not taken by an agent on its own inventory | `execspec/claimrule.go` (`CertificateRuleSQL`, `SSHCertificatesOnSQL`, `SetupRunRuleSQL` inside `DeliveryRuleSQL`), `runner/poll.go`, `execspec.EligibleOnlineRunnerForRun`, `UnclaimableReason` | **Automated:** `runner.TestCertificateRuleMirrorsAgreeWithTheClaim`, `runner.TestASetupRunIsNotTakenByAnAgentOnItsOwnInventory`, `api.TestSC3_ACertificateRunsWaitIsReadAgain` |
| SC-b | **No key on a certificate scope** — bound and connect-as keys are not delivered; a per-run key is refused; the manifest marks each target `auth: certificate` with no key name; an inventory's key-file variables are left out of the passthrough | `RunBindsKeySQL`, `RunDeliversMaterialSQL`, `runner/manifest.go`, `inventory.KeyFileLookupNames`; agent `-e ansible_ssh_private_key_file=` | **Automated:** `api.TestSC3_ACertificateScopesRunTakesNoKey`, `runner.TestManifestOnACertificateScope`, `inventory.TestKeyFileLookupNames`, `agent.TestACertificateRunNeverFallsBackToAKey` |
| SC-c | **Signing is the run's runner's, for its grant** — run owned and running, scope `certificate`, grant re-checked after the signature, key type the slot's CA's (422 `wrong_key_type`), validity capped, extensions per run type, source addresses, key id | `runner/run_certificate.go`, `settings.IssueSSHCertificate` | **Automated:** `runner.TestARunsCertificate`, `TestARunsCertificateRefusals`, `settings.TestSC1_IssueSignsWithTheSlotsCA`, `TestSC3_TheLedgerRecordsWhatWasSigned` |
| SC-d | **An issuer's answer is checked** — no wider than asked, no SHA-1, CA type and size, the slot's recorded CA, the key id | `internal/sshca` (`Check`), `sshca/hashicorp`, `settings.SaveStoreSSHIssuer` (Test signing) | **Automated:** `sshca.TestCheckRefusesWhatIsWider`, `TestCheckRefusesSHA1`, `TestAlgorithmOfRefusesWeakCAs`, `settings.TestSC2_TestSigningJudgesTheCA`, `TestSC2_SaveSignAndACAReplacedUnderneath`, `TestSC1_AFailingIssuerIsNoticedAndNeverReplaced` |
| SC-e | **A Cronomicon-managed CA's private key** — sealed under the KEK and bound to its row, no reveal and no export route, carried by `rewrap-secrets`; a random 64-bit serial checked against the ledger | `settings` (`agency_ssh_cas`), `sshca/builtin`, `cmd/cronomicon` rewrap | **Automated:** `settings.TestSC1_ABuiltinCAIsSealedAndNamedByItsSlot`, `secrets.TestProductionSealsAreBound`, `cmd/cronomicon` `TestRewrapCarriesBuiltinSSHCAs`, `builtin.TestSerialAvoidsIssued`, `builtin.TestSignedCertificatesReadByOpenSSH` |
| SC-f | **A store is written to by signing only** — the HashiCorp client's non-GET requests are its login and `<mount>/sign/<role>` for the agency's issuer rows; the connection cannot be removed while an issuer uses it (409 `vault_in_use`) | `secrets` (`SignSSH`), `settings/agency_vaults.go` (`countStoreSSHIssuers`, `ErrStoreSignsSSHCertificates`) | **Automated:** `secrets.TestTheStoreClientsWritesAreTheLoginAndTheSigns`, `settings.TestSC2_SlotsAndTheConnection` |
| SC-g | **Revoke is "stop signing", and is recorded** — removing a grant stamps the unexpired certificates it covered (not one another kept grant covers); a deregister, the reaper's delete and a change of the runner's owner (trigger `runners_owner_changed_drops_cert_grants`, which also drops the grants) stamp every unexpired certificate of the runner; the revoked keys are published for `RevokedKeys` (`GET /agencies/{agencyId}/ssh-ca/revoked-keys`) and written by setup runs | `settings.SetRunnerCertGrantsOwnedBy`, `StampRunnerCertificatesRevoked`, `RevokedSSHKeysFile` | **Automated:** `settings.TestSC3_RemovingAGrantRevokes`, `TestSC3_AnOwnerChangeDropsGrantsAndRevokes`, `runner.TestADeregisterRevokesTheRunnersCertificates` |
| SC-h | **The installation's stop** — off: no signature for a run, a renewal or a test; runs wait | `sshCertificatesEnabled`, `IssueSSHCertificate` (`ErrSSHCertificatesOff`), `SSHCertificatesOnSQL` | **Automated:** `runner.TestCertificatesOffStopsSigning`, `settings.TestSC3_OffStopsTheFirstIssuerAndSigning` |
| SC-i | **The agent holds the certificate alone** — the per-run key in memory; a shell run never consults the key map, key directory or environment keys; an Ansible run's socket lists only the certificate, refuses Add, Remove, RemoveAll, Lock and Unlock, is `0600` in the `0700` run directory and is removed after the run's control masters end; a target naming `via` fails before any dial | `agent/runcert.go` (`runCert`, `certAgent`, `serveCertAgent`), `agent/executor.go`, `agent/exec_local.go` | **Automated:** `agent.TestACertificateRunLogsInWithEachKeyType`, `TestACertificateRunNeverFallsBackToAKey`, `TestTheRunsAgentHoldsTheCertificateAlone`, `TestAnAnsibleCertificateRunGetsItsOwnAgent`, `TestACertificateRunRefusesAHostBehindABastion`, `runner.TestRunnerAgentE2ECertificateRunAndTest` |
| SC-j | **A certificate scope stays put** — no move, no rename while runs wait, prune deferred; the switch refuses a scope with no hosts, a bound runner without a grant, and hosts not all ready (and, until 2.6.0 removed bastions, a host behind one) | `settings.SetScopeSSHAuth`, trigger `scopes_certificate_stays`, `boundScopeBusy`/`BoundScopeBusySQL` | **Automated:** `settings.TestSC3_TheScopesSwitch`, `TestSC3_ACertificateScopeStays`, `api.TestSC3_TheScopeSwitchOverHTTP`, `gitlab.TestSyncPreservesScopeSSHAuth` |
| SC-k | **A CA's retirement and an emergency** — an ordinary retirement keeps the CA's line on the hosts until its private key is wiped (30 days, or the next switch if sooner); an emergency retirement wipes it at once, stamps every unexpired certificate it signed revoked; its line comes off the hosts only by a separate setup run (*Remove retired CAs from the hosts*, or any setup run but Retire), which the scope's panel offers, naming the hosts that still hold it | `settings/ssh_ca_lifecycle.go` (`SwitchSSHIssuer`, `EmergencyRetireSSHCA`, `WipeRetiredSSHCAs`) | **Automated:** `settings.TestSC5_TheSwitch`, `TestSC5_AReturnAndTheWipe`, `TestSC5_AnEmergencyRetirement`, `TestSC5_ThePublishedFile` |
| SC-l | **The setup helper on a host** (below) — Cronomicon's input never templated; one writer per host; atomic writes; only its own agency's lines; a login's files reached by descriptor | `internal/sshsetup/ssh-certificates-setup.yml` | **Automated:** `sshsetup.TestTheInputIsOpaque`, `TestALaterRunKeepsTheManagedOptions`, `TestASwappedDirectoryDoesNotRedirectAWrite`, `TestASymlinkedKeysDirectoryIsRefused`, `TestASymlinkBelowALoginsHomeIsRefusedForThePrincipalsFile`, `TestTheOwnerRulesWithoutRoot`, `TestOnlyTheLastMissingLevelIsTheLogins`, `TestAFIFOOrAForeignByteDoesNotStopTheHelper`, `TestASharedPrincipalsFileIsNotWritten`, `TestTheBreakGlassKeysFiles`, `TestRenderAndParse` |

### A leaked CA, and what it opens

A CA's private key signs a certificate for any login, of any length, from any
address: its holder writes their own, so neither the grants, the maximum
validity nor `source-address` bound it. It opens every host whose
`TrustedUserCAKeys` file holds the CA's line, as every login those hosts accept
by name (principals are plain login names; an `AuthorizedPrincipalsFile` on a
host narrows it there), until the line is removed from the hosts. The revoked
keys file revokes certificates already signed; it does not stop new ones.

What a leak takes depends on the issuer and on the route:

- **Through Cronomicon** (the database with the KEK, a backup with the KEK, or
  control of the running server):
  - a **Cronomicon-managed CA** is taken, and with it **every** Cronomicon-managed
    CA in the installation, every agency's, including a next CA published as a
    standby: they are in one database under one KEK. Retire it in an emergency
    (Settings → SSH certificates): its key is wiped at once and nothing more is
    signed with it, and every unexpired certificate it signed is stamped revoked.
    **The hosts go on trusting the CA until its line is removed from them**,
    which the next setup run does; until then a certificate the leak's holder
    signs is accepted. Where the retired CA was the agency's only one, a scope on
    certificates has no certificate that reaches its hosts, so that setup run
    must log in another way: over the scope's static key, with the scope switched
    back to keys, while that key is still on the hosts (Prepare hosts and the
    break-glass key's run may log in with a key while the agency has no active
    issuer but still has CAs), or the published playbook run by hand with the
    break-glass key;
  - a **Vault / OpenBao CA** is not taken: its key never leaves the store.
    What is taken is the power to ask the store to sign, within the role's
    limits, with the agency's sealed store credential. Rotating that credential
    in the store ends it; the CA need not be retired.
- **One CA alone** (a store's mount, or a copy of one key): retire that CA in an
  emergency. An agency with a next CA already published on its hosts switches
  to it first and then retires the old one (the emergency retirement of an
  active CA with a next one beside it is refused for that reason). The standby
  is a real one only when it does not share the leaked CA's route: a Vault /
  OpenBao next CA beside a Cronomicon-managed active one, or two stores' mounts.
  An emergency retirement of an agency's only CA leaves it with no issuer; that
  is a documented limit, and the standby is its remedy.
- **A host taken over** holds only CA public lines and leaks no CA.
- **A leaked run certificate** (with its per-run key) is good until it expires,
  for its principals, from its source addresses: remove the runner's grant and
  put the revoked keys file on the hosts. It is not a reason to retire the CA.

A retired Cronomicon-managed CA's private key is kept sealed for 30 days, or
until the next switch if that comes sooner, so that a bad switch can be rolled
back; older backups still hold it after it is wiped. A database restored from
before a CA was made has no CA, and the hosts go on trusting one nobody holds:
the break-glass key is the way back in.

### A backup and the KEK together

A Cronomicon-managed CA's private key is sealed under the KEK, so a backup alone
does not open it. A backup and the KEK together sign as the agency on every host
that trusts the CA, and backups are kept longer and in more places than the
database. Creating a Cronomicon-managed CA while backups are not encrypted asks
for a custody acknowledgement (a confirmation, not a refusal), and the notice
`ssh_ca_in_plain_backups` stands, one per agency, filed under the
administration, until backups are encrypted (Settings → Backups, keys the server
never holds; *Secrets guarded (2.5.1)*, SG-b) or the agency's
Cronomicon-managed CAs are retired and their keys wiped. Encryption is not
retroactive, and a wiped key stays in every backup taken before the wipe. An
agency that has its own Vault / OpenBao keeps its CA's key out of both.

### The break-glass key: a static key kept on purpose

Before Retire removes a scope's static keys, the scope needs a break-glass key:
a key pair the agency makes and keeps offline, whose **public** half an
administrator records on the scope (an `authorized_keys` line with no options
and no private material; the fingerprint is the server's). Setup runs install it
for the scope's logins in the first file of each login's effective
`AuthorizedKeysFile` and read it back; Retire is offered only when the latest
reading on every host says it is present, and never removes it. It is a
long-lived static key again, deliberately: outside Cronomicon's revoke, its
ledger and its record (only the host's own log sees its use), and its safety is
how the agency keeps the private half. "Present" means written and read back,
not a login that worked: Cronomicon cannot test a key it does not hold, so try
it once from outside. Replacing it is recording a new public half and running
Install the break-glass key (or Prepare hosts) again, which removes the old
line by its key.

### A job's author within a run's window

Since 2.5.7 a person who can write a job that uses a key can take the key.
Under a certificate they cannot: the per-run key stays in the agent's memory and
is never exported. What they get is the run's window:

- **An Ansible run.** A play runs on the agent as the agent's user, and its
  tasks (a `local_action`, a `shell` delegated to localhost) can use the run's
  socket to log in to any host that trusts the agency's CA, not only the
  scope's hosts, as any of the certificate's principals, from the runner, while
  the run lives. Where the run's login is not known to the server (an inventory
  that sets its own users), the certificate carries every login the runner's
  grants cover on the scope.
- **A shell run.** The script runs on the target, as its login; the certificate
  carries no `permit-agent-forwarding`, so the target cannot reach back to the
  key.
- **A session opened while the certificate is valid is not ended when it
  expires**: `sshd` checks a certificate at login only. A play can start a
  long-lived session inside the window.
- The window ends with the run: renewal stops, the socket is closed and removed,
  and the certificate lasts at most the run's timeout plus two minutes, capped by
  the agency's maximum validity.

### `source-address`

Each runner has a list of addresses and CIDR blocks (`runners.cert_source_addresses`,
set by `configureApp` on its owner on its row in Runners; no host names; at most
32), empty by default. Every certificate issued to the runner carries it, and
the ledger records it. Empty means no `source-address`: a certificate is good
from anywhere, and the notice `cert_source_address_unset` lists the agency's
runners that hold a grant and have none. It must be the address the hosts see
(through NAT): a wrong one makes every certificate refused. It bounds a copied
certificate used from elsewhere. It does not bound use from the runner itself
(the run's socket, any process of the agent's user), from another machine behind
the same NAT address, or a leaked CA, whose holder signs without it. Restore
placement carries the list to the accepting runner, to confirm; *Replace this
runner* carries it when the replacement has none.

### The setup helper on the targets

Preparing hosts (and Retire, the break-glass key, publishing a next CA) is a
setup run: the published playbook (`/ssh-certificates-setup.yml`, the same
bytes Cronomicon runs) with a Python helper (3.6 and later, standard library)
it runs **as root** on each host. Cronomicon builds the run's inventory from the
scope's host records (name, address, port), not from the scope's inventory
file, so no inventory variable can make the run local, add a jump, add a key or
change how it becomes root; a host left out of it (unresolved, or with a name
or address the inventory cannot carry) reports nothing. Its input is
base64 JSON, never templated by Ansible. It holds a lock file
(`/run/cronomicon-ssh-setup.lock`) for its edits, writes every file through a
temporary file and a rename, checks the change with `sshd -t` (a change to
`sshd_config` itself before it is in place; a drop-in just after it is put in
place, and removed or restored on a refusal), and owns only its own agency's lines in the CA and
revoked-keys files (each marked `cronomicon:<agency id>:<fingerprint>`).

A login's own files (its `authorized_keys`, a principals file) sit in
directories the login may control, which root then writes in. The helper walks
to each one from `/` a name at a time, opening each directory
`O_DIRECTORY|O_NOFOLLOW` and judging it by `fstat`, and reads, writes and
renames by directory descriptor, so nothing is resolved by path between the
check and the write: a directory renamed in between (the rename race) leaves the
write in the directory that was checked. It follows a symlink only where it sits
in a directory only root writes (`/home -> /var/home`). It refuses, and records
per login with the path it stopped at:

- a symlink a login could have placed, and a directory on the login's side that
  is neither root's nor the login's (homes under a third account's directory,
  `/opt/app/users/…`, are refused), and a symlink in a group-writable root
  directory (`unsafe_path`);
- a file that is not a regular file with one link, owned by root or the login
  (`not_regular_file`, `unsafe_path`), or larger than 4 MiB (`too_large`).

A missing directory is made with only its last level the login's (0700 for its
keys); levels above it are root's (0755). A principals file every account shares
(an absolute `AuthorizedPrincipalsFile` naming no login) is not written. A
binary KRL `RevokedKeys` is left alone, asked with `ssh-keygen -Q`, and when it
does not revoke the agency's revoked keys the notice `revoked_keys_not_applied`
says so: on that host the agency's revocations do not apply.

**What Retire does not prove.** Retire removes the ticked keys' lines (matched by
key, never by comment) from every file `sshd -T -C user=<login>,host=<host>,addr=<addr>`
names for each login, and from the default one, and reads them back. Its
confirmation says "retired as far as the files show", because:

- a host whose configuration sets `AuthorizedKeysCommand` cannot be judged from
  files (*not confirmed: keys come from a command*);
- the reading is made for the run's own address, so a `Match` block for other
  addresses is not seen, and `host=` is the inventory name, so a `Match Host`
  written for the host's real name may be judged differently;
- configuration management may put a line back (every later setup run re-checks,
  shows *retired key present again* and raises `retired_key_present`);
- the private key still exists wherever it was kept.

Trying each retired key once from outside Cronomicon, and seeing it refused, is
the only full proof. Retire then revokes each key in Cronomicon (RK-14) unless a
job or host record of another scope still uses it, or a host did not read it
gone.

**Not promised, and why:**

- **A revoke does not take back a certificate already signed.** Removing a grant,
  a deregister and the installation's switch stop signing; a signed certificate
  is accepted until it expires (the agency's maximum validity at most) unless
  the revoked keys file reaches the hosts, which a host with a binary KRL does
  not get.
- **The agent account's `~/.ssh`**, and keys named by other SSH arguments
  (above).
- **The run's socket is the agent user's** while the run lives, other runs on
  the same agent included (above).
- **A session outlives its certificate** (above).
- **The per-run key may linger in the agent's memory** after the run (Go does
  not promise to clear it).
- **Requests per run are not rate-limited**; each is a ledger row and, for a
  store issuer, a store call. They come from an agent's own key for its own
  running run.
- **One setup run per scope is a check, not a constraint**: two requests at the
  same instant could both pass. The helper's lock still keeps one writer per
  host.
- **A crash between the drop-in's rename and `sshd -t`** leaves a drop-in `sshd`
  has not validated; the next setup run checks it again, and a reload still owed
  is kept by a marker (`/run/cronomicon-ssh-setup.reload-pending`).
- **After a restart, `agency_ssh_issuer_failing`** is raised again by the next
  signature that fails, not carried over.
- **A store's clock.** A Vault / OpenBao issuer sets a certificate's end from its
  own clock; one running more than 30 seconds ahead of Cronomicon's fails every
  signature (Test signing says *the store's clock is ahead*). Keep both on NTP.

## Freezes, and running during one (2.5.9)

A freeze is a control on change: while the installation freeze or an agency's
freeze calendar holds, nothing of that agency is started (FO-1 to FO-13 in the
plan). 2.5.9 makes freezes a permission of their own, **Manage freezes**, lets
a person walk one run through a freeze in force, with a reason, and judges a
freeze where a run is taken as well as where it is produced. An override is an
**authorised walk through a control**: the person and the reason are recorded
and announced, so that it is seen, not prevented.

**Watch for it.** Make an alert rule for **A run is started during a freeze**
(`freeze-overridden`) on Administration, which matches every agency's runs, and
send it where the people who set the freeze will read it. Each override is also
a change-log row (category Runs, the run's agency, with the person's relation
to it as judged when they asked) and an Activity row, and History marks the
run *During a freeze*. The upgrade gives Manage freezes to the built-in `admin`
role only; `cronomicon preflight` lists the grants that lose freeze abilities.

| # | Control | Enforced by | Verification |
|---|---|---|---|
| FO-a | **Freezes are their own permission** — Manage freezes (`roles.manage_freezes`, migration 1870, given to `admin` only) sets, schedules and lifts freezes; a freeze calendar is Manage freezes's and an ordinary one compose's, checked on the stored kind before AND after every write (create, edit, days, delete, catalogue copies, updates, auto mode, push), inside the write's transaction; the installation freeze is Manage freezes on a grant that reaches every agency; a delegate grants it only where they hold it | `api.requireCalendarWrite`, `requireStoredCalendarKind`, `freeze_mount.go` (`requireGlobal(PermManageFreezes)`), the grant writers' amplification check | **Automated:** `api.TestFO11_EachCalendarKindIsItsPermissions`, `api.TestFO11_DeleteAddToAgenciesAndPropagation`, `api.TestFO_ADelegateCannotGrantManageFreezes`, `preflight.TestThe259SectionListsTheGrantsThatLoseFreezes` |
| FO-b | **An override is the run's permission and Manage freezes on one grant** — judged per freeze before the gate: a freeze calendar on a grant covering the run's scope in its agency, the installation freeze (and a job with no scope) on one reaching every agency; a setup run configureApp in place of Run; 403 `freeze_override_not_allowed` names what is lacking | `api.mayOverride` (`auth.GlobalAdminAll`, `CanInAll`, `CanAgencyAll`) | **Automated:** `auth.TestFO_SeveralPermissionsComeFromOneGrant`, `api.TestFO_APersonsRunThroughAFreeze`, `api.TestFO_BothFreezesSplitGrantsAndAParkedStart` |
| FO-c | **Only the freeze tier, only that run, only what was judged** — the override skips the freeze tier and no other gate (pause, the caps, Administration runs nothing); a person's start only (a token's is refused, a workflow is not started through a freeze, a deferred run cannot carry one); the gate's second read of the freezes must be covered by the ones the person was judged on, else 409 with the freezes now in force | `scheduler.Evaluate` (`OverrideFreeze`, `Overrode`, `FreezesUnread`), `scheduler.FreezesCovered`, `SameFreeze` | **Automated:** `scheduler.TestFO_TheGateOverridesAFreezeForTheStartsThatMay`, `scheduler.TestFO_AnOverrideLetsNoOtherGateThrough`, `scheduler.TestFO_AnOverrideCoversOnlyWhatItNames`, `api.TestFO_AServiceAccountsStartCarriesNoOverride`, `api.TestFO_AWorkflowIsNotStartedThroughAFreeze` |
| FO-d | **Recorded with the run and announced** — `runs.freeze_override` (who, why, when, relation, every freeze), written by the one run writer at insert; a change-log row, an activity row and the alert `freeze-overridden`; a run parked by Queue policy keeps its override only while the freezes it named are the ones in force (a calendar by uid), announced at promotion | `scheduler.FreezeOverride`, `AnnounceFreezeOverride`, `promoteOne` | **Automated:** `scheduler.TestFO_AParkedOverrideIsHonouredWhileItsFreezeHolds`, `scheduler.TestFO_AParkedOverrideOutlivesMidnightUnderTheSameCalendar`, `api.TestFO_APersonsRunThroughAFreeze` |
| FO-e | **A freeze is judged where a run is taken** — a queued run is not claimed while the installation freeze or a freeze calendar of its agency holds, in the claim and both mirrors (workflow steps and overridden runs exempt); the scheduler's tick ends such a run as skipped with the reason; a running run is not touched; the local runner the same | `execspec.FreezeRuleSQL`, `runner.Claim`, `EligibleOnlineRunnerForRun`, `UnclaimableReason`, `Scheduler.EndFrozenQueuedRuns`, `calendar.ReadFreezesNow` | **Automated:** `runner.TestFO13_AFreezeStopsAQueuedRunAndTheTickEndsIt` (96 arrangements, the claim, both mirrors and the tick agreeing), `runner.TestFO13_TheWindowTheReasonAndARunningRun`, `runner.TestFO13_TheLocalRunnerTakesNothingAFreezeStops`, `scheduler.TestFO_TheFreezeReadersAgree` |

**Not promised, and why:**

- **An override is not a second person's approval.** One person holding both
  permissions on one grant starts the run; the record and the alert are how it
  is seen afterwards. Give Manage freezes to the people who set freezes, not to
  everyone who runs jobs.
- **A freeze does not stop a run already taken.** A run a runner holds when the
  freeze comes into force finishes, and so does a running workflow's next step.
- **A freeze read that fails admits.** The gate and the claim log a failed read
  and let the run through rather than stopping every agency's work on a
  database error.
- **The reason is free text.** It is recorded as written, masked like any audit
  text, and judged by nobody.
- **The tick ends a frozen queued run at its next pass**, not at the instant the
  freeze comes into force; no runner takes it in between.


## One owner per definition, and Cronomicon read-only to Git (2.6.0)

A job, a workflow or a schedule is **managed in Git** (a file of its agency's
repository, read-only in the app) or **built in the app**, never both, and a
name is one definition per agency (DS-1 to DS-10 in the plan). Until 2.6.0 an
agency could hold one name in both places, and a reference by name chose
between them by an order: making or removing one definition could change
which of the two a reference by name took (a workflow step, a sub-workflow
step, a composed job's schedule), with no edit to the reference. That order
is deleted within an agency. A step of a
workflow built in the app names its job by identity. Cronomicon reads an
agency's repository and never writes to one: Publish and "Give to an
agency…" are removed, and **Download files** hands a definition's files to a
person instead. Bastions are removed.

**Before the upgrade.** Run `cronomicon preflight` with the new image and keep
its output. Its 2.6.0 section lists the names an agency holds twice (2.6.0
does not start while there is one, and `preflight` exits 4), the workflow
steps the first start pins, what becomes of the built-in role `approver`, and
the bastion and host records the upgrade changes. For `approver` that output
is the only record: a migration writes no change-log row. Lines marked `!!`
need action first.

**Watch for it.** A file whose name the app holds is listed with its
repository's problems (Settings → Repositories) and by the notice
`git_sync_problems`. A workflow that runs two agencies' jobs is listed by
`workflow_spans_agencies`. Each workflow the first start pins is a change-log
row (category Workflows, actor `system`). A download writes nothing in the
database. Its trace is the request line (`GET /api/v1/jobs/<id>/download`,
`/api/v1/workflows/<id>/download`) in the process log, which has the path and
the peer address and not the person, and in your reverse proxy's access log.

| # | Control | Enforced by | Verification |
|---|---|---|---|
| DS-a | **One name, one definition** — a job's, a workflow's and a schedule's name is held once per agency, by a file of the agency's repository or by a definition built in the app. One predicate is the rule: never between two Git definitions; otherwise when both are the same agency's, or either is a definition the built-in agency built in the app (those names count against every agency's, as before). Every writer asks it: the composers' create, an edit that moves a definition to another agency, a restore from the recycle bin, and sync; the job and workflow writers ask again inside their write transaction. A definition in the recycle bin holds its name. A person is answered "name already in use" (the oracle rule: the answer does not say who holds the name, or where). Schedules also have a unique index on agency and name (migration `1890`) | `execspec.NameConflicts`, `NamePoolConflict`, `WorkflowNamePoolConflict`, `ScheduleNameConflict`; `ux_schedules_owner_name` | **Automated:** `api.TestDS2_TheAppRefusesANameItsAgencysRepositoryHolds` (each composer's create and the restore; another agency's file of the name is no conflict), `db.TestTheNameGuard` (the index) |
| DS-b | **A database that holds a name twice is not upgraded** — the start asks the same predicate of every pair of one definition built in the app and one file, recycle bin included, before it applies a migration of 2.6.0. On any pair it refuses to start, names up to ten, and leaves the database as it was. An empty owner is read as the built-in agency's, as the predicate reads it. One departure: a database older than 2.4.0 has no owner on its jobs yet, so it is first brought to 2.5.9's schema (`1870`) and asked there; refused, it stays at `1870` and the message says to start 2.5.9 on it. `preflight` lists the same pairs ahead of time, with what refers to each and which of the two it takes today, and exits 4 | `db.refuseNameCollisions`, `NameCollisions`, `ErrNameCollisions` (asked by `db.Migrate` before any migration of 2.6.0, so no caller migrates without it); `preflight/v260.go` | **Automated:** `db.TestTheNameGuard`, `TestTheNameGuardOnAnOlderDatabase`, `TestTheNameGuardReadsAnEmptyOwnerAsTheBuiltInAgencys`, `preflight.TestThe260SectionListsTheNamesHeldTwice`, `TestThe260SectionResolvesAsTheEngineDoes`, `cmd/cronomicon` `TestPreflightExitsFourWhen260WillRefuse`. **Operator:** run `preflight` against a copy of the database before the upgrade; exit status 4 means the start will refuse |
| DS-c | **A file whose name the app holds is not synced** — sync asks the predicate for each schedule, job and workflow file (jobs and workflows inside its transaction; a job file with no `metadata.name` by the name it is stored under). Such a file is left out and listed with the repository's problems (Settings → Repositories, the notice `git_sync_problems`); the sync is not marked partial and nothing is pruned for it. So a commit to a repository cannot put a second definition beside one built in the app, for a reference by name to fall through to | `gitlab` `heldByApp`, `JobYAML.StoredName` (`gitlab/sync.go`) | **Automated:** `gitlab.TestAFileWhoseNameTheAppHoldsIsNotSynced`, `TestANamelessJobFileIsJudgedByTheNameItIsStoredUnder` |
| DS-d | **No order between the sources within an agency, and nothing resolves differently** — a workflow step, a sub-workflow step, the composer's step check and a composed job's schedule each make one lookup by name in the agency; two answers refuse. `jobSource`, `onSource` and `?source=` are statements that must hold, not an order, and a `jobSource` that names neither source is refused by the composer. The tests keep verbatim copies of 2.5.9's lookups and compare every arrangement the rule allows; an arrangement it forbids must refuse | `workflow.resolveJobDefOn`, `loadChildWorkflow`, `api.stepJobRow`, `scheduleRefQuery`; `workflow.ValidateSteps` | **Automated:** `workflow.TestDS5_AStepsJobResolvesAsBefore`, `TestDS5_ASubWorkflowStepResolvesAsBefore`, `TestDS5_TheGridHoldsTheCasesThatMatter`, `api.TestDS5_TheComposerFindsAStepsJobAsBefore`, `TestDS5_AScheduleRefFindsItsScheduleAsBefore`, `workflow.TestAJobSourceThatNamesNoSourceIsRefused` |
| DS-e | **A step of a workflow built in the app names its job by identity** — a save gives a step sent by name the identity of the one job (or sub-workflow) its workflow's own agency holds, inside the write transaction, by the engine's own lookup. The first start of 2.6.0 does the same once for stored steps (one change-log row per workflow changed, actor `system`; the marker is written only when no write failed). A step that finds none, or more than one, stays by name and runs as it did. A pinned step runs that job and no other: a job made later under the same name is not picked up. The pin reads its result back as the engine reads it, and pins nothing where the two differ (a key in another letter case) | `workflow.PinJobSteps`, `PinStoredSteps` (marker `upgrade.2.6.0.pinSteps`), `pinnedAsMeant`; `api` `writeComposedWorkflow` | **Automated:** `api.TestDS3a_ASaveGivesAStepByNameItsJobsIdentity`, `workflow.TestDS3a_TheFirstStartPinsTheStoredSteps`, `TestDS3a_AGraphThePinCannotRewriteSafelyIsLeftAsItIs`, `preflight.TestThe260SectionListsTheStepsByName` |
| DS-f | **A workflow's stored steps are read in its own agency** — every check that asks whose a workflow is (an edit, a delete, the spanning check and its notice `workflow_spans_agencies`) reads a step by name as the workflow's own agency's job or workflow, or as nothing, as the engine runs it. Another agency's definition of the name gives that agency no authority over the workflow and takes none from its own administrators; a workflow none of whose steps resolve is its owner agency's to change. A revision restored is read in the workflow's agency, as an edit is. The three defects this closes are below | `api` `asStoredGraph`, `stepJobRow`, `requireComposeStepScopes`, `requireJoblessWorkflowOwner`, `workflowJobAgencies`; `notices.SpanningWorkflows` | **Automated:** `api.TestDS3a_AnotherAgencysJobOfANameIsNotRefusedOverAWorkflowItCannotSee`, `TestQ283_AStoredSubWorkflowStepByNameIsItsOwnAgencys`, `TestQ283_ARevisionRestoredIsReadInItsWorkflowsAgency`, `workflow.TestDS3a_TheCheckReadsAStepAsTheEngineDoes`, `TestDS3a_TheCheckFindsASubWorkflowAsTheEngineDoes`, `notices.TestAStepByNameIsItsWorkflowsAgencysJob` |
| DS-g | **A save tells nothing of another agency's names** — for anyone but a global administrator, a step of the graph being saved that names a job or a workflow by name is its workflow's own agency's, or it is unknown: 422 "step references unknown job" (or "unknown workflow"), the answer a name nobody holds gets, compared byte for byte. The same holds for the dry run, the cycle check (a graph of agency and name, never another agency's edges), an `ownerAgency` the caller does not compose in (a home that holds nothing) and a made-up `workflowUid` (judged by its identity alone). A caller with no agency in use is read among the agencies they compose in, and nowhere else | `api` `composeReach`, `composeReachOf`, `noAgencyHome`, `incomingHome`, `workflowRefGraph`, `graphHome` (`api/compose_home.go`, `workflow_compose_mount.go`) | **Automated:** `api.TestQ283_NoRequestTellsAnotherAgencysNameFromNobodys`, `TestQ283_AnotherAgencysNameIsUnknownNotForbidden`, `TestQ283_AComposerOfTwoAgenciesIsReadAmongTheirOwn`, `TestQ283_AnotherAgencysWorkflowsCloseNoCycle`, `TestQ283_ACallerWithNoHomeIsJudgedInTheWorkflowsOwnAgency`, `TestDS5_TheComposerFindsAStepsJobAsBefore` |
| DS-h | **Cronomicon never pushes to a repository** — it makes no commit and no push: `POST /schedules/publish` and `POST /agencies/{agencyId}/assign` are not registered, and the code that committed and pushed (`gitlab/publish.go`, `assign.go`, `commitfiles.go`) is deleted. The connection test asks the remote for its refs and nothing more, and a save accepts a token that can only read (`token_cannot_push` is gone). With the route went the check of the base commit that refused a publish over a branch that had moved: there is no write for it to guard. **Recommended:** give each repository a token with read access only, and replace one that can write; a compromised server, or a copy of its database with the KEK, then cannot change what an agency's repository says | `api/git_mount.go`, `gitlab.TestConnection`, `api` `requireAnsweringConnection` | **Automated:** `api.TestDownloadFilesIsARead` (both routes answer as routes that are not there), `TestEveryWriteRouteIsClassified` (neither is in its table, and a route with no class fails it), `gitlab.TestTestingAConnectionListsTheRemotesBranches`, `api.TestI3_GlobalsConnectionIsRefusedAndAnEditOfTheTokenAloneIsTestedAgain` (a read-only token is saved). No test scans the code for a push: that part is by inspection. **Operator:** on the Git host, confirm each repository's token cannot write |
| DS-i | **Seven permissions, and nobody's access changes** — the permission to publish (`publishSchedule`) is gone with its one route; `/capabilities` carries neither it nor `publishScheduleGlobal`, and a role `PUT` that still sends the key has it ignored. Migration `1900` settles the built-in role `approver`, which differed from `operator` by that permission alone, judged against `operator` as it is now: removed where nothing names it; its grants and service accounts moved to `operator` where the two grant the same; kept as an ordinary role where an administrator changed one of them. A role is matched as sign-in matches it, white space included | migration `1900_publish_removed`; `auth.PermissionNames`; `preflight/v260_readonly.go` | **Automated:** `preflight.TestThe260SectionSaysWhatTheMigrationDoesWithApprover` (nine cases, on schema `1870` and on `1410`: what `preflight` says against what the migration does, and what every grant and service account may do before and after), `auth.TestPermissionsOrIsCompleteOverEveryField` (seven), `api.TestRolesAreDataAndSeeded` (three built-in roles), `TestRoleLockoutFloors` (the ignored key) |
| DS-j | **Download files is a read, gated as the definition's detail** — `GET /jobs/{jobId}/download` and `GET /workflows/{workflowId}/download` answer whoever may read the definition; anyone else gets 404 with the body a definition that is not there gets. A job that a workflow's step runs is included only when the caller may read that job, by the detail's own rule; one left out is named in the zip's `README.txt`. Every file comes from the definition's own repository. The README names the secrets, variables and SSH keys the files refer to or are bound to in the app; no stored value is read for it | `api/download_mount.go` (`requireReadableJob`, `workflowReadable`, `mayReadJobOf`), `gitlab.Registry.Download` | **Automated:** `api.TestDownloadFilesIsARead`, `TestDownloadLeavesOutAJobTheCallerMayNotRead`, `gitlab.TestADownloadCarriesAJobWithWhatItNeeds`, `TestADownloadOfAWorkflowFollowsItsSteps` |
| DS-k | **A download reads the repository's objects, never the working tree** — each file is read from the clone's objects at the repository's synced commit. A symbolic link or a submodule is never followed: one inside a script's project directory is left out and named, and a path that is one is refused. A path that is not a clean path inside the repository (a backslash, a control character) is left out and named, because another agency's people unpack the zip; a tree with an entry named `..` or `.git` (in any letter case) is refused by the Git library's own walk (go-git 5.19), and the download with it. The zip's writer holds every entry to a clean path again itself (2.6.1). A handover's download (`?handover=1`, 2.6.1) holds only what is marked to be handed over and nothing of the repository's (HO-f below) One file is read where one is meant; only a script's project directory is copied whole. One download is bounded at 64 MiB, held against the files' recorded sizes before any content is read | `gitlab.ReadCommitTree` (`TreeRead.Budget`, `FileOnly`), `validateCommitPath`, `MaxDownloadBytes` | **Automated:** `gitlab.TestReadCommitTreeReadsFilesAndNeverFollowsALink`, `TestADownloadLeavesOutAnUnsafePath`, `TestADownloadReadsOneFileWhereOneIsMeant`, `TestADownloadIsRefusedWhereThereAreNoFiles`, `TestHO6_ACraftedTreeReachesNoFurtherThanTheZip` (a crafted tree through to the zip unpacked as `unzip` would), `TestHO6_ADownloadDuringASyncIsOfOneCommit` (a sync, and a re-clone, in the middle of a download), `TestHO6_TheZipHoldsItsOwnEntries` |
| DS-l | **A Git-owned job's environment names no reserved variable** — a job file's new `spec.env` is held to the composer's rule: no name in the `CRONOMICON_` namespace, which is where injected references and the run's own variables live. A refused or malformed value is an error in `cronomicon validate` and a warning at sync, where it is stored as none and the job still syncs | `gitlab` `JobYAML.StepDefaults` (`envref.ValidateOperatorEnv`) | **Automated:** `gitlab.TestDS8_SyncStoresAJobsEnvAndStepDefaults`, `TestDS8_ValidateHoldsAJobsNewKeys`, `api.TestDS8_AFileCanSayWhatTheEditorCan` |
| DS-m | **Bastions are removed** — migration `1880` deletes the bastion records and each host record's bastion, and resets the *verified* state of a host that was last tested through one. The local runner builds no hop, a bastion is neither scanned nor trusted, `/ssh/bastions*` are gone, and a host record written with `via` is refused (422). The server names no hop in any run's manifest. History stays readable: a secret use `bastion_auth`, the change log's Bastions rows. The pass that carries pre-2.3.0 host keys no longer carries a bastion's | migration `1880_bastions_removed`; `sshexec` (`dial`, `hostTrust`); `runner.CarryServerHostKeys` | **Automated:** `db.TestMigrate1880RemovesBastions`, `api.TestBastionsAreGone`, `sshexec.TestSSHExecutorDoesNotConnectToAnUnapprovedHost`, `preflight.TestThe260SectionListsWhatUsesABastion`, `TestThe260SectionReadsItsOldestSchema` |

### What the reviews of 2.6.0 found in a workflow's steps

Each was an authority or disclosure defect in code that read a step **by
name across agencies**. All three are fixed, and each fix has a test that
fails on the code as it was.

- **Another agency's job of a name locked an agency out of its own workflow,
  and let the other agency delete it** (the review of DS3a, finding 1). The
  edit and the delete authorize against the graph that is stored. They read a
  step by name among every agency's jobs. Where FIN's workflow named `ghost`
  and TAX then made a job `ghost`, FIN's administrator was refused the edit
  and the delete of FIN's workflow (403, naming TAX's scope). Where every step
  of FIN's workflow named only names TAX holds, TAX's administrator could
  delete FIN's workflow. The same defect stood for a sub-workflow step: FIN's
  workflow whose one step named a workflow only TAX holds was TAX's
  administrator's to edit and delete (found building DS4). Fixed in DS-f.
- **A save told a composer whether another agency holds a name** (question
  283, and the review of DS4, findings H1 and H2). A composer who named, by
  name, a job only another agency holds was answered 403 "compose is required
  on scope tax-hosts": a job of that name exists, and here is its scope. A
  name nobody holds was answered 422 "unknown job". The first fix left two
  ways round it: writing another agency as `ownerAgency` with no agency in
  use, and sending a made-up `workflowUid` beside a name. The cycle check
  also joined every agency's workflows by name, so another agency's edges
  could refuse a save and spell their names in the refusal. Fixed in DS-g.
- **A revision's restore was read with no agency** (the review of DS4, finding
  M1). Its steps by name were looked up across agencies, so a restore could be
  refused as a change of agency, and a global administrator told to repair
  could move the workflow to another agency where the same graph sent as an
  edit stayed put. Fixed in DS-f.

**What a global administrator still sees, and what identity still tells.** A
global administrator's save looks a name up across agencies, as before: a
repair names another agency's jobs by name. A step that names another
agency's job **by identity** keeps the answers it had: 403 on the scope the
job is on, 409 `crosses_agencies`, 403 "a repair". And a step sent with a
job's identity and the wrong name is told the pinned job's name. An identity
is not guessed; whoever holds one has been shown the job.

### A former bastion host, dialled directly

The upgrade refuses nothing (the owner's decision): a host record that was
behind a bastion is dialled directly afterwards. Where the hop was needed,
the run fails as unreachable. The other case is the one to check before
upgrading (the review of DS1, finding 1):

- **Host-key trust is by address.** A record's key is looked up under the
  address the record is dialled at. If another machine has that address in
  the runner's own network, the run reaches **that** machine. It passes
  host-key verification when the runner trusts that machine's key, and it
  runs there when the login is accepted. Private address ranges repeat
  between networks, so this is not far-fetched.
- **What `preflight` says.** Its 2.6.0 section lists every bastion record the
  upgrade deletes and every host record it will dial directly. It marks with
  `!!` each such host whose own address a bastion or a directly dialled record
  also uses. It lists the bastion addresses the local runner still trusts a
  key for: remove each under Runners → Local runner → Host keys unless a host
  record is dialled there. An agent's own `known_hosts` may hold them too.
- **What it does not do.** The migration does not supersede a ledger row, and
  `preflight` compares records with records: a machine at that address that
  no record names is not flagged. The owner's decision was that flagging is
  enough.

Give each such host a runner inside its network and bind the scope to it, or
change the record's address, before the upgrade.

**Not promised, and why:**

- **A download is not recorded.** It writes no change-log row and no Activity
  row: it is a read, like opening the definition's panel. Cronomicon's
  records do not say who took a definition's files (the process log's request
  line names no person).
- **A reader takes the files, not only a composer.** Anyone who can read a
  job can download its script's whole project directory at the synced commit:
  files beyond the script's body (roles, templates, variable files; a vaulted
  file in its encrypted form). They are files of the job's own agency's
  repository.
- **Nobody is told when an original changes.** The record of assignments is
  gone and a download leaves none. The files an agency commits are its own;
  nothing compares them with where they came from.
- **The built-in agency's leftover repository can be downloaded from.**
  Assignment refused it. A definition left in it is read at the commit it last
  synced, by whoever may read that definition.
- **Downloads are not rate-limited.** Each is built in the server's memory,
  up to the 64 MiB bound, for any reader of the definition.
- **Checked since 2.6.1:** a download while a sync or a re-clone of the
  repository is under way (one commit's rows and files, or a refusal), and a
  crafted tree followed through to the unpacked zip (DS-k). Not checked: the
  zip unpacked by every archive tool on a real machine.
- **A pinned step does not follow a recreated job.** A job or workflow deleted
  and made again under its name (in the app: purged and made again; in Git:
  its file removed, synced, and added again) has a new identity. The step
  fails until it is picked again in the editor. That is the point of the pin,
  and it is a change for a workflow whose steps were by name.
- **The order between the sources stays where a lookup crosses agencies.** Two
  agencies may hold a name, one in each source. A workflow with no agency, a
  global administrator's save, and the reaction routes that take a bare name
  still choose between the two there by 2.5.9's order
  (`SourceOrderAcrossAgencies`: the workflow's own source first; for a
  reaction route, the definition built in the app), so that no reference
  changes what it resolves to. The trigger route counts and refuses instead
  (409 `ambiguous_name`).
- **Two steps of one name with different `jobSource`** are one reference to
  the engine (the last decides) and two to the spanning check. Only the
  workflow's own agency can be counted wrongly. Older than 2.6.0, not changed.
- **A stored token that can write keeps working.** Cronomicon does not tell a
  read-only token from one that can push, and does not ask for the change.
  (The bot name and email of a repository were stored and read by nothing
  until 2.6.1, which dropped them: migration `1980`.)
- **Cronomicon has no bastion feature.** A host a runner cannot reach directly
  needs a runner inside its network. The agent's code still follows a hop that
  its own local inventory file names (unsupported and not documented); a
  certificate run is never offered to one.
- **A machine that shares a former bastion host's address** (above).
- **A Git schedule's `env`** is not held to the `CRONOMICON_` rule by sync or
  `validate`, where the composer refuses it. Older than 2.6.0; the new
  `spec.env` of a job is held to it.
- **Going back to 2.5.9 is lossy.** The bastion table comes back empty, the
  assignment records are gone, the permission to publish comes back held by
  `admin` alone, and grants moved from `approver` to `operator` stay there.

## A definition changes owner and stays itself, and GitHub webhooks (2.6.1)

A definition built in the app can be **handed over** to its agency's
repository, and one managed in Git **returned** to the app, keeping its
identity (its uid, and with it its runs, tags, notes, bindings, pause state
and reactions). Before 2.6.1 the only move was to delete and recreate. A
move is two acts by two parties: a composer's **mark** in the app, then the
repository's change (a file added, or removed), found by a sync. An omitted
`onSource` on a reaction now means the agency's definition of that name,
whichever owns it. A GitHub repository's push starts its sync.

**Before the upgrade.** Run `cronomicon preflight` with the new image and keep
its output. Its 2.6.1 section lists the files a 2.6.0 sync refused that 2.6.1
accepts (they start to sync, and their definitions to run, at the first sync;
read from each repository's stored problems, so it can over-report), the
kinds of file whose pruning comes back on, and the repositories on github.com
whose webhook moves to the GitHub route. The first start logs the same once.

**Watch for it.** A takeover ("Handed over") and a return ("Returned to the
app") are each a change-log row of the definition's agency (actor `git-sync`)
and an Activity row; a file that
changed what the app held is a warning in the repository's problems, naming
each `spec.` key. The notices `handover_waiting` (a mark waiting 14 days) and
`returned_to_check` (a definition kept in the app with something to check)
list what is pending.

| # | Control | Enforced by | Verification |
|---|---|---|---|
| HO-a | **A move is marked by whoever may delete the definition** — setting and withdrawing a mark, in either direction, takes Create jobs & workflows on the definition's agency, as its delete does; a mark records who set it and when. The read that tells the screens whether the caller may mark asks the same gate without writing a denial to the audit stream (it asks, it does not try) | `api` `moveGate`, `mayMark` (`moves_mount.go`); `auth.WithQuietDenials` | **Automated:** `api.TestHO2_AMarkIsSetAndWithdrawnAsADeleteIs`, `TestHO5_TheMoveReadSaysWhatTheScreensNeed`, `TestHO5_WhatIsClearedAndWhoMayMarkEachKind` |
| HO-b | **Only a marked definition is taken over, and only by its own agency's repository** — a file takes over a definition built in the app only when that definition is marked for a handover and the file is in the repository of the definition's own agency, under its name. A file carries no database identity: a copy committed to another agency's repository makes a new definition there, and claims nothing (question 284). With no mark, a file whose name the app holds is still refused (DS-c). The takeover keeps the app's last state as a final revision (read-only while the definition is managed in Git) and names each `spec.` key the file changes | `gitlab` `takeOver`, `compareTakeovers` (`handover.go`), `definition_moves` (migration `1920`) | **Automated:** `gitlab.TestHO2_NoMarkNoHandover`, `TestHO2_AnotherAgencysMarkIsNotThisRepositorys`, `TestHO2_AJobHandedOverStaysItself`, `TestHO2_AWorkflowAndAScheduleAreHandedOver`, `TestHO2_AFileThatReplacesAnAppEditSaysSo`, `TestHO2_TheFinalRevisionIsAState`, `api.TestHO2_AHandedOverDefinitionsRevisionsAreReadNotRestored` |
| HO-c | **A return keeps only what the app can hold, judged by the editor** — the mark is judged when it is set by the editors' own checks (a dry run that writes nothing), on what the definition's row holds; one the app cannot hold is refused its mark, saying what the file must stop saying. A file changed after its mark is still kept in the app, with a warning and the notice `returned_to_check` until it is saved in its editor (which runs every check); a definition with no app form at all is held back. A mark withdrawn while a sync runs fails that sync rather than delete the definition | `api` `returnJudgement`, `withComposeDryRun`; `gitlab` `planReturns`, `judgeReturn`, `returnDef` (`return.go`); `definition_moves.judged_digest` (`1940`), `definition_return_checks` (`1960`) | **Automated:** `api.TestHO3_AReturnMarkIsJudgedByTheEditor`, `TestHO3_AReturnMarkIsJudgedOnWhatARealSyncStored`, `gitlab.TestHO3_AJobKeptInTheAppStaysItself`, `TestHO3_AFileChangedAfterTheMarkIsKeptWithAWarning`, `TestHO3_AMarkedDefinitionWhoseFileIsRefusedStaysInTheApp`, `TestHO3_ThereAndBackAgain` |
| HO-d | **An omitted `onSource` resolves within the reaction's own agency** — a reaction that states no source names its own agency's definition of that name, whichever owns it, and never another agency's; a stated source is still a statement that must hold. Whether it was stated is kept (`reactions.on_source_stated`, `1950`) | `gitlab` `omittedOnSource`; `api` `omittedOnSource` (`reactions_mount.go`) | **Automated:** `api.TestHO4_AnOmittedOnSourceIsTheAgencysDefinitionOfTheName`, `TestHO4_AnOmittedOnSourceFindsItsOwnAgencysJobOfASharedName`, `gitlab.TestHO4_AnOmittedSourceOfADefinitionNewInTheSameSyncAndAgain` |
| HO-e | **A GitHub delivery is signed, and checked before its body is read** — `POST /api/v1/webhooks/github/{repoId}` takes a delivery whose `X-Hub-Signature-256` is the HMAC-SHA256 of the raw body under the repository's webhook secret (or the previous one, inside a rotation's overlap), compared in constant time. Before the body is read, a declared length over 25 MiB is 413 and a signature header absent or not of GitHub's shape is 401; the body must arrive within 30 seconds (408) and is read under 25 MiB. A wrong signature, an unknown repository and a repository not recorded as GitHub's are one 401, with the same read made; the GitLab route likewise refuses a GitHub repository (the repository's kind, `git_repos.kind`, migration `1970`, decides). Then the repository's Webhook Enabled setting (403). The body is never parsed: a sync fetches the configured branch whatever a delivery says. A repository is connected with no webhook secret, so it takes no delivery until one is made; Cronomicon never changes a hook at GitHub | `gitlab.Handlers.WebhookGitHub`, `Service.webhookSecrets`, `ValidateWebhookSignature`, `ValidateWebhookToken` (`gitlab/webhook.go`, `handlers.go`); `api` `limitBody` (`isGitHubDelivery`) | **Automated:** `gitlab.TestHO6_AGitHubSignatureIsVerifiedAsGitHubPublishesIt` (GitHub's published example), `TestHO6_AGitHubDeliveryIsCheckedBeforeItsBodyIsRead`, `api.TestHO6_AGitHubRepositorysPushStartsItsSync`, `settings.TestHO6_AWriteKeepsTheKindAndAGitHubRotationAsksNoGitLab` |
| HO-f | **The handover's download is what the marks say** — `?handover=1` holds the definition, which must be built in the app and marked (409 `not_marked`; 422 for one managed in Git), and each definition built in the app it uses that is marked as well, read in the download's one read transaction; nothing of the repository's. It is gated as every download is (DS-j) | `gitlab.Registry.Download` (`DownloadRequest.Handover`, `markedForHandover`) | **Automated:** `gitlab.TestHO6_AHandoverDownloadHoldsWhatIsMarkedAndNothingElse`, `api.TestHO6_TheHandoverDownloadThroughTheRouter` |
| HO-g | **A redirect is still not followed, and is named** — the guarded Git client refuses a redirect (SU-8); since 2.6.1 the Test's and the sync's message says so and names where it pointed (without its user part, query or the path git asked for), offering it as the repository's address only when it is on the same host | `gitlab` `redirectHint`, `withRedirectHint` (`redirect.go`), applied in `transfer` and `TestConnection` | **Automated:** `gitlab.TestHO6_ARedirectSaysWhatToDo` |

**Not promised, and why:**

- **A move is not atomic across the two sides.** Between the mark and the
  sync that finds the file (or its absence), the definition is what it was.
  An edit made in the app after its files were downloaded is replaced by the
  file at the takeover (the panel and the editor say so; the takeover names
  the keys that changed). A revert of a handover's commit removes the file
  without a return mark, and the sync deletes the definition, as it deletes
  any whose file is removed: undo a handover with a return.
- **The unauthenticated GitHub route does work before it can refuse.** A
  well-shaped forged signature header with a real body makes the server hash
  up to 25 MiB (twice inside a rotation's overlap) before its 401; the sender
  pays for the upload. There is no rate limit on either webhook route; put one
  in the reverse proxy if it matters.
- **At the upgrade a github.com repository's deliveries move route.** A hook
  or relay that posted `X-Gitlab-Token` to `/webhooks/gitlab/{id}` for one is
  refused afterwards; `preflight` names each such repository.
- **A repository whose token may only read cannot have its GitLab hook
  updated by a rotation.** The form offers a rotation that leaves the hook to
  be set by hand.
- **Going back to 2.6.0 is lossy.** The marks, the record of what a return
  left to check and each repository's kind are dropped; a definition moved
  stays where it went; the bot columns come back with their defaults.

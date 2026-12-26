# Upgrading Cronomicon

This page collects what to know before you move an installation to a newer release. The [README](README.md) covers a first deployment. The [administrator manual](https://cronomicon.io/docs/administrator-manual.html) (§8.7, also in the app under **Help**) has the full steps for each release, and the [CHANGELOG](CHANGELOG.md) lists everything that changed.

## Before you start

- **Coming from a release before 2.5.1? That upgrade is one-way.** Read [From a release before 2.5.1](#from-a-release-before-251-including-223) before anything else.
- **Migrations run automatically and cannot be rolled back.** The new version converts the database at its first start. The only way back is a snapshot taken before the upgrade.
- **Run `preflight` with the new image first.** It reads the existing database without changing it and lists, for this installation, what the upgrade will stop, move or change. Lines marked `!!` need action before you upgrade. You can run it while the old server is still up:

  ```bash
  docker run --rm -v cronomicon-data:/var/lib/cronomicon ghcr.io/resetsmith/cronomicon:2.7.3 \
    preflight -db /var/lib/cronomicon/cronomicon.db
  ```

- **Upgrade every runner with the server.** The server refuses agents that speak an older protocol version.
- **Read the notes below** for every release between the one you run and the one you are moving to.

## The upgrade procedure

1. **Snapshot the data.** Stop the container and archive the volume:

   ```bash
   docker stop cronomicon
   docker run --rm -v cronomicon-data:/data:ro -v "$PWD":/backup busybox \
     tar czf /backup/cronomicon-before-upgrade.tgz -C /data .
   ```

2. **Start the new version.** Remove the old container (`docker rm cronomicon`) and run the `docker run` command from the README's [Step 3: Start the container](README.md#step-3-start-the-container) with the new version tag.
3. **Confirm** that `/readyz` returns 200 and `/version` shows the new version.
4. **Upgrade your runners** to the same version.

To roll back, restore the volume from the archive and start the previous version. Anything changed since the snapshot is lost.

After an upgrade, a global administrator should read the **Notices** page, which lists by agency anything that needs a person.

## Notes by release

### To 2.7.3 from 2.7.2

A change of image with one migration, `2040_workflow_steps` (schema v2040), which applies itself at the first start: it adds two columns and changes no run already recorded. **Take a snapshot first**: it is the only way back to 2.7.2, which must not be started on a database 2.7.3 has opened. No `preflight` section, and the runner protocol stays 15, so agents need no upgrade. See the administrator manual's [From 2.7.2 to 2.7.3](documentation/administrator-manual.html#upgrade-2-7-3).

Two things act differently:

- **A step that someone stops is not tried again**, whatever its retries. Before, the next try started. That includes *Stop all queued*, stopping runs while revoking an SSH key, and a sub-workflow in which someone stopped a step or whose run someone cancelled. A step that fails by itself is tried again as before.
- **Cancelling a scheduled workflow ends it at once.** Before, a step that failed after the cancel could still be tried again. A job already running is left to finish.

What people will notice:

- **A workflow run's page tells the whole story of a step.** A retried step shows how its last try ended, where one that failed and then succeeded stayed red; a step someone stopped says who; a sub-workflow's box has a status, and its own run names the workflow it was part of. For runs from before the upgrade, retried steps still show the first try.
- **A runner's host-key lists show five rows and scroll**, problems first, with a filter. In a list filled in by hand, every line reads *Not approved here* and so counts as a problem.
- **The line at the top of the Dashboard and of All agencies counts a workflow that was cut off once**, not again for each of its jobs. *Failed (24h)* still counts every failed run, so it can show more.
- **A Dashboard left open while the server is down says it could not check**, where it went on saying all was healthy. Expect it during the upgrade itself; it clears when the server answers.

The upgrade is itself a restart: a workflow it cuts off is marked failed and sends an alert, so upgrade when none is running.

For scripts, dashboards and monitors:

- In a workflow run's step graph, a retried step's `id` is its last try's run (it was the first's).
- `presentInFile` is absent on an approved host key that a truncated `known_hosts` report does not show (it was `false`).
- The API description now gives every answer to starting a job or workflow. The answers are the same, but a client generated from it gets new types for them.

### To 2.7.2 from 2.7.1

A change of image with two migrations (schema v2030), which apply themselves at the first start; no `preflight` section, and the runner protocol stays 15, so agents need no upgrade; one that is not upgraded goes on without a reason for a run its timeout ended (below). See the administrator manual's [From 2.7.1 to 2.7.2](documentation/administrator-manual.html#upgrade-2-7-2).

2.7.2 makes the app say each thing one way. Nothing a job does changes. What people will notice first:

<!-- old-words -->
- **The permissions are named differently on screen.** *Trigger jobs* is now **Run jobs**, *Kill jobs* is **Stop and pause**, *Configure app* (or *application*) is **Configure**, *Manage roles* (or *roles & access*) is **Manage access**, and *Manage env vars* is **Manage variables & secrets**. A message that asked for *Compose* names **Create jobs & workflows**, as the role editor does. What each allows, the API keys and your roles are unchanged.
<!-- /old-words -->
- **Times.** Each person picks a 24-hour (the default) or 12-hour clock in the account menu. Most tables and panels show a date and time where they said "3 hours ago". Every date-and-time field (Run later, a schedule's active period, a service account's expiry, the Activity range) is read in the **application's timezone**, which is named beside it, where most were read in the browser's. What was saved before is an instant and does not move.
- **A job whose last run warned reads Warn**, under its own tab on Jobs, and no longer counts as Failed.
- **A job's panel is laid out anew.** It opens with the last run in its result's color, the last 20 runs (as bars or a line, each person's choice) and the next run; the setup and the recent runs are below. *Analytics* and *Where it is managed* (the job's file, and handing it over or keeping it in the app) are folded until someone opens them. **Every other expanded row has the same layout**: workflows, scopes, agencies, runners, schedules, scripts, variables, secrets, SSH keys and History's runs. Nothing was taken out of them; the buttons are at the top right, and a workflow's or a schedule's move to or from Git is under *Where it is managed*. A section with nothing set, or at its default, is one line until it is opened (*Tags: None*), and the buttons are worded alike: *Edit in Composer*, *⚙ Settings*, *Edit groups*, *Edit cap* and *Edit Vault paths* are all **Edit** on their section.
- **Checking a reference no longer tells of other agencies.** `POST
  /references/validate` answers `not_found` for a secret, variable or SSH key of
  an agency the caller does not read, where it could answer `out_of_scope`; a
  script's scan lists its own agency's names only.
- **An agency's own people may change what its scripts declare.** Anyone who holds *Manage variables & secrets* on an agency (its administrators, unless you changed the roles) may set the secrets, variables and SSH key files its scripts declare, and every job that runs such a script receives them. Until now only a global administrator could. They could already add the same to each job; now they may also take away what a global administrator declared on a script. A run still receives its own agency's rows only.
- **Scripts take tags and declared references again.** On the Scripts page, saving either answered "script not found" for a script of an agency's repository, which since 2.5.3 is every script.
- **How a run was started has one set of words**: *Schedule*, *Manual*, *Reaction*, *Workflow step*, *Token or file* (was *Webhook*) and *Setup run*.
- **A failed job says which workflow it is part of**, on the Dashboard, in History and in its alert, whose body has a new `Workflow:` line. Subjects are unchanged, so mail filters keep working.
- **Reasons are said in words**, not as codes, on every screen; in most places, hover one for the code. **A job's alert has a new `Reason:` line** in its body where Cronomicon knows why the run ended (its runner was lost, a restart cut it off, it ran past its timeout, it was refused what it needed). For a timeout on an agent, upgrade the agent. Subjects are unchanged.
- **The Dashboard may ask for attention where it said all was healthy.** It lists a workflow that failed with no failed job to show for it, the same ones the new alert below is sent for.
- **A waiting run reads Queued in History**, not Running, and is a choice of its own in the Result filter.
- **The columns and the filter named User, By and Trigger are Triggered By.**
- **One new alert.** A workflow that fails because a step never started (its job was already active, is disabled, no runner took it in time), or that Cronomicon stopped following (a restart cut it off, it ran past 24 hours, or a step was still running well past its timeout), used to tell nobody. Alert rules for *Job fails* (or `any`) whose target is **All Jobs** now get one message for the workflow, with the reason: `[Cronomicon] nightly-load FAILED`. A rule that names one job does not. A step that ran and failed has its job's alert, as before, and the workflow adds none.
- **Fewer false "did not run" alerts, and a few more *skipped* runs.** A schedule that rightly did not start its job, because the job was still running, could be reported as missed, and so could a start that was due just before its schedule was added or changed. (One made in the first minute after the upgrade can still be, once.) Each schedule a running job holds back now leaves at least one *skipped* run a day.
- **The upgrade is itself a restart.** The first start of 2.7.2 sends that alert for each workflow the upgrade cut off. Upgrade when no workflow is running, or expect the messages; a job that the local runner was running sends its own as well, as it did before.

Check these after the upgrade:

- **If the environment sets `CRONOMICON_VAULT_ADDR`**, open Settings → Installation secret store. The card now shows the stored connection and says which one is in force: the environment's is in force only when an AppRole (`CRONOMICON_VAULT_ROLE_ID` and `CRONOMICON_VAULT_SECRET_ID`) is set beside the address. With the address alone it is ignored, as before; the card and a start-up warning now say so. Before 2.7.2 the card showed the environment's address as if it were stored, and saving the card stored it, so the stored address may not be the one you expect.
- **If reactions use a long minimum interval**, read Notices. The interval is measured from the reaction's last fire, which is deleted with the runs, so an interval longer than the *Run History* window (Settings → Audit & Compliance) does not hold. The save judged this against `CRONOMICON_RETENTION_RUNS_DAYS`, not the stored window that the clean-up uses. Now it uses the stored one, a sync warns, and the notice `reaction_interval_unanchored` lists what is left. An editor refuses to save such a reaction until its interval is shorter or runs are kept for longer.

For scripts, dashboards and monitors:

- `GET /api/v1/jobs` answers `status: "warning"` for a job whose last run warned (it was `danger`), so `?status=danger` no longer lists it.
- A workflow run that a service account started, deferred ones included, is `triggerKind: "webhook"` (it was `manual`). Migration 2030 relabels past ones by their actor, `svc:…`, so the runs of a person whose sign-in begins with `svc:` would be relabelled too. Going back to 2.7.1 does not undo it.
- `PUT /api/v1/me/preferences` keeps a field that is left out, matches field names exactly, and refuses a body that names none (422). A script that sent `{}` to clear the default agency sends `{"defaultAgencyId": null}`.
- `GET /api/v1/settings/vault` returns the stored connection whichever is in force, and the new read-only `source`, `environmentAddr` and `environmentNamespace`.
- `statusReason` keeps its codes; `statusReasonText` beside it holds the words, where they differ. A script that reads an alert's **body** should expect the `Reason:` and `Workflow:` lines.
- The metric `cronomicon_schedule_publishes_total` is gone (it had not moved since 2.6.0). An alert rule with `absent()` on it would fire.

Going back to 2.7.1 drops each person's clock choice.

### To 2.7.1 from 2.7.0

A change of image with one migration, `2010_definition_renames` (schema v2010), which applies itself at the first start and changes no definition; no `preflight` section, and the runner protocol stays 15. See the administrator manual's [From 2.7.0 to 2.7.1](documentation/administrator-manual.html#upgrade-2-7-1).

2.7.1 adds **renaming a job or workflow built in the app** (Rename… on its panel), and makes **renaming a scope or an SSH key** move what names it. Three things to know:

- **Going back to 2.7.0 loses the rename records.** The down migration keeps every definition's current name but drops the names it had before and its *renamed* revisions. After it, a run made under an old name is found by that name only.
- **A scope's or a key's rename does more, and can be refused.** Through the API, `PATCH /api/v1/scopes/{scopeId}` with a new `scope` and `PUT /api/v1/ssh/credentials/{credentialId}` with a new `label` now move what the agency holds under the old name (variables, secrets, key bindings, waiting runs) and are refused while a run on the scope, or using the key, is running (409 `scope_busy`, `key_busy`), and when job files of a repository name it unless the body says `gitFilesChanged: true` (409 `git_files_named`). A key binding with no variable name of its own is given the old label as one, so its script keeps reading `CRONOMICON_KEY_<old label>`. A script that renamed scopes or keys through the API should send `gitFilesChanged` where it expects Git files to name them. Such an edit is one transaction with the rename, so a refusal leaves the rest of the edit unsaved too; a script that sends `nameAsRead` or `labelAsRead` is refused (409 `renamed_since_read`) when the item was renamed after it read it.
- **A trigger by an old name stops working at the rename.** After a rename, a service account that calls the old name is answered 404, as for a name nobody holds. Before you rename a job or workflow that pipelines call, point them at the new trigger by identity (`POST /api/v1/trigger/jobs/by-uid/{uid}`, `/trigger/workflows/by-uid/{uid}`), which no rename changes.

### To 2.7.0 from 2.6.2

A change of image with one migration, `2000_target_groups` (schema v2000), which applies itself at the first start and changes no existing job or run; no `preflight` section, and the runner protocol stays 15, so agents need no upgrade. The migration adds a column to `jobs` and one to `runs` for **target groups**: a job may now name inventory groups of its scope as its target (the composer's *Target groups*, `spec.target_groups` in Git), and every run of it is limited to them. Going back to 2.6.2 drops the two columns: a job that named groups then runs on its whole scope, so give such a job a target host, or pause it, first.

One more thing changes what people see. **A run's log names the secret behind a masked value**: `[REDACTED:DB_PASSWORD]`, or `[REDACTED:key deploy]` for an SSH key, where it said `[REDACTED]`. Every stored secret and key that a run's log is masked against is named, also one the run was not given and one the administration agency owns, so a person who can read a run can now see the *name* (never the value) of an administration-agency secret whose value appears in that run's output. If the names of the administration agency's secrets are themselves sensitive, rename them before you upgrade. A value with no name stays `[REDACTED]`, logs written before the upgrade are not rewritten, and the audit stream is unchanged. A tool that looks for the exact text `[REDACTED]` in a run's log should look for `[REDACTED` instead. The runs API masks what was typed for a run the same way: `overrides.env` and `overrides.ansibleExtraVars` on `GET /runs` and `GET /runs/{traceId}` now read `[REDACTED:<name>]` where a value is a stored secret's (they were returned as typed), so a script that reads typed values back from the API gets the masked text; the stored record is unchanged. On the runs list (`GET /runs`), a run that binds a secret held outside Cronomicon (Vault, OpenBao, AWS) has every typed value read `[REDACTED]`, plain ones included, because the list does not read the store; a script that needs those values reads the single run (`GET /runs/{traceId}`).

**A runner that uses its own inventory now refuses a shell run that names a target.** Such a runner resolves a scope to every host its inventory lists, and it never applied a job's target host or the hosts picked in the Run dialog to a shell run (Bash, Perl, PowerShell, Python): before 2.7.0 those runs went to the whole scope. From 2.7.0 a shell run that names a target host, hosts or groups is refused there (409 `target_local_inventory`) instead. Before you upgrade, look for shell jobs with a target host or groups whose scope is served by such a runner. For each one, add a scope to the runner's inventory file that lists only the hosts the job is meant for and point the job at it, or remove the job's target if it really is meant to run on every host, or run it as Ansible. Ansible runs are not affected: they receive the target as `--limit`. Bind the segment's scopes to the runner (Scopes → bound runners), so that no other runner takes their runs and the runner takes no run of a scope its file does not list; Cronomicon does not route a run by what a runner's file holds. The notice `local_inventory_unbound_scopes` lists an agency's scopes that name no runner while it has such an agent.

See the administrator manual, [From 2.6.2 to 2.7.0](https://cronomicon.io/docs/administrator-manual.html#upgrade-2-7-0).

### To 2.6.2 from 2.6.1

A change of image. 2.6.2 changes screens only: no migration, no `preflight` section, and the runner protocol stays 15, so agents need no upgrade. Two things people will notice: **Edit** and **Delete** for a variable, a secret, an SSH key, a scope, an agency and a schedule moved from the row to a strip at the top of the item's expanded row (open the row to edit or delete), and working in the administration agency the sidebar leaves out the pages that could only say it runs nothing. See the administrator manual, [From 2.6.1 to 2.6.2](https://cronomicon.io/docs/administrator-manual.html#upgrade-2-6-2). From 2.5.8 or earlier, the 2.6.1 note below applies to 2.6.2 as well: read it first.

### To 2.6.1 from 2.5.8

> [!IMPORTANT]
> **2.5.9 and 2.6.0 were not released on their own: 2.6.1 carries them.** If you run 2.5.8, read all three notes below. Run `preflight` first and keep its output: it reports all three releases in one pass, and for the built-in role `approver` it is the only record of what the upgrade did. The runner protocol stays 15, so a 2.5.8 agent serves a 2.6.1 server.

**2.6.1: files a 2.6.0 sync refused are accepted.** Three kinds of file are now synced: a `scheduleRef` to a schedule built in the app, a schedule with an interval or a start and no cron, and a reaction with no `onSource` that names a definition only the app holds (an omitted `onSource` now means the agency's definition of that name, whichever owns it). Each such file starts to sync at the first sync after the upgrade: its definition appears and its schedules begin to fire, and its repository's pruning of that kind comes back on. `preflight` lists them. Every repository on github.com is recorded as GitHub's, and its webhook deliveries are taken only at the new GitHub route, signed with its webhook secret; `preflight` names each. See the administrator manual's [*From 2.6.0 to 2.6.1*](https://cronomicon.io/docs/administrator-manual.html#upgrade-2-6-1).

**2.6.0: one owner per definition, and Cronomicon does not start while an agency holds a name twice.** A job, a workflow or a schedule is managed in Git or built in the app, never both, and a name is one definition per agency. A database where an agency holds a name both in the app and in a file of its repository is refused at start and left as it was; `preflight` exits with status 4 and lists each pair. Resolve them on the release you run now, then upgrade. Bastions are removed, and nothing is refused for them: a host that was reached through one is dialled directly afterwards, so put a runner inside each such network and bind the scope to it before you upgrade. On 2.5.8 the **Notices** page lists what still uses a bastion. There are seven permissions: the permission to publish is gone, and `preflight` says what becomes of the built-in role `approver`. Cronomicon no longer pushes to a repository, so a repository's token needs read access only. See [*From 2.5.9 to 2.6.0*](https://cronomicon.io/docs/administrator-manual.html#upgrade-2-6-0).

**2.5.9: freezes become their own permission, Manage freezes**, given to the built-in `admin` role only. Until now compose set an agency's freeze calendars and configureApp on every agency the installation freeze; other roles lose that. `preflight`'s 2.5.9 section lists every grant that loses something, and **Settings → Users & Access → Roles** gives the permission back where it belongs. A run waiting for a runner when a freeze comes into force is no longer started; it is ended as skipped, with the reason. See [*From 2.5.8 to 2.5.9*](https://cronomicon.io/docs/administrator-manual.html#upgrade-2-5-9).

### To 2.5.8

**An installation still on 2.5.4 or earlier with an agency secret store connected goes through 2.5.6 or 2.5.7 first.** 2.5.8 drops the columns that held such a connection's AppRole credential before 2.5.5, and only the start-up pass of 2.5.5 to 2.5.7 moves it to where 2.5.8 reads it. Where a connection was never moved, 2.5.8 refuses to start, changes nothing and names the agencies; `preflight` reports the same ahead of time and exits with status 4.

SSH certificates start off on an upgraded installation (a global administrator turns them on in **Settings → General**), and the runner protocol stays 15. An Ansible or Terraform run's `ssh` offers the agent account's own `~/.ssh` keys, which no setting stops; with that limit, a runner enrolled from now on starts with *Allow keys kept on this runner* off. See [*From 2.5.7 to 2.5.8*](https://cronomicon.io/docs/administrator-manual.html#upgrade-2-5-8).

### To 2.5.7

**Run `preflight` first, and upgrade every runner with the server.** A job that uses Ansible Vault now decrypts only with the password it names (`spec.vault_password_secret`, or the composer's *Ansible Vault password*), delivered to each run; the runner's own password file is no longer read, and a job that names none fails. With `CRONOMICON_SECRETS_INJECTION_ENABLED` off, a job that names a Vault or a become password is refused instead of running without it. The runner protocol is 15, so a 2.5.6 runner is refused until it is upgraded. `preflight` lists, for this installation, the jobs that will fail and why. See [*From 2.5.6 to 2.5.7*](https://cronomicon.io/docs/administrator-manual.html#upgrade-2-5-7).

### From a release before 2.5.1, including 2.2.3

> [!CAUTION]
> **This upgrade is one-way: back up before you start it.** The first start of any release from 2.5.1 onward re-encrypts every stored secret, SSH key and sealed setting so that each value is bound to its own row. After that, **the release you came from cannot open them**: starting it again on the same data leaves every secret, key, repository token and Vault credential unreadable. The only way back is the snapshot from the procedure above, and anything changed since is lost.

From 2.2.3 the upgrade has several steps, some of them before you stop the old server; the administrator manual's [*Upgrading from 2.2.3*](https://cronomicon.io/docs/administrator-manual.html#upgrade-2-5-1) lists them. Run `preflight` before anything else: it lists what stops or moves at the first start. Git jobs on an agency's scope stop running until each agency has its own repository, and an agency's shell jobs need an agent of that agency. Versions 2.3.x, 2.4.x, 2.5.0 and 2.5.1 were development builds and were not published as releases.

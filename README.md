<h1 align="center">
  <img src="assets/cronomicon-logo.png" alt="Cronomicon: ancient rites of scheduling, made easy" width="440">
</h1>

<p align="center">
  <img src="assets/cronomicon-demo.gif" alt="Cronomicon in action: the Dashboard, the Jobs catalog, starting a run from the Run dialog, switching between light and dark mode, the run landing in History, and a workflow's step graph" width="900">
</p>

<p align="center">
  <a href="CHANGELOG.md"><img src="https://img.shields.io/badge/version-2.6.1-blue" alt="Version 2.6.1"></a>
  <a href="https://cronomicon.io/docs/"><img src="https://img.shields.io/badge/docs-cronomicon.io-blue" alt="Documentation"></a>
  <a href="https://github.com/ResetSmith/cronomicon/pkgs/container/cronomicon"><img src="https://img.shields.io/badge/image-ghcr.io-blue" alt="Container image"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-blue" alt="License: Apache-2.0"></a>
</p>

Cronomicon is a self-hosted **script orchestrator**. It schedules and runs Bash, Ansible, PowerShell, Perl and Python jobs across your servers from a single web console, and records every run: who or what started it, where it ran, what it printed and how it ended.

It is built for teams that have outgrown crontabs scattered across hosts. Several departments can share one installation, each running its own jobs on its own networks under its own credentials, without seeing each other's work.

Cronomicon runs as **one Go binary with one SQLite database**. There is no message broker or separate database server to operate. Jobs are executed by **runners**: the server itself can run shell jobs over SSH (the *local runner*), and **agents** you install extend execution into isolated networks and to local toolchains.

**Highlights**

- **Six ways to start a run.** A schedule, a click, a Git push, an API call, another run finishing, or a file arriving.
- **Workflows.** Chain jobs in sequence or in parallel, branch on results, pass values between steps and reuse common sequences.
- **Definitions in Git or in the app.** Keep jobs as reviewed YAML in a Git repository (GitLab or GitHub), or build them in the browser. Each definition has one owner, both kinds run the same way, and a definition can move from one to the other and keep its history. Cronomicon only reads the repository.
- **Departmental access control.** Access comes from your directory groups, scoped per department, with roles you can edit.
- **Secrets by reference.** Jobs name the secrets they need; values are injected at run time from an encrypted store, HashiCorp Vault / OpenBao or AWS Secrets Manager, and masked in every log.
- **Distributed runners.** Agents inside isolated networks pick up only their own department's work, and install with one command.
- **Operational visibility.** A live dashboard, searchable history with live log tailing, an audit trail, Prometheus metrics, and notifications by email or [Apprise](https://github.com/caronc/apprise).

## Contents

- [Try it locally](#try-it-locally)
- [Deploying Cronomicon](#deploying-cronomicon)
  - [What you need](#what-you-need)
  - [Option 1: Deploy the published image](#option-1-deploy-the-published-image)
  - [Option 2: Build your own image](#option-2-build-your-own-image)
  - [Adding runners](#adding-runners)
  - [Upgrading](#upgrading)
- [How Cronomicon works](#how-cronomicon-works)
- [Features](#features)
- [Defining jobs as code](#defining-jobs-as-code)
- [Documentation](#documentation)
- [API and automation](#api-and-automation)
- [Known limitations](#known-limitations)
- [Building from source and contributing](#building-from-source-and-contributing)
- [Troubleshooting](#troubleshooting)
- [License](#license)

## Try it locally

To look around before planning a deployment, run the published image in **demo mode**. It skips single sign-on and loads sample data:

```bash
docker run --rm -p 127.0.0.1:8080:8080 \
  -e CRONOMICON_DEV_AUTH=true \
  -e CRONOMICON_DEV_SEED=true \
  -e CRONOMICON_COOKIE_SECURE=false \
  ghcr.io/resetsmith/cronomicon:2.6.1
```

Open <http://localhost:8080> and choose **Developer login**. The data disappears when the container stops.

> [!WARNING]
> Demo mode gives administrator access to anyone who can reach the port. Keep it bound to `127.0.0.1` as shown, and never enable `CRONOMICON_DEV_AUTH` in a real deployment.

## Deploying Cronomicon

Cronomicon ships as a container image. You can pull the published image (Option 1) or build the same image yourself from this repository (Option 2). Either way, the result is one container, one persistent volume, and a reverse proxy in front of it.

```text
 browser ──HTTPS──▶ reverse proxy ──▶ cronomicon :8080 ──▶ volume: /var/lib/cronomicon
                    (TLS, sign-in)          │               (database, logs, backups)
                                            └──▶ your servers over SSH, or via runner agents
```

### What you need

| Requirement | Notes |
|---|---|
| A Linux host with Docker | The published images are `linux/amd64`. Any runtime that runs OCI images works; the examples use Docker. |
| Persistent storage | One volume at `/var/lib/cronomicon` for the database, run logs and local backups. |
| HTTPS and sign-in | Either a reverse proxy that authenticates users and passes their identity in headers (**trusted-header** mode, the default), or an OpenID Connect provider such as Keycloak, Entra ID or Okta (**OIDC** mode). |
| A directory group for administrators | Used once, to create the first administrator. |
| An encryption key | A 32-byte key that encrypts stored secrets. You generate it in Step 1. |

In **trusted-header mode**, your proxy signs the user in (for example with Authelia, Authentik or oauth2-proxy) and forwards `Remote-User`, `Remote-Email`, `Remote-Name` and `Remote-Groups`. Cronomicon accepts these headers only from the proxy addresses you list. In **OIDC mode**, Cronomicon redirects users to your identity provider itself and reads their groups from the `groups` claim.

### Option 1: Deploy the published image

Every release publishes four images to the GitHub Container Registry. They are public, so no registry login is needed.

| Image | Purpose |
|---|---|
| `ghcr.io/resetsmith/cronomicon` | The server: API, scheduler and web interface |
| `ghcr.io/resetsmith/cronomicon-runner` | Runner agent for Bash, Perl, PowerShell and Python over SSH |
| `ghcr.io/resetsmith/cronomicon-runner-fat` | Runner agent with Ansible and Git installed |
| `ghcr.io/resetsmith/cronomicon-validate` | `cronomicon validate` for a CI pipeline that checks a definitions repository ([`backend/deploy/ci-validate-template.yml`](backend/deploy/ci-validate-template.yml)) |

Each image is tagged with its full version (`2.6.1`), its minor version (`2.6`) and `latest`. **Pin the full version** in production so that upgrades happen only when you choose.

**Verifying a release.** Since 2.5.3 every image carries a build-provenance attestation and a signed SBOM, made by this repository's release workflow from the tag's commit, and the GitHub Release carries each image's SBOM and Trivy report and the source's `govulncheck` and `npm audit` reports. With the [GitHub CLI](https://cli.github.com/):

```bash
gh attestation verify oci://ghcr.io/resetsmith/cronomicon:2.6.1 --repo ResetSmith/cronomicon
gh attestation verify oci://ghcr.io/resetsmith/cronomicon:2.6.1 --repo ResetSmith/cronomicon \
  --predicate-type https://spdx.dev/Document/v2.3          # the SBOM
gh attestation verify cronomicon-docs-2.6.1.zip --repo ResetSmith/cronomicon
```

Each release's notes, SBOMs, scan reports and docs zip are on the [Releases page](https://github.com/ResetSmith/cronomicon/releases), and every attestation the release workflow has made is listed on the repository's [attestations page](https://github.com/ResetSmith/cronomicon/attestations). The scan reports are as of the release; scan the image again for what has been found since.

#### Step 1: Prepare the host

Create a volume for Cronomicon's data and a directory for its configuration:

```bash
docker volume create cronomicon-data
sudo mkdir -p /etc/cronomicon
```

Generate the encryption key (the KEK) and store it where only the container's user can read it. The server runs as UID 65532 and refuses to start if the key file is readable by other users.

```bash
openssl rand -base64 32 | sudo tee /etc/cronomicon/kek >/dev/null
sudo chown 65532:65532 /etc/cronomicon/kek
sudo chmod 0400 /etc/cronomicon/kek
```

> [!IMPORTANT]
> Back up the key somewhere separate from your database backups. Without it, stored secrets cannot be decrypted, and a lost key cannot be recovered.

#### Step 2: Write the configuration

Create `/etc/cronomicon/cronomicon.env`. For **trusted-header mode**:

```ini
CRONOMICON_AUTH_MODE=trusted-header
# The address or network of your reverse proxy. The server refuses to start without it.
CRONOMICON_TRUSTED_PROXIES=10.0.0.5/32
CRONOMICON_COOKIE_SECURE=true
CRONOMICON_KEK_FILE=/run/secrets/cronomicon_kek
# First deploy only: members of this directory group become administrators.
# Removed again in Step 5.
CRONOMICON_BOOTSTRAP_ADMIN_GROUP=cronomicon-admins
# Optional: where the Sign out button sends users.
CRONOMICON_LOGOUT_REDIRECT_URL=https://auth.example.com/logout
```

For **OIDC mode**, replace the `CRONOMICON_AUTH_MODE`, `CRONOMICON_TRUSTED_PROXIES` and `CRONOMICON_BOOTSTRAP_ADMIN_GROUP` lines with your provider's details. The redirect URL is your public address followed by `/api/v1/auth/callback`, and the session key keeps users signed in across restarts (generate it with `openssl rand -base64 32`):

```ini
CRONOMICON_AUTH_MODE=oidc
CRONOMICON_OIDC_ISSUER=https://idp.example.com/realms/main
CRONOMICON_OIDC_CLIENT_ID=cronomicon
CRONOMICON_OIDC_CLIENT_SECRET=change-me
CRONOMICON_OIDC_REDIRECT_URL=https://cronomicon.example.com/api/v1/auth/callback
CRONOMICON_SESSION_HASH_KEY=<base64 value>
```

Restrict the file, since it may hold credentials: `sudo chmod 0600 /etc/cronomicon/cronomicon.env`. The annotated template [`backend/deploy/cronomicon.env.example`](backend/deploy/cronomicon.env.example) covers backups to S3, Git integration, logging and more, and [`backend/deploy/env-matrix.md`](backend/deploy/env-matrix.md) documents every setting.

#### Step 3: Start the container

```bash
docker run -d --name cronomicon --restart unless-stopped \
  -p 8080:8080 \
  -v cronomicon-data:/var/lib/cronomicon \
  -v /etc/cronomicon/kek:/run/secrets/cronomicon_kek:ro \
  --env-file /etc/cronomicon/cronomicon.env \
  ghcr.io/resetsmith/cronomicon:2.6.1
```

Database migrations run automatically at startup. Confirm the server is ready:

```bash
curl -s http://localhost:8080/readyz     # 200 once the database is ready
curl -s http://localhost:8080/version    # {"version":"2.6.1", ...}
```

<details>
<summary>The same deployment with Docker Compose</summary>

```yaml
services:
  cronomicon:
    image: ghcr.io/resetsmith/cronomicon:2.6.1
    restart: unless-stopped
    ports:
      - "8080:8080"
    env_file: /etc/cronomicon/cronomicon.env
    volumes:
      - cronomicon-data:/var/lib/cronomicon
      - /etc/cronomicon/kek:/run/secrets/cronomicon_kek:ro

volumes:
  cronomicon-data:
    external: true
```

Start it with `docker compose up -d`.
</details>

#### Step 4: Put it behind your reverse proxy

Point your proxy at port 8080 on the host and serve it over HTTPS. In trusted-header mode, the proxy must also:

1. **Remove any `Remote-*` headers sent by the client** before adding its own. Otherwise a user could claim any identity.
2. **Let runner traffic through without a browser sign-in.** Runners authenticate with their own tokens, and a sign-in redirect breaks them. Exempt `/runner-install.sh`, `/install/*`, `/agents/*`, `/healthz`, `/readyz`, `/version` and the runner API paths. The administrator manual's Deployment chapter lists the exact paths.

If the proxy runs on the same host, bind the container to the loopback address (`-p 127.0.0.1:8080:8080`) so that nothing can bypass the proxy.

#### Step 5: Sign in and set up access

Cronomicon grants nothing by default, so the first step is to make someone an administrator.

**In trusted-header mode**, sign in through the proxy as a member of the group named in `CRONOMICON_BOOTSTRAP_ADMIN_GROUP`. You arrive as an administrator.

**In OIDC mode**, give your administrators' group an administrator grant from the command line. The server must be stopped while you do this:

```bash
docker stop cronomicon
docker run --rm -v cronomicon-data:/var/lib/cronomicon ghcr.io/resetsmith/cronomicon:2.6.1 \
  grant-admin -db /var/lib/cronomicon/cronomicon.db cronomicon-admins
docker start cronomicon
```

Then sign in as a member of that group. In either mode:

1. Open **Settings → Users & Access** and create **access grants**. Each grant gives a directory group a role, either in one department or across all of them.
2. In trusted-header mode, remove `CRONOMICON_BOOTSTRAP_ADMIN_GROUP` from the configuration file and recreate the container: run `docker rm -f cronomicon`, then the Step 3 command again. The warning the server logs while the setting is present then stops.

Group names are case-sensitive and must match your directory exactly.

#### Step 6: Next steps

- **Name your agency.** A new installation starts with one agency, **Operations**, and opens in it: its Dashboard offers **Name your agency** (a name and, optionally, the directory group that administers it). Add more agencies under **Scopes → Agencies**. The built-in agency, **Administration**, keeps the installation's settings and runs nothing.
- **Connect each agency's Git repository** of job definitions under **Settings → Repositories**, working in that agency, or start composing jobs in the app. The repository's token needs read access only. See [Defining jobs as code](#defining-jobs-as-code).
- **Add your servers** as scopes on the **Scopes** page.
- **Decide what runs your jobs.** On a new installation nothing does, and runs wait in the queue. Turn on the local runner so that the server runs shell jobs itself, enrol agents, or both: see [Adding runners](#adding-runners).
- **Configure backups.** The server takes a nightly snapshot of its database to the volume, and uploads it to S3 when the `CRONOMICON_BACKUP_S3_*` settings are present. See [`backend/deploy/backup-restore.md`](backend/deploy/backup-restore.md).
- **Set up notifications**: the mail relay under **Settings → Notifications**, and each agency's alert rules and push targets under **Settings → Alerts**.

### Option 2: Build your own image

Build the image yourself when you need a different base, want to review what goes into it, or cannot pull from public registries. The build compiles the web interface and the server from source inside Docker, so the host needs only Docker and Git.

#### Step 1: Get the source

Check out the release you want to run:

```bash
git clone https://github.com/ResetSmith/cronomicon.git
cd cronomicon
git checkout v2.5.2
```

#### Step 2: Build the server image

Run the build from the repository root, since the Dockerfile uses both `frontend/` and `backend/`:

```bash
docker build -f backend/Dockerfile \
  --build-arg VERSION=2.5.2 \
  --build-arg COMMIT=$(git rev-parse --short HEAD) \
  --build-arg BUILD_DATE=$(date -u +%Y-%m-%dT%H:%M:%SZ) \
  -t cronomicon:2.6.1 .
```

The version arguments are optional. They appear in the interface and at `/version`.

#### Step 3: Build the runner images (optional)

These are only needed if you run runners as containers:

```bash
docker build -f backend/Dockerfile.runner     --build-arg VERSION=2.5.2 -t cronomicon-runner:2.5.2 .
docker build -f backend/Dockerfile.runner.fat --build-arg VERSION=2.5.2 -t cronomicon-runner-fat:2.5.2 .
```

The fat image's Ansible version is a build argument (`ANSIBLE_VERSION`). To add Ansible collections or other tools, build a derived image from it.

#### Step 4: Deploy

Follow [Option 1](#option-1-deploy-the-published-image) from Step 1, replacing `ghcr.io/resetsmith/cronomicon:2.6.1` with `cronomicon:2.6.1`. To run the image on another host, push it to your own registry first.

### Adding runners

Every run is queued, and a **runner** takes it. Nothing on a job chooses which: the first runner that is eligible takes the run. There are two kinds of runner.

**The local runner** is the server itself, running shell jobs (Bash, Perl, PowerShell, Python) over SSH. It is **off on a new installation**. A global administrator chooses its agency under **Settings → Local runner**, turns it on there, and chooses how many runs it executes at once. It takes that agency's shell runs only (with no agency it is off): another agency's shell jobs need an agent of that agency. Turned on, the server holds SSH private keys in memory and opens SSH connections to your job targets, and logs a warning to say so. To make sure a server never runs jobs itself, start it with `CRONOMICON_LOCAL_RUNNER=forbid`.

**Agents** are small programs you install inside networks the server cannot reach, or where a job needs local tools such as Ansible. An agent connects out to the server, so its network needs no inbound firewall rules. Each agent belongs to one agency and takes only that agency's runs.

1. In Cronomicon, open **Runners** and choose **+ Add Runner**. Pick the agency the runner is for; an administrator of one agency enrols agents for that agency.
2. Copy the generated command and run it on the target host. It carries a single-use registration token, downloads the agent from your server, verifies its checksum and installs it as a hardened systemd service.
3. The runner appears in the registry within a minute, owned by the agency you picked. That cannot be changed afterwards: to serve another agency, enrol another agent for it.
4. To decide where a scope's jobs run, bind the scope to runners: open **Scopes**, expand the scope and choose **Bind runners…**. The scope's jobs then run on those runners and no other. Without a binding, any runner of the scope's agency may take them (the local runner too, for Global's scopes).
5. A runner connects only to hosts whose SSH key an operator has approved for it, and nothing is trusted on first connect. Expand the runner's row, and under **Trusted host keys** choose **Scan keys…**, scan the scope, compare the fingerprints and approve them. The local runner's keys are approved the same way, on its own row.

To run an agent as a container instead, the same page generates a `docker run` command for the image that matches your server's version. Keep agents on the server's release: an agent that speaks an older protocol is refused. The [runner install guide](https://cronomicon.io/docs/runner-install.html) covers every option.

### Upgrading

> [!CAUTION]
> **An upgrade from a release before 2.5.1 is one-way: back up before you start it.** At its first start, 2.5.1 (and so 2.5.2) re-encrypts every stored secret, SSH key and sealed setting so that each value is bound to its own row. After that, **the release you came from cannot open them**: starting it again on the same data leaves every secret, key, repository token and Vault credential unreadable. The only way back to it is the snapshot you take in step 1 below, and anything changed since is lost.

Migrations run automatically when a new version starts, and they cannot be rolled back. Read the [CHANGELOG](CHANGELOG.md)'s **Upgrading** section: from 2.2.3 (or any release before 2.5.1) to 2.5.2 it is one step of eight, some of them before you stop the old server; from 2.5.1 it is a change of image. 2.5.0 was never published; it is a step of the development line, like 2.3.x and 2.4.x. Then take a snapshot:

1. **Snapshot the data.** Stop the container and archive the volume:

   ```bash
   docker stop cronomicon
   docker run --rm -v cronomicon-data:/data:ro -v "$PWD":/backup busybox \
     tar czf /backup/cronomicon-before-upgrade.tgz -C /data .
   ```

2. **Start the new version.** Remove the old container (`docker rm cronomicon`) and run the `docker run` command from [Option 1, Step 3](#step-3-start-the-container) with the new version tag.
3. **Confirm** that `/readyz` returns 200 and `/version` shows the new version.
4. **Upgrade your runners** to the same version.

To roll back, restore the volume from the archive and start the previous version. The [CHANGELOG](CHANGELOG.md) lists what changes in each release.

> [!NOTE]
> **Upgrading from 2.2.3.** Before you stop the old server, run the report with the new image against the existing database: `docker run --rm -v cronomicon-data:/var/lib/cronomicon ghcr.io/resetsmith/cronomicon:2.6.1 preflight -db /var/lib/cronomicon/cronomicon.db` (read-only). It lists, for this installation, what stops or moves at the first start: Git jobs on an agency's scope stop running until each agency has its own repository, and an agency's shell jobs need an agent of that agency. Lines marked `!!` need action first. After the upgrade, a global administrator reads the **Notices** page, which lists each item by agency.

> [!IMPORTANT]
> **Upgrading to 2.5.7: run `preflight` first, and upgrade every runner with the server.** A job that uses Ansible Vault now decrypts only with the password it names (`spec.vault_password_secret`, or the composer's *Ansible Vault password*), delivered to each run; the runner's own password file is no longer read, and a job that names none fails. With `CRONOMICON_SECRETS_INJECTION_ENABLED` off, a job that names a Vault or a become password is refused instead of running without it. The runner protocol is 15, so a 2.5.6 runner is refused until it is upgraded. `preflight` lists, for this installation, the jobs that will fail and why. The administrator manual's *From 2.5.6 to 2.5.7* has the steps.

> [!IMPORTANT]
> **Upgrading to 2.5.8: an installation still on 2.5.4 or earlier with an agency secret store connected goes through 2.5.6 or 2.5.7 first.** 2.5.8 drops the columns that held such a connection's AppRole credential before 2.5.5, and only the start-up pass of 2.5.5 to 2.5.7 moves it to where 2.5.8 reads it. Where a connection was never moved, 2.5.8 refuses to start, changes nothing and names the agencies; `preflight` reports the same ahead of time and exits with status 4. SSH certificates start off on an upgraded installation (a global administrator turns them on in Settings → General), and the runner protocol stays 15. An Ansible or Terraform run's `ssh` offers the agent account's own `~/.ssh` keys, which no setting stops; with that limit, a runner enrolled from now on starts with *Allow keys kept on this runner* off. Bastions are removed in 2.6.0; the **Notices** page lists what still uses one.

> [!IMPORTANT]
> **Upgrading to 2.5.9: freezes become their own permission, Manage freezes, given to the built-in `admin` role only.** Until now compose set an agency's freeze calendars and configureApp on every agency the installation freeze; other roles lose that. Run `preflight` first: its 2.5.9 section lists every grant that loses something, and Settings → Users & Access → Roles gives the permission back where it belongs. A run waiting for a runner when a freeze comes into force is no longer started; it is ended as skipped with the reason. The runner protocol stays 15.

> [!IMPORTANT]
> **Upgrading to 2.6.0: run `preflight` first and keep its output. 2.6.0 does not start while an agency holds a name twice.** From 2.6.0 a job, a workflow or a schedule is managed in Git or built in the app, never both, and a name is one definition per agency. A database where an agency holds a name both in the app and in a file of its repository is refused at start and left as it was; `preflight` exits with status 4 and lists each pair, which you resolve on 2.5.9. Bastions are removed, and nothing is refused for them: a host that was reached through one is dialled directly afterwards, so put a runner inside each such network and bind the scope to it before you upgrade. Lines marked `!!` need action first. There are seven permissions: the permission to publish is gone, and `preflight` says what becomes of the built-in role `approver` (its output is the only record of that). Cronomicon no longer pushes to a repository, so a repository's token needs read access only. The runner protocol stays 15. The [CHANGELOG](CHANGELOG.md) and the administrator manual's [*From 2.5.9 to 2.6.0*](https://cronomicon.io/docs/administrator-manual.html#upgrade-2-6-0) have the steps.

> [!IMPORTANT]
> **Upgrading to 2.6.1: run `preflight` first.** Three kinds of file a 2.6.0 sync refused are accepted from 2.6.1 (a `scheduleRef` to a schedule built in the app, a schedule with an interval or a start and no cron, and a reaction with no `onSource` to a definition only the app holds, since an omitted `onSource` now means the agency's definition of that name, whichever owns it). Each such file starts to sync at the first sync after the upgrade: its definition appears and its schedules begin to fire, and its repository's pruning of that kind comes back on. `preflight` lists them. Every repository on github.com is recorded as GitHub's, and its webhook deliveries are taken only at the new GitHub route, signed with its webhook secret; `preflight` names each. The runner protocol stays 15. The [CHANGELOG](CHANGELOG.md) and the administrator manual's [*Upgrading to 2.6.1*](https://cronomicon.io/docs/administrator-manual.html#upgrade-2-6-1) have the steps.

## How Cronomicon works

Cronomicon is built from a few pieces that combine:

```text
 Scripts ──┐
 Schedules ├──▶ Jobs ──▶ Workflows
 Env vars ─┘
```

| Concept | What it is |
|---|---|
| **Script** | The code to run: a Bash, Ansible, PowerShell, Perl or Python body, kept in Git. |
| **Schedule** | A reusable, named timetable: a cron expression, a fixed interval, or a single run, with optional start and end dates. |
| **Env var / Secret** | A named value supplied to runs. Secrets are encrypted at rest or resolved from a secret store (HashiCorp Vault / OpenBao, AWS Secrets Manager), and masked in logs. |
| **Scope** | Where a job runs: a named group of hosts, such as `Production`. |
| **Job** | A script bound to a scope, one or more schedules and its settings: timeouts, retries, concurrency, notifications. |
| **Workflow** | Jobs run in a defined order, with parallel groups, branches and values passed between steps. |
| **Agency** | A department. Every scope, secret, variable, SSH key, host record and runner belongs to exactly one, and access is granted per agency. **Administration** (on an installation made before 2.5.3, **Global** or **Central**, until it is renamed) is the installation's administration: since 2.5.3 it runs nothing, and its global administrators keep the installation's settings, the agency catalog, the calendar catalogue and the alert rules that hear every agency. Agencies are independent: nothing in one agency is another's to use, and an agency's rows are read by its own people and by those whose access reaches every agency. |
| **Runner** | What executes a run: an **agent** installed inside a network the server cannot reach directly, or the **local runner**, which is the server itself running shell jobs over SSH. |

A job, a workflow or a schedule has **one owner**. It is **managed in Git** (a file of its agency's repository, synchronized automatically and read-only in the app) or **built in the app** (made in the editors), never both, and a name is one job, one workflow and one schedule per agency. The two kinds are labelled on every screen and run through the same scheduler. Scripts and playbooks always come from Git; a scope comes from an inventory file in Git or is made in the app. Cronomicon reads a repository and never writes to one.

## Features

### Scheduling and triggers

- **Flexible schedules.** Cron expressions, fixed intervals and one-time runs, with activation windows and a forward view of everything due to run.
- **Working calendars.** Holidays and maintenance freezes stop automatic starts, on a job, a workflow or a schedule (Forbid and Allow), and each stop is recorded. A freeze (the installation's, or an agency's freeze calendar) also holds back runs no runner has taken yet; someone holding **Manage freezes** may start one run through it, with a reason that is recorded and announced. Administration keeps a catalogue of calendars that agencies copy, taking its updates when they choose or as they come.
- **Six triggers.** A schedule, a manual run (optionally deferred to a later time), a Git push, an API call from a service account, the completion of another job or workflow (a *reaction*), or a file arriving on a watched host.
- **Concurrency control.** Allow overlapping runs, skip them, or queue them, with shared concurrency keys across related jobs.
- **Service-level expectations.** Flag a run that is taking longer than usual, one that will miss a deadline, or one that never started.

### Workflows

- **Step graphs.** Sequential steps, parallel groups, branches on a previous step's result or output, and nested sequences, edited on a visual canvas or in YAML.
- **Values between steps.** A step prints `::cronomicon-output name=KEY::value`, and a later step receives it as an environment variable.
- **Sub-workflows.** Write a common sequence once and call it from other workflows.
- **Resilience.** Per-step retries with backoff, continue-on-error, and graceful cancellation.

### Execution

- **One queue, two kinds of runner.** The local runner (the server itself, over SSH) for its agency's shell jobs, and agents for isolated networks and local toolchains such as Ansible. A run goes to the first eligible runner; no job or run setting chooses one.
- **Runner isolation by department.** A run is taken only by a runner that serves its scope's agency. An agent serves exactly the agency that owns it, and an agency's administrators enrol and manage their own agents.
- **Runners bound to scopes.** A scope can name the runners that reach its hosts. Its jobs then run on those runners only, and wait, with a stated reason, if none is available. Binding is the one control over where a scope's jobs run. Tags on runners are labels and never route work.
- **SSH certificates.** A scope can log its runs in with a certificate instead of a key: the agent makes a key for the run in memory, the agency's own CA (kept by Cronomicon, or in the agency's Vault or OpenBao) signs it for that run's logins and length, and the hosts trust the CA. No static key reaches the runner (but for Prepare new hosts, which sets new hosts up with one), a runner's grant is the revoke, the host's own log names the run, and Cronomicon prepares the hosts and retires the old keys as runs recorded in History, testing each host before the scope switches.
- **Reviewed host keys.** A runner connects only to hosts whose SSH key an operator has approved for it from the Runners page, after a scan or a paste, fingerprint by fingerprint. Nothing is trusted on first connect, by an agent or by the server. Every approval, rejection and removal is recorded, and the page shows what an agent's own `known_hosts` file holds.
- **Ansible projects.** Runners can check out a playbook repository at a pinned commit, with roles, templates, collections and Ansible Vault.
- **Run inputs.** A job can declare values that the operator provides when starting a run, and can require them.
- **Live logs.** Follow a run's output in History while it runs.

### Security and access

- **Directory-driven access.** Grants pair a directory group with a role and a department. Roles are editable, and a department can administer its own access. A change to a grant takes effect within seconds, with no need to sign in again, and **My access** shows each user which permissions they hold in which agency.
- **Self-sufficient departments.** An agency's administrators manage its scopes, host records, Vault-backed secrets, agents, Git repository, alerts, recycle bin and the access grants of the directory groups listed for it. What belongs to the whole installation is kept apart in Administration, which runs nothing, and changed only by a global administrator.
- **Read-only to Git.** Cronomicon reads each agency's repository and never commits or pushes to one, so a repository's token needs read access only. To hand a job or workflow managed in Git to another agency, **Download files** gives its files with what they need (the script or project, the schedules, and for a workflow every job its steps reach) as a zip, with a README that names the secrets, variables and keys the files refer to; that agency commits them to its own repository.
- **Same name, different departments.** Two departments can each own a job called `monthly-close` without conflict. Within one department a name is one definition, whether it is managed in Git or built in the app.
- **Secrets by reference.** Jobs name the secrets they need; the values are injected at run time, masked in logs and audited. With HashiCorp Vault, each agency may point only at the Vault paths assigned to it, or connect a secret store of its own: a Vault, OpenBao or AWS Secrets Manager, read with the agency's own credential.
- **Secrets an agency can review.** Each secret and key shows which runs used it, what refers to it, and who changed or revealed it, marked when that was someone outside the agency. An agency can download a report of its secrets, be alerted when one is revealed or changed, and make a secret unrevealable for everyone, global administrators included.
- **Sealed at rest, bound to their place.** Stored secrets, keys and credentials are encrypted with a key kept apart from the database, and each value is bound to its own row, so a copy moved elsewhere in the database does not open.
- **Encrypted backups.** Optionally, nightly backups are encrypted to public keys whose private halves never reach the server.
- **Key rotation.** Rotate the encryption key and re-encrypt every stored secret with `cronomicon rewrap-secrets`.
- **Service accounts.** Machine identities with their own tokens and permissions, for triggering runs from CI or other tools.

### Visibility and compliance

- **Dashboard.** A summary of anything needing attention, a timeline of the past 24 hours and the next 12, upcoming runs and recent errors.
- **History and activity.** Every run with its trace ID, timing, inputs and logs, plus a searchable feed of runs, configuration changes and sign-ins.
- **Notices.** An inbox of conditions that need a person, such as a runner serving agencies it does not belong to or a host with no approved key. Each user sees the notices for the agencies they administer, and a notice clears itself when its condition no longer holds.
- **Audit trail.** A compliance audit stream with configurable retention, masked with the same rules as run logs.
- **Notifications.** Email and Apprise (Slack, Microsoft Teams, Discord, webhooks and more), naming the job's contact and whether it is critical.
- **Metrics and archiving.** A Prometheus endpoint, and optional archiving of run logs to S3-compatible storage.
- **Change safety.** Revision history with restore for definitions created in the app, and a recycle bin for deletions.

## Defining jobs as code

Keeping definitions in Git gives you review, history and repeatability. Cronomicon reads a repository with this layout:

```text
.
├── scripts/      # The code to run
├── schedules/    # Reusable named schedules
├── jobs/         # Jobs: a script, where it runs and when
├── workflows/    # Ordered and parallel sets of jobs
└── inventory/    # Host inventories that become scopes
```

**1. Add a script.** Commit the file itself, and its extension sets the type: `.sh` Bash, `.py` Python, `.pl` Perl, `.ps1` PowerShell, or a `.yml` Ansible playbook. A raw script keeps its extension in its name, so `scripts/db/backup.sh` registers as `db/backup.sh`. To set options or write the body inline, use a YAML wrapper instead:

```yaml
# scripts/backup-db.yaml, registers as "backup-db"
apiVersion: cronomicon.io/v1
kind: Script
metadata:
  name: backup-db
spec:
  run_type: bash       # bash, ansible, powershell, perl or python
  script: |
    pg_dump -h db-01 -U postgres app_db > /backups/app_db.sql
```

A script or job file does not say which runner executes it. An `executor:` line left over from an earlier release is ignored, with a warning; where a job runs is decided by its scope (see [Adding runners](#adding-runners)).

**2. Create a job** that runs the script somewhere, on a schedule:

```yaml
# jobs/nightly-db-backup.yaml
apiVersion: cronomicon.io/v1
kind: Job
metadata:
  name: nightly-db-backup
spec:
  script_ref: backup-db        # the script's registered name, exactly
  scope: Production            # where it runs
  target_host: db-01           # optional: one host within the scope
  schedules:
    - name: nightly
      cron: "0 2 * * *"
  timeout_seconds: 3600
  retries: 2
  concurrency_policy: Forbid   # Allow, Forbid or Queue
  warn_after_seconds: 1200     # optional: flag a run still going after 20 minutes
  must_finish_by: "06:00"      # optional: flag a run that will miss this time
```

A job's file can say what a job built in the app can. Since 2.6.0 that includes `env` (a mapping of plain variables; no name may start with `CRONOMICON_`), and `backoff_seconds` and `continue_on_error`, the job's defaults for a workflow step that runs it.

**3. Combine jobs into a workflow** (optional):

```yaml
# workflows/prod-release.yaml
apiVersion: cronomicon.io/v1
kind: Workflow
metadata:
  name: prod-release
spec:
  steps:
    - type: job
      name: build                 # prints ::cronomicon-output name=ARTIFACT::app-1.2.3
    - type: parallel
      jobs:
        - type: job
          name: deploy-web
          inputs:
            DEPLOY_ART: { fromStep: build, fromOutput: ARTIFACT }
        - type: job
          name: deploy-worker
```

The other step types are `branch` (choose a path from an earlier step's result), `sequence` (a series of steps inside a parallel group) and `workflow` (call another workflow).

**4. Validate before you push.** The `cronomicon` binary checks syntax and cross-references with the same parser the server uses. You can run it from the image without installing anything:

```bash
docker run --rm -v "$PWD":/repo:ro ghcr.io/resetsmith/cronomicon:2.6.1 validate /repo
```

**5. Push.** A GitLab or GitHub webhook triggers a sync automatically (the repository's form under **Settings → Repositories** shows its address and makes its secret), or choose **Resync** on the repository under **Settings → Repositories**. A definition managed in Git is read-only in the app, and every screen that shows one says so and names its file: change the file. A file whose name a definition built in the app already holds is not synced, and is listed with the repository's problems.

**Prefer the browser?** Users holding the *compose* permission can build jobs in **Compose**, workflows in the **Workflow Editor** and schedules in the **Schedule Builder**. These definitions take effect immediately, keep a revision history and can be restored from the recycle bin. A definition moves between the two and stays itself: mark one built in the app with **Hand over to its repository…** on its panel, download its files, commit them and sync, and it is managed in Git with its runs, tags, notes and bindings. The other way, mark a definition managed in Git with **Keep in the app when its file is removed…**, then remove its file. The [user manual](https://cronomicon.io/docs/user-manual.html) covers both approaches in full.

## Documentation

The manuals are available in four places, all with the same content:

| Where | Version | How to open |
|---|---|---|
| [cronomicon.io/docs](https://cronomicon.io/docs/) | Latest release | In your browser, before you deploy |
| The running application | The version you run | The **Help** menu, and the help links on each screen |
| [GitHub Releases](https://github.com/ResetSmith/cronomicon/releases) | Each release | Download `cronomicon-docs-X.Y.Z.zip`, unzip it and open `administrator-manual.html` |
| A copy of this repository | That commit | Open `backend/web/dist/administrator-manual.html` in a browser; no server needed |

What each covers:

- **[Administrator manual](https://cronomicon.io/docs/administrator-manual.html)**: deployment, first-run setup, access control, secrets, Git integration, runners and day-to-day operation.
- **[User manual](https://cronomicon.io/docs/user-manual.html)**: every screen, with step-by-step tasks for operators and job authors.
- **Runner guides**: [install](https://cronomicon.io/docs/runner-install.html), [manage](https://cronomicon.io/docs/runner-manage.html) and [security](https://cronomicon.io/docs/runner-security.html).
- **Guides for job authors**: [Bash](https://cronomicon.io/docs/bash-guide.html), [Ansible](https://cronomicon.io/docs/ansible-guide.html), [PowerShell](https://cronomicon.io/docs/powershell-guide.html) and [Python](https://cronomicon.io/docs/python-guide.html).
- **Training courses**: an [operator course](https://cronomicon.io/docs/training-operator.html) (ten modules) and an [administrator course](https://cronomicon.io/docs/training-admin.html) (seven modules).
- **Reference**: [configuration settings](backend/deploy/env-matrix.md), [backup and restore](backend/deploy/backup-restore.md), [security review](backend/deploy/security-review.md) and the [changelog](CHANGELOG.md).

## API and automation

Everything the interface does goes through a REST API under `/api/v1`, described in [`openapi.yaml`](openapi.yaml) (OpenAPI 3.1).

- **From a browser session**, requests carry the session cookie and a CSRF token.
- **From scripts and CI**, create a **service account** under **Settings → Service Accounts**. Its token is shown once, so store it securely.

To start a job from a CI pipeline:

```bash
curl -fsS -X POST \
  -H "Authorization: Bearer $CRONOMICON_TOKEN" \
  https://cronomicon.example.com/api/v1/trigger/jobs/nightly-db-backup
```

Workflows start the same way at `/api/v1/trigger/workflows/{name}`. A service account can start only what its permissions allow, and each run records which account started it.

The health endpoints need no authentication: `/healthz` (the process is up), `/readyz` (the database is ready) and `/version`. Prometheus metrics are served at `/metrics` once enabled under **Settings → Observability**.

## Known limitations

- **Single instance.** One server process and one SQLite database. High availability is planned but not yet available.
- **No native Windows remoting.** PowerShell runs over SSH or on a runner; WinRM is not supported.
- **No built-in metrics dashboard.** Point Grafana or a similar tool at the Prometheus endpoint.
- **Bounded queues.** The `Queue` concurrency policy holds at most three waiting runs per key; further runs are skipped with a recorded reason. Workflows do not queue.
- **Scripts are bound by a global administrator.** Script reference bindings and script tags are a global administrator's, and an agency's own scripts cannot be tagged or bound yet.
- **A bound SSH key needs an agent.** A job that binds a stored SSH key receives it as a key file on the machine that runs the job, which only an agent provides. The local runner never takes such a run; it waits for an agent, and is refused when no agent serves its scope. The key a run *connects with* is separate and works on the local runner.
- **No shared agents.** An agent serves exactly one agency, so serving several agencies from inside one network means enrolling an agent for each.
- **No bastion hosts.** Cronomicon has no bastion feature. A host that a runner cannot reach directly needs a runner placed inside its network, with the scope bound to it.
- **Runners must match the server.** The server refuses agents that speak an older protocol version, so upgrade runners with the server.

## Building from source and contributing

Building from source needs **Go 1.26** (with CGO enabled, since SQLite is compiled in) and **Node.js 20.19 or later** (the images build with 24).

```bash
# Build the web interface, then the server, which embeds it
cd frontend && npm ci && npm run build && cd ..
cd backend && make build

# Run locally with demo login and sample data
CRONOMICON_DEV_AUTH=true CRONOMICON_DEV_SEED=true CRONOMICON_COOKIE_SECURE=false \
  CRONOMICON_DB_PATH=/tmp/cronomicon-dev.db ./bin/cronomicon
```

Open <http://localhost:8080> and choose **Developer login**.

Run the test suites before submitting a change:

```bash
cd backend && make verify               # tidy, vet, race-enabled tests and a build
cd frontend && npm run build && npm test
```

| Path | Contents |
|---|---|
| [`backend/`](backend/) | The Go server (API, scheduler and the local runner) and the runner agent ([README](backend/README.md)) |
| [`frontend/`](frontend/) | The React and TypeScript interface ([README](frontend/README.md), including the design system) |
| [`documentation/`](documentation/) | Sources for the manuals and guides |
| [`openapi.yaml`](openapi.yaml) | The API contract |

[CONTRIBUTING.md](CONTRIBUTING.md) explains how to report issues and submit pull requests. Record user-facing changes in the [CHANGELOG](CHANGELOG.md).

## Troubleshooting

| Symptom | Where to look |
|---|---|
| The server does not start | Run `docker logs cronomicon`. The most common causes are a missing `CRONOMICON_TRUSTED_PROXIES` in trusted-header mode and a key file readable by other users. |
| `/readyz` returns 503 | The database is unavailable or a migration failed. The container log names the cause. |
| Sign-in loops or shows no permissions | Check that the proxy forwards `Remote-User` and `Remote-Groups`, that requests come from an address in `CRONOMICON_TRUSTED_PROXIES`, and that group names match your grants exactly, including case. If every administrator is locked out, stop the server and run `grant-admin` as in [Step 5](#step-5-sign-in-and-set-up-access). |
| A runner cannot register | The proxy may be redirecting runner traffic to a sign-in page; see [Step 4](#step-4-put-it-behind-your-reverse-proxy). Registration tokens are single-use and expire after 24 hours. |
| A runner shows as offline | It has not contacted the server recently. Check the agent's log with `journalctl -u cronomicon-runner` or `docker logs`. |
| A run stays queued | History says why. The usual causes are that no online runner serves the scope's agency, or that the local runner would take the run and is turned off (**Settings → Local runner**). |
| A job fails over SSH | Check the host record under **Settings → SSH Targets**; **Test** reports whether the server can reach the host and authenticate. A host the server cannot reach directly needs an agent inside its network. |
| A job fails with `host_key_unverified`, or a host-key error | The runner has no approved key for that host. Expand the runner under **Runners** (the local runner included), choose **Scan keys…** under **Trusted host keys** and approve the key. |
| A run stays queued on a scope bound to runners | Its bound runners are offline or were removed; the run's reason names them. Bring one back, or change the binding under **Scopes**. |

Run logs are grouped by job under the log directory configured in **Settings → Log Storage**. The [administrator manual](https://cronomicon.io/docs/administrator-manual.html) has a full troubleshooting chapter.

## License

Copyright 2026 ResetSmith. Licensed under the [Apache License, Version 2.0](LICENSE). Third-party components and notices are listed in [NOTICE](NOTICE).

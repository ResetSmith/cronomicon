# Security policy

## Reporting a vulnerability

Report a vulnerability privately, through GitHub's private vulnerability
reporting: on the repository `ResetSmith/cronomicon`, open **Security →
Report a vulnerability**. Do not open a public issue, pull request or
discussion for it.

Please include:

- the version (`GET /version`, or the image tag) and how Cronomicon is deployed
  (the server image or binary, the runner image or installer, the proxy in front);
- what an attacker needs first (a sign-in and which permissions, a runner's
  token, network access to what) and what they gain;
- the steps to reproduce it, with requests or a script where you have them;
- whether you have told anyone else, and any date you plan to publish.

A report is acknowledged as soon as possible. No response time is promised
beyond that. The fix ships in a release, and the advisory is published with it.

## Supported versions

Only the latest release is supported: the top entry of `CHANGELOG.md`, which
is also the latest tag and the `latest` image tag. A fix is not backported to an
older release; upgrade to get it.

## What is published, and how to check it

Each release tag `vX.Y.Z` is built by this repository's workflow,
`.github/workflows/publish-images.yml`, from the tagged commit. It publishes four
linux/amd64 images, each tagged `X.Y.Z`, `X.Y` and `latest`:

| Image | What it is |
|---|---|
| `ghcr.io/resetsmith/cronomicon` | the server |
| `ghcr.io/resetsmith/cronomicon-runner` | the slim runner agent |
| `ghcr.io/resetsmith/cronomicon-runner-fat` | the runner agent with Ansible and Git |
| `ghcr.io/resetsmith/cronomicon-validate` | `cronomicon validate`, for a definitions repository's CI |

Every image carries a **build-provenance attestation** (SLSA, signed through
GitHub's attestations with Sigstore) and a **signed SPDX SBOM**, both pushed
beside the image. The documentation zip attached to the Release,
`cronomicon-docs-X.Y.Z.zip`, carries a build-provenance attestation too. The
workflow verifies every attestation before it finishes. To check one yourself:

```bash
gh attestation verify oci://ghcr.io/resetsmith/cronomicon:X.Y.Z --repo ResetSmith/cronomicon
gh attestation verify oci://ghcr.io/resetsmith/cronomicon:X.Y.Z --repo ResetSmith/cronomicon \
  --predicate-type https://spdx.dev/Document/v2.3
gh attestation verify cronomicon-docs-X.Y.Z.zip --repo ResetSmith/cronomicon
```

The same commands work for the other three images.

The GitHub Release for the tag also has, as of the release:

- each image's SBOM (`<image>-X.Y.Z.spdx.json`);
- each image's Trivy report (`trivy-<image>-X.Y.Z.txt` and `.json`);
- the source's `govulncheck-X.Y.Z.txt` / `.json` and `npm-audit-X.Y.Z.json`.

These are reports, not a gate: a release is not held back by a finding in a
base image that has no fix yet. Between releases, the weekly
`scan-images.yml` workflow scans each published image's `latest` and raises a
code-scanning alert when a fix exists.

## The security model

`backend/deploy/security-review.md` lists each control, how it is enforced and
how it is checked, with the accepted risks. The runner's posture (what an agent
holds, what reaches it, and when) is `documentation/runner-security.html`.

Since 2.5.8 a scope may log in with SSH certificates signed by its agency's CA.
The review's *SSH certificates (2.5.8)* section states what that promises and
what it does not: what a leaked CA opens, by issuer and by route; a backup
together with the KEK; the break-glass key each agency keeps outside Cronomicon;
what a job's author can do within a run's window; `source-address`; and the
setup helper that runs as root on the target hosts.

Since 2.6.0 Cronomicon reads an agency's Git repository and never writes to
one, so give each repository a token with read access only. A job, a workflow
or a schedule has one owner (managed in Git, or built in the app), and bastions
are removed. The review's *One owner per definition, and Cronomicon read-only
to Git (2.6.0)* section states what that promises and what it does not: a
download of a definition's files is a read and is not recorded, and a host that
was reached through a bastion is dialled directly after the upgrade.

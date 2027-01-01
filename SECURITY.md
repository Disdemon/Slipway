# Security policy

## Supported versions

DokForge is before 1.0: **only the latest release** gets security fixes. A fix
ships as a new release, which you take with `dok upgrade latest` or from the
dashboard. See [Upgrades](https://disdemon.github.io/DokForge/operations/upgrades/).

## Reporting a vulnerability

Please report it privately, through GitHub's private vulnerability reporting:

**<https://github.com/Disdemon/DokForge/security/advisories/new>**

Do not open a public issue, pull request or discussion about it.

It helps to say:

- which version (`dokd -version`), and how it is installed;
- what an attacker needs first: network access only, an account and its role,
  access to a repository DokForge deploys, a container on a server;
- what they get;
- steps or a proof of concept.

## What to expect

- We acknowledge your report within a few days.
- We tell you whether we can reproduce it, and keep you posted while we fix it.
- We agree with you when it becomes public. That is normally once a release
  with the fix is out: then we publish a GitHub security advisory, and credit
  you unless you would rather not be named.

Please give us that time before you write about it.

## Scope

In scope:

- `dokd`, `dok-agent`, `dok` and the dashboard;
- the installer (`deploy/install.sh`) and self-upgrade;
- the release workflow and how releases are signed and checked;
- the `dok-probe` image;
- how DokForge configures what it runs: the edge proxy, the mesh, its
  firewall rules, the registry, databases.

Not in scope:

- flaws in software DokForge runs, such as Docker, Caddy, Postgres or a
  template's app: report them to that project. How DokForge configures it is in
  scope;
- what someone can do who already has root on a server, or is the owner of the
  dashboard;
- what the roles are meant to allow. A Developer can deploy code, which can
  read that project's secrets: see
  [Security](https://disdemon.github.io/DokForge/operations/security/);
- denial of service by sheer volume of traffic.

Test against your own installation only, never one that belongs to someone else.

## Checking a release

Every release file is signed by this repository's release workflow, with no
long-lived key. The installer and self-upgrade check the signature before
installing anything. To check a download yourself, see
[Verifying releases](https://disdemon.github.io/DokForge/operations/verifying-releases/).

The signature shows that the release workflow made a file from a `v*` tag, so
releases rely on who may create those tags: a GitHub tag ruleset on this
repository has to limit it to the maintainers. Without one, anyone with write
access can make a signed release.

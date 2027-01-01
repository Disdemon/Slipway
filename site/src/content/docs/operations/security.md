---
title: Security
description: How DokForge protects secrets, who can do what, how projects are isolated, and which ports a server needs.
sidebar: { order: 3 }
---

This page lists what DokForge does for security and where to find each part.

## Secrets at rest

Every secret dokd stores is encrypted in its database: service secrets, git tokens, API keys, the SMTP password, TOTP secrets and more.

- Each project has its own data key, and one more covers cluster-wide settings. Each data key is wrapped by the master key in `/etc/dokforge/master.key`.
- Values are sealed with AES-256-GCM. Passwords, tokens and recovery codes are stored as hashes.
- A database copy without the master key cannot be read. Anyone with root on the control plane's server still can.
- The API never returns a secret's value.

Back up the master key, and see how to replace it, in [Control-plane backup](/operations/control-plane-backup/).

Secrets are never copied into another environment or a preview. Set them in each.

A saved secret goes only to the address it was given for. Point a service at another repository, or DokForge at another mail server, and you are asked for the password or token again.

## Roles and secrets

| Role | Secrets |
|---|---|
| Viewer | Cannot see values, nor the Compose files they can be written in. |
| Developer | Can set secrets, but cannot read them back. |
| Admin | Can export secrets with `dok eject --with-secrets` and download a database backup, which the other roles cannot. |
| Owner | As Admin. |

A shell can print a container's environment, secrets included, so opening one needs Developer or above. A Developer can already deploy code that prints its environment, so this keeps secrets out of screenshots and laptops, not out of a hostile Developer's reach.

AI diagnosis redacts secret values before anything leaves the server, and keeps the exact text it sent. MCP agents never read secret values. See [AI diagnosis and agents](/guides/ai/).

## Sign-in

- Two-factor sign-in with an authenticator app, with recovery codes. An Admin can require it for everyone.
- Single sign-on with Google, GitHub or OpenID Connect, and passkeys. An Admin can require single sign-on. The owner keeps a password.
- Only the Owner can add an OpenID Connect provider, because whoever runs one decides who signs in as whom.
- API tokens can be read-only, limited to some projects, and set to expire.
- Ten wrong passwords or codes from one address are followed by a pause of 15 minutes. Members can still sign in from where they have signed in before, so nobody can lock them out.
- An open terminal closes within 15 seconds when its member is removed or may no longer use it.

See [Teams and access](/guides/teams-and-access/).

## Known holes in images

DokForge can scan the image of every app and database each day for published holes, and stop a new version that brings a serious one. It is off at first. See [Image scanning](/guides/image-scanning/).

## Audit log

Every change, sign-in, secret reveal and automatic action is recorded, with secret values left out. Entries are hash-chained, so a changed or missing entry shows. See [Activity and audit](/guides/activity-and-audit/).

## Logs

Each server stores its containers' output and the requests to its services' domains. Request logs leave out query strings, headers and cookies, and can be switched off. A log drain's URL and headers are secrets like any other, and only Admins can add one. A drain can point inside a server's private network, and testing it shows whether an address there answers. What an app prints is stored and drained as it is, secrets included. See [Logs](/guides/logs-metrics-alerts/).

## Isolation between projects

Servers join a WireGuard mesh, so services reach each other by name, such as `db.shop.internal`, from any server. Each project's environment sees only its own services:

- DokForge's firewall rules allow traffic between an environment's networks on different servers.
- They drop all other traffic into or out of the tunnel, and between one environment's network and another's on the same server.
- Containers reach only the agent's DNS port on the server's mesh address.
- A builder's registry lets your other servers fetch images. Only the builder itself can add, replace or delete one.

A project runs only images built for it, and the files of a deleted project stay out of reach of others.

### The cloud's metadata address

Most clouds answer a server's questions about itself at `169.254.169.254`. On some, such as Amazon's, the answer can include keys to your cloud account. DokForge refuses apps and builds a connection to that address, so an app that is broken into cannot fetch them.

If an app of yours needs it, because it signs in to the cloud as the server, allow it for that server. Every app and build there can then use it. On the server, as root:

```sh
mkdir -p /etc/dokforge
echo DOK_AGENT_CLOUD_METADATA=on >>/etc/dokforge/dok-agent.env
systemctl restart dok-agent
```

A server you keep off the mesh has no such protection, and neither have containers on it that DokForge did not start.

A database has no public port unless an Admin opens one, optionally with an IP allowlist. See [Databases](/guides/databases/).

### Addresses that people type

DokForge itself connects to addresses your team sets, such as a git server or a webhook. It never connects to the cloud's metadata address for anyone. For a repository, which Developers can set, it refuses the server itself too: give a git server on the same server its domain or private address instead of `localhost`.

## Releases

Releases are signed without a long-lived key, and come with SBOMs. The installer and self-upgrade check the signature before installing anything. See [Verifying releases](/operations/verifying-releases/).

To report a vulnerability, see the [security policy](https://github.com/Disdemon/DokForge/security/policy).

## Ports

- **80 and 443** (TCP; 443 also UDP) on every server. The edge proxy owns them, so services cannot publish those ports.
- **UDP 51820** between servers, for the mesh. The installer opens it in ufw. Open it in your cloud firewall too.
- **TCP 7443** on the control plane's server, where your other servers connect. The installer opens it in ufw. Open it in your cloud firewall too.
- **20000 to 29999** only for a database you open to the internet. DokForge picks the port.

## Learn more

- [ADR-027: Secrets at rest](/adr/0027-secrets-at-rest/)
- [ADR-055: Signed releases](/adr/0055-signed-releases/)
- [ADR-031: Teams and roles](/adr/0031-teams-and-roles/)
- [ADR-028: Audit log](/adr/0028-audit-log/)
- [ADR-051: Stored logs](/adr/0051-stored-logs/)
- [ADR-016: Mesh](/adr/0016-mesh/)
- [ADR-111: Cloud metadata and registry writes](/adr/0111-metadata-and-registry-writes/)
- [ADR-125: Hardening the panel](/adr/0125-hardening-the-panel/)
- [ADR-036: Public database access](/adr/0036-public-databases/)
- [ADR-045: Single sign-on and passkeys](/adr/0045-sso-and-passkeys/)

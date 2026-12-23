---
title: Teams and access
description: Add members with roles, require two-factor or single sign-on, use passkeys, and make API tokens for CI and agents.
sidebar: { order: 16 }
---

## Members and roles

Add your team in Settings → Team, or with `slip members add`. Each member has one role:

| Role | Can |
|---|---|
| Owner | Everything, including managing Admins. There is exactly one, made at setup. |
| Admin | Run servers, members, settings, backups, AI, alert channels, upgrades and the audit log; delete projects; export secrets and download database backups. |
| Developer | Ship apps: create projects, environments and services; deploy, roll back and restart; set variables and secrets; open shells; see logs and metrics. |
| Viewer | Look at services, deploys, logs, metrics and alerts. Changes nothing. |

Only the Owner manages Admins. Admins manage Developers and Viewers.

```sh
slip members                                              # members, roles and projects
slip members add --role developer --projects shop,blog sam@example.com
slip members set --role viewer --all-projects sam@example.com
slip members set --role developer --projects shop sam@example.com
slip members password sam@example.com                     # a new temporary password
slip members rm sam@example.com
```

- `--role` is `admin`, `developer` or `viewer`.
- An Admin can limit a Developer or Viewer to some projects. To them, other projects do not exist. Without `--projects`, they reach every project.
- `slip members add` makes the account at once with a temporary password, printed once. The member must choose their own at their first sign-in. There are no invite links or emails.
- Developers set secrets but cannot read them back. Only Admins can get secrets out, with `slip eject --with-secrets` or a database backup download.

## Two-factor sign-in

Two-factor sign-in is optional, and each member turns it on in Settings → Account.

- It uses an authenticator app (TOTP). The dashboard shows a QR code, and you confirm with a code.
- Turning it on gives ten one-time recovery codes, shown once. Each one works once. There is no email or server command to turn it off: if you lose your phone and the codes, an Admin must reset it.
- Every sign-in asks for a code. `slip login` asks for it after the password, or takes `--code`.
- API tokens are not asked for a code.

```sh
slip members require-2fa on          # everyone needs two-factor; an Admin with it on can set this
slip members reset-2fa sam@example.com    # also removes their passkeys
```

When the rule is on, a member without two-factor must set it up before they can do anything else. An authenticator app, a passkey or a single sign-on sign-in all meet it.

## Single sign-on

Members can sign in with Google, GitHub or any OpenID Connect provider (Authentik, Keycloak, Okta, Entra ID and others). Make an OAuth app at the provider first, and register the callback URL that `slip sso` shows.

```sh
slip sso                                                    # providers and their callback URLs
echo "$GITHUB_SECRET" | slip sso set github --client-id Iv1.abc --client-secret-stdin --join-orgs acme
echo "$OIDC_SECRET" | slip sso set oidc --client-id ID --client-secret-stdin \
  --issuer https://id.example.com --name "Company login"
slip sso rm github                                          # remove it and unlink the accounts
```

In the dashboard this is Settings → Team → Single sign-on.

- A member's provider account links by a **verified email** they have in Slipway. `--trust-email` accepts a provider's addresses when it sends no verified flag.
- `--join-domains` (and, for GitHub, `--join-orgs`) let people join on their own at first sign-in, as `--join-role` (`viewer` unless given, or `developer`), reaching `--join-projects` or every project. They never join as Admins.
- `slip members add --sso EMAIL` adds a member who has no password and signs in only with single sign-on.
- Changing an OIDC issuer, or removing a provider, unlinks its accounts.
- Removing someone at the provider stops new sign-ins, but not their existing session or tokens. Remove the member in Slipway to end both.

```sh
slip sso require on        # no passwords for anyone but the owner
```

**Require single sign-on** ends password sessions. The owner keeps a password, as the way back in if the provider breaks. It can be turned on only if a provider exists, and an Admin who is not the owner must have signed in with single sign-on or have a passkey. The last provider cannot be removed while it is required.

Single sign-on and passkeys work at the dashboard's own address (`--public-url`, which the installer sets), not at an IP address.

## Passkeys

Settings → Account → Passkeys adds one, up to 20 per member. A passkey signs in with no password or code, and can stand in for the authenticator code after a password. Adding or removing one needs a sign-in within the last 15 minutes. Passkeys work only at the dashboard's HTTPS address, or `localhost`.

## API tokens

Make a token in Settings → API tokens, or with the CLI, for CI or an agent:

```sh
slip tokens                                         # list your tokens
slip tokens create ci                               # prints the token once
slip tokens create claude --read-only --project shop --expires 30d
slip tokens rm 5
```

- `--read-only` makes the token act as at most a Viewer.
- `--project P` (repeat it for more) limits it to those projects, as at most a Developer.
- `--expires 30d` stops it working after that time.
- A scoped token cannot widen itself. Tokens it makes inherit its scope and expiry, and it can revoke only itself.

Use a token in CI by setting `SLIP_TOKEN`:

```sh
SLIP_TOKEN=... slip ps --project shop
```

For members with no password (single sign-on or a passkey), save a token on your computer:

```sh
echo "$SLIP_TOKEN" | slip login --token-stdin
```

`slip login` otherwise signs in with email and password, asking for the two-factor code if needed, and saves a token for the computer. `slip logout` revokes it.

## Learn more

- [ADR-031: Teams and roles](/adr/0031-teams-and-roles/)
- [ADR-022: Two-factor sign-in](/adr/0022-totp/)
- [ADR-045: Single sign-on and passkeys](/adr/0045-sso-and-passkeys/)
- [ADR-040: MCP server](/adr/0040-mcp-server/)

# ADR-045: Single sign-on and passkeys

**Status:** Accepted

## Context

Every member signed in with an email and a password, plus an authenticator
code if they turned it on (ADR-022). Teams that already keep their people in
Google Workspace, GitHub or an identity provider had to make and hand out a
second set of passwords, and remove people twice when they left. Passwords
can be phished, and codes from an app can be phished along with them.

- **Coolify** has OAuth sign-in with a list of built-in providers.
- **Dokploy** keeps SSO out of its open-source edition.
- **Railway** signs in with GitHub, Google or email links; SAML is for its
  enterprise customers.
- None of them makes passkeys a way to sign in to a self-hosted install.

## Decision

### Providers

**Google, GitHub, and any OpenID Connect provider**, one of each.
- The admin makes an OAuth app at the provider and pastes its client ID and
  secret into Settings → Single sign-on (`dok sso set`). DokForge shows the
  callback URL to register, `<dashboard>/api/v1/auth/sso/<provider>/callback`.
- The secret is sealed like every other secret (ADR-027).
- Google and OIDC use OpenID Connect discovery, with PKCE and a nonce. An
  OIDC issuer must be `https://`, or `http://` on a loopback address, and
  DokForge reads its discovery document before saving it.
- GitHub uses OAuth with PKCE. DokForge reads `/user`, the verified emails
  from `/user/emails` (primary first, never the `noreply` addresses), and,
  only when the provider lets organisations join, `/user/memberships/orgs`.
- A flow lives in memory for 10 minutes and is used once. A `SameSite=Lax`
  cookie binds it to the browser that started it, so a callback link sent to
  someone else does nothing.
- The callback answers with a small page that moves on with a meta refresh.
  Then the browser sends the `SameSite=Strict` session cookie on the next
  request, which it would not after a redirect from the provider.

### Who signs in

**Members, matched by a verified email; others join only if allowed.**
- A first sign-in links the provider account to the member with that email.
  From then on, the account signs in as that member even if its email
  changes.
- An email the provider does not mark verified never matches. Some OIDC
  providers check addresses but send no `email_verified` claim (Entra ID);
  **Trust its email addresses** covers them.
- Optionally, people with an email at named domains, or in named GitHub
  organisations, join at their first sign-in as Viewers or Developers (never
  Admins), reaching all projects or the ones named.
- Admins can add a member with no password, who signs in only with SSO.
- Changing an OIDC issuer unlinks that provider's accounts, since subjects
  from two issuers are not comparable. Removing a provider unlinks them too.

### Passkeys

**Passkeys sign in on their own, and stand in for the authenticator code.**
- Settings → Passkeys adds up to 20. They are discoverable credentials, made
  with no attestation; signing in with one alone needs user verification.
- After a right password, a member with a passkey may use it instead of the
  6-digit code.
- Adding or removing a passkey needs a sign-in in the last 15 minutes.
- WebAuthn ties a passkey to a domain. The relying party is the dashboard's
  host: `--public-url` (which the installer sets) or else the address it was
  reached at. Passkeys work there only, over HTTPS or on `localhost`, never
  at an IP address. Elsewhere the sign-in page links to the right address.
- A credential that reports a cloned authenticator (its counter went back)
  is refused.

### Passwords and the rules

**Passwords stay; admins may require SSO.**
- Settings → Single sign-on → **Require single sign-on** (`dok sso require
  on`) turns off password sign-in for everyone but the owner, and ends their
  password sessions. The owner keeps a password as the way back in if the
  provider breaks.
- An admin can turn it on only if a provider exists and, unless they are the
  owner, they have signed in with SSO or have a passkey, so they cannot lock
  themselves out.
- The last provider cannot be removed while it is required.
- A sign-in with SSO or a passkey skips DokForge's own code: the provider, or
  the device, did that check. The **require two-factor** rule (ADR-031) is
  met by an authenticator app, a passkey, or an SSO sign-in.
- API tokens keep working under both rules. `dok login --token-stdin` signs
  the CLI in with a token, for members who have no password.
- Resetting a member's two-factor also removes their passkeys.
- Sessions record how they signed in; the audit log records each SSO and
  passkey sign-in, and each provider and passkey change.

## Consequences

- Teams can manage people in one place, and members who join by domain or
  organisation need no invitation.
- Passkeys give phishing-resistant sign-in to every install, free.
- SSO and passkeys need the dashboard's real address. An install reached
  only by IP gets neither, and says so.
- Removing someone at the provider stops new sign-ins but not their existing
  DokForge session or API tokens; removing the member in DokForge does both.
- There is no SAML and no SCIM: OIDC covers most identity providers, and
  member removal stays manual.

## Alternatives considered

- **SAML.** Older and heavier; almost every provider that speaks SAML also
  speaks OIDC.
- **Built-in OAuth apps.** DokForge cannot hold one OAuth app for every
  install, since each has its own callback URL.
- **Passkeys as a second factor only.** Simpler, but it keeps the password
  as the weak link.
- **Removing passwords when SSO is required, owner included.** A broken
  provider would then lock everyone out.

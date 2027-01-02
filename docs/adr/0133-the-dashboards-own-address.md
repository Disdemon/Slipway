# ADR-133: The dashboard's own address

- **Status:** Accepted
- **Date:** 2027-01-01

## Context

The dashboard had one address, set when DokForge was installed. Whoever had no domain at
that moment got one from sslip.io, which holds the server's IP address, and stayed with it:
to change it they had to edit a service file on the server and restart DokForge. Every link in
an email, every webhook and every passkey belonged to that name.

Changing it is risky. If the only address becomes one that does not work, nobody can sign in
to change it back.

## Decision

**The address DokForge was installed with always works.** An Owner can add up to five more
domains in **Settings → Address**, or with `dok address`. None of them takes the first one
away, so a typing error locks nobody out.

**One address is the main one.** Links in emails, webhooks of git hosts and invitations use
it. A domain becomes the main one by itself once it works, and not before.

**DokForge finds out by itself whether a domain works.** It asks for
`/.well-known/dokforge/<word>` at the domain over HTTPS, with a word only it knows, and sees
whether that request comes in. This tests DNS, the certificate and the proxy at once, and a
domain that leads to another DokForge does not pass. It looks every ten seconds for half an
hour, then less often, and says what is missing. Behind some home routers a server cannot
reach its own public address. For those there is **Use anyway**.

**The domain travels the way a status page's does.** The agent of the server with the
dashboard already leads such domains to dokd and gets their certificates, so agents need no
upgrade. A domain in a Cloudflare zone gets its records as an app's does, and moves to a
tunnel if the server has one.

**Webhooks move with the main address.** DokForge changes them at GitHub and the other git
hosts. Until then, deliveries come in at the address before. If a host refuses, the page
says so and what to change there.

**Each address signs in by itself.** A passkey belongs to the name it was made at; that is
how passkeys work, and sharing one among names would need every name to vouch for the others.
Somebody who signs in with a password where their passkey does not work is told where it
does. Single sign-on starts and ends at the address it began at, whose callback address the
provider must know.

## Consequences

- At a new address everybody signs in again, and adds a passkey there.
- Removing an address ends the passkeys made at it. The dialog says so.
- The open check answers 404 for any word that DokForge did not just make up, so it tells
  nobody more than the sign-in page does.
- A dashboard that no server's proxy leads to, such as one somebody put behind a proxy of
  their own, cannot get a domain this way. The page says why.
- A backup of DokForge brings the domains along. Until their DNS points at the new server they
  show as not working, and the address of the new installation is used.

## Alternatives considered

- **Changing the installed address in place.** One field instead of a list, and one mistake
  away from being locked out.
- **Asking public DNS servers instead of the own page.** This says where a name points, but not
  that the certificate came or that the proxy passes it on.

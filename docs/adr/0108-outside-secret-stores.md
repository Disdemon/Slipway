# ADR-108: Outside secret stores, Infisical first

**Status:** Accepted

## Context

Teams that keep their passwords and keys in a secret store had to copy each one into
Slipway by hand, and again whenever it changed. A key changed in the store and not here
breaks an app hours later, with no hint why.

## Decision

**A store fills an environment's shared secrets.** An environment is connected to one
project, environment and folder of the store. What is there appears as shared secrets
([ADR-063](0063-shared-variables.md)) under the same names. So references, encryption,
masking, and deploying only what uses a changed value work as they did, and there is no
second way to give a service a secret. A service still gets only what it asks for.

**Infisical first.** It is open source, so it can run on one's own server, also from the
Marketplace. The table and the API have a kind, for others later.

**Two plain HTTP calls, no SDK:** sign in as a machine identity, and list the secrets. The
official Go SDK brings along those of three clouds, for ways to sign in we do not offer.

**Read every five minutes, and on Sync now.** No webhook: it would need slipd reachable
from the store, and Infisical does not document what exactly it signs. After a failure
the wait doubles, up to an hour.

**The last values are kept, sealed with the project's key.** Apps start and deploy while
the store is down. After 30 minutes without it the alert **Secrets out of date** fires.

**A changed secret deploys what uses it at once,** also where changes wait for review. The
change was made and approved in the store. Holding it here would keep an app on a key that
may be revoked already. As with every deploy, the old version stays until the new one
answers.

**What is set by hand wins.** Connecting a store thus never changes what runs. The page
shows which names have both and offers to use the store's.

**A secret that is gone there but in use here stays,** with a warning, until nothing refers
to it. Somebody who renames a secret should not take an app down.

**Admins connect, developers sync.** slipd sends requests to the address, which may be
inside its network. No answer of the store appears in an error. The client secret is never
shown again, and changing the address asks for it anew, so that it cannot be sent to
someone else's server. Plain `http` is refused unless the address is in a private network.

**Disconnecting changes nothing that runs.** The secrets become ones set by hand.

## Consequences

- A copy of an environment and a preview do not get the store, as they do not get secrets.
  Connect them on their own, to the store's own environment for them.
- A secret changed in the store is used up to five minutes later, or sooner with Sync now.
- The store's secrets are in slipd's database, encrypted, and in its backups.
- Folders inside the chosen one are not read. Imports are; where two have the same name
  the later import wins, as with Infisical's own command line.
- A value may refer to a service, such as `${{db.DATABASE_URL}}`. One that refers to
  something that is not there stops the whole sync, and the page says which.
- Built against Infisical's published API and tried on a stand-in, not on a real account.

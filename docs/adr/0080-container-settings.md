# ADR-080: Container settings, and keys signed with others

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

Compose files say more of a container than DokForge kept: the folder a program
starts in, a host name, extra names, limits such as open files, and rights taken
away. DokForge warned about each and left it out, so a file that locks its
containers down lost that, and an app that needs 65,536 open files got Docker's
default. The catalogue left such apps out.

Supabase was left out for another reason. Its services recognise each other by
two tokens signed with a key of the same deployment, and DokForge could only make
random values.

## Decision

**One block of settings, which can only add names and limits or take rights
away.** ADR-003 says that an app gets no power over its server. That stays:

| Compose | DokForge |
| --- | --- |
| `working_dir` | the folder it starts in |
| `hostname` | what the container calls itself |
| `extra_hosts` | names only this app knows: an IP address, or `host-gateway` |
| `ulimits` | `core`, `fsize`, `memlock`, `nofile`, `nproc`, `stack` |
| `security_opt: no-new-privileges` | the same |
| `cap_drop` | the same |
| `cap_add` | only to keep some of Docker's default rights when dropping all |

- A right that containers do not have by default, such as `NET_ADMIN`, is
  refused with the reason. So are `privileged`, other `security_opt` values, and
  limits that let an app run before others.
- `cap_add` or `cap_drop` that changes nothing is taken without a word.
- Services keep their own names. A host name is not a way to reach a service, as
  two in a project could claim the same one.
- They are in the dashboard, in `dokforge.toml`, and in Compose files; `dok run`
  has the folder and host name. Changing them is a deploy, and can wait for a
  review like other settings. Managed databases do not have them.
- An agent that does not know them would start the container without, which for
  dropped rights is worse than not starting. Its deploys are refused, and the
  containers it runs are left alone.

**A template can make a token signed with another of its secrets**, and a UUID:

```toml
[generate.db]
JWT_SECRET = "alnum:32"
[generate.api]
ANON_KEY = 'jwt:db.JWT_SECRET {"role":"anon"}'
```

It is signed with HMAC-SHA256 and is good for ten years, as it is a key of the
app rather than a session. `dokd` sets when it was made and when it ends. It is
stored as a secret like the others.

## Consequences

- 19 more apps in the catalogue, 669 in all, among them Supabase, SigNoz,
  OpenSearch and Pterodactyl. They load and are checked like the others, but
  have not been deployed for a test.
- Services of a converted app that mount the same folder now share a volume. Each
  had its own before, so what one wrote never reached the other.
- Changing a key by hand does not renew the tokens signed with it.
- Apps that need more rights, such as Pi-hole and WireGuard, are still left out.

## Alternatives considered

- **Pass any Docker option through.** Some of them are the server's root account
  under another name, and any developer could set them.
- **Give extra rights with an admin's consent.** It may come, as its own decision.
- **Tokens made in a job of the app.** Then they would sit in a file, where other
  services cannot refer to them.

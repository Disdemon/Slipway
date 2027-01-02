# ADR-138: The name DokForge

- **Status:** Accepted
- **Date:** 2027-01-01
- **Amends:** [ADR-047](0047-look.md)

## Context

The project was called Slipway up to v0.5.0. Several other projects and products have that name, so
people who looked for it found those. Nobody had v0.5.0 or an older one installed yet.

## Decision

**It is called DokForge, and its command is `dok`.**

**The old name is gone everywhere, and nothing accepts it.** Names stay cheap to change only until
the first server depends on them, so this was the time for all of them:

| Before | Now |
| --- | --- |
| `slipd`, `slip-agent`, `slip` | `dokd`, `dok-agent`, `dok` |
| `slipway.toml`, `.slipwayignore` | `dokforge.toml`, `.dokforgeignore` |
| `/etc/slipway`, `/var/lib/slipd`, `/var/lib/slip-agent` | `/etc/dokforge`, `/var/lib/dokd`, `/var/lib/dok-agent` |
| `SLIPWAY_PRIVATE_HOST` and the others an app gets | `DOKFORGE_PRIVATE_HOST` and so on |
| `SLIPD_*`, `SLIP_AGENT_*`, `SLIP_TOKEN` | `DOKD_*`, `DOK_AGENT_*`, `DOK_TOKEN` |
| Containers and volumes `slipway-*`, labels `slipway.*` | `dokforge-*`, `dokforge.*` |
| Network interfaces `slw*` | `dkf*` |
| Tokens `slp_*`, `slpp_*` | `dok_*`, `dokp_*` |
| Commit status `slipway/<service>` | `dokforge/<service>` |

The interfaces are `dkf*` and not `dok*`: the firewall matches them by their first letters, and what
else runs on a server should never fall under that.

**The releases start again at v0.6.0.** Those up to v0.5.0 stay published as Slipway's. They cannot be
upgraded, and the installer refuses them and says why.

**The repository is called `Disdemon/DokForge` too.** A release is accepted only if the release
workflow of that repository signed it, by exactly that name. So the repository gets its name before
the first release of DokForge is published.

**The mark is a stacked D:** three containers that make the letter, the lowest one still glowing from
the forge. It takes the place of the bow wave, on a dark tile. It stays legible at 16 pixels.

## Consequences

- A server with v0.5.0 is installed again, and its apps are deployed again.
- A template counts as tested by the hash of its files, and their names and texts changed. All of
  them count as not tested until the workflows that try them ran once more, which they do every week.
- The templates published between releases (ADR-123) start again. What was signed as Slipway's counts as not
  published, and until v0.6.0 is out there is no release to try new ones on.
- Links to the repository and its API go on working after it is renamed, as GitHub forwards them. Those
  to the documentation at `disdemon.github.io/Slipway` do not.

## Alternatives considered

- **Accept both names.** It was half built: a link from `slip` to `dok`, two names for each variable, two
  for the file, two repositories that may sign. All of it would have had to be kept and tested for
  good, for no server at all.
- **Change only what people see,** and keep `slipd` and the folders. Whoever reads a log or looks for a
  setting meets those too, and would have to know a name that is explained nowhere.

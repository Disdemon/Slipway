# ADR-124: Removing the other platform

**Status:** Accepted

## Context

DokForge runs beside Dokploy or Coolify while somebody moves over ([ADR-120](0120-beside-another-platform.md)).
That was where it ended: once DokForge had the ports, the old platform went on running, used
memory, and cleaned up each night on a server it no longer had for itself. Nobody had written down
how to remove it, and a hand-written list of `docker rm` is how data gets lost. People who move
want to end with one platform.

Two platforms that both look after one Docker are also a danger while both are there. Dokploy's
clean-up removes stopped containers and unused volumes, and its own stopped proxy is one of them.

## Decision

**Three steps, each with its own yes.** DokForge takes the ports, turns the platform off, and
deletes it. Turning off can be undone with one press for as long as nothing was deleted. Deleting
works only when it is off, so a server has run without it before anything is lost.

**Turning off stops everything of it and remembers how it was.** Swarm services go to zero
replicas, containers stop and no longer start with the server, and its systemd units are stopped.
The agent writes down each one before it touches it, so that an agent that dies halfway carries on,
and turning on puts back what was written down.

**DokForge lists what is only there.** The agent reports all the platform runs, with volumes and
folders. The control plane matches that with what moved in (`service_origins`) and with when its
data was last copied. Apps that are only there, and data that never came over or not all of it, are
named before turning off and again before deleting.

**Data goes only if somebody ticks it.** Every volume is listed. Ticked from the start are those
whose data came over, and the platform's own. The rest stays on the server unless it is ticked,
and is named afterwards. A volume that anything else uses is never deleted.

**What is not the platform's stays.** Its things are known by their names and labels. Other
containers on the server are listed as staying. Both platforms make networks by hand that only have
the name of an app. Those go as well, unless something else is on them. The swarm is left only if
nothing else uses it and no other server is in it.

**What is DokForge's is out of reach of the other's clean-ups.** A volume of a stopped app is held
by a small container that runs, so a prune does not take it. The definition of the other proxy is
kept when DokForge stops it, so it can be made again if a clean-up removed it, and so can its
networks, which are all that Coolify's clean-up takes.

**A takeover can be cut off anywhere.** The agent writes down what it is about to do before it
does it. After a crash or a restart it finishes or undoes that. `dok-agent ports back` on the
server gives the ports back without the dashboard, which is itself reached through them.

**A look before installing, and a way out.** `install.sh --check` names what would be in the way,
and changes nothing. `install.sh --remove` gives the ports back first and then removes DokForge,
and only that. Data stays, unless `--delete-data` is there.

**A real Dokploy and a real Coolify are the test.** `deploy/test-leave.sh` installs one with its own
installer, and leaves it with visitors coming all the time, on each pull request that touches this,
and each week with its newest release.

## Consequences

- A move ends with one platform, and every step before the last can be undone.
- Turning off stops apps that were left there, also those without a domain, such as bots. They are
  listed before.
- DokForge has to know how Dokploy and Coolify name their things. Something they add later may be
  left behind; the weekly test shows that.
- Backups the platform made on the server are in its folder, and go with it if the folder does.

## Alternatives considered

- **Instructions in the guide.** They cannot know which volume was copied, and are read once, by
  somebody in a hurry.
- **Deleting right after taking the ports.** What is missing shows after days: a monthly job, a
  worker without a domain.
- **Running the platforms' own removal steps.** They delete everything in Docker, DokForge's too.

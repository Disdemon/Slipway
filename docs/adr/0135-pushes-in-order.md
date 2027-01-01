# ADR-135: Pushes take turns, and builds outlive a restart

- **Status:** Accepted
- **Date:** 2027-01-01

## Context

ADR-128 ended the builds that never end. Some still ended wrongly:

- A restart of DokForge or Docker on the builder, as in an upgrade, failed the build that ran and
  each one that waited.
- Git hosts deliver at the same time what happened one after the other. DokForge asks the host
  where a branch is and then acts on the answer. Between the two, another delivery could make the
  answer untrue, and the older of two commits was built last.
- A commit's status at the git host was sent when it changed, several at once. "Pending" could
  arrive after "success" and stay. A build that a newer push replaced stayed pending for good.
- Cleaning the registry closed it for pushes for as long as that took, and builds failed
  meanwhile.

## Decision

**A builder waits for who is away.** While DokForge or Docker does not answer, a build waits up
to ten minutes and then goes on. If Docker itself went away in the middle of a build, that build
runs once more. What Docker refuses for another reason is tried three times.

**Whatever builds the newest commit of a repository takes its turn.** Deliveries about one
repository are handled one after the other. Somebody who saves a service waits at most five
seconds for them, and a delivery two minutes for the one before. Then it goes ahead: a git host
that takes long to answer is no reason to refuse.

**What a git host is told about a commit goes out in the order it happened**, and a build or
deploy that a newer one replaced is reported as ended, with the number of the one that replaced it.

**Cleaning the registry lets builds go first.** It waits until nobody pushes, and stops deleting
when somebody wants to. Only freeing the space of what it deleted cannot be cut short, and a push
waits for that. Images of services that are gone are deleted too.

**What a failed container wrote is kept with its deploy**, up to 16 KiB of its end. The container
is removed, and after a rollback the agent forgets it. The dashboard shows it with the deploy,
and `dok` prints it when a deploy that it waits for fails.

## Consequences

- During an upgrade builds take longer instead of failing.
- Two apps from one repository are still built at the same time. Only asking and queueing take
  turns.
- A build that was cut off twice fails, as it is likely what brings Docker down.
- The output can hold what an app should not have written, such as a password. It is shown to
  those who can read the app's logs, and to nobody else.

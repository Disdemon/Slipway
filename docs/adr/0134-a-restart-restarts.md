# ADR-134: A restart starts new containers

- **Status:** Accepted
- **Date:** 2027-01-01

## Context

An agent compares what a service should run with what its container was started from, and does
nothing if they are equal (ADR-003). **Restart** in the dashboard and `slip redeploy` made a new
deploy of the same version, so to the agent nothing had changed. The deploy was reported as
done within seconds, and the same container ran on. Somebody who restarts an app that hangs
saw a success and the same hanging app.

## Decision

**A restart is part of what a service runs.** Its spec says the number of the deploy that last
restarted it. That makes it another spec, and the new containers come up as in any deploy: beside
the old ones, and they take over once they are healthy. Only a restart changes the number.
Changing a domain still starts nothing anew.

**An older agent does not know the number**, and would take every spec with one for a new
one, or for the same. Agents say whether they know it. On a server whose agent does not, a restart fails
and says that the agent has to be upgraded first. The app runs on.

## Consequences

- A restart takes as long as a deploy, and fails as one does when the new container is not
  healthy. The old one keeps running then.
- A rollback to an earlier deploy brings back its number, and that too is another spec.
- The first restart after the upgrade of a server works as the later ones do. The upgrade
  itself restarts nothing.

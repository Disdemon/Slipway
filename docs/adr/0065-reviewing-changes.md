# ADR-065: Reviewing changes before they are deployed

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

Every setting saved in the dashboard deployed its service at once. Changing a
variable, a limit and the image of one app meant three deploys, and a change
that needs two services to change together had a moment when only one had. Nobody
saw what a save would do before it did it.

## Decision

**Changes saved in the dashboard wait until they are deployed together.** A bar
in the project says how many there are. The review lists each one, old and new,
with who made it, and what deploying does: which services restart, which are
built again, and which restart only because they use a value that changes.

**What waits is a difference from what runs, not a copy of the settings**: one
entry for each variable, secret, build scope and config file, and one for each
other setting. So a change made another way meanwhile is not undone, one that is
put back disappears, and one can be taken out alone. It is sealed like the
secrets it may hold ([ADR-027](0027-secrets-at-rest.md)).

**The review is a trial, not a guess.** slipd makes the changes in a database
transaction with the code that deploys them, notes what happened, and undoes it.
What it reports is what deploying does. The same trial refuses a change that is
wrong when it is saved.

**All or nothing.** They are deployed in one transaction. Changes may need each
other, such as a variable that refers to a new shared one, so those that fail
are tried again after the others; if any still fails, none is made. Each service
gets one deploy, whatever number of changes reach it. A review that is no longer
current is refused, and shown again.

**It is on by default, and each environment has a switch.** Waiting has to be
asked for by the request, and only the dashboard asks. `slip`, the API, the AI's
actions and `slipway.toml` say what they want deployed, so they deploy at once.
Previews never wait.

**Only what restarts containers waits.** Domains, replicas, maintenance, backups
and the settings of git pushes take effect at once, as do making, deleting,
moving and redeploying a service.

## Consequences

- Saving in the dashboard takes one more click to go live. The switch is for
  those who do not want it.
- Forms show a service as it will be; the map, its status and the API's `spec`
  show it as it runs.
- A deploy caused by something else, such as a push to git, does not take the
  waiting changes with it.
- Copies of an environment do not get what waits.

## Alternatives considered

- **A copy of the whole service to edit.** Deploying it would undo whatever
  changed since the copy was made.
- **A list of actions to replay.** Saving the same variable three times would be
  three entries, and taking one out could break the next.
- **Waiting for everyone, `slip` included.** Scripts and CI jobs that deploy
  today would stop doing so.

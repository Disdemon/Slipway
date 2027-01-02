# ADR-084: Your own templates

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

The Marketplace has other people's apps. Somebody who sets up the same thing
again and again, for each customer or each new project, had to make it by hand
each time, or keep a `dokforge.toml` and remember which values to change in it.
A copy of an environment (ADR-010) stays within its project, and has no
secrets.

## Decision

**An environment can be saved as a template.** It appears first in the
Marketplace, and deploys like every other app, into any project.

It is kept in the control plane's database in the form every template has: a
`dokforge.toml` and a `template.toml`. It goes with the control plane's backup,
and nothing is sent anywhere.

**What belongs to one environment is taken out:**

| In the environment | In the template |
| --- | --- |
| A domain, also inside variables | Asked for |
| A secret | Made anew, or asked for |
| A variable that looks like a password or key | Asked for, unless one chooses otherwise |
| Another variable | Kept, unless one chooses to be asked |
| A shared variable | Its value, where it was used |
| A volume or database | Starts empty |
| Which server a service runs on, cron jobs, a database's public address, visitors' passwords | Left out, and listed |

**A secret's value never goes into a template.** Two services with the same
secret get the same new one: the second refers to the first. If a secret's
value is also written somewhere else, such as in a command, the template is not
saved, and the message says which secret it is.

**Templates can ask for secrets.** An input of kind `secret` goes into the
secrets of the services that need it, and is not kept with the other inputs.
Templates of a catalogue can use it too, with `input:KEY` under `[generate]`.

**A saved template is not checked like one for everybody.** It may build from a
Git repository and use images without a version. Source uploaded with `dok up`
cannot be in one, because the template would have nowhere to get it from.

**Saving again makes a new version.** Apps deployed from it are offered the
update (ADR-083). Only the environment it was first saved from can do that.

A Developer of a project may save it. Everybody who signs in can see and deploy
saved templates, and an Admin can remove them.

## Consequences

- Whoever can see the Marketplace can read the variables that a template keeps,
  also without access to the project. The dialog lists each of them first.
- Whether a variable looks like a password is a guess by its name. The person
  saving it has the last word.
- An app that needs a key in a form DokForge cannot make is asked for it.

## Alternatives considered

- **Ask people to publish a catalogue.** It works today, and is a repository and
  a format to learn for something they already have running.
- **Copy the project.** A copy is made once. A template has a name, asks for
  what differs, and tells its copies about changes.
- **Keep the secrets, encrypted.** Every deploy would share them, and a leak
  from one would open all.

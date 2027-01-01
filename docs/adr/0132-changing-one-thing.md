# ADR-132: Changing one thing leaves the rest

- **Status:** Accepted
- **Date:** 2026-12-31

## Context

Several forms of the dashboard sent back everything they had shown, and the API replaced
everything it had. What the form did not know was lost: a new backup schedule for a file
storage took its domain away, a variable a colleague had just added was gone, and editing a
cron job turned it on again after somebody had turned it off.

Forms were also made anew whenever the service changed, so a deploy by a colleague took
what somebody was typing.

## Decision

**What was not touched is not sent.** A form keeps what was typed apart from what is saved,
follows what is saved for the rest, and sends only the difference.

The API takes that in two ways, and what it took before means what it did:

- `PATCH` beside `PUT` for settings with several fields: what is left out stays.
- `change_env` beside `env` for variables: a name with a value is set, a name with `null` is
  removed. Both in one request is an error.

A backup schedule has a route of its own, which deploys nothing. `"new": true` when creating
a service refuses a name that is taken, instead of replacing the service that has it.

**What is typed stays until it is saved or given up.** The variables, a config file, the
watch paths and the pre-deploy command are kept in the page's memory while somebody moves
within the service, and never in the browser's storage, as they may be secrets. Leaving the
service asks first. The form for a new service is kept the same way: closing it keeps what
was typed, the Create box offers to go on with it, and only Cancel gives it up.

## Consequences

- An older `slip` and scripts that send the whole list work as before.
- `slip env set` still sends the whole list, because a newer `slip` may talk to an older
  Slipway that does not know `change_env`.
- Two people who change the same variable still overwrite each other, but the second is told
  before saving.
- Settings that only make sense together are still sent whole: the mail server, the DNS
  account, the backup storage and the AI provider.

## Alternatives considered

- **A revision number, and a 409 when it is old.** It would refuse a change for reasons that
  have nothing to do with it, such as a deploy, and the person would have to type it again.
- **Changing what `PUT` means.** Scripts rely on it to remove what they leave out.

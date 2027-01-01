# ADR-068: An inbox for each member

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

The dashboard shows what is wrong now, and each project's activity shows what
changed. Neither says what happened since a person last looked: an app that
stopped at night and came back left no trace unless they opened the Alerts page
or had a channel set up. Nothing was ever new to one person and old to another.

A failed build told no one at all. The `deploy_failed` alert looks at deploys,
and a build that fails does not make one.

## Decision

**Each member has an inbox**, opened from a button next to the logo that shows
how many items are new to them. It lists:

- the alerts of the projects they can reach, and those about servers;
- for those who may approve them, fixes the AI proposed, and what became of them,
  including ones a policy let it run by itself because of an alert;
- for admins, a newer version of DokForge.

What still needs someone comes first, then the rest, newest first. Each item
opens the page where the trouble is.

**Nothing is copied.** As with the timeline (ADR-043), the inbox is a query over
what DokForge keeps anyway. Only what someone has read is stored: a time everything
before was read, and the items read since. So the alert rules, their thresholds
and their switches per project also decide what reaches the inbox, and there is
no second list of settings to keep in step.

**One item for each thing that happened.** An alert that ends stays the same
item and does not become new again.

**It starts empty** for new members, and for everyone at the upgrade.

**A failed build raises `deploy_failed`.** It ends when a later build is
deployed. While the next build or deploy is under way the alert stays as it is:
it used to end, and could fire again a minute later.

## Consequences

- Channels that send `deploy_failed` now also send failed builds.
- Deploys that go well are not in the inbox: the activity has them.
- Marking items read is not in the audit log. It changes nothing for others.
- Items go with their alerts, 30 days after they end.

## Alternatives considered

- **A table of notifications for each member**, written when something happens.
  It would allow messages about anything, but needs a copy for everyone, a rule
  for who gets which at that moment, and care when access changes.
- **Marking everything read when the inbox opens.** Simple, but one glance at a
  phone would lose what was still to be done.

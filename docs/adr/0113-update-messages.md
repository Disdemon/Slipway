# ADR-113: The alert channels tell of a new version of Slipway

**Status:** Accepted

## Context

slipd looks for a new release once a day ([ADR-029](0029-self-upgrade.md)), and only the
dashboard showed one. Someone who does not open it for a month does not hear of a security
fix for a month. Slipway does not upgrade on its own, so hearing of it matters.

## Decision

**One message for each release, through the alert channels**, which people have already
set up. It is a rule, `update_available`, so it is on by default and switched off for
everyone or left out of a channel like the others.

- It is news, not trouble: it is not stored as an alert, does not resolve, and has the
  colour and priority of a test message. A webhook gets it as `update.available`.
- PagerDuty does not get it. It would wake someone, and nothing would close the incident.
- slipd remembers the last release it told of in a file beside the upgrade's status, so a
  restart does not repeat it, and going back to an older slipd stays possible as the
  database does not change. If no channel got the message, the next daily look tries again.

**Whether it fixes a security problem comes from the release notes**: they have a
"### Security" section, or those of a release in between do. The message quotes the notes'
first paragraph as plain text.

## Consequences

- Whoever writes the notes must use that heading for security fixes, and for nothing else.
  CHANGELOG.md says so at its top.
- A channel that gets only some rules does not get this one until it is added.
- The version that brings this cannot tell of itself: the first message is about the one
  after it.
- The look for a release is not signed, unlike the release. A false message could be sent by
  whoever controls GitHub's answer, but what it leads to installs only signed releases.

## Alternatives considered

- **Upgrading by itself.** It restarts the control plane, and release notes can ask for
  something first.
- **A mailing list.** One more thing to sign up for, and an address for us to keep.

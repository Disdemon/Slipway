# ADR-082: More alert channels

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

Alerts went to Discord, Slack, email, Telegram or a signed webhook (ADR-014,
ADR-023, ADR-054). Companies on Microsoft Teams or Google Chat, people with a
chat server of their own, and people who want their phone to buzz had to write
something in between. Nothing woke the person on call, and closed the incident
when it was over.

## Decision

**Seven more kinds of channel:**

| Channel | It takes | It sends |
| --- | --- | --- |
| Microsoft Teams | the address of a workflow | an Adaptive Card |
| Google Chat | a space's webhook URL | a text message |
| Mattermost, Rocket.Chat | an incoming webhook URL | an attachment |
| ntfy | a topic's address, and a token if it needs one | a notification |
| Gotify | the server's address and an application's token | a notification |
| Pushover | an API token and a user or group key | a notification |
| PagerDuty | an integration key, and US or EU | an incident, closed when the alert ends |

- **Teams means workflows.** Microsoft retired the older Office 365 connectors.
  A workflow's address has no fixed host, so only a link to Teams itself, which
  people paste by mistake, is refused.
- **An alert's text cannot make links or mentions.** Part of it comes from
  containers. Each message keeps it as plain text in the way its service allows.
- **PagerDuty gets the same key when an alert starts and when it ends**, made of
  the alert's number and start time, so that two Slipways that share an
  integration never close each other's incidents. A test opens an incident and
  closes it.
- **Keys and tokens are kept like a Telegram bot's**: encrypted, never shown
  again, and left out of errors. The command line reads them from standard input.
  A webhook URL and an ntfy topic work as passwords too, and are shown shortened.
- When a service refuses, its own reason is shown.

## Consequences

- slipd has to reach each service that is used, from inside its network.
- Going back to a version from before this removes channels of these kinds.
- Nobody has sent through real accounts of these services yet: the messages
  follow their documentation, and tests check them against that.

## Alternatives considered

- **One "any service" channel with a template for the body.** It covers
  everything and leaves the work, and the escaping, to the person.
- **A library for a hundred services.** Many would never be used, and each is
  code that sees secrets.

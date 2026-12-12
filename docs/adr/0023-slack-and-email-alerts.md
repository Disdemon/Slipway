# ADR-023: Slack and email alerts

**Status:** Accepted

## Context

[ADR-014](0014-observability.md) sends alerts to Discord and to a signed
webhook, and every alert to every channel. The MVP promises Slack and email
too. Once email is in, "every alert everywhere" gets noisy: an on-call
inbox wants "a service is down", not every restart loop on a staging box.

## Decision

**Slack through an incoming webhook.** A Slack channel is a
`https://hooks.slack.com/services/…` URL, like a Discord channel: no Slack
app to create, approve or keep a bot token for. The message is one coloured
attachment (red firing, green resolved, purple test) whose title links to the
service or server in the Control Center, with the time in the reader's own
time zone. Text from containers is escaped (`&`, `<`, `>`), so a log line
cannot mention `@channel` or make a link. The API shows the URL shortened,
because it holds the webhook's token. Slack's short error words, such as
`no_service`, are kept with a failed delivery.

**Email through one SMTP server, set once.** Settings → Email (or `slip
alerts smtp set`) takes a host, a port, the security (STARTTLS by default,
implicit TLS, or none for a relay on the same network), an optional user
name and password, and the from address. Saving connects and signs in
first, like the backup bucket check, so a typo shows at once. SMTP works
with every provider (Amazon SES, Resend, Postmark, Mailgun, Gmail,
Microsoft 365, a company relay) without an SDK for each. Slipway signs in
with PLAIN or LOGIN, and never sends a password without TLS except to this
machine. TLS 1.2 or later, with the server's certificate checked.

An **email channel** is then a list of up to 20 addresses. Each alert is one
plain-text message to all of them, with `Auto-Submitted: auto-generated`.
The email that says an alert resolved replies to the one that said it
fired (`In-Reply-To`), so mail apps show them as one thread. Values from
containers cannot start a new header.

**Each channel picks its rules.** A channel has a list of rules it gets,
or none for every rule, including rules added later. New channels get every
rule; the Alerts page and `slip alerts channel rules` change it. Tests go to
any channel. Switching a rule off (ADR-014) still stops it everywhere.

**Alerts only.** No digest or weekly summary email.

## Consequences

- The SMTP password is stored in Postgres as it is, like the backup secret
  key; encryption at rest for secrets will cover it.
- Removing the SMTP server keeps the email channels; they fail, and say
  why, until one is set again.
- Slack threads (posting "resolved" under the alert) need a bot token and
  `chat.postMessage`; with webhooks the resolution is its own message.

## Alternatives considered

- **A Slack app with a bot token** — threads and any channel from one app,
  but a longer setup and a token with wider reach than one channel's
  webhook.
- **An SMTP server per email channel** — flexible, but the same server
  typed again for every list.
- **One provider's HTTP API (such as Resend)** — easiest to set up, but ties
  Slipway to that provider.

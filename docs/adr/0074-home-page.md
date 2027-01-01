# ADR-074: A home page

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

The first page after signing in was a list of projects. It showed that
something was wrong as a count, and left what, where and since when to the
inbox, the alerts, the servers and each project's own page.

## Decision

The first page answers, from top to bottom: is everything fine, what needs
someone, how is each project, what happened last, and how are the servers.

- **The heading is the answer:** "All is well", or how many things need
  attention, with each listed below it and linked to the page that deals with
  it.
- **What needs attention** is what the member's inbox has open (ADR-068), then
  what no alert has told of yet: an app that is not well, or a server that is
  not connected. A thing is listed once. Apps on a server that is away are told
  of with the server.
- **A project's card** has its requests over the last 24 hours (ADR-073), an
  hour a bar, beside its apps and their state.
- **Latest activity** is the timeline (ADR-043) of all the projects the member
  can reach.
- **What is still to set up** is for admins: an update, backups of DokForge
  itself, somewhere to send alerts. Each can be hidden, in that browser.

One new call, `GET /api/v1/overview`, returns the requests and events of the
projects a member can reach. As on a project's own page, only admins see who
did something. The rest comes from calls the dashboard already made.

## Consequences

- "All is well" is about what DokForge can see: containers, health checks,
  servers, alerts. An app that answers with the wrong page is not among it.
- An alert rule that is switched off does not reach the inbox, but an app that
  is down is still listed here.
- The projects are no longer a page of their own.

## Alternatives considered

- **A page of charts.** It looks busy and leaves reading them to the visitor.
  Charts are one click away, on the Metrics pages.
- **Panels each member arranges.** More to build and to set up, for a page
  whose job is to need no setup.

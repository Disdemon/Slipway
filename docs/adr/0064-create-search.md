# ADR-064: One search for everything a project can run

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

Making a service began with a question about how it is packaged: a repository, a
template, an image or a Compose file. People know what they want to run, not
which of those it is. Public repositories and images had to be found elsewhere
and their address pasted.

## Decision

**Create opens one box that searches everything**: databases, ready-made apps,
your connected repositories, public repositories on GitHub and images on Docker
Hub. Picking one opens the form it always had, filled in. An address or an
image name that is typed or pasted is used as it is.

**slipd asks GitHub and Docker Hub, not the browser.** The dashboard's pages may
only talk to slipd, and that stays so. The request has the search and nothing
about who asks. Where the GitHub App is installed its token is used, as GitHub
allows more searches with one; private repositories are left out of the public
results either way.

**Few requests are made.** The dashboard asks once typing stops, from three
letters on, and slipd keeps an answer for ten minutes. When a site says it was
asked too often, slipd leaves it alone for as long as it says, and the box says
so. Everything else in it keeps working, as it does on a server with no way out
to the internet.

**What is safest to pick comes first**: what Slipway runs itself, then what is
yours, then official images, then GitHub. Images anyone uploaded come last and
say so. Searching for a well-known app finds copies of it by strangers, with
nothing but the name to tell them apart.

**An image picked from Docker Hub offers its versions**, so that people do not
run whatever `latest` becomes.

Only those who can deploy can search.

## Consequences

- What people search for is sent to GitHub and Docker Hub from the server.
- Without the GitHub App, GitHub allows ten searches a minute for the whole
  server.
- A public repository that is not yours sends no word of new commits. It is
  built again when someone presses Deploy, and the form says so.

## Alternatives considered

- **Searching more registries and git hosts.** Two answer most searches. The
  others work by address.

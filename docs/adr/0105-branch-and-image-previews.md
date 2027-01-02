# ADR-105: Previews of a branch or an image

- **Status:** Accepted
- **Date:** 2026-12-27

## Context

A preview came only with a pull request (ADR-009). People also want to show a
branch before there is a request, and to try an image somebody else built: a
release candidate, or what their own CI pushed.

## Decision

- **The same previews, asked for by hand.** A developer picks an app, and a branch
  of its repository or another image. Everything else is as for a pull request:
  a copy of the base environment without its secrets, empty volumes, one address per
  app, a time limit and a place among the project's most.
- **A branch's preview is of the repository, not of one app.** Every app built from
  that repository is built from the branch, as a pull request's are. There is one
  preview per branch and project.
- **It follows the branch.** The webhook that builds the apps updates the preview on a
  push, with the watch paths and skip markers they have, and removes it with the
  branch.
- **An image runs in the place of one app**, also of one built from git. It does not
  follow its tag: nothing tells DokForge about a new image. Asking again looks the
  tag up again.
- **Asking again is how to update.** It takes the newest commit or image and starts the
  time over, so there is one call, one command and one button for both.
- **Names come from what is previewed.** `feature/gift-cards` is `gift-cards`, and
  `acme/web:2.0-rc1` as `web` is `web-2-0-rc1`. A name that is taken gets a few
  characters more. `pr-<N>` stays for pull requests.
- **A branch's code is trusted.** Whoever can push it can already open a pull request
  that is previewed, and only a developer of the project can ask.

## Consequences

- A branch with a preview that gets a pull request has two, until one goes. Joining
  them would move an address people may have been given.
- Without a webhook a preview of a branch works, and is updated only by hand.
- An image is run with the app's variables, ports and health check. One that needs
  others fails its health check in the preview, and nowhere else.

## Alternatives considered

- **A copy of the environment with the branch changed by hand.** Possible before, but it
  stays until somebody remembers it, and has no address.
- **Previews of every branch by themselves.** Most branches are never looked at, and each
  would take memory.

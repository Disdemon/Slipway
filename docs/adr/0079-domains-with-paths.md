# ADR-079: Domains with paths

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

A domain led to one service. Many projects put a website and its API on one
address, such as `shop.example.com` and `shop.example.com/api`, so that
browsers need no cross-origin rules and cookies are shared. In Slipway that
took a proxy of one's own. A Compose file that did it with `PathPrefix` gave the
whole domain to whichever service came last, and the catalogue left such apps
out.

## Decision

**A domain still belongs to one service.** Its rules (ADR-053) can say that some
of its paths lead elsewhere: to another service of the environment, or to
another port of its own. The certificate, DNS, uptime check, password, redirects
and headers stay with the domain, so there is one place to look.

- A path is a prefix of whole parts: `/api` takes `/api` and `/api/users`, not
  `/apiary`. The longest wins, whatever order they are written in. There are no
  patterns.
- The service gets the address as it was, or without the path if asked to.
- Like other rules, paths change only the proxy: nothing is deployed, and they
  do not wait for a review.
- The domain's password covers its paths and is not passed on. A service's
  maintenance page shows at its paths and nowhere else.
- `slipd` sends the target's containers, on this server and on others, as it
  does for replicas (ADR-034). So the two may run on different servers, and a
  target that moves is followed.
- A path to a service that is not there answers 503. Setting one in the
  dashboard is refused; a file may name a service that it makes later.
- A service that a path leads to cannot sleep or run once. Only a domain's own
  service is woken by a visitor.
- Requests to a path count for the service that answered, in its logs and
  traffic, if it runs on the server the visitor reached. Otherwise they count
  for the domain's own.

An agent that does not know paths would send every visitor to the domain's own
service, which may show what should be behind another. So `slipd` refuses to set
paths on such a server.

**Compose files say it already.** `Host(...) && PathPrefix(...)` gives a path of
the domain to that service, and `stripprefix` cuts it off. The service with the
rest of the host owns it. Applying the file again replaces the paths, and
leaves the password and other rules as they are: the file says nothing of them.

## Consequences

- 7 more apps in the catalogue, 650 in all. They load and are checked like the
  others, but have not been deployed for a test.
- A service with no domain of its own has no uptime check by default, also when
  a path leads to it.
- Removing the last `PathPrefix` rule from a Compose file leaves the domain's
  paths as they were. They are removed in the Domains tab.

## Alternatives considered

- **A domain that several services list**, each with a path. Then the password
  and the certificate have no owner, and two services can disagree about them.
- **Patterns.** They need an order that people have to maintain, and are easy to
  get wrong.

# ADR-085: API reference

- Status: accepted
- Date: 2026-12-23

## Context

The dashboard and `slip` do everything through one HTTP API, and API tokens let
anyone use it. Nothing said what is in it: people had to read our source, or
watch what the dashboard sends. The API has about 280 routes and changes often,
so a reference written by hand would soon be wrong.

## Decision

**The reference is made from the source.** `internal/api/apidoc` type-checks
`internal/api` and reads from it, for each route: the role it needs, what it
reads from the address, the type of its body, and the status and type it answers
with. The comments of types and fields become descriptions, with the names
fields have in JSON. The result is `internal/api/openapi.json`, OpenAPI 3.1.

We did not annotate handlers with comments in a language of their own, as other
generators ask: those are written by hand too, and nothing checks them.

**What a route is for is written by hand**, a line each, in `routes.go`. A route
without a line fails the build of the reference, and so does a line without a
route, a parameter nobody explained, and an example with a field that the body
does not have. A test makes the reference again and compares.

**Some routes are left out, by name and with a reason:** the dashboard's own
sign-in, a person's own two-factor and passkeys, steps of connecting GitHub that
need a browser, and what git hosts and probes call.

**It is in two places.** The website draws it as pages. Each Slipway serves its
own at `/api/v1/openapi.json`, without signing in, so a client can be made for
the version that runs. It has nothing that the public source does not.

## Consequences

- The reference says which fields an answer always has. For a body it does not
  say which are needed, because the code does not say so in a form that can be
  read. An answer of 400 does.
- Most fields have only a name and a type. A comment on the field in the source
  is all it takes to describe one.
- The API keeps no promise yet that a route stays as it is. That comes with 1.0.
- The file is about 500 KB in the repository and in `slipd`.

# ADR-106: AI tools sign in with your account

**Status:** Accepted

## Context

The MCP server (ADR-040) takes an API token. So connecting an AI tool means making a
token, copying it, and pasting it into a file that stays on a disk for months. Some tools
cannot be given a token at all: they know only "sign in". ADR-040 left that for later.

The protocol says how signing in works: OAuth 2.1 with PKCE, where the MCP server tells
the tool who to ask, and the tool sends the person's browser there.

## Decision

**slipd signs people in to its own MCP server.** It is both the resource and the
authorization server, at the address the tool used. `/mcp` answers 401 with where to
read about it, `/.well-known/oauth-protected-resource/mcp` names the server, and
`/.well-known/oauth-authorization-server` says how it works.

**The dashboard asks.** The tool sends the browser to `/connect`. The person signs in as
always, with whatever the team requires, and sees who asks, whether a site vouches for
that name, and where the browser goes next. They choose whether the tool may make
changes, and in which projects. Only a session can say yes: a token cannot let in
another tool.

**A connected tool is an API token that is renewed.** The token lasts an hour. A renewal
key makes the next one, and works once. Each lives as a hash in `api_tokens`, so the
member's role, the project limits, the audit log, and removal with the member or a new
password hold with no second set of rules. After 30 days without use it ends.

**Copies are noticed.** All renewal keys of one sign-in share a part. A code used twice, or
a renewal key that is not the newest, ends the tool's access, since one of the two who hold
it stole it. For a minute the same key gets
the same answer, for a tool whose answer got lost or that runs in two windows.

**Its token opens only the MCP server.** The rest of the API refuses it. The tools there
turn changes to an app into plans, so an AI tool cannot go around the rules for what an AI
may do without asking (ADR-039). A pasted API token can, as before.

**Two ways to be known, neither stored.** A tool may be named by the address of a page
that describes it, which its domain vouches for. slipd reads that page only for somebody
signed in, only from public addresses, follows no redirects, and keeps it for an hour.
A tool without one registers, and gets an ID that holds its name and addresses. Anyone
may register, so a table of registrations would only be something to fill.

**Where the browser may go.** To an HTTPS address, to this computer over HTTP on any port,
or to an app that opens its own kind of address: known editors, or one named after a
domain. It must be one the tool named. Domains with letters that can look like others are
refused unless written as `xn--`, which is then what the page shows.

**No scopes.** The person chooses on the page, in words. A tool asking for scopes changes
nothing.

## Consequences

- Connecting is an address and a click. No key is copied, and none lasts for months.
- The dashboard needs HTTPS, and for tools that run on the internet a public address.
- Codes, pages and the last minute's renewals are kept in memory. After a restart of slipd
  a sign-in in progress has to start over.
- A name without a page behind it is only what the tool says. The page says so.

## Alternatives considered

- **A library for OAuth servers.** The Go one we looked at had its last release in 2024 and
  wants a storage layer of its own. With no client secrets, scopes or ID tokens, what is
  left is one page and two kinds of trade. The types, and the client that the tests sign in
  with, come from the protocol's own Go library.
- **An outside sign-in service.** Another thing to run and to break, for a server that
  already knows who its members are.
- **Tokens that carry their own claims.** Ending one at once would need a list to check
  anyway.

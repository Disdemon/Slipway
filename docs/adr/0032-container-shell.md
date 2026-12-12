# ADR-032: Container shell

**Status:** Accepted

## Context

Logs (ADR-014) and AI diagnosis (ADR-013) answer most "why is it broken"
questions, but sometimes you need to look inside: run a migration, check a
file, open `rails console`, query the database. Railway, Dokploy and
Coolify all offer a terminal into a running container. Without one,
Slipway users had to SSH into the server and find the container by hand,
which skips the role checks (ADR-031) and the audit log (ADR-028).

## Decision

**Who.** Developers and up, through a route at the deploy level; Viewers
never, and a member limited to some projects only into those. A shell can
print the container's environment, secrets included, which Developers
otherwise cannot read back (ADR-031). That adds convenience, not reach: a
Developer could already deploy code that prints it.

**Where.** A Shell tab in the service panel (xterm.js, loaded only when
the tab opens), a "Shell into …" item in Ctrl+K, and `slip shell <name>`
from your own terminal. `slip shell <name> -- cmd args` runs one command
and exits with its exit code, with piped input going to it; `--console`
opens a database's own client.

**Databases.** A database service's tab has a second button for its own
client, signed in as the user Slipway made: `psql`, `mysql`, `mariadb`,
`mongosh` or `redis-cli`. Passwords come from the container's environment
or a file only the user can read, never a command line, except mongosh's,
which reads it from nowhere else.

**The path.** The browser or `slip` opens a WebSocket to slipd at
`GET /api/v1/projects/{p}/services/{n}/shell`. slipd asks the service's
node, over the request stream every node already keeps (ADR-013), to start
the command; the node finds the service's running container, starts a
`docker exec` with a TTY, and opens a new two-way gRPC stream, `Shell`,
naming the session. slipd pairs the stream with the WebSocket by session
ID and node, and bytes flow both ways: input and resizes down, output up,
and finally the exit code. Docker's exec is taken over on its own
connection, so a command without a terminal can read end of file.

Messages on the WebSocket are JSON both ways: typed text (`i`), piped
bytes (`b`, base64), `resize`, `eof`; and from slipd the session, output
(`o`, base64), `exit`, or `error` alone when it could not start.

**Cross-site requests.** A WebSocket cannot carry the custom header the
API asks browsers for (ADR-008), so a session cookie is accepted only with
an Origin header naming slipd's own host. API tokens need no Origin.

**Limits.** At most 32 sessions open at once across the cluster; a session
with no input or output for 30 minutes is closed. Closing the tab or
losing the connection hangs up the command, as a dropped SSH connection
would.

**Audit.** `service.shell.open` records who opened what kind of session
(shell, console or command) into which service, or why it could not open.
`service.shell.close` records how it ended (exited, closed, idle), its
length, the exit code, and each line typed. Lines are rebuilt from
keystrokes: backspace and Ctrl-U apply, Ctrl-C drops a line, and escape
sequences such as arrow keys are skipped, so a line recalled from history
or completed with Tab shows as typed, not as run. Values that look like
secrets are cut (`NAME=value` where the name says it is one, `--password`,
`-p…`, credentials in URLs, bearer tokens), and a line typed after a
password prompt is kept only as "a reply to a password prompt". At most
500 lines are kept per session. What the command prints is not kept: it
can be large, and it is where secrets show.

## Consequences

- Debugging no longer needs SSH to a server, and what was done shows in
  the audit log under the person's name.
- The dashboard has its first large dependency, xterm.js, in its own
  chunk.
- The line record is a best effort, not a transcript: someone set on
  hiding a command can, for example by pasting it from history.

## Alternatives considered

- **Admins only.** Keeps secrets strictly with Admins, but makes
  Developers ask an Admin for routine work, while they can already reach
  secrets through code they deploy.
- **A full transcript.** Most thorough, but output holds secrets and grows
  large; the lines typed say what was done.
- **SSH to the node.** Needs keys handed out per server, bypasses roles
  and the audit log, and does not cross the mesh to a container.
- **Server-sent events and POSTs instead of a WebSocket.** Works through
  any proxy, but adds a request per keystroke; the edge proxy (Caddy)
  carries WebSockets already.

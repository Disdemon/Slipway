# ADR-122: Following one request through all apps

**Status:** Accepted

## Context

Metrics say that a page is slow, and logs say what each app printed. Neither says why one
request took two seconds when it passed through three apps and a database. For that, each
app has to note what it does and for how long, and the notes have to be put together.

OpenTelemetry does this for most languages, but somebody has to add it to every app, run a
place that collects, and run another that shows. On a small installation nobody does.

## Decision

**A service has a setting, `trace`, that has its requests followed.** It is off by default.
Changing it is a deploy, like any setting of the container.

**OpenTelemetry's own packages do the recording.** For Node.js, Python, Java and .NET they
load into an app without a change to its code. The agent copies the package out of
OpenTelemetry's image once per server, mounts it read-only into the container, and sets the
variables that load it. It finds the language by looking at the image in a container that
never starts. Whoever knows better sets the language by hand. A variable the app sets itself
is never replaced.

**An app in another language records by itself.** It gets the same variables for the address
and the format, so an app that has OpenTelemetry built in works without settings.

**What goes wrong with recording never stops an app.** If there is no package, or an image
cannot be looked at, the app starts without it, and the page says why.

**The edge proxy gives each visitor's request its number.** It also chooses which requests
are followed: all, or one in 4, 16, 64 or 256, by the digits of that number. All apps on the
way keep to the choice, so a request is followed as a whole or not at all. A number that a
request brings along is kept.

**Apps hand their notes to the edge proxy, which they reach already.** It listens on a port
that is not published, and passes them to the agent on a socket with the address
they came from. The agent finds the service by that address, so an app cannot write into
another's.

**Notes stay on the server they were made on**, in the store that holds the logs, for 3 days
and at most 256 MB. slipd asks all servers when somebody looks, and puts the parts of a
request together. Nothing is sent to anybody else.

**Values are taken out before anything is stored.** Queries lose the values in them, Redis
commands everything but the kind of key, and addresses what follows the question mark.
Headers, visitors' addresses, and everything named like a password or token are dropped.

**The page says what stands out.** The same query many times, one call that took most of the
time, or the step where a failure began is said in a sentence above the steps. Steps of the
app's framework are hidden until asked for.

## Consequences

- An app that is followed uses some more CPU and memory, and starts more slowly.
- A Go, Rust, PHP or Ruby app shows only how long it took until OpenTelemetry is added to it.
- Following one request in 16 may miss the slow one, so every request is followed unless
  somebody asks for less.
- A visitor who sends a number that says "do not record" is not followed.
- An app may send 1,000 steps a second. More are dropped, and the page says so.
- Static websites ([ADR-121](0121-sites-without-a-container.md)), databases, and what runs once
  have nothing to follow. The time of a database is seen from the app that asked it.
- An older agent ignores the setting. The app runs, and the page says that its server records
  nothing.

## Alternatives considered

- **Write our own recording.** It would be years behind what OpenTelemetry has for each language.
- **Run Jaeger or Tempo with a collector.** Two or three more programs for every installation,
  with a page of their own that knows nothing of deploys, logs and services.
- **Watch system calls in the kernel.** It needs no change in any app, but sees little inside
  encrypted connections, and cannot tell reliably which query belongs to which request.
- **Send everything to slipd.** Its database would fill with what hardly anybody looks at, and
  servers in other places would pay for the traffic.
- **On for every app.** It costs memory, and changes how an app starts, without anybody
  asking for it.

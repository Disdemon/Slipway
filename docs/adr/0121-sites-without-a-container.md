# ADR-121: Websites of files only need no container

**Status:** Accepted

## Context

Many apps are only files once they are built: a landing page, documentation, a single-page
app. DokForge ran each in a container of its own, with a web server in it. That server used
memory day and night, had to pass a health check, could crash, and sat behind the edge
proxy, which is a web server already and could have sent the files itself.

## Decision

**A service has a setting, `site`, that has the edge proxy serve it from files.** Nothing
of the service runs. It is off by default.

**The image stays what is built, kept and rolled back.** Builds, the registry, previews,
history and rollback work as before, from git, from an upload or from an image. To deploy a
version, the agent makes a container from its image that it never starts, copies the
website's folder out of it, and removes it. The files go to
`<data dir>/proxy/sites/<service>/<version>`, which the proxy already sees.

**A new version is one changed link.** The proxy serves `sites/<service>/current`. The agent
unpacks a version beside the others and then changes that link, in one step, so no visitor
gets half of one. The proxy is not reloaded. The version before stays as `previous`, and
older ones are deleted. If anything fails, the link is not touched and the website stays as
it was.

**Who has the old page open still gets its scripts.** Build tools name scripts after
their content, so a deploy removes the names an open page asks for next. Files below the
assets folder are looked for in `previous` too.

**Browsers keep what cannot change and ask about everything else.** A file in the assets
folder with a hash in its name is cached for a year. All else is asked about on each visit,
which costs a short answer when nothing changed: files that are the same in two versions
keep their time, and with it their ETag.

**The build says what the website is.** Railpack knows where a framework puts its files,
what it calls the assets folder, and whether `index.html` answers every address. The builder
hands that over with the build, and dokd keeps it with the build. `folder` and `fallback`
can be set by hand, for a Dockerfile or a finished image. A repository with a Caddyfile of
its own has rules we would drop, so nothing is reported for it.

**It is suggested, not done.** When a build comes to a website, the app's page suggests to
serve it without a container, once. An app's image can do more than its files show, such as
a redirect in the server's configuration, and only its owner knows.

**A folder without an `index.html` fails the deploy.** So does one that does not exist.
A wrong folder could show visitors the app's source. Files that start with a dot (except
`.well-known`), and the files at the top that say how to build or serve it, are never copied.
Links that lead out of the folder are left out.

**What needs a program is refused:** volumes, config files, server ports, a start command, a
pre-deploy command, running once and automatic scaling. A setting that did nothing without
a word would be worse. Replicas work: each server keeps the files.

**The image scan leaves it out.** Nothing in the image runs, so its holes reach nobody, and
the web server that does run is part of DokForge.

**An older agent gets no such version.** It would run the image. The deploy fails and says
which server to upgrade, as with [ADR-116](0116-stop-first-services.md).

## Consequences

- No memory is set aside, and there is nothing to crash, restart, or put to sleep.
- The files are on the server twice, in the image and unpacked, and those of the version
  before as well. One website may have 4 GB and 200,000 files.
- There is no console and no output. Requests are still counted and logged.
- Other apps cannot reach it at a private address, only at its domain.
- A path of a domain that leads to a website works only if that website is on the server
  that answers for the domain. Elsewhere visitors get "Nothing is running here yet".
- An edge proxy that is down takes these websites with it. It takes the others with it too.
- Cron jobs of the service still start its image in a container for each run.

## Alternatives considered

- **Keep the container and give it less memory.** Every website would still be a process to
  watch, and a deploy would still start one and wait for it.
- **Put the files in a bucket.** A small installation has none, and it would be one more
  thing that must be up.
- **Mount the image into the proxy.** The proxy would have to be made again for every
  deploy, and all websites with it.
- **One shared web server container beside the proxy.** It would do what the proxy already
  does, one step further away.
- **Turn it on for every app a build finds to be files.** Deploys that worked yesterday
  would be served another way today, without anybody asking for it.

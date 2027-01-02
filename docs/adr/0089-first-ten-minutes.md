# ADR-089: Look before asking

- **Status:** Accepted
- **Date:** 2026-12-24

## Context

Deploying a repository from the dashboard asked for its branch, a name, a
domain and a port, and said "you can add variables next". Whoever left the
port empty got 80, and an app that listens on 3000 then answered nothing. The
first deploy of an app that needs a database or a secret failed, and the
second had to wait for its variables. All of that is written in the repository
already: in its Dockerfile, and in the `.env.example` that most have.

## Decision

- **dokd looks first.** `GET /api/v1/discover/repository` reads a few files of
  a repository at its newest commit and says which branch it starts on, whether
  it has a Dockerfile, on which port the app answers, which variables it names,
  and whether it has a Compose file. `GET /api/v1/discover/image` says which
  port an image exposes. Both only help to fill in a form: what they cannot
  read they leave out, and nothing is saved. They use the same saved sign-ins
  as a deploy does, and are for members who may deploy.
- **The port** is the Dockerfile's `EXPOSE`, `PORT` in the example file, the one
  its Compose file publishes, or that of the image it starts from, in that
  order. An app built without a
  Dockerfile is told its port, so there it is always right. If a Dockerfile
  names none, the form asks.
- **The variables** come from `.env.example` or one of the names like it.
  Without one, they are those of the app in the Compose file, if it is clear
  which of its services that is. A
  value that is of no use in a deployment is shown as an example and never
  sent: a password, a placeholder, or an address on `localhost`. What is left
  empty is left out.
  - The address of a database becomes a reference to one in the environment, or
    to a new one that is made first.
  - The app's own address becomes `${{app.DOKFORGE_PUBLIC_URL}}`.
  - A secret that may be any random text gets one, made in the browser.
  - Names that end up in the built files, such as `VITE_…` and `NEXT_PUBLIC_…`,
    also reach the build (ADR-049).
- **It gets an address at once**: the free one, unless somebody chooses their
  own domain or to keep it private. An image that answers on a database's or a
  queue's port stays private.
- **Only the repository is asked.** The rest of what DokForge found is shown in
  three lines. The name, branch, folder and files to keep are under *More
  settings*.
- **A new service takes its secrets with it.** `PUT …/services/{name}` accepts
  `secrets` for a service that does not exist yet, so its first deploy already
  has them. For one that exists it refuses them: a client that sends the whole
  service must not replace secrets by accident.

## Consequences

- An app with a database and secrets of its own can be up after pasting one
  address and pressing Deploy.
- The rules that tell a secret, a database or the app's own address go by the
  variable's name, and will be wrong at times. Every value can be changed
  before the deploy, and later.
- Asking a registry for an image's port counts as a pull to Docker Hub. The
  answer is kept for ten minutes.

## Alternatives considered

- **BuildKit's own Dockerfile parser.** Exact, but it brings about thirty
  libraries to read one instruction. A short reader of `FROM`, `ARG`, `ENV` and
  `EXPOSE` does, and only a suggestion depends on it.
- **Finding the port once the app runs**, by looking at what it listens on.
  Right in more cases, but only after a first deploy that seems to fail. It can
  still be added for apps that say nothing.
- **Sending the example file's values as they are.** They hold passwords such
  as `changeme`, which would then be somebody's real one.

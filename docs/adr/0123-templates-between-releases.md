# ADR-123: New versions of templates between releases

- **Status:** Accepted
- **Date:** 2026-12-31

## Context

The apps DokForge tests are built into `dokd` (ADR-021), so a new Ghost reached
a server only with the next DokForge. The community apps come from a file every
server fetches each hour (ADR-038), but nobody moved them to newer versions: that
took an import by hand.

Building the tested apps in was a choice, for two reasons that still hold. What a
server deploys was tested with the DokForge it runs, and it works without a
network.

## Decision

### The apps DokForge tests

**They are published when their test has passed.** The workflow Templates deploys
the templates that changed on main, as it did before. Those that pass are also
deployed on the latest release, which is what most servers run. What passes both
is published. A template that fails stays published as it was.

**Servers fetch them every hour**, like a catalogue, and keep the last copy. The
built-in ones stay: they are what a server without a network has.

**The newer one counts.** Every published template lists the versions of it that
came before, by the hash of its files, from the git history. A server takes the
published one only if the one built into it is on that list. After an upgrade of
DokForge the built-in one may be the newer, and then it counts until the next
fetch.

**A template may ask for a newer DokForge.** One that uses a setting a server does
not know does not load there, and the server keeps the one it has. Where an older
DokForge would load it and get it wrong, `needs = "v0.6.0"` in `template.toml` says
so.

**They are signed.** An app DokForge tests deploys without the warning a community
app has, so it must not be enough to be able to write to a branch. The workflow
signs what it publishes as releases are signed (ADR-055), and a server accepts
only a signature by that workflow on the main branch. The signature is in the same
file as what it signs, so that nobody gets one without the other.

It is in the list of catalogues as *Apps DokForge tests*, and admins can turn it
off. Then a server has the apps that came with its version.

### The community apps

**A weekly job moves them on.** It asks the registries which images have a newer
version, starts every app that does on a fresh server, and opens one pull request
with those that started. A person merges it, and servers have it within the hour.
The next run replaces a pull request nobody merged.

What counts as newer is narrow on purpose:

- The same kind of tag: `1.4-alpine` moves to `1.6-alpine`, not to `1.6`.
- The same major version. A new one is for a person to look at.
- For a database, only the last number of its version, as it may not read the data
  of an older one otherwise.
- Parts of an app that have the same version move together, or not at all.
- An image pinned to a digest because its tag moves gets the tag's newest.

**An import keeps them.** `catalogue/versions.json` has what each app was imported
with and what it runs now, and the import lays it over what it writes.

**Merging starts the changed apps once more**, on main, so that the marks in the
Marketplace are of what people get.

## Consequences

- Nothing changes for an app that runs. It is offered the update, as before
  (ADR-083).
- A test shows that a new version starts and answers on an empty server. It does
  not show that it can read the data of an older one. The offer says to take a
  backup.
- A server asks GitHub for one more file an hour, and Sigstore for its keys when
  that file has changed.
- GitHub starts no checks on a pull request that a workflow opens, so the job runs
  the catalogue's tests before it opens one. If the repository does not let
  workflows open pull requests, the job opens an issue with the link instead.
- `.github/workflows/templates.yml` is a name servers check. If the file is
  renamed, servers that run an older DokForge stop taking new versions.

## Alternatives considered

- **All templates online, none built in.** One way less, but a server without a
  network could deploy nothing.
- **A version number in each template.** Someone has to remember to raise it. The
  hash of the files cannot be forgotten.
- **Renovate for the community apps too.** It stops at the first registry that says
  no, and with about 860 images one always does. It also has no step between
  finding a version and proposing it, in which the app could be started.
- **Merging without a person.** The test does not see everything, such as an app
  that starts and has lost a feature.

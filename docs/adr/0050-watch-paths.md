# ADR-050: Watch paths and skip markers

- **Status:** Accepted
- **Date:** 2026-12-13

## Context

A repository can hold several services, each with its own build folder
(`--context`), but any push to the branch built every one of them. In a
monorepo that wastes builder time, restarts services that did not change and
fills the deploy history with noise. Some commits, such as a note in a README,
should not deploy anything at all.

## Decision

**Watch paths are one list of globs per service**, part of its git source.
- Globs are relative to the repository root, not to the build folder, so a
  service can watch a shared folder outside what it builds.
- `**` crosses folders, and a plain path also names everything under it.
- A pattern starting with `!` leaves files out. It wins over the others,
  whatever the order. A list of only `!` patterns watches everything else.
- An empty list builds on every push, as before.

**Skip markers are read from the head commit message**, anywhere in it and in
any case: `[skip deploy]`, `[deploy skip]`, `[skip dokforge]`, `[skip ci]`,
`[ci skip]` and `[no ci]`. They skip every service the push would build, and
the stacks (`dokforge.toml`, Compose) it would apply.

**A push is compared with what each service was last built from,** not with
the push before it. That one may have been skipped by its marker, lost on the
way, or made before its folder was watched, and its changes are still to be
built.

**Whatever cannot be told is built.** Skipping a change that mattered is worse
than a build that was not needed. A push builds a watched service when:
- the host does not give a whole list of the changed files (a force push, a
  new branch, a list that was cut short, an API that failed or took too long),
- the service has no image yet, or its last build failed or was canceled, or
- its source settings changed, which queues a build by itself.

Manual builds ignore both filters.

**Where the changed files come from.** The delivery's own commit list is used
only when the push starts at the commit the service was built from, and the
host says enough to know the list is whole. Otherwise, and always for
Bitbucket, which sends no file names, DokForge compares the two commits through
the host's API with the token it already has for the repository. It asks once
for each commit compared from, only when a service has watch paths.

**A delivery is finished once it is taken.** The host hanging up does not cut
it short. All its questions to the host share one deadline of seven seconds,
under the ten that hosts commonly wait; what is unanswered by then is built.

**A skip is visible.** The delivery's answer names each skipped service and
why, and the service's timeline records it. A skip by watch paths also gets a
successful `dokforge/<service>` commit status reading `Skipped: ...`, so a
required check does not wait for a build that will never come. A skip marker
gets no status: anyone who can write a commit message could otherwise turn a
required check green for code that was never built.

**Previews use the base environment's image** for a service the pull request
does not touch, so the preview is whole without building it.
- A service the request touches is built. A later push builds it again only if
  the commits since its last build touch it, or what its builds get has changed
  (ADR-049).
- The base's image holds the values of the base's builds. A service whose
  builds would get another value in the preview, such as the address of the
  preview's own API, is built although the request does not touch it. A secret
  the preview was not given is no such difference.
- A request that touches no watched service, where nothing else of the
  repository would be built, gets no preview.
- A skip marker in the head commit leaves the preview as it was, and does not
  extend its life.
- Because a preview can run another service's image, a builder's registry now
  keeps every image any service runs (ADR-017), not only the ones run by the
  service that built them, and remembers where an image was built after that
  service is removed.

**Declared like the rest of the source.** `watch` in `dokforge.toml`,
`dok run --watch`, `dok watch-paths`, the dashboard's service panel and
`PUT /api/v1/projects/{project}/services/{name}/watch`. Changing only the
watch paths builds nothing. In `dokforge.toml`, leaving `watch` out keeps what
the service has, and `watch = []` clears it.

## Consequences

- Pushes to a monorepo build only what changed, and the history says what was
  left out.
- A skipped service stays on an older commit than the branch head. Its
  timeline says so, but its current build does not.
- GitLab and Gitea push deliveries do not say whether a push was forced.
  Without a token, DokForge reads the delivery's file list, so a force push that
  drops the commit a service was built from can miss what it changed. Build by
  hand after one.
- A change to a build variable is not a push: it builds the running commit
  again (ADR-049), whatever the watch paths say.
- Without a token, hosts other than github.com cannot be asked to compare, so
  the push after a skipped one builds.
- While a build is under way, a later push is compared with its commit. If that
  build then fails, the next push builds.
- A squash merge whose message quotes a commit that had a marker is skipped.
- Deciding what to build stays apart from queuing it, so a later "deploy only
  when CI passes" can hold a queued build without changing the filters.

## Alternatives considered

- **Separate include and ignore lists.** Two settings to keep in step, and an
  order to explain. One list with `!` says the same.
- **Defaulting the watch paths to the build folder.** It would silently stop
  builds for services that use code outside their folder.
- **Building every service in a preview.** Simple, but it spends builder time
  on the services the request does not change.
- **Saying nothing on the commit for a skip.** A branch rule that requires the
  status would block the merge.

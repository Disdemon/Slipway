# ADR-038: Community templates

**Status:** Accepted, extended by [ADR-072](0072-marketplace.md)
and [ADR-123](0123-templates-between-releases.md)

## Context

DokForge ships twenty verified templates (ADR-021). CI deploys each one
every week, which keeps the list short. People expect hundreds:

- **Coolify** has about 400 Compose templates in its repository.
- **Dokploy** fetches its templates from a separate repository.
- **Railway** has a large marketplace that anyone can publish to.

Most of those are not tested end to end.

The question is how to offer that breadth without passing untested apps
off as tested ones.

## Decision

**Two tiers.**
- *Verified* templates are the built-in ones of ADR-021.
- *Community* templates come from catalogues. They are listed in the same
  gallery, marked **Community · untested**, and the dashboard has a filter
  for each tier.
- A community template becomes verified by moving it into `templates/`
  with a `[check]` and passing the template deploy test.

**Catalogues.** A catalogue is one `index.json`: a version, a title, and
for each template its folder's two files (`template.toml` and
`dokforge.toml`), in the format verified templates use.
- `go run ./catalogue/cmd/build-index` writes `index.json` from a folder of
  templates.
- DokForge's own catalogue is `catalogue/` in this repository, fetched from
  `raw.githubusercontent.com`. It can be turned off but not removed or
  pointed elsewhere.
- Admins add other catalogues by https URL, with an optional bearer token
  (sealed like every other secret) for a private one.
- Catalogues are stored in `template_catalogues`, managed with
  `/api/v1/template-catalogues`, **Settings → Template catalogues**, or
  `dok templates catalogues`, and audited.

**The default catalogue is seeded from Coolify's.**
`catalogue/cmd/import-coolify` converts Coolify's Compose templates
(Apache-2.0; see `catalogue/README.md` and `catalogue/LICENSE-coolify`):
- `SERVICE_URL_*` / `SERVICE_FQDN_*` become domain inputs.
- `SERVICE_PASSWORD_*` and similar become `[generate]` secrets, read by
  other services through `${{svc.KEY}}`.
- Database images become databases DokForge manages and backs up, and other
  services reach them through `DOKFORGE_PRIVATE_HOST` references.
- Required variables become inputs. Unset optional ones are left for the
  Variables tab.
- A template is left out, with the reason in `catalogue/import-report.md`,
  if it:
  - needs what DokForge does not do (the Docker socket, bind mounts, host
    ports, privileged mode, `entrypoint`);
  - is marked ignored in Coolify;
  - is one DokForge already has a verified template of.
- About 180 of Coolify's 400 convert.

**Fetching.** dokd fetches each enabled catalogue when it starts, every
hour after that, and on **Refresh**.
- https only, 30-second timeout, 16 MiB at most, at most 2,000 templates.
- `If-None-Match` with the last ETag.
- Every template must pass the same checks a verified one does: pinned
  images, volumes named after their service, every secret generated, and
  limits on text lengths. One that fails is listed as left out; the rest
  load.
- A fetch that fails, or a catalogue none of whose templates load, keeps
  the last copy that loaded and shows the error.
- Changing a catalogue's URL drops what came from the old one.

**Showing before deploying.**
- The gallery list leaves out community templates' files.
- Opening one fetches it and shows a warning: which catalogue it is from,
  where it came from, and its images, volumes and the ports its domains
  route to. Its `dokforge.toml` is shown open, and the button reads
  **Deploy untested template**.
- `dok templates show catalogue/name` prints the same, and
  `dok templates deploy` takes `--untested` for a community template.
- Anyone who may deploy apps may deploy one: choosing the sources is the
  admin's control.

Deploying goes through the same path as a verified template
(`POST .../templates/{name}?catalogue=ID`).

## Consequences

- The gallery goes from 20 apps to about 200, without CI deploying 180
  more each week.
- An untested template can fail to start, or start broken. The badge, the
  warning and the files shown say so, and the deploy log shows why.
- What a server offers changes without a release. Verified templates still
  match the release.
- A catalogue runs whatever images it names: adding one means trusting it,
  which the form says.
- Templates and images in DokForge's catalogue go stale unless the importer
  is run again. Renovate does not cover them.

## Alternatives considered

- **Only verified templates.** Honest, but a short list loses users to
  tools that list hundreds.
- **Raw Compose files from any URL, converted at deploy time.** Simpler,
  but each deploy would hit the converter's gaps live. Converting ahead of
  time leaves out what does not work and records why.
- **Admins approve each community template.** Safer, but a chore that
  would leave the gallery empty. The tier badge and the warning put the
  decision with whoever deploys, and admins still choose the catalogues.
- **A separate catalogue repository.** Likely later, once the catalogue
  has contributors; for now it lives beside the code that reads it.

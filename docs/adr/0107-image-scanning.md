# ADR-107: Scan images for known holes

**Status:** Accepted

## Context

An app is mostly other people's software: a base image, its packages, and libraries. Holes
in those are found and published every day, also in an image that has not changed for a
year. Until now DokForge said nothing about them, and somebody had to run a scanner by hand.

## Decision

**Grype does the looking.** It is one program in one image, Apache-2.0, and reads both the
system's packages and an app's libraries. Its version is pinned and Renovate offers new
ones. DokForge does not keep a list of holes of its own.

**Each server scans its own images.** The image is there already, and nothing about it
leaves the server. One container fetches the list of holes and sees no image. A second
reads the image from a file, with the list read-only, and has no network, no capabilities,
a memory limit, and goes first when the server runs out of memory. A server scans one
image at a time, and none when that could fill its disk.

**Off until an admin turns it on.** Each server fetches a scanner of 33 MB and a list of
about 240 MB, and needs several gigabytes of free disk while it unpacks the first one.
That is for the owner of a small server to decide.

**Every day, and before a new image goes live.** Every service's image is looked at again
after 20 hours, since the list changes even when the image does not. The same image with
the same list is not looked at twice.

**What may stop a deployment is a choice of three:** nothing, critical holes, or critical
and high ones. Only a hole that has a fix counts, as stopping for one nobody can mend helps
no one. A deployment is held only when its image is not one that ran here before. Changing
a variable, going back, and an automatic rollback never wait.

**A stopped deployment ends as a failed one does:** the version before it goes on, and the
page lists what stopped it.

**When the scan cannot run, the deployment goes ahead** and says so. The scan is there to
keep apps safe. An outage of the list must not keep somebody from putting out a fix.

**Whoever may deploy may accept a hole,** for one service. It then no longer counts, there
only. It is in the audit log. Developers already decide what code runs, so an approval by
an admin would guard a door beside an open one.

**Databases are scanned and never stopped.** DokForge chose their images, and not starting
a database is worse than nearly any hole in it.

**A critical hole with a fix raises an alert** in what runs, which is how somebody hears of
one found today in last year's image.

## Consequences

- A new image takes longer to go live, by one scan, when something may stop it.
- With replicas, one server looks for all. A tag that moves between two pulls can give
  another server an image that was not looked at.
- Only holes that are known and published are found. An image without any is not proven
  safe, and the page says "none known".
- At most 2,000 holes of an image are kept. The least of more are left out, and the
  page says how many there are.

## Alternatives considered

- **Trivy.** As good at finding holes. In March 2026 its release pipeline was broken into
  and harmful versions were published (GHSA-69fq-xp46-6x23). For a tool that runs on every
  server that weighs heavily.
- **Docker Scout and other services.** They need an account, and send away what an image
  is made of.
- **Scanning on the build server only.** Images that are not built here, such as those of
  the marketplace, would never be looked at.
- **On by default.** Too heavy for the smallest servers, for something nobody asked for.

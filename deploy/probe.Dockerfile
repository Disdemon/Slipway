# The uptime probe: dok probe in a small image, built by the release
# workflow from the release's dok binaries (docs/adr/0041-uptime.md).
#   docker run -d --restart unless-stopped -e DOK_PROBE_TOKEN=dokp_... \
#     ghcr.io/disdemon/dok-probe --server https://dok.example.com probe
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
ARG TARGETARCH
# The workflow gets dist/ from an artifact, which keeps no executable bit.
COPY --chmod=0755 dist/dok-linux-${TARGETARCH} /dok
USER nonroot
ENTRYPOINT ["/dok"]

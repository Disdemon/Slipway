# The uptime probe: slip probe in a small image, built by the release
# workflow from the release's slip binaries (docs/adr/0041-uptime.md).
#   docker run -d --restart unless-stopped -e SLIP_PROBE_TOKEN=slpp_... \
#     ghcr.io/disdemon/slip-probe --server https://slipway.example.com probe
FROM gcr.io/distroless/static-debian12:nonroot
ARG TARGETARCH
# The workflow gets dist/ from an artifact, which keeps no executable bit.
COPY --chmod=0755 dist/slip-linux-${TARGETARCH} /slip
USER nonroot
ENTRYPOINT ["/slip"]

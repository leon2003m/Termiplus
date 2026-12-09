# syntax=docker/dockerfile:1
# Builds the gateway, the socket proxy and the MCP server (the mcp image also
# holds /mcpfront, the request-buffering hop in front of oauth2-proxy). Pick
# one with --target:
#   docker build --target gateway   -t termiplus-gateway .
#   docker build --target sockproxy -t termiplus-sockproxy .
#   docker build --target mcp       -t termiplus-mcp .
# The build image is pinned to tag and digest; Updatecli bumps both
# (updatecli.d/go.yaml).
ARG GO_VERSION=1.27
ARG GO_IMAGE_DIGEST=sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f

FROM golang:${GO_VERSION}-bookworm@${GO_IMAGE_DIGEST} AS build
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w -X main.version=${VERSION}" -o /out/gateway ./cmd/gateway \
 && CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w -X main.version=${VERSION}" -o /out/sockproxy ./cmd/sockproxy \
 && CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w -X main.version=${VERSION}" -o /out/mcp ./cmd/mcp \
 && CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w -X main.version=${VERSION}" -o /out/mcpfront ./cmd/mcpfront

# ---------------------------------------------------------------------------
# All final images are empty except for one static binary: no shell, no
# package manager, no libc. They run as nobody (65534).
FROM scratch AS base
ARG VERSION=dev
ARG REVISION=unknown
LABEL org.opencontainers.image.source="https://github.com/leon2003m/termiplus" \
      org.opencontainers.image.licenses="GPL-3.0-only" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}" \
      org.opencontainers.image.vendor="termiplus"
USER 65534:65534

FROM base AS gateway
LABEL org.opencontainers.image.title="termiplus-gateway" \
      org.opencontainers.image.description="Routes Open WebUI terminal traffic to per-user Open Terminal containers"
COPY --from=build /out/gateway /gateway
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 CMD ["/gateway", "-healthcheck"]
ENTRYPOINT ["/gateway"]

# Needs access to the Docker socket. Instead of running as root, grant the
# socket's group at runtime: `group_add: ["<docker gid>"]` (see deploy/).
FROM base AS sockproxy
LABEL org.opencontainers.image.title="termiplus-sockproxy" \
      org.opencontainers.image.description="Deny-by-default filter in front of the Docker socket"
COPY --from=build /out/sockproxy /sockproxy
EXPOSE 2375
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 CMD ["/sockproxy", "-healthcheck"]
ENTRYPOINT ["/sockproxy"]

# Control-plane MCP server (docs/mcp.md). Talks only to the gateway's
# /control/v1 API; it never sees the Docker socket or the proxy token.
FROM base AS mcp
LABEL org.opencontainers.image.title="termiplus-mcp" \
      org.opencontainers.image.description="MCP control plane for provisioning termiplus sessions"
COPY --from=build /out/mcp /mcp
# Second entrypoint of the same image: the buffering front (service mcp-auth).
COPY --from=build /out/mcpfront /mcpfront
EXPOSE 8090
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 CMD ["/mcp", "-healthcheck"]
ENTRYPOINT ["/mcp"]

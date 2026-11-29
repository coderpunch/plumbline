# Renovate Orchestrator
#
# Stage 1 builds the Go orchestrator (single dependency: pgx, the PostgreSQL
# driver behind optional job persistence — everything else is stdlib).
# The runtime image is the official Renovate image (v43, "-full" flavor with
# all package managers pre-installed so runs don't download tools at runtime);
# the orchestrator adds GitHub App authentication, a webhook server, and Azure
# Container Registry auth via AKS workload identity.
#
# Build:  docker build -t <registry>/renovate-orchestrator:<tag> .
# Test:   docker build --target test .
ARG RENOVATE_VERSION=43-full

FROM golang:1.26 AS build
WORKDIR /src
# Module downloads as their own layer: source edits don't re-download.
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/renovate-orchestrator ./cmd/renovate-orchestrator

# --- test stage: `docker build --target test .` ---
FROM build AS test
RUN test -z "$(gofmt -l .)" && go vet ./... && go test -race ./...

FROM renovate/renovate:${RENOVATE_VERSION} AS base

LABEL org.opencontainers.image.title="renovate-orchestrator" \
      org.opencontainers.image.description="Self-hosted Renovate with GitHub App auth (github.com/ghe.com), webhooks, and ACR workload-identity auth"

# Copy from the *test* stage (which inherits /out from build) so the default
# build cannot produce an image without gofmt/vet/tests having passed.
COPY --from=test /out/renovate-orchestrator /usr/local/bin/renovate-orchestrator

ENV PORT=8080
EXPOSE 8080

# The base image already runs as the non-root 'ubuntu' user (UID 12021, GID 0).
USER 12021

# Keep the upstream entrypoint: it sources the containerbase environment and
# execs through dumb-init (proper PID-1 signal forwarding). Because the first
# CMD element is an executable command, the wrapper runs it verbatim instead
# of prepending "renovate".
ENTRYPOINT ["/usr/local/sbin/renovate-entrypoint.sh"]
CMD ["renovate-orchestrator", "serve"]

# Default build target is the runtime image.
FROM base AS final

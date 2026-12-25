# syntax=docker/dockerfile:1
# The server image ghcr.io/coderpunch/plumbline (Plumbline spec Section 10.9.1,
# Section 2.8.4): one static binary for all roles. PLUMBLINE_ROLE selects
# webhook, api, controller or depot-http. The image contains no Renovate; the
# job image (images/job/) starts FROM the Renovate image instead (ADR-007).
#
# Build:  docker build --build-arg VERSION=<version> --build-arg REVISION=<git sha> \
#           -t ghcr.io/coderpunch/plumbline:<version> .
#         (multi-platform: --platform linux/amd64,linux/arm64)
# Test:   docker build --target test .
#
# Renovate updates the two digests through a normal pull request.
ARG GO_IMAGE=golang:1.26.12-trixie@sha256:b2c8c53becd3d01a624909c470eb30447fd04bbdd6785b24dfc6ec9842f73045
# Design choice: distroless static nonroot (UID 65532) as the runtime base. It
# has the public CA bundle that the roles need for api.github.com and no shell.
ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

# --- build stage: the static binary (prototype:Dockerfile:L21) ---
FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS build
WORKDIR /src
# The toolchain of the image, never a download (Spec 11.10.2: exact tool versions).
ENV GOTOOLCHAIN=local
# Module downloads as their own layer: source edits do not download again.
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
# The contract file of the extension API, embedded by package api (Spec 7.4).
COPY api ./api
# The root package plumbline (legal.go) embeds LICENSE and
# THIRD_PARTY_NOTICES.md for the About page of the Web UI (Spec 8.6, Spec
# 11.10.3); internal/ui imports it, so go build needs the files.
COPY *.go LICENSE THIRD_PARTY_NOTICES.md ./
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG REVISION=unknown
# Design choice: main.version and main.revision feed plumbline_build_info
# (Spec 10.4.2); -X sets them only if cmd/plumbline declares them.
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION} -X main.revision=${REVISION}" \
    -o /out/plumbline ./cmd/plumbline

# --- test stage: `docker build --target test .` (prototype:Dockerfile:L23-L25) ---
# gofmt, go vet and go test -race. The tests read the specification, the Mend
# files, the job wrapper, the charts and the CI workflow (the pinned test
# images of Section 13.1.2), so the stage copies them too. The
# database tests and the chart tests skip here (no database, no helm, no CI
# variable); the CI workflow runs them.
FROM build AS test
COPY charts ./charts
COPY docs ./docs
COPY third_party ./third_party
COPY images ./images
# The file schema of Spec 9.8, checked against the Go types by charts/schema_test.go.
COPY config.schema.json ./
# The TypeScript sources of the Web UI: internal/ui checks that each module of
# web/ui/src has its compiled file in internal/ui/static/js (Spec 8.6). The
# image has no Node; the CI job ui compiles and compares the output.
COPY web ./web
# internal/logstore/s3test and internal/events/kafkatest read the S3 and the
# Kafka test image pins of the CI workflow. The generated GraphQL code of
# internal/pkgapi is committed, so the stages run no go generate; the tool
# directive of go.mod (gqlgen) is part of go mod download above, and the
# build, go vet and the test compile need no network after it (checked for
# M5 with GOPROXY=off on a fresh module cache).
COPY .github/workflows/ci.yml ./.github/workflows/ci.yml
RUN test -z "$(gofmt -l api cmd internal charts *.go)" \
    && go vet ./... \
    && CGO_ENABLED=1 go test -race ./...

# --- runtime image ---
FROM ${RUNTIME_IMAGE} AS final
ARG VERSION=dev
ARG REVISION=unknown
LABEL org.opencontainers.image.title="plumbline" \
      org.opencontainers.image.description="Plumbline, a self-hosted orchestrator for the Renovate CLI on Kubernetes" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}" \
      org.opencontainers.image.source="https://github.com/coderpunch/plumbline" \
      org.opencontainers.image.licenses="MIT"
# Copy from the test stage (which inherits /out from build), so the default
# build cannot produce an image without gofmt, vet and the tests
# (prototype:Dockerfile:L32-L34).
COPY --from=test /out/plumbline /usr/local/bin/plumbline
# Ports by role (Spec 10.9.1): 8080 HTTP, 8443 depot-http mirror or HTTPS,
# 8444 job API, 8445 depot-http admin, 9090 metrics.
EXPOSE 8080 8443 8444 8445 9090
# A non-root numeric user (Spec 10.9.1); the chart sets the same UID.
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/plumbline"]

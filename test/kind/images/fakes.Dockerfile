# syntax=docker/dockerfile:1
# Test-only image of the fake services (test/kind/fakes). setup.sh builds the
# static binary on the host; the build context is a directory with the file
# `fakes`. The base is the runtime base of the root Dockerfile.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --chmod=0555 fakes /usr/local/bin/fakes
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/fakes"]

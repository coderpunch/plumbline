# syntax=docker/dockerfile:1
# Test-only image of the fake services (test/kind/fakes). setup.sh builds the
# static binary on the host; the build context is a directory with the file
# `fakes`. The base is the runtime base of the root Dockerfile. From M5 the
# same image runs the stub Mend server of ET-14 with the argument `mend`
# (Spec 13.1.3, Spec 12.6.5; M5 Q-102); the release workflow never pushes it.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --chmod=0555 fakes /usr/local/bin/fakes
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/fakes"]

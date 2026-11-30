# syntax=docker/dockerfile:1
# The job image of Plumbline (Plumbline spec Section 5.3.1). Build context: the
# directory images/ of the repository, for example
#   docker build --build-arg PLUMBLINE_RELEASE=<release> -f images/job/Dockerfile \
#     -t ghcr.io/coderpunch/plumbline-job:45.3.2 images
# Renovate updates this pin, the label renovate-version below, the full pin of
# Dockerfile.full and the stub in one pull request; it never automerges it
# (Spec 5.3.6, renovate.json5).
FROM ghcr.io/renovatebot/renovate:45.3.2@sha256:d0358088501c7665688673c8932474b02517941703a16e970e8b4fcf235299cb

ARG PLUMBLINE_RELEASE
# No CA of a deployment in the image. The wrapper reads the internal CA of
# depot-kv, depot-http and the job API from the job Secret at run time (ADR-027).
# Spec 5.3.1: /usr/local/bin is a symlink to /opt/containerbase/bin, which the
# emptyDir volume containerbase of the job Pod hides, so the wrapper is in sbin.
COPY --chmod=0555 job/plumbline-job.sh /usr/local/sbin/plumbline-job
ENV RENOVATE_X_EXEC_GPID_HANDLE=true
LABEL plumbline.h3x.cat/renovate-version="45.3.2" \
      plumbline.h3x.cat/job-protocol="1" \
      plumbline.h3x.cat/release="${PLUMBLINE_RELEASE}" \
      plumbline.h3x.cat/dockerfile="https://github.com/coderpunch/plumbline/blob/main/images/job/Dockerfile"
USER 12021

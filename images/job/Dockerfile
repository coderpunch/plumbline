# syntax=docker/dockerfile:1
# The job image of Plumbline (Plumbline spec Section 5.3.1). Build context: the
# directory images/ of the repository, for example
#   docker build --build-arg PLUMBLINE_RELEASE=<release> -f images/job/Dockerfile \
#     -t ghcr.io/coderpunch/plumbline-job:45.3.2 images
# Renovate updates this digest through a normal pull request. It never automerges it.
FROM ghcr.io/renovatebot/renovate:45.3.2@sha256:d0358088501c7665688673c8932474b02517941703a16e970e8b4fcf235299cb

ARG PLUMBLINE_RELEASE
# No CA of a deployment in the image. The wrapper reads the internal CA of
# depot-kv, depot-http and the job API from the job Secret at run time (ADR-027).
COPY --chmod=0555 job/plumbline-job.sh /usr/local/bin/plumbline-job
# Design choice: a second copy outside /opt/containerbase. In the upstream image
# /usr/local/bin is a symlink to /opt/containerbase/bin, so the emptyDir volume
# containerbase of the job Pod (Section 5.2.2) hides /usr/local/bin/plumbline-job,
# and renovate-entrypoint.sh then starts the CLI without the wrapper. The Pod
# command must name /usr/local/sbin/plumbline-job (reported as a spec change).
COPY --chmod=0555 job/plumbline-job.sh /usr/local/sbin/plumbline-job
ENV RENOVATE_X_EXEC_GPID_HANDLE=true
LABEL plumbline.h3x.cat/renovate-version="45.3.2" \
      plumbline.h3x.cat/job-protocol="1" \
      plumbline.h3x.cat/release="${PLUMBLINE_RELEASE}" \
      plumbline.h3x.cat/dockerfile="https://github.com/coderpunch/plumbline/blob/main/images/job/Dockerfile"
USER 12021

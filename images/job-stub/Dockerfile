# syntax=docker/dockerfile:1
# The stub job image of M0 (Plumbline spec Section 2.8.3, Section 13.1): the job
# image of images/job/Dockerfile with the real wrapper and a fake CLI. It has the
# labels of the pinned CLI version and the release 0.0.0 (Section 13.1.2). Its
# tag is the pinned CLI version, as for the real job image: the image check of
# Section 5.3.2 makes a pool usable only if the tag equals the label
# plumbline.h3x.cat/renovate-version, and the label plumbline.h3x.cat/stub tells
# the stub apart. A test of internal/dispatch runs that check on this file.
# Build context: the directory images/, for example
#   docker build -f images/job-stub/Dockerfile -t ghcr.io/coderpunch/plumbline-job:45.3.2 images
FROM ghcr.io/renovatebot/renovate:45.3.2@sha256:d0358088501c7665688673c8932474b02517941703a16e970e8b4fcf235299cb

ARG PLUMBLINE_RELEASE=0.0.0
COPY --chmod=0555 job/plumbline-job.sh /usr/local/sbin/plumbline-job
# /usr/local/sbin, not /usr/local/lib or /usr/local/bin: those are symlinks into
# /opt/containerbase, which the emptyDir volume of the job Pod hides.
COPY --chmod=0444 job-stub/stub.js /usr/local/sbin/plumbline-stub.js
COPY --chmod=0555 job-stub/renovate /usr/local/sbin/renovate
COPY --chmod=0555 job-stub/renovate-config-validator /usr/local/sbin/renovate-config-validator
ENV RENOVATE_X_EXEC_GPID_HANDLE=true
LABEL plumbline.h3x.cat/renovate-version="45.3.2" \
      plumbline.h3x.cat/job-protocol="1" \
      plumbline.h3x.cat/release="${PLUMBLINE_RELEASE}" \
      plumbline.h3x.cat/stub="true" \
      plumbline.h3x.cat/dockerfile="https://github.com/coderpunch/plumbline/blob/main/images/job-stub/Dockerfile"
USER 12021

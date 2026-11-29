#!/bin/bash
# Runs wrapper_test.sh in a disposable container of the pinned base image of
# images/job/Dockerfile (Plumbline spec Section 5.3). The wrapper has fixed
# paths (/plumbline/job, /tmp, /etc/ssl/certs, /usr/local/sbin/renovate), so
# the test must not run on a host. Usage: images/job/test/run.sh [image]
set -eu
here="$(cd "$(dirname "$0")" && pwd)"
images="$(cd "$here/../.." && pwd)"
image="${1:-$(sed -n 's/^FROM \(.*\)$/\1/p' "$images/job/Dockerfile")}"
# The two tmpfs mounts stand for the two work disks of the job Pod (Section 5.2.2).
exec docker run --rm --user 0 --network none --entrypoint bash \
  --tmpfs /tmp:exec --tmpfs /opt/containerbase \
  -e PLUMBLINE_WRAPPER_TEST_IN_CONTAINER=1 \
  -v "$images:/src:ro" "$image" /src/job/test/wrapper_test.sh

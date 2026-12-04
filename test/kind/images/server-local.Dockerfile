# syntax=docker/dockerfile:1
# KT_SERVER_IMAGE=local only: the server image of the root Dockerfile
# (final stage) from a binary that setup.sh builds on the host, with the same
# base, user, ports and entrypoint. setup.sh uses it where `docker build .`
# cannot run, for example where the build containers cannot reach the Go
# module proxy. The build context is a directory with the file `plumbline`.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --chmod=0555 plumbline /usr/local/bin/plumbline
EXPOSE 8080 8443 8444 8445 9090
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/plumbline"]

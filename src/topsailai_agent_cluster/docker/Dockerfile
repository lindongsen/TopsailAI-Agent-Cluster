# Author: DawsonLin
# Purpose: Build the Agent Cluster server as a self-contained container image.
#
# The server is a static Go binary: SQLite comes from the pure-Go
# modernc.org/sqlite driver, so CGO is disabled and the runtime image needs no
# libc toolchain. TLS material and the SQLite database are mounted at run time
# instead of being baked in, so one image serves every deployment and rotating a
# certificate never requires a rebuild.
#
# The image uses the same /opt/agent-cluster tree as the Debian package, and every
# mount point is the same path on both sides. A container that kept state in
# /var/lib while the package kept it in /opt/agent-cluster forced an operator to
# translate between two names for one file, and made a container and a package
# look like different products. The image still differs from a package where the
# difference is real: it carries no conffile because it is configured by
# environment variables, and it writes no pid file because the container runtime
# supervises the process.
#
# The container listens on every interface. A loopback-only bind would make the
# published port unreachable from other containers, which is the whole point of
# publishing it: endpoints reach the server through a bridge gateway address and
# never depend on the container's own IP, which changes on every recreate.
#
# The runtime stage installs no packages. This host's resolver forwards
# dl-cdn.alpinelinux.org to unreachable public resolvers, so `apk add` fails with
# a DNS lookup error; busybox already provides addgroup, adduser and wget, and the
# CA bundle is copied from the build stage. A runtime stage that needs no network
# also builds reproducibly on an air-gapped host.

# syntax=docker/dockerfile:1

FROM golang:1.25-alpine AS build

WORKDIR /src

# Dependencies are copied first so a source-only change reuses the module layer.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# The version identity is injected rather than derived, because the build context
# carries no .git and `-buildvcs` therefore records nothing. Without these values
# the binary reports 0.0.0-unpackaged, which is correct for a local build and
# wrong for a released image: an operator asking a container what it runs would
# be told nothing. The defaults keep a plain `docker build` honest.
#
# TREE_STATE is passed in rather than probed here, because the build context has no
# repository metadata to probe. It is a separate field rather than a suffix on the
# commit, because a dirty tree means the binary contains code that is not in HEAD.
ARG VERSION=0.0.0-unpackaged
ARG COMMIT=unknown
ARG TREE_STATE=unknown
ARG BUILD_TIME=unknown
# The version label is written in the runtime stage, not here. A label set in a
# build stage does not survive to the final image, so `docker image inspect` would
# report none of it and the release target's label check could never pass.
#
# -trimpath keeps host paths out of the binary and -s -w drops the symbol table,
# which is safe because the image ships no debugger. The -X values are the same
# four the Debian package injects, so a container and a package of one release
# report one identity. The symbol must be named by its full module path: -X
# silently ignores a path it cannot resolve, so a short form would leave the
# defaults in place and still exit zero.
RUN CGO_ENABLED=0 GOOS=linux go build \
        -trimpath \
        -ldflags="-s -w \
          -X topsailai_agent_cluster/internal/version.Version=${VERSION} \
          -X topsailai_agent_cluster/internal/version.Commit=${COMMIT} \
          -X topsailai_agent_cluster/internal/version.TreeState=${TREE_STATE} \
          -X topsailai_agent_cluster/internal/version.BuildDate=${BUILD_TIME}" \
        -o /out/agent-cluster-server ./src/main/agent-cluster-server
FROM alpine:3.20.2
# The build-stage ARGs do not cross this FROM, so the same four values are
# declared again here. Without this the label would render the defaults and every
# image would claim to be `0.0.0-unpackaged`.
ARG VERSION=0.0.0-unpackaged
ARG COMMIT=unknown
ARG TREE_STATE=unknown
ARG BUILD_TIME=unknown

# The label is what makes the image's identity inspectable without running it. A
# tag can be retagged and a tag is not part of the bytes, so a tag alone cannot
# answer "which build is this". The release target reads the version label back
# and refuses to tag a release whose image disagrees with its package, so the
# label is load-bearing rather than decorative.
#
# The label carries the product version, not the release version. It is rendered
# from the same build argument that feeds the binary's own `version` field, so the
# container and the binary inside it report one identity. The Debian revision is
# packaging metadata and is deliberately absent: injecting it would make the
# binary claim a version no release ever had. The release string is carried by the
# image tag, which is the release version, so the release target compares the
# label against the product version and the tag against the release version.
#
# The keys follow the OpenContainers convention, which is what `docker inspect`
# and registry tooling already surface, so no custom reader is needed.
LABEL org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}" \
      org.opencontainers.image.created="${BUILD_TIME}" \
      org.opencontainers.image.title="agent-cluster-server" \
      org.opencontainers.image.authors="DawsonLin"

# The CA bundle is copied rather than installed so the runtime stage performs no
# network access. It is only needed if the server ever dials an external TLS
# peer; the endpoint certificates it verifies come from the mounted ca.pem.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt

COPY --from=build /out/agent-cluster-server /opt/agent-cluster/bin/agent-cluster-server

# A fixed unprivileged identity keeps the container from running as root. The
# state and log directories are owned by it here so the image is usable on its
# own; a bind mount replaces that ownership with the host directory's, which is
# why the run command grants it again per entry instead of recursively.
#
# The directory tree mirrors the package layout under /opt/agent-cluster, so the
# container path and the host path are the same string and an operator inspecting
# either side sees one shape. conf/ and run/ are deliberately absent: the image
# takes its configuration from environment variables rather than a conffile, and
# the container runtime supervises the process so no pid file is written. Creating
# them empty would suggest a node.conf or a pid file is honoured here, which it is
# not.
RUN addgroup -S -g 10001 agent-cluster \
    && adduser -S -u 10001 -G agent-cluster -h /opt/agent-cluster/data agent-cluster \
    && mkdir -p /opt/agent-cluster/bin /opt/agent-cluster/certs \
        /opt/agent-cluster/data /opt/agent-cluster/logs \
    && chown -R agent-cluster:agent-cluster /opt/agent-cluster/data /opt/agent-cluster/logs

# The database path and the TLS paths are fixed here so the run command only has
# to supply the token and the mounts. Every path is under /opt/agent-cluster,
# which is the same directory the package uses, so the container path and the
# host path are identical. Logs go to stderr because a container should not own a
# log file: the Docker log driver rotates it.
ENV AGENT_CLUSTER_SERVER_API_LISTEN_ADDR=:53680 \
    AGENT_CLUSTER_SERVER_CHANNEL_LISTEN_ADDR=:53943 \
    AGENT_CLUSTER_DATABASE_PATH=/opt/agent-cluster/data/server.sqlite \
    AGENT_CLUSTER_TLS_CA_FILE=/opt/agent-cluster/certs/ca.pem \
    AGENT_CLUSTER_TLS_CERTIFICATE_FILE=/opt/agent-cluster/certs/server.pem \
    AGENT_CLUSTER_TLS_KEY_FILE=/opt/agent-cluster/certs/server-key.pem \
    AGENT_CLUSTER_LOG_OUTPUT=stderr

USER agent-cluster

EXPOSE 53680 53943

# /healthz is served without authentication, so the probe needs no token.
HEALTHCHECK --interval=10s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1:53680/healthz || exit 1

ENTRYPOINT ["/opt/agent-cluster/bin/agent-cluster-server"]

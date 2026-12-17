# AegisForge sandbox workspace image.
#
# This image is only a toolchain carrier. Isolation is enforced by the control
# plane at container creation: --network=none, --read-only rootfs, --cap-drop
# ALL, --security-opt no-new-privileges, non-root uid 1000, tmpfs-only writes,
# pid/memory/cpu limits, and (optionally) --runtime=runsc (gVisor).
#
# Build:   docker build -t aegisforge/sandbox:local sandbox/
# Swap the base image for your organisation's toolchains as needed. Python
# dependencies must be vendored or pre-installed because the sandbox has no
# network access at run time.
FROM golang:1.25-alpine

RUN apk add --no-cache \
        bash \
        git \
        make \
        nodejs \
        npm \
        python3 \
        py3-pip \
        tar \
    && rm -rf /var/cache/apk/* \
    && adduser -D -u 1000 -h /tmp agent \
    && mkdir -p /workspace/repo \
    && chown -R 1000:1000 /workspace

ENV HOME=/tmp \
    GOCACHE=/tmp/go-build \
    GOMODCACHE=/tmp/go-mod \
    GOPROXY=off \
    GOTOOLCHAIN=local \
    CI=true

USER 1000:1000
# /workspace is a fresh tmpfs (mode 1777) at runtime; the control plane creates
# /workspace/repo during seeding so it is owned by uid 1000.
WORKDIR /workspace

CMD ["sleep", "infinity"]

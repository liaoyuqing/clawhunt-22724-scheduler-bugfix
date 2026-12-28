# schedd Bug Fixing task image. Both base images are pinned by digest.
FROM golang:1.22@sha256:1cf6c45ba39db9fd6db16922041d074a63c935556a05c5ccb62d181034df7f02

ENV CGO_ENABLED=0 \
    GOTOOLCHAIN=local

WORKDIR /workspace

# Cache module dependencies at build time so runtime tests work offline.
COPY repo/go.mod repo/go.sum ./
RUN go mod download

# Agent workspace and an untouched pristine copy used by the harness.
COPY repo/ /workspace/
COPY repo/ /opt/pristine/
COPY runner.sh /opt/task/runner.sh
RUN chmod +x /opt/task/runner.sh

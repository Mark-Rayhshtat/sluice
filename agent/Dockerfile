# syntax=docker/dockerfile:1

# ---------------------------------------------------------------------------
# Stage 1: build the static Go binary for linux/arm64.
# Nothing from this stage except /out/sluice-agent reaches the final image.
# ---------------------------------------------------------------------------
FROM golang:1.26.12-alpine3.25 AS build

WORKDIR /src

# Target: Lambda MicroVM image built as ARM_64 (created by `sluice init`).
ENV CGO_ENABLED=0 \
    GOOS=linux \
    GOARCH=arm64

# Dependencies first, so source edits do not invalidate the module cache layer.
# go.sum pins the checksums of the WebSocket library; go mod download verifies them.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY main.go allow.go hook.go ./
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags="-s -w" -o /out/sluice-agent .

# ---------------------------------------------------------------------------
# Stage 2: runtime. Lambda-published MicroVM base image (Amazon Linux 2023).
# Only the binary is copied; no compiler, no source, no shell tools added.
# ---------------------------------------------------------------------------
FROM public.ecr.aws/lambda/microvms:al2023-minimal AS runtime

LABEL org.opencontainers.image.title="sluice-agent" \
      org.opencontainers.image.description="Sluice agent for Lambda MicroVMs" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.source="https://github.com/Mark-Rayhshtat/sluice"

WORKDIR /app

# Numeric UID:GID, not a name: the image has no /etc/passwd entry for it, and
# --chown/--chmod on a linked layer do not depend on user lookups.
# Read and execute only for the owner; nothing writable by the app user.
COPY --from=build --link --chown=1001:1001 --chmod=0555 /out/sluice-agent /app/sluice-agent

ENV SLUICE_PORT=8080
EXPOSE 8080

# Non-root. Port 8080 is unprivileged, so no capabilities are needed.
USER 1001:1001

ENTRYPOINT ["/app/sluice-agent"]

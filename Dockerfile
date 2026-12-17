# syntax=docker/dockerfile:1

# One image: the Go binary with the frontend embedded. Build from the repo root:
#   docker build -t kcogs .
# Multi-arch: docker buildx build --platform linux/amd64,linux/arm64 -t kcogs .

ARG NODE_VERSION=26
ARG GO_VERSION=1.27

# The frontend is the same on every platform, so build it once natively
FROM --platform=$BUILDPLATFORM node:${NODE_VERSION}-alpine AS frontend
WORKDIR /src/frontend
COPY frontend/package.json frontend/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci --no-audit --no-fund
COPY frontend/ ./
RUN npm run build

# Cross-compile instead of emulating the target platform
FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine AS backend
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src/backend
COPY backend/go.mod backend/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY backend/ ./
COPY --from=frontend /src/frontend/dist/ ./internal/api/dist/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/kcogs ./cmd/kcogs

# Nothing but the static binary and the CA certificates the cloud price APIs
# need: no shell, no libc, no users file. Build tools come from the alpine
# images above, so their CA bundle is kept current by rebuilding.
FROM scratch
COPY --from=backend /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
ENV SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt
COPY --from=backend /out/kcogs /kcogs
# Numeric, since there is no /etc/passwd, and so runAsNonRoot can verify it
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/kcogs"]

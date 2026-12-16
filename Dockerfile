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

# Static binary, CA certificates for the cloud price APIs, and no shell
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=backend /out/kcogs /kcogs
# Numeric, so runAsNonRoot can verify it (65532 is distroless's nonroot)
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/kcogs"]

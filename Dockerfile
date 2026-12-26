# syntax=docker/dockerfile:1
# Single-origin image (ADR-0030): one app serves the built SPA + the /api
# backend. Three stages — build the SPA, build the Go binary, assemble a
# distroless runtime with both. The SQLite driver and excelize are pure Go, so CGO is off and
# the binary runs on a scratch-class base.

# ---- web (SPA) ----
# Built on the native build platform — the SPA bundle is architecture-agnostic,
# so there's no reason to emulate the target arch here.
FROM --platform=$BUILDPLATFORM node:26@sha256:e18c3ccdf7d71619990b0e85639f506e2028a95410999cab24cc373cbd10e0ac AS web
WORKDIR /web
# Release tag baked into the bundle (issue #75). The deploy workflow passes it
# as a build arg; Vite picks up BALANCES_VITE_*-prefixed vars from the environment at
# `npm run build`. Local builds use the default. The deploy target (BALANCES_DEPLOY_ENV)
# is NOT baked in here — it's read at runtime (#354), since the same built
# image is deployed to every environment.
ARG APP_VERSION=dev
ENV BALANCES_VITE_APP_VERSION=$APP_VERSION
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci
COPY frontend/ ./
RUN npm run build   # -> /web/dist

# ---- build (Go) ----
# Run the toolchain on the native build platform and cross-compile to the
# target arch (TARGETOS/TARGETARCH are supplied by buildx per --platform). Go
# cross-compiles cleanly with CGO off, so this is far faster than emulating the
# target under QEMU, and it produces a multi-arch image (amd64 + arm64).
FROM --platform=$BUILDPLATFORM golang:1.27.5@sha256:69a66737734b5ce5a8fd0d5f4a6f2cfa052d4c5771d9617947b0603680551deb AS build
ARG TARGETOS
ARG TARGETARCH
# Same release tag as the SPA's BALANCES_VITE_APP_VERSION (issue #75), baked into the Go
# binary so /healthz can report exactly what rolled out (#355) and the PDF
# report footer carries the deployed version (#414).
ARG APP_VERSION=dev
WORKDIR /src
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
# -tags timetzdata embeds the zoneinfo DB (distroless static has none).
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -tags timetzdata \
    -ldflags="-s -w -X github.com/kerti/balances-v2/backend/internal/version.Version=${APP_VERSION}" \
    -o /out/balances ./cmd/balances
# The run stage has no shell to mkdir with, so /data is made here (ADR-0060 R6).
RUN mkdir -p /out/data

# ---- run ----
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
WORKDIR /app
COPY --from=build /out/balances /app/balances
COPY --from=web /web/dist /app/web
# The database directory, writable by the user the app runs as.
COPY --from=build --chown=nonroot:nonroot /out/data /data
ENV BALANCES_DATABASE_PATH=/data/balances.db
# Third-party license notices travel with the artifact they cover (issue #345):
# the aggregate for the Go binary + SPA bundle, plus the curated font OFL texts.
COPY THIRD-PARTY-NOTICES /app/THIRD-PARTY-NOTICES
COPY frontend/licenses /app/licenses
EXPOSE 16710
USER nonroot:nonroot
# BALANCES_WEB_DIR (set in fly.toml) makes the binary serve /app/web alongside /api.
# The default command migrates, then serves.
# Distroless has no shell or curl, so the binary probes its own /healthz (#1013).
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 \
    CMD ["/app/balances", "healthcheck"]
ENTRYPOINT ["/app/balances"]
CMD ["serve"]

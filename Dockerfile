# syntax=docker/dockerfile:1
#
# One image for the Split Shift browser interface:
#   core  Rust core -> wasm32-wasip1 (automerge)
#   web   Vite build of the xterm.js client
#   app   Go tests with the real core embedded, then a static binary
#   final debian slim, non-root, `splitshift serve` on $PORT
#
#   docker build -t splitshift .
#   docker run --rm -p 8080:8080 splitshift

# ---------------------------------------------------------------- core (Rust)
FROM rust:1.95.0-slim-trixie AS core
RUN rustup target add wasm32-wasip1
WORKDIR /src/core
COPY core/ ./
RUN cargo build --release --locked --target wasm32-wasip1

# ------------------------------------------------------------ web (Vite build)
FROM node:24.22.3-trixie-slim AS web
WORKDIR /src/web
ENV PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1
COPY web/package.json web/package-lock.json web/.npmrc ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# ------------------------------------------------------------------- app (Go)
FROM golang:1.27.4-trixie AS app
ENV GOTOOLCHAIN=local CGO_ENABLED=0
WORKDIR /src/app
COPY app/go.mod app/go.sum ./
RUN go mod download
COPY app/ ./
# The canonical fixtures, so the test comparing the embedded copies runs too.
COPY fixtures/ /src/fixtures/
COPY --from=core /src/core/target/wasm32-wasip1/release/splitshift-core.wasm internal/engine/splitshift-core.wasm
RUN go test -tags embedcore ./...
RUN go build -trimpath -tags embedcore -ldflags="-s -w" -o /out/splitshift ./cmd/splitshift

# -------------------------------------------------------------------- runtime
FROM debian:trixie-20261123-slim
RUN groupadd --system --gid 10001 splitshift \
 && useradd --system --uid 10001 --gid 10001 --no-create-home --home-dir /nonexistent \
      --shell /usr/sbin/nologin splitshift
COPY --from=app /out/splitshift /usr/local/bin/splitshift
COPY --from=web /src/web/dist /app/web
WORKDIR /app
ENV PORT=8080 STATIC_DIR=/app/web
EXPOSE 8080
USER 10001:10001
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD ["splitshift", "healthcheck"]
CMD ["splitshift", "serve"]

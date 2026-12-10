# syntax=docker/dockerfile:1.7
#
# Lartheca server: one image, two processes (server-go + stream-rust),
# supervised by s6-overlay. See ADR-0003 and ADR-0004 in lartheca/docs.

ARG RUST_VERSION=1.99.1
ARG GO_VERSION=1.24
ARG DEBIAN_RELEASE=bookworm
ARG CARGO_CHEF_VERSION=0.1.78
ARG S6_OVERLAY_VERSION=3.2.3.2

# ---------------------------------------------------------------- rust: chef --
FROM rust:${RUST_VERSION}-${DEBIAN_RELEASE} AS chef
ARG CARGO_CHEF_VERSION
RUN apt-get update \
 && apt-get install -y --no-install-recommends protobuf-compiler cmake \
 && rm -rf /var/lib/apt/lists/*
RUN cargo install cargo-chef --locked --version ${CARGO_CHEF_VERSION}
WORKDIR /src/stream-rust

# ------------------------------------------------------------- rust: planner --
FROM chef AS planner
COPY stream-rust/ ./
RUN cargo chef prepare --recipe-path recipe.json

# --------------------------------------------------------------- rust: build --
FROM chef AS rust-build
COPY --from=planner /src/stream-rust/recipe.json recipe.json
# build.rs reads the proto contract, so it must be present for the cook step.
COPY contracts/ /src/contracts/
# Dependencies only: this layer is reused until Cargo.lock changes.
RUN --mount=type=cache,target=/usr/local/cargo/registry,sharing=locked \
    cargo chef cook --release --recipe-path recipe.json
COPY stream-rust/ ./
RUN --mount=type=cache,target=/usr/local/cargo/registry,sharing=locked \
    cargo build --release --locked \
 && install -D target/release/lartheca-engine /out/lartheca-engine

# ----------------------------------------------------------------- go: build --
FROM golang:${GO_VERSION}-${DEBIAN_RELEASE} AS go-build
WORKDIR /src/server-go
COPY server-go/go.mod server-go/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download
COPY server-go/ ./
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X github.com/lartheca/server/server-go/internal/httpapi.Version=${VERSION}" \
      -o /out/lartheca ./cmd/lartheca

# ------------------------------------------------------------------ runtime --
FROM debian:${DEBIAN_RELEASE}-slim AS runtime
ARG S6_OVERLAY_VERSION
ARG TARGETARCH

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates ffmpeg xz-utils curl \
 && rm -rf /var/lib/apt/lists/*

RUN set -eux; \
    case "${TARGETARCH}" in \
      amd64) S6_ARCH=x86_64 ;; \
      arm64) S6_ARCH=aarch64 ;; \
      *) echo "unsupported arch ${TARGETARCH}"; exit 1 ;; \
    esac; \
    base="https://github.com/just-containers/s6-overlay/releases/download/v${S6_OVERLAY_VERSION}"; \
    for f in s6-overlay-noarch.tar.xz "s6-overlay-${S6_ARCH}.tar.xz"; do \
      curl -fsSLo "/tmp/$f" "$base/$f"; \
      curl -fsSLo "/tmp/$f.sha256" "$base/$f.sha256"; \
      (cd /tmp && sha256sum -c "$f.sha256"); \
      tar -C / -Jxpf "/tmp/$f"; \
      rm "/tmp/$f" "/tmp/$f.sha256"; \
    done

COPY --from=rust-build /out/lartheca-engine /usr/local/bin/lartheca-engine
COPY --from=go-build /out/lartheca /usr/local/bin/lartheca
COPY migrations/ /usr/share/lartheca/migrations/
COPY docker/s6-rc.d/ /etc/s6-overlay/s6-rc.d/
RUN chmod +x /etc/s6-overlay/s6-rc.d/*/run /etc/s6-overlay/s6-rc.d/*/finish

ENV LARTHECA_HTTP_ADDR="127.0.0.1:7700" \
    LARTHECA_ENGINE_SOCKET="/run/lartheca/engine.sock" \
    LARTHECA_API_SOCKET="/run/lartheca/api.sock" \
    LARTHECA_IROH_PORT="7700" \
    LARTHECA_CONFIG_DIR="/config" \
    LARTHECA_MEDIA_DIR="/media" \
    LARTHECA_TRANSCODING="true" \
    # Fail the container if a service cannot start, and give services time to stop.
    S6_BEHAVIOUR_IF_STAGE2_FAILS=2 \
    S6_CMD_WAIT_FOR_SERVICES_MAXTIME=30000 \
    S6_KILL_GRACETIME=10000 \
    S6_KEEP_ENV=1

VOLUME ["/config"]
# iroh (QUIC). TCP 7700 is the health check, on 127.0.0.1 inside the container.
EXPOSE 7700/udp

HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD curl -fsS http://127.0.0.1:7700/api/v1/health || exit 1

ENTRYPOINT ["/init"]

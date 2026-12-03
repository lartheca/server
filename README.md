# Lartheca Server

Self-hosted, open-source and sovereign media server. One Docker image, two processes:

| Process | Language | Role |
|---|---|---|
| `server-go` | Go | Business core: accounts, permissions, libraries, *arr integrations, public REST API |
| `stream-rust` | Rust | Media engine: probing, Direct Play, HLS transcoding, later iroh/QUIC |

They talk over gRPC on a Unix socket, supervised by s6-overlay. Design and decisions: [lartheca/docs](https://github.com/lartheca/docs) (architecture, ADR-0002 to ADR-0006).

**Status:** V0 scaffolding. The engine serves `Health`, `Probe` and Direct Play sessions (`StartSession`, `StopSession`, HTTP Range streaming under `/stream/`); the API serves `GET /api/v1/health`, which reports whether the engine answers its gRPC `Health` call.

## Layout

```
server-go/          Go business core (cmd/lartheca, internal/…)
stream-rust/        Rust media engine (lartheca-engine)
contracts/
  openapi/          Public API: source of truth for clients
  protobuf/         Internal Go ↔ Rust contract
migrations/         Schema, applied at startup: sqlite/ and postgres/
integrations/       *arr and metadata provider adapters
docker/s6-rc.d/     s6-overlay service definitions
tests/              Cross-process and end-to-end tests
scripts/            Developer tooling
```

## Run with Docker

```sh
docker compose up --build
curl http://localhost:7700/api/v1/health
```

Edit `compose.yaml` first to point `/media` at your library.

## Develop without Docker

Requirements: Go 1.24+, Rust (stable), `protoc`.

```sh
make run-engine   # terminal 1
make run-api      # terminal 2
make check        # fmt, lint, tests for both sides
```

## Configuration

| Variable | Default | Used by |
|---|---|---|
| `LARTHECA_HTTP_ADDR` | `:7700` | api |
| `LARTHECA_ENGINE_SOCKET` | `/run/lartheca/engine.sock` | both (gRPC) |
| `LARTHECA_ENGINE_HTTP_SOCKET` | `/run/lartheca/stream.sock` | both (media bytes, proxied under `/stream/`) |
| `LARTHECA_CONFIG_DIR` | `/config` | api (holds the SQLite database `lartheca.db`; must be local storage) |
| `LARTHECA_DATABASE_URL` | empty | api: empty keeps SQLite in `LARTHECA_CONFIG_DIR`; `sqlite:/absolute/path.db` puts the SQLite file elsewhere (local storage only, never SMB/NFS); `postgres://user:password@host:5432/database` uses PostgreSQL. Any other value stops the server. Never logged. |
| `LARTHECA_DATABASE_MAX_CONNS` | `10` | api (PostgreSQL pool size; SQLite always uses one connection) |
| `LARTHECA_MIGRATIONS_DIR` | `/usr/share/lartheca/migrations` | api (applied at startup from its `sqlite/` or `postgres/` subfolder) |
| `LARTHECA_MEDIA_DIR` | `/media` | both (the engine refuses any file outside it) |
| `LARTHECA_FFPROBE` | `ffprobe` | engine |
| `LARTHECA_TRANSCODING` | `true` | engine |
| `LARTHECA_SHUTDOWN_GRACE` | `10s` | api |

## License

[AGPL-3.0](LICENSE).

# Changelog

All notable changes to the Lartheca server are recorded here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses [Semantic Versioning](https://semver.org/). Until 1.0.0, minor versions may contain breaking changes; they are always listed under **Changed** or **Removed** with migration notes.

Every pull request that changes behavior, the API, the database schema or the Docker image adds a line under **Unreleased**.

## [Unreleased]

### Added

- iroh is the server's only entry point: apps connect to the engine over iroh (UDP `LARTHECA_IROH_PORT`, default `7700`) with a ticket from the engine's `MakeTicket` RPC. `/config/iroh.key` is the server's identity: back it up with `/config`, losing it means every device pairs again. iroh uses n0's public relays and DNS discovery by default (`LARTHECA_IROH_RELAYS=off` turns them off) and asks the router to open the UDP port (UPnP, NAT-PMP, PCP).
- `server-go`: the API is served on the Unix socket `LARTHECA_API_SOCKET` (default `/run/lartheca/api.sock`, mode `0600`, removed on exit; a leftover socket is replaced, any other file at that path stops the server), behind the engine's iroh gateway. Every request there must carry exactly one `X-Lartheca-Device` (64 lowercase hex characters), else `400` `application/problem+json`. The TCP port `LARTHECA_HTTP_ADDR` (default now `127.0.0.1:7700`) serves only `GET /api/v1/health`; the `/stream/` reverse proxy and `LARTHECA_ENGINE_HTTP_SOCKET` are gone from server-go.
- `stream-rust`: iroh gateway. The engine serves HTTP/1.1 over iroh (ALPN `lartheca/1`, one exchange per bidirectional stream; stopping a stream abandons its response, as a player does when it seeks). `/stream/…` is served by the engine itself; every other request is forwarded to server-go on `LARTHECA_API_SOCKET` with the peer's authenticated iroh NodeID in `X-Lartheca-Device` (every copy sent by the client is removed first), bodies streamed both ways. If the API socket cannot be reached the gateway answers `502` `application/problem+json` and the connection stays open. On shutdown it stops accepting and gives open streams 5 s.
- `stream-rust`: the engine binds its iroh endpoint at startup (ALPN `lartheca/1`, UDP `0.0.0.0:<LARTHECA_IROH_PORT>`, identity from `<LARTHECA_CONFIG_DIR>/iroh.key`) before reporting ready, logs its node ID, port and relay mode (never the key), and closes it on shutdown. New `MakeTicket` RPC builds a `lartheca…` ticket from the endpoint's current address, a purpose (server, bootstrap, device, invite) and a token issued by server-go (none for a server ticket); invalid input returns `INVALID_ARGUMENT` without repeating the token.
- `stream-rust`: groundwork for iroh as the only entry point (iroh 1.6.0, iroh-tickets 1.0.0, postcard, hyper; MIT/Apache-2.0). New engine settings `LARTHECA_API_SOCKET` (default `/run/lartheca/api.sock`), `LARTHECA_CONFIG_DIR` (default `/config`), `LARTHECA_IROH_PORT` (UDP, default `7700`) and `LARTHECA_IROH_RELAYS` (empty or `n0`, `off`, or a comma-separated list of `https://` relay URLs). An invalid engine setting now stops the engine with a message naming the variable (never its value). Persistent iroh secret key in `<LARTHECA_CONFIG_DIR>/iroh.key` (mode `0600`, written atomically) and the `lartheca…` ticket format (server address, optional token, purpose).
- Optional PostgreSQL (ADR-0013). `LARTHECA_DATABASE_URL` chooses the database: empty keeps SQLite in `LARTHECA_CONFIG_DIR`, `sqlite:/absolute/path.db` moves the file, `postgres://…` or `postgresql://…` uses PostgreSQL, and any other value stops the server. `LARTHECA_DATABASE_MAX_CONNS` sets the PostgreSQL pool (default 10). The connection string is never logged: the log shows the database kind and host only. Every store test runs on both databases in CI.

- Direct Play sessions. `StartSession` checks the streaming token (32 to 512 printable ASCII characters) and the path (same confinement as `Probe`), and returns `/stream/{session}/file`. `StopSession` closes it; sessions idle for 4 hours are closed automatically. HLS returns `UNIMPLEMENTED`, or `FAILED_PRECONDITION` when transcoding is disabled.
- `stream-rust`: HTTP byte server on a second Unix socket (`LARTHECA_ENGINE_HTTP_SOCKET`): `GET`/`HEAD`, single `Range` requests (206/416), token via `?token=` or `Authorization: Bearer`, compared in constant time. Wrong token and unknown session both answer 404; a file deleted, or replaced by a symlink, during a session answers 410 (the path is checked on every request). On shutdown, streams still open are cut after a grace period instead of blocking either process.
- `server-go`: `/stream/` reverse proxy to the engine socket, unbuffered, cookies stripped; 502 if the engine is down. The container still exposes a single port.
- `stream-rust`: `Probe` implemented with FFprobe. Returns container, duration, size and the video, audio and subtitle streams (codec, language, title, default/forced flags, resolution, HDR, channels). Cover art and attachments are ignored.
- `stream-rust`: every requested path is confined to `LARTHECA_MEDIA_DIR`. `..` components and symlinks are resolved first; paths outside the media directory return `PERMISSION_DENIED`, missing files `NOT_FOUND`. FFprobe runs with a 30 s timeout and is killed if the request is cancelled.
- New engine settings: `LARTHECA_MEDIA_DIR`, `LARTHECA_FFPROBE`.
- `server-go`: library scanner (`internal/library`). Walks video libraries, recognizes movies (`Title (Year)`, `Title.Year.1080p…`, year from the folder) and episodes (`S01E02`, `S01E02E03`, `1x02`, season folders in English, French and other languages, specials as season 0). Skips extras folders, samples, trailers, hidden and incomplete downloads (`.!qB`, `.part`).
- `server-go` opens the SQLite database `lartheca.db` in `LARTHECA_CONFIG_DIR` at startup (folder created with mode 700) and applies pending migrations from `LARTHECA_MIGRATIONS_DIR`. It refuses to start if the folder holds no migration, instead of running without a schema.
- `server-go`: Go gRPC client for the engine contract, generated into `internal/gen` (`make proto`, pinned plugin versions). The health check now calls the engine's `Health` RPC: `engine` is `up` only if it answers, no longer as soon as its socket accepts connections.
- `server-go`: SQLite driver `modernc.org/sqlite` (pure Go, BSD-3-Clause). The store can now open a database; the image still builds without cgo.
- Scanner: titles containing "French", "Multi" or "Proper" are kept whole; these words are treated as release tags only at the end of a title.
- Reconciliation: new files are added, changed files (size or mtime) are updated and their probe result cleared, vanished files are flagged `missing_since` rather than deleted. A library root that is missing or empty (unmounted NAS) is skipped and its files are not flagged; the same applies to a folder that cannot be read.
- `server-go`: SQLite store (`internal/store`) on `database/sql`: migration runner with a `schema_migrations` table, WAL and foreign keys on open, UUIDv7 identifiers, sort titles without leading articles. Episodes are matched by number, not title.
- Repository scaffolding: `server-go` (business core), `stream-rust` (media engine), `contracts/`, `migrations/`, `integrations/`, `docker/`.
- `stream-rust`: gRPC `EngineService` on a Unix socket. `Health` reports the version, FFmpeg availability and the transcoding switch. `Probe`, `StartSession` and `StopSession` are declared and return `UNIMPLEMENTED`.
- `stream-rust`: readiness signal for s6-overlay (`LARTHECA_READY_FD`), stale socket cleanup, clean shutdown on SIGTERM.
- `server-go`: configuration from `LARTHECA_*` environment variables, `GET /api/v1/health` returning `ok` (200) or `degraded` (503) depending on engine reachability, graceful shutdown.
- Contracts: internal `engine.proto` and public OpenAPI 3.1 v1 (health, auth, libraries, media, progress).
- `migrations/0001_init.sql`: schema covering the five universes, per-library grants, forced restriction of adult libraries, progress, encrypted secrets, integrations, requests, audit log.
- Docker image: multi-stage build with cargo-chef caching, s6-overlay supervision (engine before API, container stops after 5 consecutive crashes of a service, signals included; 60 s of uptime resets the count), `linux/amd64` and `linux/arm64`.
- CI: Go and Rust format, lint and tests, SQL migration and OpenAPI validation, multi-arch image build.
- `README.md`, `CHANGELOG.md`, `CLAUDE.md`.

### Changed

- Port 7700/TCP serves only `GET /api/v1/health`, on `127.0.0.1` inside the container, for the Docker health check (`LARTHECA_HTTP_ADDR` default `127.0.0.1:7700`, was `:7700`). The image now exposes `7700/udp` for iroh instead of `7700/tcp`, and `compose.yaml` publishes `7700:7700/udp`: replace a `7700:7700` port mapping with `7700:7700/udp`.
- Docker image: the engine builds with Rust 1.99.1 (was 1.89; iroh needs 1.91 or later). The image sets `LARTHECA_API_SOCKET` and `LARTHECA_IROH_PORT`.
- Migrations moved to `migrations/sqlite/` (unchanged; existing databases re-apply nothing) next to the new `migrations/postgres/`. `LARTHECA_MIGRATIONS_DIR` still names the parent folder; a custom value must now contain the `sqlite/` (or `postgres/`) subfolder.

### Removed

- `/stream/` on port 7700: media bytes are served by the engine over iroh.
- `LARTHECA_ENGINE_HTTP_SOCKET` and the engine's HTTP Unix socket: the iroh gateway is the engine's only byte server. The variable is ignored; remove it from your configuration.

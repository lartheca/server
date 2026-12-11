# Changelog

All notable changes to the Lartheca server are recorded here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses [Semantic Versioning](https://semver.org/). Until 1.0.0, minor versions may contain breaking changes; they are always listed under **Changed** or **Removed** with migration notes.

Every pull request that changes behavior, the API, the database schema or the Docker image adds a line under **Unreleased**.

## [Unreleased]

- Persist the unlocked profile language, prioritize localized trailers, restrict discovery to visible library types, and add explicit in-app acquisition consent with validated root folders and quality profiles.

- Add encrypted administrator-managed integration settings and qBittorrent connection diagnostics and transfer rates.

### Added

- Add administrator-only TMDB association, refresh and removal for visible local movies and series. Preserve scanner titles, other provider identifiers, files and profile progress; expose verified localized metadata and short-lived artwork references in the authorized catalogue. No new database migration.

- Fix the Rust gateway test harness response type shadowing the HTTP response used by its fake API, allowing the Apple acceptance tests to compile.

- Accept legacy upload journals without an `indexed` field during native import, using the same false default as the Go recovery decoder. Preserve explicit boolean values and reject incompatible types; the original journals remain unchanged.

- Fix native import on hosts where the Docker SQLite database cannot be opened read-only in WAL mode. Copy the stopped database and recovery sidecars into private writable staging, use Python's SQLite backup API there, validate and remap the copy, and report the failing stage. Regression fixture includes committed WAL data.

- Fix Docker-to-native import of existing completed and pending upload journals: validate identifiers and canonical paths, copy records to the staging directory and remap their root/temp fields without modifying the source or media. Python 3 is required only when journals exist; malformed journals still prevent publication of the native copy.

- Validate generated Apple SDR fixtures for codec, dimensions, 8-bit pixel format and BT.709 signaling before running hardware tests. The Apple output matrix also checks rendition height and decoded pixel format.

- Isolate native launcher HLS cache in a private per-run directory and remove that directory after both server processes stop. Add `make video-apple-selftest` to generate disposable H.264 and HEVC SDR fixtures and run the no-fallback Apple acceptance matrix for each input codec.

- Bound each unpublished HLS startup attempt to 60 seconds and apply the existing staged fallback on timeout, not only on nonzero process exit. Never change encoder after publication. Clean up the private job directory when initial permissions cannot be set.

- Native Apple SDR playback automatically attempts VideoToolbox surface scaling (`scale_vt`) when available, with staged fallback. Experimental Apple HDR tone mapping uses `scale_vt` color conversion on compatible HEVC sources, followed by download and 8-bit SDR formatting; CPU tone mapping remains the default. Added command and fallback tests and extended the real-device matrix. Apple hardware and color accuracy are not yet validated.

- Add an explicit native Apple SDR hardware acceptance matrix (hardware decoder surfaces, H.264/HEVC single/adaptive outputs, alignment and decoding) and a disposable SQLite importer regression test with a stub Docker inspection command. Neither test runs against operator data.

- Add an explicit offline Docker-to-native SQLite importer for the default development layout. It uses a read-only SQLite backup, remaps catalogue path prefixes in the copy, preserves server identity/vault keys, validates integrity, refuses existing native data or unresolved upload journals, and shares a native-state lock with the launcher. Docker source data is not rewritten.

- Native Apple HLS automatically attempts VideoToolbox adaptive H.264/HEVC encoding and SDR H.264/HEVC hardware decoding. Failed startup retries CPU decoding before falling back to software encoding. Added command/fallback tests and Apple hardware acceptance backend; HDR conversion still uses CPU and real-device validation is pending.

- Add a foreground native macOS development launcher (`make run-native`) that builds and supervises both existing processes, reuses the host media directory, keeps native state separate from Docker, uses private Unix sockets and stops both processes on exit. Native runs can automatically use Apple VideoToolbox without container GPU passthrough.

- Automatic per-codec hardware discovery warms the playback cache at startup, reports the detected H.264/HEVC backend union to engine health, and logs selected encoders. VideoToolbox probes and HLS explicitly disallow implicit software encoding. Native runs can set an absolute `LARTHECA_TRANSCODE_DIR`; Docker keeps `/transcode`.

- Opt-in real-device video acceptance tests and Make targets exercise the production hardware command builder without fallback for VAAPI, QSV and NVENC, including H.264/HEVC, single/adaptive delivery, decoded output and SDR signaling. A separate Vulkan/libplacebo dynamic HDR smoke test is available; real device execution is required.

- HDR inspection checks Dolby Vision profile/base-layer compatibility and samples frame metadata for HDR10+. HLS rejects detected incompatible Dolby Vision rather than applying a generic HDR10 transform; compatible bases can use static SDR conversion. Optional Vulkan/libplacebo conversion for compatible profile 8 and HDR10+ has pre-publication static fallback; dynamic metadata fidelity is not validated. CPU SDR conversion removes inherited frame side data.

- Embedded PGS and VobSub bitmap subtitles can be explicitly burned into SDR single-rendition H.264 or HEVC HLS (`subtitle_mode=burn`). The video is composited before encoding; no WebVTT path is returned. HDR, adaptive and nonzero-offset bitmap compositing remain unsupported. Added a synthetic PGS pixel-level regression test.

- Experimental hardware adaptive H.264/HEVC encoding for VAAPI, QSV and NVENC (opt in with `LARTHECA_HARDWARE_ADAPTIVE=true`), with codec-specific forced IDR options, shared cache accounting and staged pre-publication fallback. Adaptive jobs check common segment durations before publication and final segment counts on completion. Real-device switching validation remains pending.

- Experimental GPU HDR-to-SDR conversion for VAAPI, Intel QSV and NVIDIA OpenCL/NVENC, gated by detected HDR metadata and `LARTHECA_GPU_TONE_MAPPING=true`. Startup fallback proceeds through CPU tone mapping plus GPU encoding, then software encoding. Decoding remains on CPU. Dynamic HDR metadata and real GPU validation are pending.

- HLS playlist rewriting validates generated tags, rendition-specific segment names and initialization maps before inserting streaming tokens. Unknown URI-bearing tags and cross-rendition references fail closed.

- Automatic playback can select HEVC fMP4 HLS when the client explicitly advertises `hls_fmp4` and HEVC but lacks H.264. H.264 remains preferred for HLS and compatible native playback is unchanged.

- Opt-in adaptive HEVC HLS adds two software fMP4 variants with aligned closed GOPs, separate hvc1 initialization files and variant-specific authenticated map rewriting. Hardware adaptive encoding and measured peak bandwidth remain pending.

- Resumed HLS sessions now rebase extracted WebVTT timestamps to the requested source offset, discard expired cues and clip cues overlapping the start. Inline karaoke timestamps remain unsupported for resumed sessions.

- HLS checks the combined cache footprint again on process completion, fails closed when the cache cannot be inspected, and reports a terminal job as HTTP 410 instead of indefinitely asking clients to retry. The single session slot remains reserved until cleanup to bound retained output.

- Opt-in adaptive H.264 HLS: two software MPEG-TS renditions with aligned keyframes, a master playlist and authenticated variant playlists/segments. The renditions share one process and cache budget; hardware/HEVC adaptive encoding and measured peak bandwidth remain pending.

- Device-bound GET/PUT video progress endpoints persist position and completion per unlocked profile in the existing profile_progress table. Movie and episode access is checked in the same SQL statement; absent progress reads as zero and incomplete. Clients can use the saved position when starting a new HLS session.

- HLS and Direct Stream can extract an explicitly selected embedded text subtitle as a bounded WebVTT resource, returned separately to the player and protected by the same device-bound streaming authorization. Automatic playback honors selection; bitmap subtitles, styling preservation and nonzero source offsets with subtitles remain unsupported.

- Fixed automatic playback validation to check selected audio after examining all streams, regardless of stream order.

- Encoded HLS sessions can start at a requested source offset in milliseconds, including automatic playback mode. Nonzero offsets are validated against the probed duration and use accurate FFmpeg input seeking; remux and Direct Play remain client-seek paths. Persistent profile progress is not part of this change.

- HDR-to-SDR transcoding can use the selected hardware encoder after CPU tone mapping. VAAPI/QSV upload NV12 frames, while NVENC/VideoToolbox accept NV12 in system memory. Startup failures still retry in software. Added PQ and HLG software HLS color metadata regression tests; full GPU tone mapping remains pending.

- Playback accepts an optional absolute audio stream index from the probe response in HLS, Direct Stream and automatic mode. The engine validates the selected stream before encoding AAC; omitting the index retains the first-track default. Direct Play leaves audio selection to the player.

- Failed hardware HLS startup retries once in software before publishing any playlist or segment. Partial output is discarded first; once assets are published, the encoder never changes within that session.

- HLS regression tests exercise the real software FFmpeg command for H.264 MPEG-TS and HEVC fragmented MP4, including playlist and codec checks. Transcoding ignores attached cover art and explicitly signals BT.709 limited-range SDR after tone mapping.

- HEVC HLS can use VAAPI, QSV, NVENC or VideoToolbox after an independent HEVC encode probe. Unsupported accelerators fall back to libx265; HDR tone mapping remains software-only. Real-device and runtime failure recovery validation are pending.

- Automatic playback now selects SDR H.264 HLS with tone mapping for HDR sources when native Direct Play is incompatible and the client supports HLS, H.264 and AAC. HDR video is never copied through Direct Stream.

- Explicit software HEVC HLS output using fragmented MP4, with authenticated initialization and media segments. HDR input is tone-mapped to SDR for transcoding; native Direct Play remains unchanged. GPU HEVC, Dolby Vision and HDR10+ validation are pending.

- Runtime H.264 hardware encoder checks and operator-selectable GPU encoding for HLS; software selected when the requested accelerator is unavailable. Actual GPU deployments and runtime failure recovery require validation.

- Direct playback API and FFprobe for authorized local videos. Device-bound streaming grants are checked by Go before each Rust gateway media request; stopping playback invalidates the grant. HLS and active-stream revocation remain pending.

- Live local operator scan and activation commands over a separate permission-0600 Unix socket; shares the API library operation lock and is not exposed through iroh or TCP.

- Local operator CLI for creating, listing, enabling and disabling libraries with explicit administrator ownership. Requires trusted container shell access; not exposed over HTTP. Scan remains an authenticated API operation.

- Private upload journal under the configuration volume; synced offsets and restart recovery of partial uploads, including recovery after publication before completion is recorded. Automatic indexing and scheduled expiry cleanup remain pending.

- Opt-in administrator video uploads over binary chunks (512 KiB, up to 100 GiB per file), device/account ownership, SHA-256 verification and no-clobber publication. Upload state is process-local; server restart recovery, automatic indexing, disk quotas and scheduled cleanup remain pending. Keep media mounts read-only unless uploads are explicitly needed.

- Grant-filtered local catalogue with paginated library items, media details, direct child traversal and indexed file availability; no storage paths exposed. Streaming authorization remains pending.

- Bounded administrator-triggered movie/series scans and profile-authorized enabled library listing; scanner rejects symbolic links and separates movie from episode classification. Item listing and playback authorization remain pending.

- Administrator library registration with canonical local roots, non-destructive activation and explicit creator grants. Dual-dialect migration 0005. Catalog access, scanning and playback integration remain pending.

- Current integration snapshot (2026-12-10): secondary profile CRUD/avatar, ordinary-account administration, device session counts/activity, versioned appearance assets, AES-256-GCM provider vault, TMDB/Fanart.tv credential save/delete/status and live connection checks, TMDB movie/series discovery and search. Discovery denies age-restricted profiles; requests remain disabled. Local credential UI and connection tests reported working; latest discovery, PostgreSQL and server CI remain unverified. Earlier entries below describe their original implementation stages, not current limitations.

- Versioned server appearance document, dual-dialect migration, authenticated retrieval and administrator-only publication with optimistic concurrency. Asset references remain disabled until asset storage is implemented.

- Administrator-issued pairing tickets and invitations, with bounded lifetime and use counts, engine ticket encoding, and atomic redemption. Pairing may lock a device to an existing account; invitations create an ordinary account and main profile with an account-locked device. Revoked devices cannot redeem tickets. Dual-dialect persistence tests added.

- Account-scoped profile listing and session-bound profile unlocks (maximum 15 minutes), including PIN-free profile selection. Device administration endpoints require a main-profile unlock header and administrator or delegated permissions. Full bootstrap-to-device-revocation HTTP integration test added; account-level throttling and concurrent authorization hardening remain pending.

- First administrator bootstrap: startup rotates a 24-hour single-use setup ticket until an administrator exists; trusted setup endpoint hashes credentials and atomically creates the administrator, main profile and approved device while consuming the ticket. Setup ticket is deliberately logged for the local operator; keep it private. Tests cover rotation, rollback, concurrent setup and replay.

- Argon2id password/PIN hashing with fixed-cost PHC validation, bounded concurrent authentication work and per-device cooldown. Device request/status and device-bound login/logout handlers are wired only to the trusted Unix API socket. HTTP integration tests added; bootstrap, account-level throttling and profile authorization remain pending.

- Internal device approval and transactional revocation, with administrator and delegated approver scope checks. Revocation marks sessions revoked and removes profile unlocks. Main-profile authentication and request addressing are still required at the API boundary; dual-dialect tests added.

- Internal device-bound session issuance, lookup and logout: opaque token digests only, approved-device and locked-account checks, expiry and disabled-account checks on every resolution. Credential verification and public handlers remain to be implemented; dual-dialect regression tests added.

- Opaque token primitives: 256-bit CSPRNG tokens, canonical unpadded base64url encoding and SHA-256 storage digests. Tests cover generation and malformed input; no session or ticket issuance endpoint yet.

- Internal pending-device registration and lookup by authenticated iroh NodeID. Repeated registration preserves existing metadata and approval/revocation state; dual-dialect tests cover invalid identities and revoked devices. Approval and authorization are not implemented yet.

- Internal account persistence: transactional creation of an account and its main profile, case-insensitive email lookup without credential hashes, and cross-dialect regression tests. No authentication handlers or password hashing yet.

- Migration `0002_access` for SQLite and PostgreSQL: profiles, devices, device-bound sessions, profile unlocks, tickets and profile progress (ADR-0014). Legacy progress and refresh-token tables are retained pending explicit cleanup; no authentication handlers yet.

- iroh is the server's only entry point: apps connect to the engine over iroh (UDP `LARTHECA_IROH_PORT`, default `7700`) using tickets built by the engine's `MakeTicket` RPC (server-go hands them out in a later step). `/config/iroh.key` is the server's identity: back it up with `/config`, losing it means every device pairs again. iroh uses n0's public relays and n0 DNS discovery by default (the server publishes its NodeID and home relay URL, not its IP addresses); `LARTHECA_IROH_RELAYS=off` turns both off. Port mapping (UPnP, NAT-PMP, PCP) is on, but under Docker's default bridge network it does not reach the router, and the server knows only its container address: apps connect through the relays (or a direct path found by hole punching). Direct LAN connections and `LARTHECA_IROH_RELAYS=off` need `network_mode: host`; forward UDP 7700 on the router for direct connections from outside the LAN. The image exposes `7700/udp` (`compose.yaml` publishes `7700:7700/udp`); TCP 7700 answers only `GET /api/v1/health`, on `127.0.0.1` inside the container, for the Docker health check. The engine builds with Rust 1.99.1 (iroh needs 1.91 or later).
- `server-go`: the API is served on the Unix socket `LARTHECA_API_SOCKET` (default `/run/lartheca/api.sock`, mode `0600`, removed on exit; a leftover socket is replaced, any other file at that path stops the server), behind the engine's iroh gateway. Every request there must carry exactly one `X-Lartheca-Device` (64 lowercase hex characters), else `400` `application/problem+json`. The TCP port `LARTHECA_HTTP_ADDR` (default `127.0.0.1:7700`) serves only `GET /api/v1/health`.
- `stream-rust`: iroh gateway. The engine serves HTTP/1.1 over iroh (ALPN `lartheca/1`, one exchange per bidirectional stream; stopping a stream abandons its response, as a player does when it seeks). `/stream/…` is served by the engine itself; every other request is forwarded to server-go on `LARTHECA_API_SOCKET` with the peer's authenticated iroh NodeID in `X-Lartheca-Device` (every copy sent by the client is removed first), bodies streamed both ways. If the API socket cannot be reached the gateway answers `502` `application/problem+json` and the connection stays open. On shutdown it stops accepting and gives open streams 5 s.
- `stream-rust`: the engine binds its iroh endpoint at startup (ALPN `lartheca/1`, UDP `0.0.0.0:<LARTHECA_IROH_PORT>`, identity from `<LARTHECA_CONFIG_DIR>/iroh.key`) before reporting ready, logs its node ID, port and relay mode (never the key), and closes it on shutdown. New `MakeTicket` RPC builds a `lartheca…` ticket from the endpoint's current address, a purpose (server, bootstrap, device, invite) and a token issued by server-go (none for a server ticket); invalid input returns `INVALID_ARGUMENT` without repeating the token.
- `stream-rust`: groundwork for iroh as the only entry point (iroh 1.6.0, iroh-tickets 1.0.0, postcard, hyper; MIT/Apache-2.0). New engine settings `LARTHECA_API_SOCKET` (default `/run/lartheca/api.sock`), `LARTHECA_CONFIG_DIR` (default `/config`), `LARTHECA_IROH_PORT` (UDP, default `7700`) and `LARTHECA_IROH_RELAYS` (empty or `n0`, `off`, or a comma-separated list of `https://` relay URLs). An invalid engine setting now stops the engine with a message naming the variable (never its value). Persistent iroh secret key in `<LARTHECA_CONFIG_DIR>/iroh.key` (mode `0600`, written atomically) and the `lartheca…` ticket format (server address, optional token, purpose).
- Optional PostgreSQL (ADR-0013). `LARTHECA_DATABASE_URL` chooses the database: empty keeps SQLite in `LARTHECA_CONFIG_DIR`, `sqlite:/absolute/path.db` moves the file, `postgres://…` or `postgresql://…` uses PostgreSQL, and any other value stops the server. `LARTHECA_DATABASE_MAX_CONNS` sets the PostgreSQL pool (default 10). The connection string is never logged: the log shows the database kind and host only. Every store test runs on both databases in CI.

- Direct Play sessions. `StartSession` checks the streaming token (32 to 512 printable ASCII characters) and the path (same confinement as `Probe`), and returns `/stream/{session}/file`. `StopSession` closes it; sessions idle for 4 hours are closed automatically. HLS returns `UNIMPLEMENTED`, or `FAILED_PRECONDITION` when transcoding is disabled.
- `stream-rust`: HTTP byte server, served by the engine's iroh gateway under `/stream/`: `GET`/`HEAD`, single `Range` requests (206/416), token via `?token=` or `Authorization: Bearer`, compared in constant time. Wrong token and unknown session both answer 404; a file deleted, or replaced by a symlink, during a session answers 410 (the path is checked on every request). On shutdown, streams still open are cut after a grace period instead of blocking either process.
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

- Alpha OpenAPI contract: replace unused JWT login and refresh routes with device-bound opaque sessions, first-admin setup, device requests and status, pairing redemption, profile listing and PIN unlock (ADR-0014). These routes are contract definitions only; handlers are not implemented yet.

- Migrations moved to `migrations/sqlite/` (unchanged; existing databases re-apply nothing) next to the new `migrations/postgres/`. `LARTHECA_MIGRATIONS_DIR` still names the parent folder; a custom value must now contain the `sqlite/` (or `postgres/`) subfolder.

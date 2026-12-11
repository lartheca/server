# Lartheca Server

Self-hosted, open-source and sovereign media server. One Docker image, two processes:

| Process | Language | Role |
|---|---|---|
| `server-go` | Go | Business core: accounts, permissions, libraries, *arr integrations, public REST API |
| `stream-rust` | Rust | Media engine: probing, Direct Play, HLS transcoding, and the iroh endpoint clients connect to |

They talk over gRPC on a Unix socket, supervised by s6-overlay. Design and decisions: [lartheca/docs](https://github.com/lartheca/docs) (architecture, ADR-0002 to ADR-0006, ADR-0014).

Clients reach the server only over [iroh](https://www.iroh.computer/) (QUIC, ALPN `lartheca/1`, one HTTP/1.1 exchange per stream), on UDP port 7700. The engine serves media bytes under `/stream/` itself and forwards every other request to server-go's API on a Unix socket, with the client's authenticated iroh NodeID. TCP port 7700 answers only `GET /api/v1/health`, on `127.0.0.1`, for the Docker health check.

**Status (2026-12-10):** development alpha on draft [PR #22](https://github.com/lartheca/server/pull/22). Local macOS/OrbStack testing demonstrated native bootstrap, sign-in, branding, encrypted provider credentials and connection tests. TMDB discovery is implemented but awaits local validation. Library-to-player authorization, external-service integrations and HLS are incomplete. V1 target: 2026-12-30, conditional on release gates. See [development status](https://github.com/lartheca/docs/blob/docs/contributor-progress/development-status.md) and [roadmap](https://github.com/lartheca/docs/blob/docs/contributor-progress/roadmap.md).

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
docker compose exec lartheca curl -fsS http://127.0.0.1:7700/api/v1/health
```

Edit `compose.yaml` first to point `/media` at your library. The compose file publishes `7700/udp` for iroh; the health check is not published.

### Back up `/config`

`/config` holds the SQLite database (unless configured otherwise), `iroh.key` and `provider-vault.key`. The vault key is a 32-byte secret with mode 0600; preserve it with the matching database or stored provider credentials cannot be decrypted. For PostgreSQL, back up the external database as well. Use consistent database backups; do not copy a live SQLite database without its WAL or a supported backup procedure. `/config/iroh.key` is the server's identity (its iroh NodeID): if it is lost, the server gets a new one and every device must pair again. Back it up with the rest of `/config`, and keep it private.

### Network

The engine uses iroh for client connectivity (see [network calls](https://github.com/lartheca/docs/blob/docs/contributor-progress/network-calls.md)). The Go API also makes optional HTTPS requests to fixed TMDB and Fanart.tv endpoints using administrator-provided credentials; no client keys are returned. TMDB discovery sends search text and language to TMDB. Arr integration menus do not yet imply active connectors.

The iroh network paths are:

- **n0's public relays** carry the traffic when an app cannot reach the server directly (NAT, CGNAT). They forward end-to-end encrypted traffic they cannot read, and see which NodeIDs talk to each other, their IP addresses and the traffic volume.
- **n0's DNS discovery** lets apps find the server by its NodeID. The server publishes its NodeID and the URL of its home relay, not its IP addresses; n0 sees the server's public IP address only as the source of the request.
- **Port mapping**: iroh asks the gateway of its network (UPnP, NAT-PMP, PCP) to open the UDP port for direct connections. These requests stay on your local network. Under Docker's default bridge network they go to the Docker host, not to your router.

**Direct connections need host networking.** Under Docker's default bridge network (the `compose.yaml` default), the server knows only its container address (for example `172.17.0.2:7700`), which apps on your LAN cannot reach. Apps then connect through the relays, or directly when hole punching through the public address succeeds; n0's default setup has no LAN discovery. For direct connections on the LAN, run the container with `network_mode: host` (and remove the `ports:` mapping); for direct connections from outside the LAN, also forward UDP 7700 on your router.

`LARTHECA_IROH_RELAYS=off` turns off the relays and discovery: apps then connect only directly, so it needs `network_mode: host` (under bridge networking no app can use the server's tickets). `LARTHECA_IROH_RELAYS=https://relay.example.org` uses your own relays instead, without n0 discovery.

## Develop without Docker

Requirements: Go 1.24+, Rust (stable), `protoc`.

```sh
make run-engine   # terminal 1
make run-api      # terminal 2
make check        # fmt, lint, tests for both sides
```

Hardware detection runs at startup and uses actual FFmpeg encoding probes per codec. macOS prefers VideoToolbox, Linux probes QSV, VAAPI and NVENC, and unavailable hardware falls back to software. Detection is cached per process. VideoToolbox disallows its implicit software encoder. The selected HLS encoder and any startup fallback are logged; GPU tone mapping and Linux hardware adaptive HLS remain experimental opt-in features. Native Apple adaptive encoding is attempted automatically.

### Native macOS (Apple Silicon and Intel)

Install Go, Rust, protoc and FFmpeg for the host (for example with Homebrew: `brew install go rust protobuf ffmpeg`; use a Rust toolchain compatible with the lockfile). Check `cargo --version` and `ffmpeg -encoders` before building.

Stop the Docker instance first; do not remove its volumes:

```sh
docker compose -f compose.yaml -f ../dev/compose.local.yaml stop
make run-native
```

The foreground launcher builds and starts the engine and API, waits for readiness, and stops both processes on Ctrl-C or if either exits. The API health check stays on loopback; clients still connect through iroh. No new network service is introduced.

By default, the launcher uses:

- `../dev/native/config` for the native database, identity and vault (a separate development instance).
- `../dev/media` for the existing media files.
- `../dev/native/transcode/run.*` for a private per-launch HLS cache, removed on normal launcher shutdown. A crash or forced kill can leave an orphan directory; remove it only when native mode is stopped.
- A private temporary Unix-socket directory, removed at shutdown.

Override the native state root with `LARTHECA_NATIVE_STATE_DIR` or the media root with `LARTHECA_NATIVE_MEDIA_DIR`. The launcher deliberately does **not** automatically copy or rewrite the existing Docker database. A fresh native instance has a different iroh identity and requires pairing again. To preserve an existing default SQLite installation, stop Docker and run the explicit offline importer below before first starting native mode. Do not share a live database or identity between two instances.

No hardware configuration is required. Native macOS tries actual H.264/HEVC VideoToolbox encoding and falls back to software if unavailable; Docker on macOS still runs Linux and does not access VideoToolbox. Native Apple HLS attempts VideoToolbox for both single and adaptive output. SDR H.264/HEVC automatically tries native surfaces and `scale_vt` when the filter is available, then hardware decoding with CPU scaling, then software decoding with hardware encoding and finally software encoding, before publication only. Surface-to-surface processing is attempted, not a guarantee of zero internal copies. Experimental Apple HDR conversion is opt-in with `LARTHECA_GPU_TONE_MAPPING=true`: compatible PQ/HLG 10-bit HEVC uses `scale_vt` color conversion, downloads P010 and converts to 8-bit limited SDR before encoding. CPU conversion is the default and fallback. This launcher requires local macOS validation.

### Import an existing Docker development installation

For the default Compose layout using SQLite at `../dev/config/lartheca.db` and media under `../dev/media`, run before creating a native instance:

```sh
docker compose -f compose.yaml -f ../dev/compose.local.yaml stop
make import-docker-native
make run-native
```

The importer requires Python 3 and uses its standard-library SQLite backup API on a private writable snapshot of the stopped Docker database and any WAL/rollback journal. SQLite reconstructs its SHM index in the snapshot; the original is never opened by SQLite. It checks integrity and foreign keys, remaps only `library_paths.path` and `media_files.path` from the exact `/media/` prefix, and copies both 32-byte identity/vault keys. It leaves the Docker source untouched and refuses existing native config, unknown schema versions, custom database URLs, unsupported paths or malformed upload journals. Existing completed and pending upload journals are copied with only their root and temporary paths remapped. The server retains its normal upload recovery behavior; no media or original journal is deleted. Override the source config root with `LARTHECA_DOCKER_CONFIG_DIR` if necessary. It is an offline copy, not a synchronization mechanism: keep Docker stopped while using native mode, and back up both installations before switching back. Native and Docker data diverge after import. A native-state lock prevents concurrent launcher/importer operation; only remove a stale lock after confirming both processes have stopped. The import does not move media files or verify that each file still exists. Do not use this tool on PostgreSQL installations.

### Native acceptance checks

```sh
make test-native-import
make video-apple-selftest
LARTHECA_TEST_SDR_SAMPLE=/absolute/path/sdr-test.mkv make video-apple-test
```

The importer regression uses disposable SQLite fixtures and a stub Docker command, not the operator's data. The Apple self-test generates 5-second H.264 and HEVC SDR clips and runs the strict hardware matrix for each input; it requires `scale_vt`, libx264 and libx265 in the installed FFmpeg and fails rather than hiding unsupported hardware. It does not touch the media library. The Apple test requires a 4–20 second, at least 480p, 8-bit SDR H.264 or HEVC clip. It first requests hardware decoder surfaces explicitly and downloads them to NV12, then exercises native surface scaling with the production HLS command builder for both codecs and single/adaptive outputs without the production fallback. It checks decoding and rendition alignment; it does not establish zero-copy processing or perceptual quality.

## Configuration

| Variable | Default | Used by |
|---|---|---|
| `LARTHECA_HTTP_ADDR` | `127.0.0.1:7700` | api (TCP; `GET /api/v1/health` only, for the health check) |
| `LARTHECA_ENGINE_SOCKET` | `/run/lartheca/engine.sock` | both (gRPC) |
| `LARTHECA_API_SOCKET` | `/run/lartheca/api.sock` | both (the API, forwarded by the engine's iroh gateway) |
| `LARTHECA_IROH_PORT` | `7700` | engine (IPv4 UDP port of the iroh endpoint; IPv6 uses a port chosen at start) |
| `LARTHECA_IROH_RELAYS` | empty | engine: empty or `n0` uses n0's public relays and DNS discovery; `off` turns both off (direct connections only, which needs `network_mode: host`); a comma-separated list of `https://` URLs uses those relays, without n0 discovery. Relay URLs with credentials, and any other value, stop the engine. |
| `LARTHECA_CONFIG_DIR` | `/config` | both (the SQLite database `lartheca.db` the iroh identity `iroh.key` and `provider-vault.key`; must be local storage) |
| `LARTHECA_DATABASE_URL` | empty | api: empty keeps SQLite in `LARTHECA_CONFIG_DIR`; `sqlite:/absolute/path.db` puts the SQLite file elsewhere (local storage only, never SMB/NFS); `postgres://user:password@host:5432/database` uses PostgreSQL. Any other value stops the server. Never logged. |
| `LARTHECA_DATABASE_MAX_CONNS` | `10` | api (PostgreSQL pool size; SQLite always uses one connection) |
| `LARTHECA_MIGRATIONS_DIR` | `/usr/share/lartheca/migrations` | api (applied at startup from its `sqlite/` or `postgres/` subfolder) |
| `LARTHECA_MEDIA_DIR` | `/media` | both (the engine refuses any file outside it) |
| `LARTHECA_FFPROBE` | `ffprobe` | engine |
| `LARTHECA_TRANSCODING` | `true` | engine |
| `LARTHECA_HARDWARE_ACCEL` | `auto` | engine; detects real H.264/HEVC encoders for the current OS, optional override |
| `LARTHECA_TRANSCODE_DIR` | `/transcode` | engine; absolute temporary HLS storage path |
| `LARTHECA_HARDWARE_ADAPTIVE` | `true` on macOS, `false` elsewhere | engine; two-rendition hardware encoding, optional override |
| `LARTHECA_DYNAMIC_HDR_TONE_MAPPING` | `false` | engine; experimental Vulkan/libplacebo on compatible HDR base layers |
| `LARTHECA_GPU_TONE_MAPPING` | `false` | engine; experimental GPU HDR conversion, falls back before publication |
| `LARTHECA_SHUTDOWN_GRACE` | `10s` | api |

## License

[AGPL-3.0](LICENSE).


### Experimental GPU HDR conversion

Set `LARTHECA_GPU_TONE_MAPPING=true` to try GPU tone mapping after selecting a working hardware encoder (`LARTHECA_HARDWARE_ACCEL=auto|vaapi|qsv|nvenc|videotoolbox|software`). VAAPI and Intel QSV require PQ and detected mastering metadata; NVIDIA uses the NVIDIA GPU OpenCL runtime and supports PQ/HLG. VideoToolbox can try `scale_vt` for compatible 10-bit HEVC PQ/HLG when available; the default is CPU tone mapping. Expose the appropriate render device or NVIDIA runtime and install compatible host/container drivers. A compiled-in FFmpeg filter is not proof of device support. On startup failure, the engine retries CPU tone mapping with hardware encoding and then pure software, before serving any asset. Decoding and scaling remain CPU-side; NVIDIA additionally transfers the mapped frame back to host memory for NVENC. Dolby Vision and HDR10+ dynamic metadata conversion is not validated. The optional GPU path is disabled by default until tested on actual devices.


Adaptive H.264 and HEVC can also try VAAPI, QSV or NVENC by setting `LARTHECA_HARDWARE_ADAPTIVE=true`. Each rendition uses its own encoder in a shared FFmpeg process. Both playlists must have matching segment durations before the master is exposed; after publication, detected misalignment terminates the job rather than switching encoders. Hardware session limits and switching on actual clients must still be validated. Software remains the default for adaptive HLS.


### Dynamic HDR policy

FFprobe checks stream metadata and a bounded initial frame sample for Dolby Vision and HDR10+; absence in the sample is not proof of absence throughout the film. HLS conversion of detected Dolby Vision requires a known compatible base (profile 7/CCID 6 PQ, profile 8/CCID 1 PQ or 4 HLG). Profile 5 and unknown/incompatible profiles are rejected for transcoding rather than incorrectly interpreted as HDR10. Explicit Direct Play continues to deliver original bytes; automatic playback still uses the generic HDR capability until per-format negotiation is added. `LARTHECA_DYNAMIC_HDR_TONE_MAPPING=true` optionally tries the Vulkan/libplacebo filter for HDR10+ or compatible Dolby Vision profile 8 with software encoding, falling back to static SDR conversion before publication. Dolby Vision enhancement layers, dynamic metadata fidelity, profile 5 decoding and real-device validation are not implemented/verified. No new runtime packages are installed by this change; the operator needs a compatible FFmpeg/libplacebo and Vulkan driver.


### Video acceptance checks

Run `make fmt`, `make check` and `make proto` as appropriate before merging. For hardware acceptance, mount a real 4–20 second HDR sample (at least 480p, absolute path; PQ with mastering data for VAAPI/QSV), expose the GPU and use the exact deployed FFmpeg/driver versions:

```sh
LARTHECA_TEST_GPU_BACKEND=vaapi LARTHECA_TEST_HDR_SAMPLE=/media/hdr-test.mkv make video-hardware-test
LARTHECA_TEST_GPU_BACKEND=qsv LARTHECA_TEST_HDR_SAMPLE=/media/hdr-test.mkv make video-hardware-test
LARTHECA_TEST_GPU_BACKEND=nvenc LARTHECA_TEST_HDR_SAMPLE=/media/hdr-test.mkv make video-hardware-test
LARTHECA_TEST_GPU_BACKEND=videotoolbox LARTHECA_TEST_HDR_SAMPLE=/absolute/path/hdr-test.mkv make video-hardware-test
LARTHECA_TEST_HDR_SAMPLE=/media/dynamic-hdr-test.mkv make video-dynamic-hdr-test
```

The ignored tests exercise the production FFmpeg command builder directly, without fallback: two codecs, single/adaptive outputs, decodable output, aligned rendition durations and BT.709 signaling. The dynamic HDR test requires Vulkan/libplacebo plus a detected compatible sample. These checks do not prove perceptual accuracy, per-frame dynamic metadata fidelity, client-side switching or long-session stability; evaluate those separately with representative media and actual clients.

HLS startup attempts have a 60-second pre-publication deadline. A stalled hardware path is terminated and retried with the next fallback; a stalled software attempt ends the job. The existing overall job deadline and cache budget remain in force. Slow devices that cannot produce an initial playlist in 60 seconds will fail rather than occupy the only transcoding slot indefinitely.

# Integrations

Adapters for external services, one per provider, behind interfaces owned by `server-go`:

- Acquisition: Radarr, Sonarr, Prowlarr (V1); Lidarr, LazyLibrarian, Whisparr (V2+). See ADR-0009 for books.
- Download clients: qBittorrent (V1, optional; planned).
- Metadata: TMDB (V1); OpenLibrary, Last.fm, TPDB, StashDB (V2+).

Every provider uses the user's own credentials (API key or service-specific credentials) from the encrypted vault (ADR-0010), and every outbound call must be listed in the docs.

## qBittorrent (V1, planned)

qBittorrent is an optional, administrator-configured download client, not an
indexer or a replacement for Radarr, Sonarr or Prowlarr. The adapter belongs to
`server-go`; qBittorrent runs as a separate user-managed service.

- Use the qBittorrent Web API v2 on the configured base URL. Authenticate with
  the user's Web UI credentials (`POST /api/v2/auth/login`) and keep the session
  cookie on the server. Store credentials in the encrypted vault and never
  expose credentials, cookies or the upstream URL to regular client users.
- Validate the connection using `GET /api/v2/app/version` and retrieve transfer
  and torrent status using `GET /api/v2/transfer/info` and
  `GET /api/v2/torrents/info`. Use bounded timeouts, certificate validation
  for HTTPS and no redirects to other origins.
- V1 scope: connection test and read-only download status (progress, state,
  speed and ETA). Radarr/Sonarr remain responsible for acquisition and import;
  correlate only downloads associated with a permitted Lartheca request.
  Unrestricted queue visibility is admin-only. Do not expose raw torrent
  names, paths, trackers or hashes to other users.
- Keep the integration optional. If it is disabled or unreachable, library
  browsing and playback must continue to work. No hardcoded credentials,
  automatic service discovery or public exposure of the qBittorrent Web UI.
- Before enabling network calls, update
  [network-calls.md](https://github.com/lartheca/docs/blob/main/network-calls.md)
  and define authenticated, permission-checked Lartheca endpoints in OpenAPI
  (ADR-0005). Clients consume those endpoints through the existing iroh
  transport; they never connect to qBittorrent directly.

This entry describes the planned integration; the adapter, vault wiring,
API endpoints and tests are not implemented yet.

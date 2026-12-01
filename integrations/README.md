# Integrations

Adapters for external services, one per provider, behind interfaces owned by `server-go`:

- Acquisition: Radarr, Sonarr, Prowlarr (V1); Lidarr, LazyLibrarian, Whisparr (V2+). See ADR-0009 for books.
- Metadata: TMDB (V1); OpenLibrary, Last.fm, TPDB, StashDB (V2+).

Every provider uses the user's own API key from the encrypted vault (ADR-0010), and every outbound call must be listed in the docs.

# Servarr integrations (development)

Lartheca connects to existing operator-managed services. It does not install
them, configure indexers, bypass provider access controls, or include a download
client. Use only content and sources you are authorized to access.

An optional [experimental local webhook bridge](webhook-bridge.md) can request
operator scans after lifecycle events; it does not provide live progress.

## Configuration

Administrators can now configure Radarr, Sonarr, Prowlarr and qBittorrent through the client. The URL and credentials are encrypted together in the server vault; environment configuration takes precedence and remains read-only in the app. Test and save validate the provider before persistence. Non-loopback HTTP for app settings requires explicit private-network consent; public HTTP, link-local targets and redirects are rejected. HTTPS certificates are verified. For app-managed Radarr and Sonarr connections, the unlocked administrator explicitly enables requests in the integration form and selects a root folder and quality profile returned by GET /api/v3/rootfolder and GET /api/v3/qualityprofile. The server validates both choices before saving. Environment-managed connections retain LARTHECA_ACQUISITIONS_ENABLED. Only media kinds with an enabled library accessible to the profile are offered in discovery or acquisition.

Alternatively, set these variables in the server process environment (or a protected local
service-manager configuration). Do not commit credentials, paste them into
support logs, or expose service APIs publicly.

| Variable | Meaning |
| --- | --- |
| LARTHECA_PROWLARR_URL | Prowlarr base URL, e.g. http://127.0.0.1:9696 |
| LARTHECA_PROWLARR_API_KEY | Prowlarr API key |
| LARTHECA_SONARR_URL | Sonarr base URL, e.g. http://127.0.0.1:8989 |
| LARTHECA_SONARR_API_KEY | Sonarr API key |
| LARTHECA_SONARR_ROOT_FOLDER | Existing Sonarr root folder |
| LARTHECA_SONARR_QUALITY_PROFILE_ID | Existing positive numeric profile ID |
| LARTHECA_RADARR_URL | Radarr base URL, e.g. http://127.0.0.1:7878 |
| LARTHECA_RADARR_API_KEY | Radarr API key |
| LARTHECA_RADARR_ROOT_FOLDER | Existing Radarr root folder |
| LARTHECA_RADARR_QUALITY_PROFILE_ID | Existing positive numeric profile ID |
| LARTHECA_ACQUISITIONS_ENABLED | Explicitly set true to permit administrator submissions; disabled by default |
| LARTHECA_ARR_ALLOW_HTTP | Explicitly set true only for a trusted private network requiring non-loopback HTTP; prefer HTTPS |

The URL is the service origin/base path, without /api/v3 or /api/v1,
credentials, query or fragment. Loopback HTTP is allowed by default. Keep
TLS verification enabled. API keys are sent only to that configured service
via the X-Api-Key header. Redirects are rejected. Environment configuration is operator-owned and not editable by a device. App configuration requires an unlocked main administrator profile.

Configure the root and quality profile in the corresponding service first.
Do not guess a profile ID or select an arbitrary folder. Choose a quality
profile that fits the authorized source and your storage and network needs.
The actual media directory must also be a configured ordinary Lartheca
library (taking container mount/path mappings into account).

## Workflow

1. Configure Sonarr/Radarr and Prowlarr using their native administration
   interfaces and authorized sources, including their download client.
2. Start Lartheca with the variables above. On native macOS the existing
   make run-native inherits the process environment.
3. In Lartheca administration, open Integrations and test the connections.
   Prowlarr currently provides connectivity diagnostics; its applications and
   indexer configuration remain managed in Prowlarr.
4. An unlocked main administrator profile can explicitly submit a title from
   its cinema detail page when acquisitions are enabled in the integration settings (or environment for operator-managed connections). The server verifies
   its TMDB identity, maps series to their TVDB ID, and hands the request to
   the configured service with the selected quality profile. Existing managed
   titles are not modified or searched again by duplicate requests.
5. The status button checks whether the title is managed or the service
   reports files. This is not a precise download progress meter. After the
   service imports a file into a Lartheca library, use Analyze and identify
   to index and associate it.

Ordinary-profile request/approval workflow, automatic post-download import
and exact acquisition-to-file reconciliation, in-app offline downloads, and
byte-level queue progress are not implemented in this first version. Never
treat the submission response as proof that a file has downloaded.

## Verification

Run the HTTP/store tests before restarting the development server:

    (cd server-go && go test ./internal/httpapi ./internal/store)

The integration unit tests exercise configuration and mocked status requests.
A real end-to-end search/download requires locally configured services and
authorized source media.

Official API docs:
- https://prowlarr.com/docs/api/
- https://sonarr.tv/docs/api/
- https://radarr.video/docs/api/

## qBittorrent

Configure the Web UI base URL, username and password. The server calls POST /api/v2/auth/login, GET /api/v2/app/version, GET /api/v2/transfer/info, GET /api/v2/torrents/info?filter=downloading and POST /api/v2/auth/logout on that user-configured origin. Only aggregate transfer rates, active download count, size-weighted progress, longest known ETA and connection state are returned to the administrator. The provider receives its credentials and the server IP; deleting the configuration stops calls. No torrent mutation or raw torrent listing is exposed. Radarr and Sonarr continue to manage acquisition and import.

## Download policies

Connection settings no longer validate or save download choices. App-managed connections start with requests disabled; enable them separately in Administration > Downloads, for Radarr and Sonarr independently. The default resolution ceiling is unlimited, and the server selects the existing profile with the highest allowed resolution and source rank, preferring higher cutoff and upgrades when tied. This does not bypass the provider's ranking, custom formats, availability or monitoring rules. The optional resolution ceiling excludes profiles permitting higher or unknown resolutions. Root selection accepts only provider roots matching enabled Lartheca library paths; a saved root is usable only if it matches. Otherwise exactly one match is required. Unmatched provider roots, including a sole root, are rejected. Ambiguous or absent roots stop the request without creating anything. Existing managed titles are not changed.

Size controls explicitly update one existing provider-wide quality definition (minimum, maximum and preferred MiB/minute) via GET/PUT /api/v3/qualitydefinition/{id}; listing uses GET /api/v3/qualitydefinition. These settings affect existing media searches too. Sonarr v5 and unknown Sonarr versions are not edited because their sizes are profile-specific. No provider profile is created, deleted or rewritten automatically. Operator environment configuration remains authoritative and read-only.

## Per-title acquisition tracking

The administrator's title status GET reads the matching provider entity, then GET /api/v3/queue/details?movieId=… (Radarr) or ?seriesId=… (Sonarr). If the queue is empty, GET /api/v3/command is inspected for an explicitly matching active title search. The server independently checks provider IDs, aggregates only the matching transfer records and deduplicates shared series download IDs. No raw queue entries, source names, indexer information, paths, command bodies or download IDs leave the server. Progress refers to active transfers, not the completion of a whole series; speed is estimated from remaining bytes and provider ETA and omitted when unavailable. ETAs above seven days are treated as unknown rather than rendered as a misleading countdown. No search or transfer is started by polling. The client refreshes every 3 seconds during an active transfer and every 15 seconds otherwise on an open managed-title detail page, stops polling when disposed or access is denied, and labels stale data on temporary failures. A provider import is not proof of local playability. Administrators may explicitly index an existing matching Lartheca library from the detail page after an import, and local movie availability is rechecked.

Imported movie reconciliation optionally reads GET /api/v3/movie?tmdbId and GET /api/v3/moviefile?movieId and associates only an exact already-indexed file in the selected authorized library, with verified TMDB metadata. Existing manual associations are preserved. No file is moved or downloaded by reconciliation. Differing filesystem paths must be configured consistently by the administrator.

### Explicit remote media root mapping

When the native server and the ARR containers share the same physical media tree, set `LARTHECA_ARR_REMOTE_MEDIA_ROOT` to the absolute container mount of that tree (for example `/media`). The server translates that prefix to its configured local media root (`LARTHECA_MEDIA_DIR`, set by the native launcher). This applies to automatic root matching and exact imported-movie reconciliation. Set this only if every connected ARR service uses the same mount and the relative directory structure is identical. No Docker socket access, arbitrary filesystem reads, file moves, or automatic guesses are performed. Without the setting, absolute paths are compared directly. Existing media-library and authorization checks still apply.

Example for the native launcher: `LARTHECA_ARR_REMOTE_MEDIA_ROOT=/media make run-native`.

### Audio and subtitle preferences

Administration > Downloads stores an independent language policy for each connected service. The default audio preference is the requesting profile's language, falling back to the server's default interface language. The default priority is resolution and multilingual preference is enabled. Language is optional unless explicitly made mandatory. The server reads existing provider quality profiles and custom formats; it recognizes a Radarr native language constraint or positive, explicit LanguageSpecification rules, and only treats a custom format language as mandatory if the minimum format score cannot be reached without it. It ranks profiles by the selected priority and configured resolution ceiling. Multilingual preference uses explicit required language conditions, not names such as MULTI. No existing profile is edited. If language is mandatory and no existing Radarr profile demonstrably enforces it, a confirmed authorized request can create a separate profile by copying the highest compatible existing Radarr quality profile and replacing only its name and native language. This preserves existing quality and custom-format rules. Subsequent requests reuse a compatible profile. Conflicting profile names or unconfirmed creation stop the request; existing profiles are never overwritten. Sonarr still requires an existing profile with explicit language rules. Root mismatch is reported separately and prevents profile creation. Selecting a profile is not a per-release search or guaranteed fallback: provider metadata, rules and availability determine the actual result. Existing titles are not modified or duplicated. Subtitle languages are stored for future subtitle integration only; there is no subtitle retrieval or automatic track selection yet. Operator-managed connections retain their existing environment settings.

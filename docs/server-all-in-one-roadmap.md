# Server all-in-one: proposed roadmap

## Focus and status (2026-12-21)

Prioritize reliable streaming and playback, a server-owned watchlist and discovery, then local recommendations. Keep existing integrations and client work; avoid a wholesale rewrite. A local library must work without an acquisition provider.

Delegate acquisition to explicitly configured external tools through a minimal, versioned webhook or API. Native indexer, search and download engines are not MVP goals. Reuse maintained parsing libraries where appropriate. Native acquisition is deferred, not a commitment to replace *Arr. The slices below remain proposals, not delivered features.

### What exists
- `server-go` owns the business/API layer; `stream-rust` handles media, HLS and Iroh. SQLite and PostgreSQL migrations, a partial movie watchlist and *Arr integrations exist. This is not yet a single Rust server.
- `server-core-rust` is an isolated SQLite request experiment: policy, weekly quota, idempotency, transitions and paginated profile queries. The last offline run passed 13 tests. It is not connected to the running server and does not enforce live quotas.
- An optional loopback *Arr-to-library scan bridge is locally tested, not deployed. Pending work is in memory; it does not push client events or live progress. It is an inbound scan bridge, not the proposed outbound request webhook.

### Not done / next
- Integrate an authenticated request and watchlist flow end to end, with profile authorization, versioned SQLite/PostgreSQL migrations, concurrency and Iroh tests. The experiment has no production API, UI, RBAC, audit, notifications or PostgreSQL parity.
- Define and implement the opt-in outbound acquisition contract and delivery/retry behavior; no acquisition occurs by default. Local recommendations, release monitoring, authenticated live events and their client experience remain to be implemented and validated.
- Advanced transcoding, storage tiering, cleanup, OIDC/passkeys and metrics are later goals, not delivered by this prototype. Preserve existing data and configuration; no deployment, commit or push is implied by this plan.


Status: design proposal, not an implemented feature or a promise to remove existing integrations. The goal is a server-owned experience without a mandatory *Arr stack, while retaining optional adapters during migration.

## Starting point (repository)
- `server-go` owns accounts, permissions, libraries, integrations and the public API; `stream-rust` owns media, HLS and the Iroh endpoint. They are separate processes over a Unix socket.
- SQLite and PostgreSQL migrations exist. Profile media flags and saved movies provide a partial watchlist; discovery and *Arr acquisition integration exist. The documented ordinary-profile request/approval flow and automatic import are not implemented.
- The Rust media engine already invokes FFmpeg for HLS and has startup timeout/fallback logic. This is not yet background pre-transcoding, previews or intro detection.
- Clients currently reach the API through Iroh. The experimental webhook bridge is optional and is not an all-in-one acquisition engine or a live client event stream.
- [server-core-rust](../server-core-rust/README.md) contains a request-policy and isolated SQLite persistence prototype; it is not wired into the running server and does not enforce live quotas.

## Direction and boundaries
Target one Rust server deployment over time, but migrate by bounded domains behind the existing API; do not discard the Go core, databases, permissions or user data in a rewrite. Keep old and new implementations from writing the same state concurrently. Compatibility, rollback and data migration tests are gates for each cutover.
Separate catalog, watchlist, requests/policy, durable jobs/outbox, provider adapters, media processing, storage, events and observability. The API and every worker enforce profile visibility; adapters are optional and do not define authorization. SQLite is the baseline; PostgreSQL and its extensions are optional.
No provider, notification, acquisition, deletion or cache move is enabled merely by installing the server. The server should work with local media and no external account. External metadata and acquisition providers are explicitly configured and subject to their terms.

## Delivery slices
1. **Contracts and migration foundation.** Inventory current API, schema and permissions; define a versioned domain contract and compatibility tests for SQLite and PostgreSQL. Add a durable, bounded job queue and transactional outbox with idempotency keys, retry limits, leases and restart recovery. No externally visible action is assumed successful until acknowledged.
2. **Watchlist and requests.** Extend the existing per-profile model to movies and series, including absent titles. Keep released, locally present and available from a configured source as separate facts. Add an authenticated request API, administrator approval and per-profile weekly quotas checked atomically. Repeated submissions are idempotent. A size-limited auto-approval must remain pending when candidate size is unknown; recheck policy when a candidate is selected. No automatic acquisition in the first slice.
3. **Catalog and release monitoring.** Provider adapters ingest versioned data with bounded pages, checkpoints, provenance and freshness; retain last good snapshot on failure. Validate export contents, licensing, attribution and update limits before supporting TMDB or TVDB. Exports alone must not be treated as proof that a file is available. Scheduled checks enqueue deduplicated per-profile notifications or configured webhooks through the outbox; retries and delivery failures are observable.
4. **Delegated acquisition.** Define an opt-in, versioned webhook or API for explicitly configured external tools, with durable delivery, retry and idempotence. Do not build native indexers, source search or downloaders in the first milestone; keep existing integrations compatible.
5. **Local recommendations.** Start with deterministic local popularity and genre/credit similarity, no cloud or pgvector required. Apply visibility before ranking and aggregation; exclude restricted/private items and support opt-out. PostgreSQL vector indexing is an optional optimization with equivalent SQLite behavior, not a prerequisite for basic recommendations.
6. **Media and storage.** Add bounded background FFmpeg jobs with cancellation, timeouts, retry and priority below playback; key artifacts by source identity and invalidate on change. Generate preview sprites and chapter VTT, then evaluate intro/outro fingerprints with confidence and user override. Cache copies use staging, verification and atomic publish; protect in-use entries, enforce capacity and fall back to HDD on cache failure. Measure rather than promise instant start.
7. **Lifecycle and real time.** Garbage collection starts disabled and dry-run only; show candidates and reasons, protect any watchlisted or active media, recheck policy before an explicit enablement, and quarantine before deletion. Version session events, authenticate subscriptions, filter per profile, bound queues, support reconnect/resync and prevent stale devices from overwriting newer state. Validate streaming through Iroh before choosing SSE/WebSocket; preserve URL and LAN discovery as separate authenticated transports.
8. **Auth and operations.** Add OIDC and passkeys only with origin, TLS, recovery and account-linking design; retain a local admin recovery path. Enforce profile/child restrictions in queries, including unknown classifications, not just in clients. Add per-user/network bitrate policies. Protect metrics and omit secrets and unnecessary personal labels. Measure idle RAM, startup and transcoding with reproducible workloads; FFmpeg remains a runtime dependency unless deliberately bundled.

## First milestone: request and watchlist vertical slice
Ship one complete path before building the global index: an authorized profile saves an absent film or series, requests it and sees a durable pending state; an admin approves or rejects it. Persist changes and a profile-scoped event transactionally. The slice does not download files or imply that a release date means availability. Preserve existing saved-movie data and API compatibility.
Acceptance: SQLite and PostgreSQL integration tests cover migrations from an existing database, duplicate and concurrent submissions at quota boundary, weekly reset and unknown size, profile isolation including child restrictions, admin decisions, restart between commit and event delivery, and recovery after a failed notification. Exercise the API through the actual Iroh path; test forbidden and expired sessions. No feature is marked complete without the client-visible result and an end-to-end test.

## Later release gates
- Import: interrupted copy, source changed, path traversal, duplicate and rollback; no overwrite of a user's original.
- Storage/GC: full or failed cache, crash during copy, active playback, watchlist changes between preview and action, and recovery from quarantine.
- Playback/events: FFmpeg crash and cancellation, disconnect/reconnect, stale session version, slow subscriber and cross-profile leakage.
- Operations: backup/restore on both databases, offline startup, provider outage, permission changes and bounded metrics cardinality.

This roadmap does not deploy, modify production configuration or enable automatic deletion. Measurements and provider terms remain to be verified; the RAM and startup targets are goals, not guarantees.

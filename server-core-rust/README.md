# Experimental server core

This Rust library is an isolated prototype. It is not linked to `server-go` or `stream-rust`, exposes no endpoint and changes no running quota. Do not use its schema on a production database. See the [roadmap](../docs/server-all-in-one-roadmap.md).

## SQLite request experiment

`request_policy` evaluates a weekly limit and strict byte threshold. Unknown or zero size and disabled auto-approval stay pending. `request_store` uses SQLx and an isolated `experiment_*` schema to persist policies, requests and successful idempotency keys. Writes serialize duplicate and quota checks with request/key insertion. The UTC week runs Monday to Monday; the timestamp must come from a trusted server clock.

Pending requests can be approved or rejected by a trusted administrator, or cancelled by their owner. The conditional update allows just one transition from pending; approved requests cannot be cancelled by this prototype. Closed requests remain in the quota count for their creation week. A new key can create a new request for a closed item if quota permits; an active duplicate aliases the existing request without consuming quota.

A successful key is scoped to a profile and bound to kind, provider ID and normalized size. A replay returns the request's current status, including a later rejection or cancellation. Changing the bound payload is a conflict. Quota refusals are not persisted or bound to a key, so a retry can succeed later. Keys have no retention or rate limit yet.

The caller must use one provider ID namespace, authenticate and authorize the profile on every call, and restrict policy changes and reviews to administrators. `trusted_size_bytes` and the clock must not come from an untrusted client. Approval is provisional: validate the final candidate and its size before acquisition. This library implements none of those boundaries or any acquisition.

The disposable experimental schema now has a version marker. `install_schema` refuses an older unversioned experiment instead of modifying it. There is no migration from old experimental data and this is not a production migration. Enable SQLite foreign keys on every connection and configure a bounded busy timeout; surface or retry busy errors.

Still missing: PostgreSQL parity, production migrations, auth/RBAC, API, audit and notifications, bounded idempotency retention and rate limits, full lifecycle, operational monitoring, and end-to-end integration. No acquisition or admin UI is implemented.

With dependencies cached, run from the repository server directory:
`cargo test --offline --manifest-path server-core-rust/Cargo.toml`

The read-side experiment lists requests for a profile in descending ID order with bounded cursor pages. The caller must derive the profile from an authenticated session; the query does not implement authorization. Pages are not a snapshot: status may change, and new rows appear on refresh from the first page. This is not an API or a notification stream.

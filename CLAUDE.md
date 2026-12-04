# CLAUDE.md

Instructions for AI assistants (Claude and others) working in this repository. Humans: see `README.md`.

## What this repository is

The Lartheca server: one Docker image running two processes.

- `server-go/` — Go business core. Owns accounts, permissions, libraries, integrations, the public REST API and **all** persistent data.
- `stream-rust/` — Rust media engine. Owns everything that touches media bytes (probe, Direct Play, HLS, FFmpeg). Makes **no** authorization decisions.
- They talk over gRPC on a Unix socket, defined in `contracts/protobuf/`.
- Clients reach the server only over iroh (ALPN `lartheca/1`). The engine's gateway serves `/stream/` and forwards everything else to server-go's API on the Unix socket `LARTHECA_API_SOCKET`, with the peer's NodeID in `X-Lartheca-Device`.

The design and its reasons are in [lartheca/docs](https://github.com/lartheca/docs): read `architecture.md` and the ADRs before any structural change. An ADR is the rule, not a suggestion.

## Before you finish any change

Run the checks for what you touched and make sure they pass:

```sh
make check          # both sides
make go-test        # server-go only
make rust-test      # stream-rust only (needs protoc)
```

Then add a line under `## [Unreleased]` in `CHANGELOG.md` if the change affects behavior, the API, the schema, configuration or the image.

## Where to be careful

| Area | Rule |
|---|---|
| `contracts/` | Source of truth. Change the contract **first**, then the code. Never break backward compatibility of `/api/v1` or `lartheca.engine.v1`: add fields, don't rename or remove them. Protobuf field numbers are never reused. |
| `migrations/` | **Never edit a migration that has been merged.** Add a new numbered file (`0002_…sql`) in **both** `migrations/sqlite/` and `migrations/postgres/`, with the same name (`TestMigrationFoldersMatch`). Each migration must apply on an empty database and on the previous version. |
| `server-go/internal/store` | One set of queries for SQLite and PostgreSQL (ADR-0013): write `?` placeholders and pass queries through `s.q`; pass booleans and times as parameters (`timeArg`, read back with `dbTime`), never `1`/`0`, `strftime` or `now()` in a query; compare nullable values with `IS NOT DISTINCT FROM ?`; look up usernames with `lower(username) = lower(?)` (case-insensitive on both; a plain `=` is case-sensitive on PostgreSQL). Store tests use `forEachDB` so they run on both; set `LARTHECA_TEST_POSTGRES_URL` to run the PostgreSQL half locally. |
| Permissions | Every query that lists or returns media must filter by the user's `library_grants`. Restricted (adult) libraries must be excluded at query level, never only hidden in the UI. Add a test for any new access path. |
| Secrets | API keys and tokens live only in the encrypted `secrets` table. Never log them, return them from the API, send them to clients or to `stream-rust`. |
| Device identity | `X-Lartheca-Device` is trusted only on the API socket, where the engine sets it from the authenticated iroh NodeID. Never read it anywhere else. Never add a route to `PublicHandler` (the local TCP port) other than the health check. |
| Network calls | No telemetry, ever. Any new outbound call must be to a provider the user configured with their own key, and must be listed in the docs (ADR-0010). |
| `stream-rust` | Validate the streaming token on every session. Only open paths under the media directory; reject `..` and symlinks escaping it. |
| `docker/s6-rc.d/` and `Dockerfile` | Service order (engine → api), readiness via fd 3 and the crash-loop `finish` scripts are deliberate (ADR-0003). Don't remove them. Keep pinned versions pinned. |
| `LICENSE` | AGPL-3.0. Don't add a dependency whose license is incompatible with it. |

## Ask the maintainer first

Stop and ask before you:

- change a decision recorded in an ADR, or introduce a new language, database, framework or service;
- add a dependency (say why, and give its license);
- delete files, rewrite git history or force-push;
- touch CI workflows in a way that skips or weakens checks;
- change anything about authentication, permissions or the secrets vault beyond what was asked.

## Conventions

- **Go**: `gofmt`, `go vet` clean. Standard library first. Errors are wrapped with context (`fmt.Errorf("…: %w", err)`). Logs via `log/slog`, structured, never containing secrets.
- **Rust**: `cargo fmt`, `cargo clippy -- -D warnings` clean. No `unwrap()` outside tests and startup. Every `unsafe` block has a `// SAFETY:` comment.
- **Tests**: next to the code (`*_test.go`, `#[cfg(test)]`). Cross-process tests in `tests/`.
- **Commits**: one logical change per commit, imperative subject line in English.
- **Branches and PRs**: never commit directly to `main`. One topic per branch, one PR per branch. Pull requests are squash-merged.
- **Language**: code, comments, commits and docs in English.

## Current state

V0 scaffolding. See `CHANGELOG.md` for what exists and the [roadmap](https://github.com/lartheca/docs/blob/main/roadmap.md) for what comes next. The Go gRPC client is generated into `server-go/internal/gen` and committed: after changing `engine.proto`, run `make proto` and commit the result. `server-go` uses it for the health check only so far.

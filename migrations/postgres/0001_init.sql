-- 0001_init: core schema shared by all five media universes (ADR-0001, ADR-0006).
-- PostgreSQL counterpart of migrations/sqlite/0001_init.sql (ADR-0013): same
-- tables, columns, constraints and indexes, in PostgreSQL types. Applied at
-- startup by server-go, inside one transaction.

-- ---------------------------------------------------------------- accounts --

CREATE TABLE users (
    id              TEXT PRIMARY KEY,                -- UUIDv7
    username        TEXT NOT NULL,                   -- unique ignoring case, see users_username_lower
    display_name    TEXT NOT NULL,
    password_hash   TEXT NOT NULL,                   -- Argon2id, PHC string
    is_admin        BOOLEAN NOT NULL DEFAULT false,
    -- Optional second factor for restricted libraries (adult): PIN hash.
    restricted_pin_hash TEXT,
    disabled_at     TIMESTAMPTZ,
    expires_at      TIMESTAMPTZ,                     -- guest accounts (invitations, V2+)
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- SQLite's COLLATE NOCASE, without the citext extension.
CREATE UNIQUE INDEX users_username_lower ON users (lower(username));

CREATE TABLE refresh_tokens (
    id              TEXT PRIMARY KEY,
    user_id         TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash      TEXT NOT NULL UNIQUE,
    device_name     TEXT,
    expires_at      TIMESTAMPTZ NOT NULL,
    revoked_at      TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX refresh_tokens_user ON refresh_tokens(user_id);

-- --------------------------------------------------------------- libraries --

CREATE TABLE libraries (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL,
    universe        TEXT NOT NULL CHECK (universe IN ('video', 'music', 'reading', 'audiobook', 'adult')),
    -- Restricted libraries are excluded at query level for users without an
    -- explicit grant, and never listed to them (vision: adult universe).
    is_restricted   BOOLEAN NOT NULL DEFAULT false,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- Adult libraries are always restricted.
    CHECK (universe <> 'adult' OR is_restricted)
);

CREATE TABLE library_paths (
    library_id      TEXT NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    path            TEXT NOT NULL,                   -- absolute, under /media
    PRIMARY KEY (library_id, path)
);

-- Per-user, per-library permissions. No row = no access.
CREATE TABLE library_grants (
    user_id         TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    library_id      TEXT NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    can_play        BOOLEAN NOT NULL DEFAULT true,
    can_download    BOOLEAN NOT NULL DEFAULT false,
    can_request     BOOLEAN NOT NULL DEFAULT false,
    can_manage      BOOLEAN NOT NULL DEFAULT false,
    PRIMARY KEY (user_id, library_id)
);

-- ------------------------------------------------------------------- media --

CREATE TABLE media_items (
    id              TEXT PRIMARY KEY,
    library_id      TEXT NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    parent_id       TEXT REFERENCES media_items(id) ON DELETE CASCADE,
    kind            TEXT NOT NULL CHECK (kind IN (
                        'movie', 'series', 'season', 'episode',       -- video
                        'artist', 'album', 'track',                   -- music
                        'book', 'comic', 'comic_issue',               -- reading
                        'audiobook', 'audiobook_chapter',             -- audiobook
                        'scene'                                        -- adult
                    )),
    title           TEXT NOT NULL,
    sort_title      TEXT NOT NULL,
    original_title  TEXT,
    year            INTEGER,
    index_number    INTEGER,                          -- episode, track, chapter, issue
    parent_index    INTEGER,                          -- season, disc, volume
    overview        TEXT,
    external_ids    JSONB NOT NULL DEFAULT '{}'::jsonb, -- {"tmdb":..,"tvdb":..,"musicbrainz":..}
    metadata        JSONB NOT NULL DEFAULT '{}'::jsonb,
    added_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX media_items_library ON media_items(library_id, kind, sort_title);
CREATE INDEX media_items_parent ON media_items(parent_id, parent_index, index_number);

CREATE TABLE media_files (
    id              TEXT PRIMARY KEY,
    media_item_id   TEXT NOT NULL REFERENCES media_items(id) ON DELETE CASCADE,
    path            TEXT NOT NULL UNIQUE,
    size_bytes      BIGINT NOT NULL,
    mtime           TIMESTAMPTZ NOT NULL,
    container       TEXT,
    duration_ms     BIGINT,
    page_count      INTEGER,                          -- reading
    probe           JSONB,                            -- engine Probe result
    missing_since   TIMESTAMPTZ                       -- reconciliation: file vanished
);
CREATE INDEX media_files_item ON media_files(media_item_id);

-- ---------------------------------------------------------------- progress --

-- One row per user and item. Position is milliseconds for timed media,
-- page number for reading.
CREATE TABLE progress (
    user_id         TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    media_item_id   TEXT NOT NULL REFERENCES media_items(id) ON DELETE CASCADE,
    position        BIGINT NOT NULL DEFAULT 0,
    completed       BOOLEAN NOT NULL DEFAULT false,
    play_count      INTEGER NOT NULL DEFAULT 0,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, media_item_id)
);

-- ------------------------------------------------------------ integrations --

-- Encrypted vault (AES-256-GCM). Keys never leave the server (ADR-0010).
CREATE TABLE secrets (
    provider        TEXT PRIMARY KEY,                 -- 'tmdb', 'radarr', 'sonarr', ...
    nonce           BYTEA NOT NULL,
    ciphertext      BYTEA NOT NULL,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE integrations (
    id              TEXT PRIMARY KEY,
    kind            TEXT NOT NULL CHECK (kind IN ('radarr', 'sonarr', 'prowlarr', 'lidarr', 'lazylibrarian', 'whisparr')),
    base_url        TEXT NOT NULL,
    secret_provider TEXT REFERENCES secrets(provider),
    enabled         BOOLEAN NOT NULL DEFAULT true
);

CREATE TABLE requests (
    id              TEXT PRIMARY KEY,
    user_id         TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    universe        TEXT NOT NULL CHECK (universe IN ('video', 'music', 'reading', 'audiobook', 'adult')),
    kind            TEXT NOT NULL,
    external_ids    JSONB NOT NULL,
    title           TEXT NOT NULL,
    status          TEXT NOT NULL DEFAULT 'pending'
                    CHECK (status IN ('pending', 'approved', 'rejected', 'downloading', 'available', 'failed')),
    integration_id  TEXT REFERENCES integrations(id) ON DELETE SET NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX requests_user ON requests(user_id, created_at);

-- -------------------------------------------------------------------- audit --

CREATE TABLE audit_log (
    id              BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    at              TIMESTAMPTZ NOT NULL DEFAULT now(),
    user_id         TEXT REFERENCES users(id) ON DELETE SET NULL,
    via             TEXT NOT NULL CHECK (via IN ('api', 'mcp', 'system')),
    action          TEXT NOT NULL,
    target          TEXT,
    details         JSONB
);

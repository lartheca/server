-- 0001_init: core schema shared by all five media universes (ADR-0001, ADR-0006).
-- SQLite, WAL mode. Applied at startup by server-go, inside one transaction.

PRAGMA foreign_keys = ON;

-- ---------------------------------------------------------------- accounts --

CREATE TABLE users (
    id              TEXT PRIMARY KEY,                -- UUIDv7
    username        TEXT NOT NULL UNIQUE COLLATE NOCASE,
    display_name    TEXT NOT NULL,
    password_hash   TEXT NOT NULL,                   -- Argon2id, PHC string
    is_admin        INTEGER NOT NULL DEFAULT 0 CHECK (is_admin IN (0, 1)),
    -- Optional second factor for restricted libraries (adult): PIN hash.
    restricted_pin_hash TEXT,
    disabled_at     TEXT,
    expires_at      TEXT,                            -- guest accounts (invitations, V2+)
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE refresh_tokens (
    id              TEXT PRIMARY KEY,
    user_id         TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash      TEXT NOT NULL UNIQUE,
    device_name     TEXT,
    expires_at      TEXT NOT NULL,
    revoked_at      TEXT,
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX refresh_tokens_user ON refresh_tokens(user_id);

-- --------------------------------------------------------------- libraries --

CREATE TABLE libraries (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL,
    universe        TEXT NOT NULL CHECK (universe IN ('video', 'music', 'reading', 'audiobook', 'adult')),
    -- Restricted libraries are excluded at query level for users without an
    -- explicit grant, and never listed to them (vision: adult universe).
    is_restricted   INTEGER NOT NULL DEFAULT 0 CHECK (is_restricted IN (0, 1)),
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    -- Adult libraries are always restricted.
    CHECK (universe <> 'adult' OR is_restricted = 1)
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
    can_play        INTEGER NOT NULL DEFAULT 1 CHECK (can_play IN (0, 1)),
    can_download    INTEGER NOT NULL DEFAULT 0 CHECK (can_download IN (0, 1)),
    can_request     INTEGER NOT NULL DEFAULT 0 CHECK (can_request IN (0, 1)),
    can_manage      INTEGER NOT NULL DEFAULT 0 CHECK (can_manage IN (0, 1)),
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
    external_ids    TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(external_ids)), -- {"tmdb":..,"tvdb":..,"musicbrainz":..}
    metadata        TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(metadata)),
    added_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX media_items_library ON media_items(library_id, kind, sort_title);
CREATE INDEX media_items_parent ON media_items(parent_id, parent_index, index_number);

CREATE TABLE media_files (
    id              TEXT PRIMARY KEY,
    media_item_id   TEXT NOT NULL REFERENCES media_items(id) ON DELETE CASCADE,
    path            TEXT NOT NULL UNIQUE,
    size_bytes      INTEGER NOT NULL,
    mtime           TEXT NOT NULL,
    container       TEXT,
    duration_ms     INTEGER,
    page_count      INTEGER,                          -- reading
    probe           TEXT CHECK (probe IS NULL OR json_valid(probe)),  -- engine Probe result
    missing_since   TEXT                              -- reconciliation: file vanished
);
CREATE INDEX media_files_item ON media_files(media_item_id);

-- ---------------------------------------------------------------- progress --

-- One row per user and item. Position is milliseconds for timed media,
-- page number for reading.
CREATE TABLE progress (
    user_id         TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    media_item_id   TEXT NOT NULL REFERENCES media_items(id) ON DELETE CASCADE,
    position        INTEGER NOT NULL DEFAULT 0,
    completed       INTEGER NOT NULL DEFAULT 0 CHECK (completed IN (0, 1)),
    play_count      INTEGER NOT NULL DEFAULT 0,
    updated_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    PRIMARY KEY (user_id, media_item_id)
);

-- ------------------------------------------------------------ integrations --

-- Encrypted vault (AES-256-GCM). Keys never leave the server (ADR-0010).
CREATE TABLE secrets (
    provider        TEXT PRIMARY KEY,                 -- 'tmdb', 'radarr', 'sonarr', ...
    nonce           BLOB NOT NULL,
    ciphertext      BLOB NOT NULL,
    updated_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE integrations (
    id              TEXT PRIMARY KEY,
    kind            TEXT NOT NULL CHECK (kind IN ('radarr', 'sonarr', 'prowlarr', 'lidarr', 'lazylibrarian', 'whisparr')),
    base_url        TEXT NOT NULL,
    secret_provider TEXT REFERENCES secrets(provider),
    enabled         INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1))
);

CREATE TABLE requests (
    id              TEXT PRIMARY KEY,
    user_id         TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    universe        TEXT NOT NULL CHECK (universe IN ('video', 'music', 'reading', 'audiobook', 'adult')),
    kind            TEXT NOT NULL,
    external_ids    TEXT NOT NULL CHECK (json_valid(external_ids)),
    title           TEXT NOT NULL,
    status          TEXT NOT NULL DEFAULT 'pending'
                    CHECK (status IN ('pending', 'approved', 'rejected', 'downloading', 'available', 'failed')),
    integration_id  TEXT REFERENCES integrations(id) ON DELETE SET NULL,
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX requests_user ON requests(user_id, created_at);

-- -------------------------------------------------------------------- audit --

CREATE TABLE audit_log (
    id              INTEGER PRIMARY KEY,
    at              TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    user_id         TEXT REFERENCES users(id) ON DELETE SET NULL,
    via             TEXT NOT NULL CHECK (via IN ('api', 'mcp', 'system')),
    action          TEXT NOT NULL,
    target          TEXT,
    details         TEXT CHECK (details IS NULL OR json_valid(details))
);

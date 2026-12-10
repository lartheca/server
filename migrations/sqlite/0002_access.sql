-- 0002_access: device-bound accounts, profiles and tickets (ADR-0014).
-- The original migration remains immutable.
ALTER TABLE users ADD COLUMN can_approve_devices INTEGER NOT NULL DEFAULT 0 CHECK (can_approve_devices IN (0, 1));

CREATE TABLE profiles (
    id TEXT NOT NULL PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL CHECK (length(name) > 0),
    avatar TEXT,
    is_main INTEGER NOT NULL DEFAULT 0 CHECK (is_main IN (0, 1)),
    max_age INTEGER CHECK (max_age >= 0),
    pin_hash TEXT,
    max_quality TEXT,
    position INTEGER NOT NULL DEFAULT 0 CHECK (position >= 0),
    UNIQUE (id, user_id)
);
CREATE UNIQUE INDEX profiles_one_main ON profiles(user_id) WHERE is_main = 1;
CREATE INDEX profiles_user ON profiles(user_id);

CREATE TABLE devices (
    id TEXT NOT NULL PRIMARY KEY,
    node_id TEXT NOT NULL UNIQUE CHECK (length(node_id) = 64 AND node_id NOT GLOB '*[^0-9a-f]*'),
    name TEXT NOT NULL,
    platform TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'revoked')),
    requested_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
    locked_user_id TEXT REFERENCES users(id) ON DELETE CASCADE,
    shared INTEGER NOT NULL DEFAULT 0 CHECK (shared IN (0, 1)),
    approved_by TEXT REFERENCES users(id) ON DELETE SET NULL,
    approved_at TEXT,
    last_seen_at TEXT,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    CHECK (status <> 'approved' OR approved_at IS NOT NULL)
);
CREATE INDEX devices_locked_user ON devices(locked_user_id);
CREATE INDEX devices_requested_user ON devices(requested_user_id);

CREATE TABLE device_sessions (
    id TEXT NOT NULL PRIMARY KEY,
    device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE CHECK (length(token_hash) > 0),
    expires_at TEXT NOT NULL,
    revoked_at TEXT,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (id, user_id)
);
CREATE INDEX device_sessions_device ON device_sessions(device_id);
CREATE INDEX device_sessions_user ON device_sessions(user_id);

CREATE TABLE profile_unlocks (
    id TEXT NOT NULL PRIMARY KEY,
    session_id TEXT NOT NULL,
    user_id TEXT NOT NULL,
    profile_id TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE CHECK (length(token_hash) > 0),
    expires_at TEXT NOT NULL,
    FOREIGN KEY (session_id, user_id) REFERENCES device_sessions(id, user_id) ON DELETE CASCADE,
    FOREIGN KEY (profile_id, user_id) REFERENCES profiles(id, user_id) ON DELETE CASCADE
);
CREATE INDEX profile_unlocks_session ON profile_unlocks(session_id);
CREATE INDEX profile_unlocks_profile ON profile_unlocks(profile_id);

CREATE TABLE tickets (
    id TEXT NOT NULL PRIMARY KEY,
    token_hash TEXT NOT NULL UNIQUE CHECK (length(token_hash) > 0),
    purpose TEXT NOT NULL CHECK (purpose IN ('bootstrap', 'device', 'invite')),
    created_by TEXT REFERENCES users(id) ON DELETE CASCADE,
    target_user_id TEXT REFERENCES users(id) ON DELETE CASCADE,
    use_count INTEGER NOT NULL DEFAULT 0 CHECK (use_count >= 0),
    max_uses INTEGER NOT NULL DEFAULT 1 CHECK (max_uses > 0),
    expires_at TEXT NOT NULL,
    used_at TEXT,
    revoked_at TEXT,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    CHECK (use_count <= max_uses),
    CHECK (purpose = 'device' OR target_user_id IS NULL),
    CHECK (purpose <> 'bootstrap' OR (created_by IS NULL AND max_uses = 1))
);
CREATE INDEX tickets_creator ON tickets(created_by);
CREATE INDEX tickets_target ON tickets(target_user_id);

CREATE TABLE profile_progress (
    profile_id TEXT NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    media_item_id TEXT NOT NULL REFERENCES media_items(id) ON DELETE CASCADE,
    position INTEGER NOT NULL DEFAULT 0 CHECK (position >= 0),
    completed INTEGER NOT NULL DEFAULT 0 CHECK (completed IN (0, 1)),
    play_count INTEGER NOT NULL DEFAULT 0 CHECK (play_count >= 0),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    PRIMARY KEY (profile_id, media_item_id)
);

-- Preserve any unexpected pre-alpha data rather than silently dropping it.
-- The old progress and refresh token tables are not used by the new model.
-- Remove them in a follow-up migration once their emptiness is verified.

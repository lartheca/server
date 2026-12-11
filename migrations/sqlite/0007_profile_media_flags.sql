-- Personal catalogue flags are isolated by unlocked profile.
CREATE TABLE profile_media_flags (
    profile_id TEXT NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    media_item_id TEXT NOT NULL REFERENCES media_items(id) ON DELETE CASCADE,
    favorite INTEGER NOT NULL DEFAULT 0 CHECK (favorite IN (0, 1)),
    watchlist INTEGER NOT NULL DEFAULT 0 CHECK (watchlist IN (0, 1)),
    updated_at TEXT NOT NULL,
    PRIMARY KEY (profile_id, media_item_id)
);

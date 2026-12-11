-- Personal catalogue flags are isolated by unlocked profile.
CREATE TABLE profile_media_flags (
    profile_id TEXT NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    media_item_id TEXT NOT NULL REFERENCES media_items(id) ON DELETE CASCADE,
    favorite BOOLEAN NOT NULL DEFAULT false,
    watchlist BOOLEAN NOT NULL DEFAULT false,
    updated_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (profile_id, media_item_id)
);

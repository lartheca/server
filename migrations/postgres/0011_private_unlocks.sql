CREATE TABLE private_unlocks (
    token_hash TEXT PRIMARY KEY,
    profile_unlock_id TEXT NOT NULL REFERENCES profile_unlocks(id) ON DELETE CASCADE,
    profile_id TEXT NOT NULL REFERENCES private_profile_grants(profile_id) ON DELETE CASCADE,
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX private_unlocks_profile_unlock ON private_unlocks(profile_unlock_id);

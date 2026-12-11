CREATE TABLE private_account_grants (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE
);
CREATE TABLE private_profile_grants (
    profile_id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES private_account_grants(user_id) ON DELETE CASCADE,
    FOREIGN KEY (profile_id, user_id) REFERENCES profiles(id, user_id) ON DELETE CASCADE
);

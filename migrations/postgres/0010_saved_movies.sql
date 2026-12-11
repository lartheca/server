CREATE TABLE profile_saved_movies (
    profile_id TEXT NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    tmdb_id BIGINT NOT NULL CHECK (tmdb_id > 0),
    title TEXT NOT NULL,
    release_date TEXT NOT NULL,
    poster_path TEXT NOT NULL,
    favorite BOOLEAN NOT NULL DEFAULT FALSE,
    watchlist BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (profile_id, tmdb_id)
);

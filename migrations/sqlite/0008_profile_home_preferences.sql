ALTER TABLE profiles ADD COLUMN home_preferences TEXT NOT NULL DEFAULT '{"sections":["resume","watchlist","favorites","recent"],"hidden":[],"autoplay_hero":false}';

-- Library activation and media classification. Existing catalogues remain disabled
-- until the administrator explicitly enables them.
ALTER TABLE libraries ADD COLUMN enabled INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1));
ALTER TABLE libraries ADD COLUMN media_type TEXT NOT NULL DEFAULT 'legacy' CHECK (media_type IN ('legacy', 'movies', 'series', 'music', 'books', 'comics', 'manga', 'audiobooks'));

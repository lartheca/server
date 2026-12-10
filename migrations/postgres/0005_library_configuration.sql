-- Library activation and media classification. Existing catalogues remain disabled
-- until the administrator explicitly enables them.
ALTER TABLE libraries ADD COLUMN enabled BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE libraries ADD COLUMN media_type TEXT NOT NULL DEFAULT 'legacy' CHECK (media_type IN ('legacy', 'movies', 'series', 'music', 'books', 'comics', 'manga', 'audiobooks'));

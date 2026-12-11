ALTER TABLE profiles ADD COLUMN language TEXT NOT NULL DEFAULT '' CHECK (language IN ('', 'en', 'fr', 'de', 'es', 'it', 'pt', 'nl', 'ja'));

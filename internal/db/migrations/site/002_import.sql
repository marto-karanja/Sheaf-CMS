-- Import bookkeeping: which source object became which local row, and the
-- hash of the source when it was last imported, so a re-run only rewrites
-- what changed on the old site.
CREATE TABLE import_map (
  source     TEXT NOT NULL,              -- e.g. 'wp:futboltrivia.site'
  kind       TEXT NOT NULL,              -- 'entry', 'term', 'media'
  source_id  TEXT NOT NULL,              -- the WordPress ID
  target_id  INTEGER NOT NULL,
  hash       TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (source, kind, source_id)
);

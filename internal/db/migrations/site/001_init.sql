-- site.db: one per site.

CREATE TABLE entries (
  id             INTEGER PRIMARY KEY,
  type           TEXT NOT NULL CHECK (type IN ('post', 'page', 'landing')),
  slug           TEXT NOT NULL UNIQUE,
  status         TEXT NOT NULL DEFAULT 'draft'
                 CHECK (status IN ('draft', 'in_review', 'scheduled', 'published', 'trashed')),
  title          TEXT NOT NULL DEFAULT '',
  excerpt        TEXT NOT NULL DEFAULT '',
  doc_json       TEXT NOT NULL,             -- block tree: the source of truth
  html_cache     TEXT NOT NULL DEFAULT '',  -- rendered blocks, refreshed on every write
  toc_json       TEXT NOT NULL DEFAULT '[]',
  word_count     INTEGER NOT NULL DEFAULT 0,
  version        INTEGER NOT NULL DEFAULT 1, -- optimistic concurrency
  author         TEXT NOT NULL DEFAULT '',
  featured_image TEXT NOT NULL DEFAULT '',
  published_at   TEXT,
  created_at     TEXT NOT NULL,
  updated_at     TEXT NOT NULL
);
CREATE INDEX entries_listing ON entries(status, type, published_at DESC);

CREATE TABLE entry_fields (
  entry_id   INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
  key        TEXT NOT NULL,
  value_json TEXT NOT NULL,
  PRIMARY KEY (entry_id, key)
);

CREATE TABLE seo (
  entry_id              INTEGER PRIMARY KEY REFERENCES entries(id) ON DELETE CASCADE,
  title                 TEXT NOT NULL DEFAULT '',
  description           TEXT NOT NULL DEFAULT '',
  canonical             TEXT NOT NULL DEFAULT '',
  robots                TEXT NOT NULL DEFAULT '',
  og_image              TEXT NOT NULL DEFAULT '',
  schema_overrides_json TEXT NOT NULL DEFAULT '{}'
);

CREATE TABLE terms (
  id          INTEGER PRIMARY KEY,
  taxonomy    TEXT NOT NULL,
  slug        TEXT NOT NULL,
  name        TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  parent_id   INTEGER REFERENCES terms(id) ON DELETE SET NULL,
  UNIQUE (taxonomy, slug)
);

CREATE TABLE entry_terms (
  entry_id INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
  term_id  INTEGER NOT NULL REFERENCES terms(id) ON DELETE CASCADE,
  position INTEGER NOT NULL DEFAULT 0, -- position 0 = primary category
  PRIMARY KEY (entry_id, term_id)
);
CREATE INDEX entry_terms_term ON entry_terms(term_id);

CREATE TABLE media (
  id            INTEGER PRIMARY KEY,
  path          TEXT NOT NULL UNIQUE,
  mime          TEXT NOT NULL,
  width         INTEGER NOT NULL DEFAULT 0,
  height        INTEGER NOT NULL DEFAULT 0,
  alt           TEXT NOT NULL DEFAULT '',
  caption       TEXT NOT NULL DEFAULT '',
  variants_json TEXT NOT NULL DEFAULT '[]',
  sha256        TEXT NOT NULL,
  created_at    TEXT NOT NULL
);
CREATE INDEX media_sha ON media(sha256);

CREATE TABLE menus (
  location   TEXT PRIMARY KEY,
  items_json TEXT NOT NULL DEFAULT '[]'
);

CREATE TABLE redirects (
  from_path  TEXT PRIMARY KEY,
  to_path    TEXT NOT NULL,
  code       INTEGER NOT NULL DEFAULT 301 CHECK (code IN (301, 302, 307, 308, 410)),
  hits       INTEGER NOT NULL DEFAULT 0,
  source     TEXT NOT NULL DEFAULT 'manual', -- import, manual, slug-change
  created_at TEXT NOT NULL
);

CREATE TABLE revisions (
  id         INTEGER PRIMARY KEY,
  entry_id   INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
  version    INTEGER NOT NULL,
  title      TEXT NOT NULL DEFAULT '',
  doc_json   TEXT NOT NULL,
  actor      TEXT NOT NULL,
  reason     TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  UNIQUE (entry_id, version)
);

CREATE TABLE audit_log (
  id          INTEGER PRIMARY KEY,
  at          TEXT NOT NULL,
  actor       TEXT NOT NULL,
  action      TEXT NOT NULL,
  target      TEXT NOT NULL DEFAULT '',
  detail_json TEXT NOT NULL DEFAULT '{}',
  request_id  TEXT NOT NULL DEFAULT ''
);
CREATE INDEX audit_at ON audit_log(at);

CREATE TABLE settings (
  key        TEXT PRIMARY KEY,
  value_json TEXT NOT NULL
);

-- Counters. 'rev' increments on every content change; servers use it to
-- invalidate cached pages, even when another process made the change.
CREATE TABLE meta (
  key   TEXT PRIMARY KEY,
  value INTEGER NOT NULL
);
INSERT INTO meta (key, value) VALUES ('rev', 1);

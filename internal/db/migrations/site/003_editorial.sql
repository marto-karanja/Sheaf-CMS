-- Milestone 3: comments, editorial review, suggestions and internal notes.

ALTER TABLE entries ADD COLUMN comments_open INTEGER NOT NULL DEFAULT 1;
-- The control.db user who created the entry (0 = imported or CLI). The
-- public byline stays in entries.author.
ALTER TABLE entries ADD COLUMN created_by INTEGER NOT NULL DEFAULT 0;

CREATE TABLE comments (
  id            INTEGER PRIMARY KEY,
  entry_id      INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
  parent_id     INTEGER REFERENCES comments(id) ON DELETE CASCADE,
  user_id       INTEGER,              -- control.db user, for logged-in members
  author_name   TEXT NOT NULL,
  email         TEXT NOT NULL DEFAULT '',
  url           TEXT NOT NULL DEFAULT '',
  body          TEXT NOT NULL,
  status        TEXT NOT NULL DEFAULT 'pending'
                CHECK (status IN ('pending', 'approved', 'spam', 'trash')),
  ip_hash       TEXT NOT NULL DEFAULT '',
  user_agent    TEXT NOT NULL DEFAULT '',
  notify        INTEGER NOT NULL DEFAULT 0,
  source_id     TEXT NOT NULL DEFAULT '', -- WordPress comment id on import
  created_at    TEXT NOT NULL
);
CREATE INDEX comments_entry ON comments(entry_id, status, created_at);
CREATE INDEX comments_status ON comments(status, created_at);
CREATE INDEX comments_email ON comments(email);

-- Changes waiting for review: from people in suggestion mode or reviewers,
-- and (milestone 4) from agents without the publish scope.
CREATE TABLE suggestions (
  id           INTEGER PRIMARY KEY,
  entry_id     INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
  base_version INTEGER NOT NULL,
  ops_json     TEXT NOT NULL,
  actor        TEXT NOT NULL,
  reason       TEXT NOT NULL DEFAULT '',
  status       TEXT NOT NULL DEFAULT 'pending'
               CHECK (status IN ('pending', 'accepted', 'rejected', 'partial')),
  decided_by   TEXT NOT NULL DEFAULT '',
  decided_at   TEXT,
  created_at   TEXT NOT NULL
);
CREATE INDEX suggestions_entry ON suggestions(entry_id, status);

-- Internal notes on an entry, a block or a text range; admin only.
CREATE TABLE editor_notes (
  id         INTEGER PRIMARY KEY,
  entry_id   INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
  block_id   TEXT NOT NULL DEFAULT '',
  range_json TEXT NOT NULL DEFAULT '',
  author     TEXT NOT NULL,
  body       TEXT NOT NULL,
  resolved   INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL
);
CREATE INDEX editor_notes_entry ON editor_notes(entry_id, resolved);

CREATE TABLE entry_assignments (
  entry_id    INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
  user_id     INTEGER NOT NULL,
  assigned_by TEXT NOT NULL,
  created_at  TEXT NOT NULL,
  PRIMARY KEY (entry_id, user_id)
);
CREATE INDEX entry_assignments_user ON entry_assignments(user_id);

-- 404 hits, counted per path, for the dashboard and redirect suggestions.
CREATE TABLE not_found (
  path      TEXT PRIMARY KEY,
  hits      INTEGER NOT NULL DEFAULT 0,
  last_seen TEXT NOT NULL
);

-- Milestone 3: people, per-site roles, sessions, invitations, notifications.

CREATE TABLE users (
  id            INTEGER PRIMARY KEY,
  email         TEXT NOT NULL UNIQUE COLLATE NOCASE,
  name          TEXT NOT NULL,
  password_hash TEXT NOT NULL DEFAULT '',
  totp_secret   TEXT NOT NULL DEFAULT '',
  totp_enabled  INTEGER NOT NULL DEFAULT 0,
  is_owner      INTEGER NOT NULL DEFAULT 0,
  status        TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'suspended')),
  digest        TEXT NOT NULL DEFAULT 'instant' CHECK (digest IN ('instant', 'daily', 'off')),
  created_at    TEXT NOT NULL,
  last_login_at TEXT
);

CREATE TABLE site_members (
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  site       TEXT NOT NULL REFERENCES sites(name) ON DELETE CASCADE,
  role       TEXT NOT NULL CHECK (role IN ('admin', 'editor', 'author', 'contributor', 'reviewer', 'moderator')),
  status     TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'suspended')),
  created_at TEXT NOT NULL,
  PRIMARY KEY (user_id, site)
);
CREATE INDEX site_members_site ON site_members(site);

CREATE TABLE sessions (
  id_hash    TEXT PRIMARY KEY,         -- SHA-256 of the cookie value
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  csrf       TEXT NOT NULL,
  mfa_ok     INTEGER NOT NULL DEFAULT 0,
  ip         TEXT NOT NULL DEFAULT '',
  user_agent TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  seen_at    TEXT NOT NULL,
  expires_at TEXT NOT NULL
);
CREATE INDEX sessions_user ON sessions(user_id);

CREATE TABLE invitations (
  token_hash  TEXT PRIMARY KEY,
  email       TEXT NOT NULL COLLATE NOCASE,
  site        TEXT NOT NULL REFERENCES sites(name) ON DELETE CASCADE,
  role        TEXT NOT NULL,
  invited_by  INTEGER NOT NULL,
  created_at  TEXT NOT NULL,
  expires_at  TEXT NOT NULL,
  accepted_at TEXT
);

CREATE TABLE notifications (
  id         INTEGER PRIMARY KEY,
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  site       TEXT NOT NULL DEFAULT '',
  kind       TEXT NOT NULL,
  title      TEXT NOT NULL,
  link       TEXT NOT NULL DEFAULT '',
  read_at    TEXT,
  created_at TEXT NOT NULL
);
CREATE INDEX notifications_user ON notifications(user_id, read_at);

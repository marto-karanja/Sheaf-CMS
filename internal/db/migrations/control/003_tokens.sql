-- Milestone 4: scoped API tokens for agents, and server keys.

CREATE TABLE api_tokens (
  id           INTEGER PRIMARY KEY,
  name         TEXT NOT NULL UNIQUE,      -- audit actor is agent:<name>
  token_hash   TEXT NOT NULL UNIQUE,      -- SHA-256 of the token
  prefix       TEXT NOT NULL,             -- first characters, to recognise it
  sites_json   TEXT NOT NULL DEFAULT '[]',
  scopes_json  TEXT NOT NULL DEFAULT '[]',
  rate_limit   INTEGER NOT NULL DEFAULT 60, -- writes per minute
  expires_at   TEXT,
  created_by   INTEGER NOT NULL DEFAULT 0,
  created_at   TEXT NOT NULL,
  last_used_at TEXT,
  revoked_at   TEXT
);

-- Random keys the server generates once (preview link signing).
CREATE TABLE server_keys (
  name  TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

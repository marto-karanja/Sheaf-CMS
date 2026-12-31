-- control.db: the registry shared by all sites on this server.

CREATE TABLE sites (
  name       TEXT PRIMARY KEY,
  theme      TEXT NOT NULL DEFAULT 'article',
  created_at TEXT NOT NULL
);

CREATE TABLE domains (
  host       TEXT PRIMARY KEY,
  site       TEXT NOT NULL REFERENCES sites(name) ON DELETE CASCADE,
  is_primary INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX domains_site ON domains(site);

-- Background jobs, consumed by the Go scheduler and the optional Python worker.
CREATE TABLE jobs (
  id           INTEGER PRIMARY KEY,
  site         TEXT NOT NULL,
  kind         TEXT NOT NULL,
  payload_json TEXT NOT NULL DEFAULT '{}',
  status       TEXT NOT NULL DEFAULT 'queued'
               CHECK (status IN ('queued', 'running', 'done', 'failed')),
  result_json  TEXT,
  attempts     INTEGER NOT NULL DEFAULT 0,
  error        TEXT,
  run_after    TEXT NOT NULL,
  lease_until  TEXT,
  created_at   TEXT NOT NULL,
  updated_at   TEXT NOT NULL
);
CREATE INDEX jobs_ready ON jobs(status, run_after);

-- Milestone 4: entry fields per revision (so rollback restores SEO, slug,
-- status and terms too) and indexes for per-actor history.

ALTER TABLE revisions ADD COLUMN meta_json TEXT NOT NULL DEFAULT '';
CREATE INDEX revisions_actor ON revisions(actor, created_at);
CREATE INDEX audit_actor ON audit_log(actor, at);
CREATE INDEX audit_request ON audit_log(request_id) WHERE request_id != '';

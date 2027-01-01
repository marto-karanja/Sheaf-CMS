-- A category or tag can ask search engines to leave its archive out (WordPress
-- sites often noindex thin archives). Blank means the default.
ALTER TABLE terms ADD COLUMN robots TEXT NOT NULL DEFAULT '';

-- Outgoing shop email. Messages are written here when an order changes and
-- sent by a worker, so a slow or broken mail server never delays an order and
-- a failed message can be retried.

CREATE TABLE shop_emails (
  id           INTEGER PRIMARY KEY,
  order_id     INTEGER NOT NULL REFERENCES shop_orders(id) ON DELETE CASCADE,
  kind         TEXT NOT NULL,                 -- received, paid, shipped, cancelled, refunded, owner_paid
  to_email     TEXT NOT NULL,
  subject      TEXT NOT NULL,
  body_text    TEXT NOT NULL,
  body_html    TEXT NOT NULL DEFAULT '',
  state        TEXT NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','sent','failed','expired')),
  attempts     INTEGER NOT NULL DEFAULT 0,
  last_error   TEXT NOT NULL DEFAULT '',
  next_attempt TEXT NOT NULL,
  created_at   TEXT NOT NULL,
  sent_at      TEXT NOT NULL DEFAULT '',
  UNIQUE (order_id, kind)
);
CREATE INDEX shop_emails_queue ON shop_emails(state, next_attempt);

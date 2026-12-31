-- Shop: orders, payments and the payment providers a site offers.
-- Amounts are integers in the currency's smallest unit (cents, shillings*100).

CREATE TABLE shop_providers (
  id         TEXT PRIMARY KEY,            -- chosen by the owner, e.g. 'bank-transfer'
  kind       TEXT NOT NULL,               -- 'manual', 'test', a gateway
  label      TEXT NOT NULL,               -- shown at checkout
  enabled    INTEGER NOT NULL DEFAULT 1,
  position   INTEGER NOT NULL DEFAULT 0,
  config     TEXT NOT NULL DEFAULT '',    -- JSON; sealed when the kind has secrets
  created_at TEXT NOT NULL
);

CREATE TABLE shop_orders (
  id               INTEGER PRIMARY KEY,
  number           INTEGER NOT NULL UNIQUE,   -- shown to the customer
  token            TEXT NOT NULL UNIQUE,      -- unguessable, for status links
  status           TEXT NOT NULL,
  currency         TEXT NOT NULL,
  subtotal         INTEGER NOT NULL,
  shipping         INTEGER NOT NULL,
  tax              INTEGER NOT NULL,
  total            INTEGER NOT NULL,
  email            TEXT NOT NULL,
  name             TEXT NOT NULL DEFAULT '',
  phone            TEXT NOT NULL DEFAULT '',
  shipping_address TEXT NOT NULL DEFAULT '{}',
  note             TEXT NOT NULL DEFAULT '',
  tracking         TEXT NOT NULL DEFAULT '',
  flag             TEXT NOT NULL DEFAULT '',  -- something an admin must look at
  created_at       TEXT NOT NULL,
  updated_at       TEXT NOT NULL,
  paid_at          TEXT NOT NULL DEFAULT ''
);
CREATE INDEX shop_orders_status ON shop_orders (status, created_at);
CREATE INDEX shop_orders_email ON shop_orders (email);

CREATE TABLE shop_order_items (
  id            INTEGER PRIMARY KEY,
  order_id      INTEGER NOT NULL REFERENCES shop_orders(id) ON DELETE CASCADE,
  position      INTEGER NOT NULL,
  sku           TEXT NOT NULL DEFAULT '',
  name          TEXT NOT NULL,
  entry_id      INTEGER NOT NULL DEFAULT 0,
  variant       TEXT NOT NULL DEFAULT '',
  qty           INTEGER NOT NULL,
  unit_price    INTEGER NOT NULL,
  total         INTEGER NOT NULL,
  supplier_url  TEXT NOT NULL DEFAULT '',
  supplier_cost INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX shop_order_items_order ON shop_order_items (order_id);

CREATE TABLE shop_payments (
  id           INTEGER PRIMARY KEY,
  order_id     INTEGER NOT NULL REFERENCES shop_orders(id) ON DELETE CASCADE,
  provider     TEXT NOT NULL,
  provider_ref TEXT NOT NULL DEFAULT '',
  amount       INTEGER NOT NULL,
  currency     TEXT NOT NULL,
  state        TEXT NOT NULL,
  instructions TEXT NOT NULL DEFAULT '',
  redirect_url TEXT NOT NULL DEFAULT '',
  created_at   TEXT NOT NULL,
  updated_at   TEXT NOT NULL
);
CREATE INDEX shop_payments_order ON shop_payments (order_id);
CREATE UNIQUE INDEX shop_payments_ref ON shop_payments (provider, provider_ref) WHERE provider_ref <> '';

-- One row per provider notification, so a repeated delivery changes nothing.
CREATE TABLE shop_events (
  provider    TEXT NOT NULL,
  event_id    TEXT NOT NULL,
  received_at TEXT NOT NULL,
  payment_id  INTEGER NOT NULL DEFAULT 0,
  outcome     TEXT NOT NULL,
  PRIMARY KEY (provider, event_id)
);

CREATE TABLE shop_order_log (
  id          INTEGER PRIMARY KEY,
  order_id    INTEGER NOT NULL REFERENCES shop_orders(id) ON DELETE CASCADE,
  at          TEXT NOT NULL,
  actor       TEXT NOT NULL,
  from_status TEXT NOT NULL,
  to_status   TEXT NOT NULL,
  note        TEXT NOT NULL DEFAULT ''
);
CREATE INDEX shop_order_log_order ON shop_order_log (order_id);

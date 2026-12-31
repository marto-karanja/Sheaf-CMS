-- Catalogue: a product is a page entry with a row here. The entry holds the
-- title, description, pictures and SEO; this holds what is sold.

CREATE TABLE shop_products (
  entry_id      INTEGER PRIMARY KEY REFERENCES entries(id) ON DELETE CASCADE,
  sku           TEXT NOT NULL DEFAULT '',
  price         INTEGER NOT NULL,                -- minor units of the shop currency
  compare_price INTEGER NOT NULL DEFAULT 0,      -- the struck-through "was" price
  available     INTEGER NOT NULL DEFAULT 1,
  track_stock   INTEGER NOT NULL DEFAULT 0,
  stock         INTEGER NOT NULL DEFAULT 0,
  supplier_url  TEXT NOT NULL DEFAULT '',
  supplier_cost INTEGER NOT NULL DEFAULT 0,
  gallery_json  TEXT NOT NULL DEFAULT '[]',
  updated_at    TEXT NOT NULL
);

-- Options of one product (size, colour...). A product with variants is bought
-- by variant; a variant price of 0 means "the product's price".
CREATE TABLE shop_variants (
  id            INTEGER PRIMARY KEY,
  entry_id      INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
  position      INTEGER NOT NULL DEFAULT 0,
  name          TEXT NOT NULL,
  sku           TEXT NOT NULL DEFAULT '',
  price         INTEGER NOT NULL DEFAULT 0,
  available     INTEGER NOT NULL DEFAULT 1,
  track_stock   INTEGER NOT NULL DEFAULT 0,
  stock         INTEGER NOT NULL DEFAULT 0,
  supplier_url  TEXT NOT NULL DEFAULT '',
  supplier_cost INTEGER NOT NULL DEFAULT 0,
  UNIQUE (entry_id, name)
);

CREATE TABLE shop_config (
  key        TEXT PRIMARY KEY,
  value_json TEXT NOT NULL
);

ALTER TABLE shop_order_items ADD COLUMN variant_id INTEGER NOT NULL DEFAULT 0;

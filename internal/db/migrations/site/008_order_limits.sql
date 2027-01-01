-- Who placed an order (a hash of the visitor's address, never the address),
-- so the shop can limit how many unpaid orders one visitor holds stock with.
ALTER TABLE shop_orders ADD COLUMN client TEXT NOT NULL DEFAULT '';
CREATE INDEX shop_orders_client ON shop_orders (client, created_at);

-- Agry POS — Cloudflare D1 Initial Schema (Equivalent to Go SQLite Schema v3)
-- Exact integer arithmetic: prices/totals in integer centavos, quantities/stock in milli-units (1000 = 1.000 kg / 1 pc).

CREATE TABLE IF NOT EXISTS products (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  sku TEXT NOT NULL UNIQUE,
  name TEXT NOT NULL,
  category TEXT NOT NULL,
  unit TEXT NOT NULL,
  price_cents INTEGER NOT NULL CHECK (price_cents >= 0),
  weighted INTEGER NOT NULL DEFAULT 0,
  stock_milli INTEGER NOT NULL DEFAULT 0,
  low_stock_milli INTEGER NOT NULL DEFAULT 5000,
  active INTEGER NOT NULL DEFAULT 1,
  updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_products_category ON products(category);
CREATE INDEX IF NOT EXISTS idx_products_active_cat_name ON products(active, category, name);

CREATE TABLE IF NOT EXISTS daily_counters (
  business_date TEXT PRIMARY KEY,
  last_seq INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS orders (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  queue_number TEXT NOT NULL,
  business_date TEXT NOT NULL,
  client_request_id TEXT UNIQUE,
  source TEXT NOT NULL DEFAULT 'ONSITE',
  customer_name TEXT NOT NULL DEFAULT '',
  customer_phone TEXT NOT NULL DEFAULT '',
  pickup_slot TEXT NOT NULL DEFAULT 'ASAP',
  claim_code TEXT NOT NULL DEFAULT '',
  tracker_token TEXT NOT NULL DEFAULT '',
  lane TEXT NOT NULL,
  vehicle_tag TEXT NOT NULL DEFAULT '',
  notes TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  payment_status TEXT NOT NULL,
  payment_method TEXT NOT NULL DEFAULT '',
  payment_ref TEXT NOT NULL DEFAULT '',
  subtotal_cents INTEGER NOT NULL DEFAULT 0,
  discount_type TEXT NOT NULL DEFAULT 'NONE',
  discount_value INTEGER NOT NULL DEFAULT 0,
  discount_cents INTEGER NOT NULL DEFAULT 0,
  tax_rate_bps INTEGER NOT NULL DEFAULT 0,
  tax_cents INTEGER NOT NULL DEFAULT 0,
  total_cents INTEGER NOT NULL DEFAULT 0,
  amount_tendered_cents INTEGER NOT NULL DEFAULT 0,
  change_cents INTEGER NOT NULL DEFAULT 0,
  void_reason TEXT NOT NULL DEFAULT '',
  version INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  packing_at TEXT NOT NULL DEFAULT '',
  ready_at TEXT NOT NULL DEFAULT '',
  completed_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_orders_date_status ON orders(business_date, status);
CREATE INDEX IF NOT EXISTS idx_orders_status ON orders(status);
CREATE INDEX IF NOT EXISTS idx_orders_source_status ON orders(source, status);
CREATE INDEX IF NOT EXISTS idx_orders_claim_code ON orders(claim_code);

CREATE TABLE IF NOT EXISTS order_items (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  order_id INTEGER NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
  product_id INTEGER NOT NULL REFERENCES products(id),
  sku TEXT NOT NULL,
  product_name TEXT NOT NULL,
  unit TEXT NOT NULL,
  weighted INTEGER NOT NULL DEFAULT 0,
  unit_price_cents INTEGER NOT NULL,
  qty_milli INTEGER NOT NULL CHECK (qty_milli > 0),
  line_total_cents INTEGER NOT NULL,
  notes TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_order_items_order_id ON order_items(order_id);
CREATE INDEX IF NOT EXISTS idx_order_items_product_id ON order_items(product_id);

CREATE TABLE IF NOT EXISTS audit_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  order_id INTEGER NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
  action TEXT NOT NULL,
  actor TEXT NOT NULL DEFAULT 'station',
  detail TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_audit_events_order_id ON audit_events(order_id);

CREATE TABLE IF NOT EXISTS settings (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS stock_batches (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  client_request_id TEXT UNIQUE,
  batch_ref TEXT NOT NULL,
  supplier TEXT NOT NULL DEFAULT '',
  notes TEXT NOT NULL DEFAULT '',
  actor TEXT NOT NULL DEFAULT 'admin',
  item_count INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS stock_movements (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  batch_id INTEGER NOT NULL REFERENCES stock_batches(id) ON DELETE CASCADE,
  product_id INTEGER NOT NULL REFERENCES products(id),
  sku TEXT NOT NULL,
  product_name TEXT NOT NULL,
  unit TEXT NOT NULL,
  mode TEXT NOT NULL,
  delta_milli INTEGER NOT NULL,
  before_milli INTEGER NOT NULL,
  after_milli INTEGER NOT NULL,
  created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_stock_movements_product ON stock_movements(product_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_stock_movements_batch ON stock_movements(batch_id);

-- Starter agricultural catalog (idempotent seed via INSERT OR IGNORE)
INSERT OR IGNORE INTO products (sku, name, category, unit, price_cents, weighted, stock_milli, low_stock_milli, active, updated_at) VALUES
  ('VEG-TOM', 'Fresh Roma Tomatoes', 'Vegetables', 'kg', 9500, 1, 80000, 10000, 1, '2026-01-01T00:00:00Z'),
  ('VEG-ONI', 'Red Shallot Onions', 'Vegetables', 'kg', 14000, 1, 60000, 10000, 1, '2026-01-01T00:00:00Z'),
  ('VEG-GAR', 'Native White Garlic', 'Vegetables', 'kg', 18000, 1, 40000, 8000, 1, '2026-01-01T00:00:00Z'),
  ('VEG-CAB', 'Highland Cabbage', 'Vegetables', 'kg', 8500, 1, 50000, 8000, 1, '2026-01-01T00:00:00Z'),
  ('VEG-SQU', 'Sweet Squash (Kalabasa)', 'Vegetables', 'kg', 6500, 1, 70000, 10000, 1, '2026-01-01T00:00:00Z'),
  ('VEG-CRN', 'Sweet Yellow Corn (3 pcs)', 'Vegetables', 'bundle', 7500, 0, 50000, 10000, 1, '2026-01-01T00:00:00Z'),
  ('FRT-MNG', 'Ripe Carabao Mangoes', 'Fruits', 'kg', 16500, 1, 45000, 8000, 1, '2026-01-01T00:00:00Z'),
  ('FRT-BAN', 'Lakatan Bananas', 'Fruits', 'kg', 9000, 1, 65000, 10000, 1, '2026-01-01T00:00:00Z'),
  ('FRT-CAL', 'Fresh Calamansi', 'Fruits', 'kg', 11000, 1, 35000, 5000, 1, '2026-01-01T00:00:00Z'),
  ('FRT-PAP', 'Solo Sweet Papaya', 'Fruits', 'kg', 7000, 1, 40000, 8000, 1, '2026-01-01T00:00:00Z'),
  ('GRN-RCE', 'Dinorado White Rice', 'Rice & Grains', 'kg', 6200, 1, 250000, 30000, 1, '2026-01-01T00:00:00Z'),
  ('GRN-S25', 'Dinorado Rice (25kg Sack)', 'Rice & Grains', 'sack', 148000, 0, 30000, 5000, 1, '2026-01-01T00:00:00Z'),
  ('PLR-EGG', 'Farm Fresh Eggs (30s Tray)', 'Poultry & Eggs', 'tray', 23500, 0, 40000, 8000, 1, '2026-01-01T00:00:00Z'),
  ('PLR-CHK', 'Dressed Farm Chicken', 'Poultry & Eggs', 'kg', 21500, 1, 55000, 10000, 1, '2026-01-01T00:00:00Z'),
  ('ROT-KAM', 'Orange Sweet Potato', 'Root Crops', 'kg', 7500, 1, 60000, 10000, 1, '2026-01-01T00:00:00Z'),
  ('ROT-POT', 'Benguet Potatoes', 'Root Crops', 'kg', 12500, 1, 50000, 10000, 1, '2026-01-01T00:00:00Z'),
  ('BND-SIN', 'Sinigang Veggie Pack', 'Bundles', 'pack', 12000, 0, 35000, 6000, 1, '2026-01-01T00:00:00Z'),
  ('BND-FAM', 'Family Harvest Basket', 'Bundles', 'bundle', 49500, 0, 20000, 4000, 1, '2026-01-01T00:00:00Z');

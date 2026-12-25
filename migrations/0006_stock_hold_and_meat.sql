-- D1 Migration 0006: Product Stock Hold (system vs actual mismatch quarantine) & Starter Meat Catalog
ALTER TABLE products ADD COLUMN hold_milli INTEGER NOT NULL DEFAULT 0;

INSERT OR IGNORE INTO products (sku, name, category, unit, price_cents, weighted, stock_milli, low_stock_milli, active, updated_at)
VALUES
  ('MET-LMP', 'Pork Belly (Liempo)', 'Meat', 'kg', 39500, 1, 45000, 8000, 1, strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  ('MET-KSM', 'Pork Kasim (Shoulder)', 'Meat', 'kg', 34500, 1, 50000, 8000, 1, strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  ('MET-GNL', 'Ground Pork (Giniling)', 'Meat', 'kg', 33000, 1, 35000, 6000, 1, strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  ('MET-BRS', 'Chicken Breast Fillet', 'Meat', 'kg', 27500, 1, 40000, 8000, 1, strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  ('MET-BFP', 'Beef Brisket (Pecho)', 'Meat', 'kg', 46000, 1, 30000, 6000, 1, strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
  ('MET-BFS', 'Beef Shank (Bulalo)', 'Meat', 'kg', 44000, 1, 25000, 5000, 1, strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));

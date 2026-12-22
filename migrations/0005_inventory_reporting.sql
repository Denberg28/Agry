-- Agry Cloudflare D1 Migration 0005: Phase 4 Agricultural Inventory & Business Reporting
-- Parity with internal/store/sqlite.go schema v7:
--   - Product unit cost (COGS), reorder qty, and bulk pack-to-base unit conversion
--   - Immutable historical unit_cost_cents snapshot on order_items
--   - Suppliers, Purchase Orders, PO Items, Inventory Lots (batch + expiry), and Inventory Adjustments (spoilage/wastage/stocktake)

ALTER TABLE products ADD COLUMN cost_cents INTEGER NOT NULL DEFAULT 0;
ALTER TABLE products ADD COLUMN reorder_qty_milli INTEGER NOT NULL DEFAULT 0;
ALTER TABLE products ADD COLUMN pack_unit TEXT NOT NULL DEFAULT '';
ALTER TABLE products ADD COLUMN pack_size_milli INTEGER NOT NULL DEFAULT 0;

ALTER TABLE order_items ADD COLUMN unit_cost_cents INTEGER NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS suppliers (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    code TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    contact_name TEXT NOT NULL DEFAULT '',
    phone TEXT NOT NULL DEFAULT '',
    address TEXT NOT NULL DEFAULT '',
    notes TEXT NOT NULL DEFAULT '',
    active INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_suppliers_active_name ON suppliers(active, name);

CREATE TABLE IF NOT EXISTS purchase_orders (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    po_number TEXT NOT NULL UNIQUE,
    supplier_id INTEGER NOT NULL REFERENCES suppliers(id),
    supplier_name TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('DRAFT', 'ORDERED', 'PARTIAL', 'RECEIVED', 'CANCELLED')),
    expected_date TEXT NOT NULL DEFAULT '',
    total_cost_cents INTEGER NOT NULL DEFAULT 0 CHECK (total_cost_cents >= 0),
    received_cost_cents INTEGER NOT NULL DEFAULT 0 CHECK (received_cost_cents >= 0),
    notes TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL DEFAULT 'manager',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    received_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_po_supplier ON purchase_orders(supplier_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_po_status ON purchase_orders(status, id DESC);

CREATE TABLE IF NOT EXISTS purchase_order_items (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    po_id INTEGER NOT NULL REFERENCES purchase_orders(id) ON DELETE CASCADE,
    product_id INTEGER NOT NULL REFERENCES products(id),
    sku TEXT NOT NULL,
    product_name TEXT NOT NULL,
    unit TEXT NOT NULL,
    ordered_qty_milli INTEGER NOT NULL CHECK (ordered_qty_milli > 0),
    received_qty_milli INTEGER NOT NULL DEFAULT 0 CHECK (received_qty_milli >= 0),
    unit_cost_cents INTEGER NOT NULL DEFAULT 0 CHECK (unit_cost_cents >= 0),
    line_cost_cents INTEGER NOT NULL DEFAULT 0 CHECK (line_cost_cents >= 0),
    lot_code TEXT NOT NULL DEFAULT '',
    expiry_date TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_po_items_po ON purchase_order_items(po_id);

CREATE TABLE IF NOT EXISTS inventory_lots (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    product_id INTEGER NOT NULL REFERENCES products(id),
    sku TEXT NOT NULL,
    product_name TEXT NOT NULL,
    unit TEXT NOT NULL,
    supplier_id INTEGER NOT NULL DEFAULT 0,
    supplier_name TEXT NOT NULL DEFAULT '',
    po_id INTEGER NOT NULL DEFAULT 0,
    lot_code TEXT NOT NULL,
    received_qty_milli INTEGER NOT NULL CHECK (received_qty_milli > 0),
    remaining_qty_milli INTEGER NOT NULL CHECK (remaining_qty_milli >= 0),
    unit_cost_cents INTEGER NOT NULL DEFAULT 0 CHECK (unit_cost_cents >= 0),
    received_at TEXT NOT NULL,
    expiry_date TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK (status IN ('ACTIVE', 'DEPLETED', 'EXPIRED', 'DISPOSED')),
    notes TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_lots_product_status ON inventory_lots(product_id, status, expiry_date);
CREATE INDEX IF NOT EXISTS idx_lots_expiry ON inventory_lots(status, expiry_date);

CREATE TABLE IF NOT EXISTS inventory_adjustments (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    business_date TEXT NOT NULL,
    product_id INTEGER NOT NULL REFERENCES products(id),
    sku TEXT NOT NULL,
    product_name TEXT NOT NULL,
    unit TEXT NOT NULL,
    lot_id INTEGER NOT NULL DEFAULT 0,
    lot_code TEXT NOT NULL DEFAULT '',
    adjustment_type TEXT NOT NULL CHECK (adjustment_type IN ('SPOILAGE', 'WASTAGE', 'DAMAGE', 'SHRINKAGE', 'STOCKTAKE', 'CORRECTION')),
    delta_milli INTEGER NOT NULL,
    before_milli INTEGER NOT NULL,
    after_milli INTEGER NOT NULL,
    unit_cost_cents INTEGER NOT NULL DEFAULT 0,
    cost_impact_cents INTEGER NOT NULL DEFAULT 0,
    reason TEXT NOT NULL,
    actor TEXT NOT NULL DEFAULT 'manager',
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_inv_adj_date_type ON inventory_adjustments(business_date, adjustment_type);
CREATE INDEX IF NOT EXISTS idx_inv_adj_product ON inventory_adjustments(product_id, id DESC);

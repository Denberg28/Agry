-- Agry Cloudflare D1 Migration 0004: Phase 3 Drive-Through Operations & Cashier Shifts
-- Parity with internal/store/sqlite.go schema v6:
--   - Packing assignment, pickup verification, and abandoned/exception tracking on orders
--   - Original ordered quantity & scale weight verification flag on order_items
--   - Cashier shifts and cash drawer movements (PAID_IN / PAID_OUT / CASH_DROP) with exact centavos

ALTER TABLE orders ADD COLUMN assigned_packer TEXT NOT NULL DEFAULT '';
ALTER TABLE orders ADD COLUMN assigned_at TEXT NOT NULL DEFAULT '';
ALTER TABLE orders ADD COLUMN pickup_verified_by TEXT NOT NULL DEFAULT '';
ALTER TABLE orders ADD COLUMN pickup_verified_at TEXT NOT NULL DEFAULT '';
ALTER TABLE orders ADD COLUMN pickup_verification_method TEXT NOT NULL DEFAULT '';
ALTER TABLE orders ADD COLUMN abandoned_at TEXT NOT NULL DEFAULT '';
ALTER TABLE orders ADD COLUMN exception_type TEXT NOT NULL DEFAULT '';

ALTER TABLE order_items ADD COLUMN ordered_qty_milli INTEGER NOT NULL DEFAULT 0;
ALTER TABLE order_items ADD COLUMN weight_verified INTEGER NOT NULL DEFAULT 0;
UPDATE order_items SET ordered_qty_milli = qty_milli WHERE ordered_qty_milli = 0;

CREATE INDEX IF NOT EXISTS idx_orders_lane_status ON orders(lane, status);

CREATE TABLE IF NOT EXISTS cashier_shifts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    business_date TEXT NOT NULL,
    station_name TEXT NOT NULL DEFAULT 'Window 1',
    lane TEXT NOT NULL DEFAULT 'Lane 1',
    cashier_user_id INTEGER NOT NULL DEFAULT 0,
    cashier_username TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('OPEN', 'CLOSED')),
    opening_float_cents INTEGER NOT NULL DEFAULT 0 CHECK (opening_float_cents >= 0),
    cash_sales_cents INTEGER NOT NULL DEFAULT 0,
    cash_refunds_cents INTEGER NOT NULL DEFAULT 0,
    non_cash_sales_cents INTEGER NOT NULL DEFAULT 0,
    paid_in_cents INTEGER NOT NULL DEFAULT 0,
    paid_out_cents INTEGER NOT NULL DEFAULT 0,
    cash_drop_cents INTEGER NOT NULL DEFAULT 0,
    expected_cash_cents INTEGER NOT NULL DEFAULT 0,
    counted_cash_cents INTEGER NOT NULL DEFAULT 0,
    variance_cents INTEGER NOT NULL DEFAULT 0,
    order_count INTEGER NOT NULL DEFAULT 0,
    opening_notes TEXT NOT NULL DEFAULT '',
    closing_notes TEXT NOT NULL DEFAULT '',
    opened_at TEXT NOT NULL,
    closed_at TEXT NOT NULL DEFAULT '',
    closed_by TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_shifts_date_status ON cashier_shifts(business_date, status);
CREATE INDEX IF NOT EXISTS idx_shifts_cashier_status ON cashier_shifts(cashier_username, status);

CREATE TABLE IF NOT EXISTS cash_drawer_movements (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    shift_id INTEGER NOT NULL REFERENCES cashier_shifts(id) ON DELETE CASCADE,
    movement_type TEXT NOT NULL CHECK (movement_type IN ('PAID_IN', 'PAID_OUT', 'CASH_DROP')),
    amount_cents INTEGER NOT NULL CHECK (amount_cents > 0),
    reason TEXT NOT NULL,
    actor TEXT NOT NULL DEFAULT 'cashier',
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_drawer_mov_shift ON cash_drawer_movements(shift_id, id DESC);

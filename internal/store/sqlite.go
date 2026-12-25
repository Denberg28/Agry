package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const currentSchemaVersion = 8

// phLocation enforces consistent Philippine Standard Time (UTC+8) for business
// reporting, daily queue numbers, and automatic daily backups across all hosts.
var phLocation = time.FixedZone("Asia/Manila", 8*3600)

// Store owns all SQLite reads, writes, schema migrations, and hot backups.
type Store struct {
	db     *sql.DB
	dbPath string
	nowFn  func() time.Time
}

// HealthInfo summarizes local offline database durability and operational counts.
type HealthInfo struct {
	DBPath               string `json:"db_path"`
	JournalMode          string `json:"journal_mode"`
	SchemaVersion        int    `json:"schema_version"`
	ProductCount         int    `json:"product_count"`
	ActiveOrderCount     int    `json:"active_order_count"`
	PendingPreorderCount int    `json:"pending_preorder_count"`
}

// Store — SQLite durability pragmas
// WAL + synchronous=FULL + foreign_keys=ON protect committed drive-thru tickets
// across sudden power loss on Windows PCs/laptops. Do not relax synchronous mode
// without explicit durability testing.
func Open(dbPath string) (*Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("database path is empty")
	}

	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		dir := filepath.Dir(dbPath)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create data directory %q: %w", dir, err)
			}
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", dbPath, err)
	}

	// Single pooled connection serializes writers cleanly inside the process,
	// preventing spurious SQLITE_BUSY errors under LAN multi-station bursts.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	s := &Store{
		db:     db,
		dbPath: dbPath,
		nowFn:  time.Now,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if err := s.configurePragmas(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.verifyStartupIntegrity(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.seedDefaultCatalogIfEmpty(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.seedStarterMeatProductsOnce(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.ensureDefaultAdminUser(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	// Best-effort rotating daily backup so power-loss or disk glitches always have a recent copy.
	_ = s.ensureDailyAutoBackup(ctx)

	return s, nil
}

func (s *Store) configurePragmas(ctx context.Context) error {
	pragmas := []string{
		"PRAGMA foreign_keys = ON;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA journal_mode = WAL;",
		"PRAGMA synchronous = FULL;",
		"PRAGMA temp_store = MEMORY;",
	}
	for _, p := range pragmas {
		if _, err := s.db.ExecContext(ctx, p); err != nil {
			return fmt.Errorf("apply %q: %w", p, err)
		}
	}
	return nil
}

// Close checkpoints the WAL log and closes the SQLite handle cleanly.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _ = s.db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE);")
	return s.db.Close()
}

// Health verifies DB responsiveness and returns key durability indicators.
func (s *Store) Health(ctx context.Context) (HealthInfo, error) {
	var info HealthInfo
	info.DBPath = s.dbPath
	if err := s.db.QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&info.JournalMode); err != nil {
		return info, err
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations;").Scan(&info.SchemaVersion); err != nil {
		return info, err
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM products WHERE active = 1;").Scan(&info.ProductCount); err != nil {
		return info, err
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM orders WHERE status IN ('QUEUED', 'PACKING', 'READY');").Scan(&info.ActiveOrderCount); err != nil {
		return info, err
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM orders WHERE status = 'PREORDER';").Scan(&info.PendingPreorderCount); err != nil {
		return info, err
	}
	return info, nil
}

// BackupTo writes a consistent standalone SQLite snapshot atomically via a temporary
// file + VACUUM INTO + rename so a power interruption never leaves a partial backup file.
func (s *Store) BackupTo(ctx context.Context, destPath string) error {
	clean := filepath.Clean(destPath)
	if dir := filepath.Dir(clean); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create backup directory: %w", err)
		}
	}
	tmpPath := clean + ".tmp"
	_ = os.Remove(tmpPath)
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", tmpPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("sqlite vacuum backup: %w", err)
	}
	if err := os.Rename(tmpPath, clean); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("commit atomic backup rename: %w", err)
	}
	return nil
}

// Store — Versioned schema migrations
// Add new migrations sequentially; never mutate an already-released version.
func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			applied_at TEXT NOT NULL
		);
	`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	var existing int
	if err := s.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations;").Scan(&existing); err != nil {
		return err
	}
	if existing >= currentSchemaVersion {
		return nil
	}
	if existing > 0 {
		// Create an automatic pre-migration safety copy before upgrading an existing DB.
		_ = s.createPreMigrationBackup(ctx, existing, currentSchemaVersion)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if existing < 1 {
		ddl := []string{
			`CREATE TABLE IF NOT EXISTS products (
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
			);`,
			`CREATE INDEX IF NOT EXISTS idx_products_category ON products(category);`,
			`CREATE TABLE IF NOT EXISTS daily_counters (
				business_date TEXT PRIMARY KEY,
				last_seq INTEGER NOT NULL DEFAULT 0
			);`,
			`CREATE TABLE IF NOT EXISTS orders (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				queue_number TEXT NOT NULL,
				business_date TEXT NOT NULL,
				client_request_id TEXT UNIQUE,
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
			);`,
			`CREATE INDEX IF NOT EXISTS idx_orders_date_status ON orders(business_date, status);`,
			`CREATE INDEX IF NOT EXISTS idx_orders_status ON orders(status);`,
			`CREATE TABLE IF NOT EXISTS order_items (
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
			);`,
			`CREATE INDEX IF NOT EXISTS idx_order_items_order_id ON order_items(order_id);`,
			`CREATE TABLE IF NOT EXISTS audit_events (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				order_id INTEGER NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
				action TEXT NOT NULL,
				actor TEXT NOT NULL DEFAULT 'station',
				detail TEXT NOT NULL DEFAULT '',
				created_at TEXT NOT NULL
			);`,
			`CREATE INDEX IF NOT EXISTS idx_audit_events_order_id ON audit_events(order_id);`,
			`CREATE TABLE IF NOT EXISTS settings (
				key TEXT PRIMARY KEY,
				value TEXT NOT NULL
			);`,
		}
		for _, stmt := range ddl {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("migration v1 failed: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version, applied_at) VALUES (1, ?);", s.nowUTC()); err != nil {
			return err
		}
	}

	if existing < 2 {
		v2DDL := []string{
			`ALTER TABLE orders ADD COLUMN source TEXT NOT NULL DEFAULT 'ONSITE';`,
			`ALTER TABLE orders ADD COLUMN customer_name TEXT NOT NULL DEFAULT '';`,
			`ALTER TABLE orders ADD COLUMN customer_phone TEXT NOT NULL DEFAULT '';`,
			`ALTER TABLE orders ADD COLUMN pickup_slot TEXT NOT NULL DEFAULT 'ASAP';`,
			`ALTER TABLE orders ADD COLUMN claim_code TEXT NOT NULL DEFAULT '';`,
			`ALTER TABLE orders ADD COLUMN tracker_token TEXT NOT NULL DEFAULT '';`,
			`CREATE INDEX IF NOT EXISTS idx_orders_source_status ON orders(source, status);`,
		}
		for _, stmt := range v2DDL {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("migration v2 failed: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version, applied_at) VALUES (2, ?);", s.nowUTC()); err != nil {
			return err
		}
	}

	if existing < 3 {
		v3DDL := []string{
			`CREATE TABLE IF NOT EXISTS stock_batches (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				client_request_id TEXT UNIQUE,
				batch_ref TEXT NOT NULL,
				supplier TEXT NOT NULL DEFAULT '',
				notes TEXT NOT NULL DEFAULT '',
				actor TEXT NOT NULL DEFAULT 'admin',
				item_count INTEGER NOT NULL DEFAULT 0,
				created_at TEXT NOT NULL
			);`,
			`CREATE TABLE IF NOT EXISTS stock_movements (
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
			);`,
			`CREATE INDEX IF NOT EXISTS idx_stock_movements_product ON stock_movements(product_id, id DESC);`,
			`CREATE INDEX IF NOT EXISTS idx_stock_movements_batch ON stock_movements(batch_id);`,
		}
		for _, stmt := range v3DDL {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("migration v3 failed: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version, applied_at) VALUES (3, ?);", s.nowUTC()); err != nil {
			return err
		}
	}

	if existing < 4 {
		v4DDL := []string{
			`CREATE TABLE IF NOT EXISTS users (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				username TEXT NOT NULL UNIQUE,
				display_name TEXT NOT NULL,
				role TEXT NOT NULL CHECK (role IN ('ADMIN', 'MANAGER', 'CASHIER', 'PACKING')),
				password_hash TEXT NOT NULL,
				active INTEGER NOT NULL DEFAULT 1,
				must_change_password INTEGER NOT NULL DEFAULT 0,
				password_version INTEGER NOT NULL DEFAULT 1,
				failed_login_count INTEGER NOT NULL DEFAULT 0,
				locked_until TEXT NOT NULL DEFAULT '',
				last_login_at TEXT NOT NULL DEFAULT '',
				created_at TEXT NOT NULL,
				updated_at TEXT NOT NULL
			);`,
			`CREATE INDEX IF NOT EXISTS idx_users_role_active ON users(role, active);`,
			`CREATE TABLE IF NOT EXISTS system_audit_events (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				actor_user_id INTEGER NOT NULL DEFAULT 0,
				actor_username TEXT NOT NULL DEFAULT 'system',
				actor_role TEXT NOT NULL DEFAULT '',
				action TEXT NOT NULL,
				target_type TEXT NOT NULL DEFAULT '',
				target_id TEXT NOT NULL DEFAULT '',
				detail TEXT NOT NULL DEFAULT '',
				ip_addr TEXT NOT NULL DEFAULT '',
				created_at TEXT NOT NULL
			);`,
			`CREATE INDEX IF NOT EXISTS idx_system_audit_created ON system_audit_events(id DESC);`,
			`CREATE INDEX IF NOT EXISTS idx_products_active_cat_name ON products(active, category, name);`,
			`CREATE INDEX IF NOT EXISTS idx_orders_claim_code ON orders(claim_code);`,
		}
		for _, stmt := range v4DDL {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("migration v4 failed: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version, applied_at) VALUES (4, ?);", s.nowUTC()); err != nil {
			return err
		}
	}

	if existing < 5 {
		v5DDL := []string{
			`CREATE TABLE IF NOT EXISTS payment_transactions (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				order_id INTEGER NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
				business_date TEXT NOT NULL,
				idempotency_key TEXT NOT NULL UNIQUE,
				provider TEXT NOT NULL,
				payment_method TEXT NOT NULL,
				status TEXT NOT NULL,
				amount_cents INTEGER NOT NULL CHECK (amount_cents >= 0),
				refunded_cents INTEGER NOT NULL DEFAULT 0 CHECK (refunded_cents >= 0),
				currency TEXT NOT NULL DEFAULT 'PHP',
				amount_tendered_cents INTEGER NOT NULL DEFAULT 0,
				change_cents INTEGER NOT NULL DEFAULT 0,
				provider_session_id TEXT NOT NULL DEFAULT '',
				provider_payment_id TEXT NOT NULL DEFAULT '',
				provider_reference TEXT NOT NULL DEFAULT '',
				checkout_url TEXT NOT NULL DEFAULT '',
				qr_payload TEXT NOT NULL DEFAULT '',
				failure_reason TEXT NOT NULL DEFAULT '',
				expires_at TEXT NOT NULL DEFAULT '',
				paid_at TEXT NOT NULL DEFAULT '',
				created_by TEXT NOT NULL DEFAULT 'cashier',
				created_at TEXT NOT NULL,
				updated_at TEXT NOT NULL
			);`,
			`CREATE INDEX IF NOT EXISTS idx_pay_tx_order ON payment_transactions(order_id, id DESC);`,
			`CREATE INDEX IF NOT EXISTS idx_pay_tx_date_status ON payment_transactions(business_date, status);`,
			`CREATE INDEX IF NOT EXISTS idx_pay_tx_provider_sess ON payment_transactions(provider, provider_session_id);`,
			`CREATE INDEX IF NOT EXISTS idx_pay_tx_provider_ref ON payment_transactions(provider, provider_reference);`,
			`CREATE TABLE IF NOT EXISTS payment_refunds (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				payment_id INTEGER NOT NULL REFERENCES payment_transactions(id) ON DELETE CASCADE,
				order_id INTEGER NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
				idempotency_key TEXT NOT NULL UNIQUE,
				provider TEXT NOT NULL,
				provider_refund_id TEXT NOT NULL DEFAULT '',
				amount_cents INTEGER NOT NULL CHECK (amount_cents > 0),
				reason TEXT NOT NULL,
				status TEXT NOT NULL,
				actor TEXT NOT NULL DEFAULT 'manager',
				created_at TEXT NOT NULL,
				updated_at TEXT NOT NULL
			);`,
			`CREATE INDEX IF NOT EXISTS idx_pay_ref_payment ON payment_refunds(payment_id, id DESC);`,
			`CREATE INDEX IF NOT EXISTS idx_pay_ref_order ON payment_refunds(order_id);`,
			`CREATE TABLE IF NOT EXISTS payment_webhook_events (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				provider TEXT NOT NULL,
				provider_event_id TEXT NOT NULL,
				event_type TEXT NOT NULL DEFAULT '',
				signature_valid INTEGER NOT NULL DEFAULT 0,
				payment_id INTEGER NOT NULL DEFAULT 0,
				order_id INTEGER NOT NULL DEFAULT 0,
				payload_sha256 TEXT NOT NULL DEFAULT '',
				processed_status TEXT NOT NULL,
				detail TEXT NOT NULL DEFAULT '',
				received_at TEXT NOT NULL,
				processed_at TEXT NOT NULL,
				UNIQUE(provider, provider_event_id)
			);`,
			`CREATE INDEX IF NOT EXISTS idx_pay_wh_received ON payment_webhook_events(id DESC);`,
		}
		for _, stmt := range v5DDL {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("migration v5 failed: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version, applied_at) VALUES (5, ?);", s.nowUTC()); err != nil {
			return err
		}
	}

	if existing < 6 {
		v6DDL := []string{
			`ALTER TABLE orders ADD COLUMN assigned_packer TEXT NOT NULL DEFAULT '';`,
			`ALTER TABLE orders ADD COLUMN assigned_at TEXT NOT NULL DEFAULT '';`,
			`ALTER TABLE orders ADD COLUMN pickup_verified_by TEXT NOT NULL DEFAULT '';`,
			`ALTER TABLE orders ADD COLUMN pickup_verified_at TEXT NOT NULL DEFAULT '';`,
			`ALTER TABLE orders ADD COLUMN pickup_verification_method TEXT NOT NULL DEFAULT '';`,
			`ALTER TABLE orders ADD COLUMN abandoned_at TEXT NOT NULL DEFAULT '';`,
			`ALTER TABLE orders ADD COLUMN exception_type TEXT NOT NULL DEFAULT '';`,
			`ALTER TABLE order_items ADD COLUMN ordered_qty_milli INTEGER NOT NULL DEFAULT 0;`,
			`ALTER TABLE order_items ADD COLUMN weight_verified INTEGER NOT NULL DEFAULT 0;`,
			`UPDATE order_items SET ordered_qty_milli = qty_milli WHERE ordered_qty_milli = 0;`,
			`CREATE INDEX IF NOT EXISTS idx_orders_lane_status ON orders(lane, status);`,
			`CREATE TABLE IF NOT EXISTS cashier_shifts (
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
			);`,
			`CREATE INDEX IF NOT EXISTS idx_shifts_date_status ON cashier_shifts(business_date, status);`,
			`CREATE INDEX IF NOT EXISTS idx_shifts_cashier_status ON cashier_shifts(cashier_username, status);`,
			`CREATE TABLE IF NOT EXISTS cash_drawer_movements (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				shift_id INTEGER NOT NULL REFERENCES cashier_shifts(id) ON DELETE CASCADE,
				movement_type TEXT NOT NULL CHECK (movement_type IN ('PAID_IN', 'PAID_OUT', 'CASH_DROP')),
				amount_cents INTEGER NOT NULL CHECK (amount_cents > 0),
				reason TEXT NOT NULL,
				actor TEXT NOT NULL DEFAULT 'cashier',
				created_at TEXT NOT NULL
			);`,
			`CREATE INDEX IF NOT EXISTS idx_drawer_mov_shift ON cash_drawer_movements(shift_id, id DESC);`,
		}
		for _, stmt := range v6DDL {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("migration v6 failed: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version, applied_at) VALUES (6, ?);", s.nowUTC()); err != nil {
			return err
		}
	}

	if existing < 7 {
		v7DDL := []string{
			`ALTER TABLE products ADD COLUMN cost_cents INTEGER NOT NULL DEFAULT 0;`,
			`ALTER TABLE products ADD COLUMN reorder_qty_milli INTEGER NOT NULL DEFAULT 0;`,
			`ALTER TABLE products ADD COLUMN pack_unit TEXT NOT NULL DEFAULT '';`,
			`ALTER TABLE products ADD COLUMN pack_size_milli INTEGER NOT NULL DEFAULT 0;`,
			`ALTER TABLE order_items ADD COLUMN unit_cost_cents INTEGER NOT NULL DEFAULT 0;`,
			`CREATE TABLE IF NOT EXISTS suppliers (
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
			);`,
			`CREATE INDEX IF NOT EXISTS idx_suppliers_active_name ON suppliers(active, name);`,
			`CREATE TABLE IF NOT EXISTS purchase_orders (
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
			);`,
			`CREATE INDEX IF NOT EXISTS idx_po_supplier ON purchase_orders(supplier_id, id DESC);`,
			`CREATE INDEX IF NOT EXISTS idx_po_status ON purchase_orders(status, id DESC);`,
			`CREATE TABLE IF NOT EXISTS purchase_order_items (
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
			);`,
			`CREATE INDEX IF NOT EXISTS idx_po_items_po ON purchase_order_items(po_id);`,
			`CREATE TABLE IF NOT EXISTS inventory_lots (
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
			);`,
			`CREATE INDEX IF NOT EXISTS idx_lots_product_status ON inventory_lots(product_id, status, expiry_date);`,
			`CREATE INDEX IF NOT EXISTS idx_lots_expiry ON inventory_lots(status, expiry_date);`,
			`CREATE TABLE IF NOT EXISTS inventory_adjustments (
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
			);`,
			`CREATE INDEX IF NOT EXISTS idx_inv_adj_date_type ON inventory_adjustments(business_date, adjustment_type);`,
			`CREATE INDEX IF NOT EXISTS idx_inv_adj_product ON inventory_adjustments(product_id, id DESC);`,
		}
		for _, stmt := range v7DDL {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("migration v7 failed: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version, applied_at) VALUES (7, ?);", s.nowUTC()); err != nil {
			return err
		}
	}

	if existing < 8 {
		v8DDL := []string{
			`ALTER TABLE products ADD COLUMN hold_milli INTEGER NOT NULL DEFAULT 0;`,
		}
		for _, stmt := range v8DDL {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("migration v8 failed: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version, applied_at) VALUES (8, ?);", s.nowUTC()); err != nil {
			return err
		}
	}

	return tx.Commit()
}

type starterProductSeed struct {
	sku, name, category, unit string
	priceCents                int64
	weighted                  int
	stockMilli, lowStockMilli int64
}

var starterMeatProducts = []starterProductSeed{
	{"MET-LMP", "Pork Belly (Liempo)", "Meat", "kg", 39500, 1, 45000, 8000},
	{"MET-KSM", "Pork Kasim (Shoulder)", "Meat", "kg", 34500, 1, 50000, 8000},
	{"MET-GNL", "Ground Pork (Giniling)", "Meat", "kg", 33000, 1, 35000, 6000},
	{"MET-BRS", "Chicken Breast Fillet", "Meat", "kg", 27500, 1, 40000, 8000},
	{"MET-BFP", "Beef Brisket (Pecho)", "Meat", "kg", 46000, 1, 30000, 6000},
	{"MET-BFS", "Beef Shank (Bulalo)", "Meat", "kg", 44000, 1, 25000, 5000},
}

// Store — Default starter agricultural catalog
// Seeded once on a brand-new database so operators can test drive-thru flows immediately.
// Edit or replace via the Catalog tab or CSV import.
func (s *Store) seedDefaultCatalogIfEmpty(ctx context.Context) error {
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM products;").Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return nil
	}

	now := s.nowUTC()
	starter := []starterProductSeed{
		{"VEG-TOM", "Fresh Roma Tomatoes", "Vegetables", "kg", 9500, 1, 80000, 10000},
		{"VEG-ONI", "Red Shallot Onions", "Vegetables", "kg", 14000, 1, 60000, 10000},
		{"VEG-GAR", "Native White Garlic", "Vegetables", "kg", 18000, 1, 40000, 8000},
		{"VEG-CAB", "Highland Cabbage", "Vegetables", "kg", 8500, 1, 50000, 10000},
		{"VEG-SQU", "Sweet Squash (Kalabasa)", "Vegetables", "kg", 6500, 1, 70000, 10000},
		{"VEG-CRN", "Sweet Yellow Corn (3 pcs)", "Vegetables", "bundle", 7500, 0, 50000, 10000},
		{"FRT-MNG", "Ripe Carabao Mangoes", "Fruits", "kg", 16500, 1, 45000, 8000},
		{"FRT-BAN", "Lakatan Bananas", "Fruits", "kg", 9000, 1, 65000, 10000},
		{"FRT-CAL", "Fresh Calamansi", "Fruits", "kg", 11000, 1, 35000, 5000},
		{"FRT-PAP", "Solo Sweet Papaya", "Fruits", "kg", 7000, 1, 40000, 8000},
		{"GRN-RCE", "Dinorado White Rice", "Rice & Grains", "kg", 6200, 1, 250000, 30000},
		{"GRN-S25", "Dinorado Rice (25kg Sack)", "Rice & Grains", "sack", 148000, 0, 30000, 5000},
		{"PLR-EGG", "Farm Fresh Eggs (30s Tray)", "Poultry & Eggs", "tray", 23500, 0, 40000, 8000},
		{"PLR-CHK", "Dressed Farm Chicken", "Poultry & Eggs", "kg", 21500, 1, 55000, 10000},
		{"ROT-KAM", "Orange Sweet Potato", "Root Crops", "kg", 7500, 1, 60000, 10000},
		{"ROT-POT", "Benguet Potatoes", "Root Crops", "kg", 12500, 1, 50000, 10000},
		{"BND-SIN", "Sinigang Veggie Pack", "Bundles", "pack", 12000, 0, 35000, 6000},
		{"BND-FAM", "Family Harvest Basket", "Bundles", "bundle", 49500, 0, 20000, 4000},
	}
	starter = append(starter, starterMeatProducts...)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO products (sku, name, category, unit, price_cents, weighted, stock_milli, low_stock_milli, active, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?);
	`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, item := range starter {
		if _, err := stmt.ExecContext(
			ctx, item.sku, item.name, item.category, item.unit,
			item.priceCents, item.weighted, item.stockMilli, item.lowStockMilli, now,
		); err != nil {
			return fmt.Errorf("seed product %s: %w", item.sku, err)
		}
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO settings (key, value) VALUES ('starter_meat_seeded', '1')
		ON CONFLICT(key) DO UPDATE SET value = excluded.value;
	`); err != nil {
		return err
	}

	return tx.Commit()
}

// seedStarterMeatProductsOnce adds starter Meat cuts once to existing databases that predate Meat category support.
func (s *Store) seedStarterMeatProductsOnce(ctx context.Context) error {
	var flag string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = 'starter_meat_seeded';").Scan(&flag)
	if err == nil && flag == "1" {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	now := s.nowUTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	for _, item := range starterMeatProducts {
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO products (sku, name, category, unit, price_cents, weighted, stock_milli, low_stock_milli, active, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?);
		`, item.sku, item.name, item.category, item.unit, item.priceCents, item.weighted, item.stockMilli, item.lowStockMilli, now); err != nil {
			return fmt.Errorf("seed meat product %s: %w", item.sku, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO settings (key, value) VALUES ('starter_meat_seeded', '1')
		ON CONFLICT(key) DO UPDATE SET value = excluded.value;
	`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) nowUTC() string {
	return s.nowFn().UTC().Format(time.RFC3339)
}

func (s *Store) businessDate() string {
	return s.nowFn().In(phLocation).Format("2006-01-02")
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

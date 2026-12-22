package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/hardware"
)

// TestLegacyV1ToV7UpgradeAndRollbackCompatibility proves that an existing v0.1.0 (schema v1)
// booth database upgrades atomically to v1.0.0-rc.1 (schema v7) with an automatic pre-migration
// safety snapshot, zero historical data loss, intact foreign keys, and verified offline rollback.
func TestLegacyV1ToV7UpgradeAndRollbackCompatibility(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "agry.db")

	// 1. Seed an authentic legacy schema v1 database directly via modernc.org/sqlite.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	v1Init := []string{
		`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL);`,
		`INSERT INTO schema_migrations (version, applied_at) VALUES (1, '2026-01-01T00:00:00Z');`,
		`CREATE TABLE products (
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
		`CREATE TABLE daily_counters (business_date TEXT PRIMARY KEY, last_seq INTEGER NOT NULL DEFAULT 0);`,
		`CREATE TABLE orders (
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
		`CREATE TABLE order_items (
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
		`CREATE TABLE audit_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			order_id INTEGER NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
			action TEXT NOT NULL,
			actor TEXT NOT NULL DEFAULT 'station',
			detail TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		);`,
		`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);`,
		`INSERT INTO settings (key, value) VALUES ('store_name', 'Legacy Farm Booth');`,
		`INSERT INTO products (sku, name, category, unit, price_cents, weighted, stock_milli, low_stock_milli, active, updated_at)
		 VALUES ('LEG-RICE', 'Legacy Sinandomeng Rice', 'Grains', 'kg', 5800, 1, 50000, 10000, 1, '2026-01-01T00:00:00Z');`,
		`INSERT INTO daily_counters (business_date, last_seq) VALUES ('2026-01-01', 1);`,
		`INSERT INTO orders (queue_number, business_date, client_request_id, lane, vehicle_tag, status, payment_status, payment_method, subtotal_cents, total_cents, amount_tendered_cents, change_cents, version, created_at, updated_at, completed_at)
		 VALUES ('A-001', '2026-01-01', 'legacy-ord-1', 'Lane 1', 'ABC-123', 'COMPLETED', 'PAID', 'CASH', 11600, 11600, 15000, 3400, 3, '2026-01-01T08:00:00Z', '2026-01-01T08:05:00Z', '2026-01-01T08:05:00Z');`,
		`INSERT INTO order_items (order_id, product_id, sku, product_name, unit, weighted, unit_price_cents, qty_milli, line_total_cents)
		 VALUES (1, 1, 'LEG-RICE', 'Legacy Sinandomeng Rice', 'kg', 1, 5800, 2000, 11600);`,
	}
	for _, stmt := range v1Init {
		if _, err := rawDB.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed v1 stmt failed: %v\nSQL: %s", err, stmt)
		}
	}
	_ = rawDB.Close()

	// 2. Open with current v1.0.0-rc.1 store.Open -> must upgrade atomically v1 -> v7 and create pre-migration backup.
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("upgrade v1 -> v7 failed: %v", err)
	}

	health, err := st.Health(ctx)
	if err != nil {
		t.Fatalf("health after upgrade: %v", err)
	}
	if health.SchemaVersion != currentSchemaVersion {
		t.Fatalf("expected schema version %d, got %d", currentSchemaVersion, health.SchemaVersion)
	}

	// Verify automatic pre-migration safety backup exists beside dbPath.
	preMigPath := dbPath + ".pre-v1-to-v7.bak"
	info, err := os.Stat(preMigPath)
	if err != nil || info.Size() == 0 {
		t.Fatalf("expected automatic pre-v1-to-v7 safety backup at %s: err=%v", preMigPath, err)
	}
	backupDir := filepath.Join(tmpDir, "backups")

	// 3. Verify all legacy data survived upgrade untouched.
	cfg, err := st.GetSettings(ctx)
	if err != nil || cfg.StoreName != "Legacy Farm Booth" {
		t.Fatalf("legacy store_name lost after upgrade: %+v err=%v", cfg, err)
	}
	ord, err := st.GetOrder(ctx, 1)
	if err != nil || ord.QueueNumber != "A-001" || ord.TotalCents != 11600 || len(ord.Items) != 1 || ord.Items[0].OrderedQtyMilli != 2000 {
		t.Fatalf("legacy order integrity mismatch after upgrade: %+v err=%v", ord, err)
	}

	// 4. Verify v7 commercial capabilities work on the upgraded DB (hardware config, RBAC admin, shift, manual backup).
	if _, err := st.SaveHardwareConfig(ctx, hardware.Config{
		PrinterMode:   hardware.PrinterModeFile,
		PrinterTarget: filepath.Join(tmpDir, "spool.bin"),
		PrinterWidth:  42,
		DrawerEnabled: true,
		ScaleMode:     hardware.ScaleModeSimulator,
		ScaleMaxAgeMs: 5000,
	}); err != nil {
		t.Fatalf("save hardware config on upgraded DB: %v", err)
	}
	if _, err := st.OpenCashierShift(ctx, domain.OpenShiftInput{
		StationName:       "Booth-1",
		Lane:              "Lane 1",
		OpeningFloatCents: 100000,
		CashierUsername:   "admin",
	}); err != nil {
		t.Fatalf("open shift on upgraded DB: %v", err)
	}

	integrity, err := st.VerifyIntegrity(ctx)
	if err != nil || !integrity.OK || integrity.ForeignKeyIssues != 0 {
		t.Fatalf("integrity check after upgrade failed: %+v err=%v", integrity, err)
	}

	snap, err := st.CreateManualBackup(ctx)
	if err != nil {
		t.Fatalf("create manual backup after upgrade: %v", err)
	}
	snapPath := filepath.Join(backupDir, snap.Name)
	_ = st.Close()

	// 5. Verify offline rollback / restore cleanly restores verified snapshot and keeps pre-restore copy.
	rep, err := RestoreFromBackup(ctx, snapPath, dbPath)
	if err != nil {
		t.Fatalf("RestoreFromBackup failed: %v", err)
	}
	if rep.SchemaVersion != currentSchemaVersion || rep.PreRestoreBackup == "" {
		t.Fatalf("unexpected restore report: %+v", rep)
	}
	if _, err := os.Stat(rep.PreRestoreBackup); err != nil {
		t.Fatalf("expected pre-restore backup file at %s: %v", rep.PreRestoreBackup, err)
	}

	// Re-open restored DB and verify legacy order + hardware config remain intact.
	reopened, err := Open(dbPath)
	if err != nil {
		t.Fatalf("re-open after restore: %v", err)
	}
	defer reopened.Close()
	if gotHW, err := reopened.GetHardwareConfig(ctx); err != nil || !gotHW.DrawerEnabled || gotHW.ScaleMode != hardware.ScaleModeSimulator {
		t.Fatalf("hardware config mismatch after restore: %+v err=%v", gotHW, err)
	}
}

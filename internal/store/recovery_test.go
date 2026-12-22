package store_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/store"
)

func TestVerifiedBackupAndRestoreProcedure(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "agry.db")

	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}

	// Create a distinct product & order before taking a verified snapshot.
	prod, err := st.CreateProduct(ctx, domain.Product{
		SKU:        "RST-MANGO",
		Name:       "Guimaras Mangoes",
		Category:   "Fruits",
		Unit:       "kg",
		PriceCents: 18000,
		CostCents:  11000,
		Weighted:   true,
		StockMilli: 50000,
		Active:     true,
	})
	if err != nil {
		t.Fatalf("create product: %v", err)
	}
	ord, _, err := st.CreateOrder(ctx, domain.CreateOrderInput{
		ClientRequestID:     "restore-test-ord-1",
		Lane:                "Lane 1",
		VehicleTag:          "Blue Van",
		PayNow:              true,
		PaymentMethod:       domain.MethodCash,
		AmountTenderedCents: 36000,
		CompleteImmediately: true,
		Items:               []domain.CreateOrderItemSpec{{ProductID: prod.ID, QtyMilli: 2000}},
	})
	if err != nil {
		t.Fatalf("create order: %v", err)
	}

	entry, err := st.CreateManualBackup(ctx)
	if err != nil {
		t.Fatalf("create manual backup: %v", err)
	}
	if entry.SizeBytes <= 0 || len(entry.SHA256) != 64 || entry.Kind != "manual" {
		t.Fatalf("unexpected backup entry: %+v", entry)
	}

	backups, err := st.ListLocalBackups(ctx)
	if err != nil {
		t.Fatalf("list local backups: %v", err)
	}
	if len(backups) < 2 { // auto daily + manual
		t.Fatalf("expected at least 2 local backups (auto + manual), got %d", len(backups))
	}

	// Mutate live DB after backup: create a second order that should disappear after restore.
	ord2, _, err := st.CreateOrder(ctx, domain.CreateOrderInput{
		ClientRequestID: "restore-test-ord-2-post-backup",
		Lane:            "Lane 1",
		Items:           []domain.CreateOrderItemSpec{{ProductID: prod.ID, QtyMilli: 1000}},
	})
	if err != nil {
		t.Fatalf("create post-backup order: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close live store: %v", err)
	}

	// Negative test: restoring a corrupt non-SQLite file must fail and leave live DB intact!
	corruptPath := filepath.Join(tmpDir, "corrupt.db")
	if err := os.WriteFile(corruptPath, []byte("not-a-valid-sqlite-database"), 0o600); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	if _, err := store.RestoreFromBackup(ctx, corruptPath, dbPath); err == nil {
		t.Fatalf("expected RestoreFromBackup to reject corrupt file")
	}

	// Confirm live DB still has ord2 (untouched after failed restore).
	stCheck, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen after failed restore: %v", err)
	}
	if _, err := stCheck.GetOrder(ctx, ord2.ID); err != nil {
		t.Fatalf("expected live DB untouched with ord2 still present: %v", err)
	}
	_ = stCheck.Close()

	// Positive test: restore from our verified manual snapshot.
	backupFullPath := filepath.Join(tmpDir, "backups", entry.Name)
	rep, err := store.RestoreFromBackup(ctx, backupFullPath, dbPath)
	if err != nil {
		t.Fatalf("RestoreFromBackup valid snapshot failed: %v", err)
	}
	if rep.SchemaVersion != 7 || rep.BackupSHA256 != entry.SHA256 || rep.PreRestoreBackup == "" {
		t.Fatalf("unexpected restore report: %+v", rep)
	}
	if _, err := os.Stat(rep.PreRestoreBackup); err != nil {
		t.Fatalf("expected pre-restore safety backup on disk at %s: %v", rep.PreRestoreBackup, err)
	}

	// Open restored DB, verify integrity, confirm ord1 exists and ord2 is rolled back.
	stRestored, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open restored db: %v", err)
	}
	defer stRestored.Close()

	intRep, err := stRestored.VerifyIntegrity(ctx)
	if err != nil || !intRep.OK || intRep.ForeignKeyIssues != 0 {
		t.Fatalf("restored DB failed integrity check: %+v err=%v", intRep, err)
	}
	if _, err := stRestored.GetOrder(ctx, ord.ID); err != nil {
		t.Fatalf("expected original order %d restored: %v", ord.ID, err)
	}
	if _, err := stRestored.GetOrder(ctx, ord2.ID); err == nil {
		t.Fatalf("expected post-backup order %d to be absent after restore", ord2.ID)
	}
}

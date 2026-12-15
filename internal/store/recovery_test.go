package store

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/Denberg28/Agry/internal/domain"
)

func TestBatchStockReceiveAtomicityAndIdempotency(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "stock_batch.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	products, err := st.ListProducts(ctx, false)
	if err != nil || len(products) < 2 {
		t.Fatalf("list seeded products: %v", err)
	}
	p1, p2 := products[0], products[1]

	// 1. Atomic multi-item batch: ADD to p1 and SET exact count on p2.
	batchIn := domain.StockReceiveInput{
		ClientRequestID: "rcv-batch-001",
		BatchRef:        "TRUCK-AM-01",
		Supplier:        "Benguet Highland Farm Coop",
		Notes:           "Morning harvest delivery",
		Actor:           "admin",
		Items: []domain.StockReceiveItem{
			{ProductID: p1.ID, Mode: "ADD", QtyMilli: 25000}, // +25 kg
			{ProductID: p2.ID, Mode: "SET", QtyMilli: 42500}, // exact 42.5 kg
		},
	}
	res, created, err := st.ReceiveStockBatch(ctx, batchIn)
	if err != nil || !created {
		t.Fatalf("receive batch failed: created=%v err=%v", created, err)
	}
	if res.ItemCount != 2 || len(res.Movements) != 2 {
		t.Fatalf("unexpected batch result: %+v", res)
	}

	got1, _ := st.GetProduct(ctx, p1.ID)
	got2, _ := st.GetProduct(ctx, p2.ID)
	if got1.StockMilli != p1.StockMilli+25000 {
		t.Fatalf("p1 stock want %d got %d", p1.StockMilli+25000, got1.StockMilli)
	}
	if got2.StockMilli != 42500 {
		t.Fatalf("p2 stock want 42500 got %d", got2.StockMilli)
	}

	// 2. Idempotent replay (e.g. after power blip / retry) must NOT double-add stock.
	resReplay, created2, err := st.ReceiveStockBatch(ctx, batchIn)
	if err != nil || created2 {
		t.Fatalf("idempotent replay expected created=false, got created=%v err=%v", created2, err)
	}
	if resReplay.BatchID != res.BatchID {
		t.Fatalf("idempotent replay returned different batch id: %d vs %d", resReplay.BatchID, res.BatchID)
	}
	got1After, _ := st.GetProduct(ctx, p1.ID)
	if got1After.StockMilli != got1.StockMilli {
		t.Fatalf("idempotent replay double-added stock: %d -> %d", got1.StockMilli, got1After.StockMilli)
	}

	// 3. Partial invalid batch (valid item + missing product) must roll back completely.
	_, _, err = st.ReceiveStockBatch(ctx, domain.StockReceiveInput{
		ClientRequestID: "rcv-batch-bad",
		Items: []domain.StockReceiveItem{
			{ProductID: p1.ID, Mode: "ADD", QtyMilli: 10000},
			{ProductID: 999999, Mode: "ADD", QtyMilli: 5000},
		},
	})
	if err == nil {
		t.Fatalf("expected error for batch with missing product")
	}
	got1Rollback, _ := st.GetProduct(ctx, p1.ID)
	if got1Rollback.StockMilli != got1.StockMilli {
		t.Fatalf("failed batch was not atomic: p1 stock changed %d -> %d", got1.StockMilli, got1Rollback.StockMilli)
	}

	// 4. Duplicate product_id inside one batch must be rejected.
	_, _, err = st.ReceiveStockBatch(ctx, domain.StockReceiveInput{
		Items: []domain.StockReceiveItem{
			{ProductID: p1.ID, Mode: "ADD", QtyMilli: 1000},
			{ProductID: p1.ID, Mode: "ADD", QtyMilli: 2000},
		},
	})
	if err == nil {
		t.Fatalf("expected error for duplicate product_id in same batch")
	}

	// 5. Removing a product referenced by stock_movements must safely archive it (preserve FK integrity).
	delRes, err := st.DeleteProduct(ctx, p1.ID)
	if err != nil {
		t.Fatalf("delete product with stock history failed: %v", err)
	}
	if delRes.Deleted || !delRes.Archived {
		t.Fatalf("expected product with stock history to be archived, got %+v", delRes)
	}

	moves, err := st.ListStockMovements(ctx, 20)
	if err != nil || len(moves) < 2 {
		t.Fatalf("expected stock movements preserved, got len=%d err=%v", len(moves), err)
	}
}

func TestPowerLossRecoveryAutoBackupAndIntegrity(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "agry.db")

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	// Commit an order and a stock batch while the DB is open in WAL mode.
	ord, created, err := st.CreateOrder(ctx, domain.CreateOrderInput{
		ClientRequestID: "power-loss-ord-1",
		Lane:            "Lane 1",
		VehicleTag:      "White Van",
		Items:           []domain.CreateOrderItemSpec{{ProductID: 1, QtyMilli: 2500}},
	})
	if err != nil || !created {
		t.Fatalf("create order: created=%v err=%v", created, err)
	}
	batch, bCreated, err := st.ReceiveStockBatch(ctx, domain.StockReceiveInput{
		ClientRequestID: "power-loss-rcv-1",
		Supplier:        "Local Coop",
		Items:           []domain.StockReceiveItem{{ProductID: 2, Mode: "ADD", QtyMilli: 15000}},
	})
	if err != nil || !bCreated {
		t.Fatalf("receive stock batch: created=%v err=%v", bCreated, err)
	}

	// Verify automatic daily backup was created and passes integrity check.
	rep, err := st.VerifyIntegrity(ctx)
	if err != nil || !rep.OK || rep.ForeignKeyIssues != 0 || rep.AutoBackupCount < 1 {
		t.Fatalf("unexpected integrity report: %+v err=%v", rep, err)
	}

	// Simulate an abrupt power interruption: snapshot raw DB + uncheckpointed -wal/-shm
	// WITHOUT calling Close(), then reopen the raw crash copy in a fresh Store instance.
	crashDir := t.TempDir()
	crashDB := filepath.Join(crashDir, "agry.db")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		src := dbPath + suffix
		if _, statErr := os.Stat(src); statErr == nil {
			if err := copyRawFile(src, crashDB+suffix); err != nil {
				t.Fatalf("copy %s: %v", src, err)
			}
		}
	}
	_ = st.Close()

	recovered, err := Open(crashDB)
	if err != nil {
		t.Fatalf("reopen after simulated power loss failed: %v", err)
	}
	defer recovered.Close()

	recRep, err := recovered.VerifyIntegrity(ctx)
	if err != nil || !recRep.OK || recRep.ForeignKeyIssues != 0 {
		t.Fatalf("recovered DB integrity failed: %+v err=%v", recRep, err)
	}
	gotOrd, err := recovered.GetOrder(ctx, ord.ID)
	if err != nil || gotOrd.QueueNumber != ord.QueueNumber {
		t.Fatalf("committed order lost after power loss: %+v err=%v", gotOrd, err)
	}
	moves, err := recovered.ListStockMovements(ctx, 10)
	if err != nil || len(moves) == 0 || moves[0].BatchID != batch.BatchID {
		t.Fatalf("committed stock batch lost after power loss: moves=%+v err=%v", moves, err)
	}

	// Simulate a corrupted SQLite file -> Open must detect corruption loudly on startup.
	corruptPath := filepath.Join(t.TempDir(), "corrupt.db")
	if err := os.WriteFile(corruptPath, []byte("not-a-valid-sqlite-database-header-corrupted-bytes"), 0o644); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	if badStore, err := Open(corruptPath); err == nil {
		_ = badStore.Close()
		t.Fatalf("expected Open() to reject corrupted SQLite file")
	}
}

func copyRawFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}

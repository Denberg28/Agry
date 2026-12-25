package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Denberg28/Agry/internal/domain"
)

func openTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "agry_test.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, dbPath
}

func TestExactPricingAndOrderLifecycle(t *testing.T) {
	st, _ := openTestStore(t)
	ctx := context.Background()

	products, err := st.ListProducts(ctx, false)
	if err != nil || len(products) < 2 {
		t.Fatalf("expected seeded starter catalog, got len=%d err=%v", len(products), err)
	}

	tomato, err := st.GetProductBySKU(ctx, "VEG-TOM")
	if err != nil {
		t.Fatalf("lookup VEG-TOM: %v", err)
	}
	initialStock := tomato.StockMilli

	// Create drive-thru unpaid order (2.25 kg tomatoes @ 95.00 = 213.75).
	ord, created, err := st.CreateOrder(ctx, domain.CreateOrderInput{
		ClientRequestID: "req-lifecycle-001",
		Lane:            "Lane 1",
		VehicleTag:      "Red Pickup ABC-123",
		DiscountType:    domain.DiscountPercent,
		DiscountValue:   1000, // 10.00%
		Items: []domain.CreateOrderItemSpec{
			{ProductID: tomato.ID, QtyMilli: 2250, Notes: "firm ones"},
		},
	})
	if err != nil || !created {
		t.Fatalf("create order: created=%v err=%v", created, err)
	}
	if ord.QueueNumber != "A-001" {
		t.Fatalf("expected A-001, got %s", ord.QueueNumber)
	}
	// 9500 * 2250 / 1000 = 21375; 10% discount = 2138; total = 19237.
	if ord.SubtotalCents != 21375 || ord.DiscountCents != 2138 || ord.TotalCents != 19237 {
		t.Fatalf("unexpected totals: sub=%d disc=%d total=%d", ord.SubtotalCents, ord.DiscountCents, ord.TotalCents)
	}

	// Idempotent replay returns same order and does not deduct stock twice.
	dup, created2, err := st.CreateOrder(ctx, domain.CreateOrderInput{
		ClientRequestID: "req-lifecycle-001",
		Lane:            "Lane 1",
		Items:           []domain.CreateOrderItemSpec{{ProductID: tomato.ID, QtyMilli: 2250}},
	})
	if err != nil || created2 || dup.ID != ord.ID {
		t.Fatalf("expected idempotent hit: created=%v id=%d err=%v", created2, dup.ID, err)
	}
	afterDeduct, _ := st.GetProduct(ctx, tomato.ID)
	if afterDeduct.StockMilli != initialStock-2250 {
		t.Fatalf("stock deducted wrongly: want %d got %d", initialStock-2250, afterDeduct.StockMilli)
	}

	// Move to PACKING and adjust actual weighed produce to 2.50 kg.
	ord, err = st.TransitionOrderStatus(ctx, ord.ID, domain.StatusPacking, ord.Version, "packer-1", "")
	if err != nil {
		t.Fatalf("transition to PACKING: %v", err)
	}
	ord, err = st.UpdateOrderItemWeight(ctx, ord.ID, ord.Items[0].ID, 2500, ord.Version, "packer-1")
	if err != nil {
		t.Fatalf("adjust weight: %v", err)
	}
	// 9500 * 2500 / 1000 = 23750; 10% = 2375; total = 21375.
	if ord.TotalCents != 21375 {
		t.Fatalf("expected recalculated total 21375, got %d", ord.TotalCents)
	}
	afterWeigh, _ := st.GetProduct(ctx, tomato.ID)
	if afterWeigh.StockMilli != initialStock-2500 {
		t.Fatalf("expected stock %d after weigh delta, got %d", initialStock-2500, afterWeigh.StockMilli)
	}

	// Stale version fails with ErrConflict.
	if _, err := st.TransitionOrderStatus(ctx, ord.ID, domain.StatusReady, ord.Version-1, "packer-2", ""); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict on stale version, got %v", err)
	}

	// Transition to READY; cannot complete while UNPAID.
	ord, err = st.TransitionOrderStatus(ctx, ord.ID, domain.StatusReady, ord.Version, "packer-1", "")
	if err != nil {
		t.Fatalf("transition READY: %v", err)
	}
	if _, err := st.TransitionOrderStatus(ctx, ord.ID, domain.StatusCompleted, ord.Version, "window-1", ""); !errors.Is(err, domain.ErrUnpaidOrder) {
		t.Fatalf("expected ErrUnpaidOrder, got %v", err)
	}

	// Pay at pickup window with 300.00 cash and complete handoff.
	ord, err = st.PayOrder(ctx, ord.ID, domain.PayOrderInput{
		ExpectedVersion:     ord.Version,
		PaymentMethod:       domain.MethodCash,
		AmountTenderedCents: 30000,
		CompleteAfterPay:    true,
		Actor:               "window-1",
	})
	if err != nil {
		t.Fatalf("pay and complete: %v", err)
	}
	if ord.Status != domain.StatusCompleted || ord.PaymentStatus != domain.PaymentPaid || ord.ChangeCents != 8625 {
		t.Fatalf("unexpected settled order: status=%s pay=%s change=%d", ord.Status, ord.PaymentStatus, ord.ChangeCents)
	}

	// Daily report reflects completed sale.
	rep, err := st.DailyReport(ctx, ord.BusinessDate)
	if err != nil {
		t.Fatalf("daily report: %v", err)
	}
	if rep.CompletedOrders != 1 || rep.NetSalesCents != 21375 || rep.ByPaymentMethod[domain.MethodCash] != 21375 {
		t.Fatalf("unexpected daily report: %+v", rep)
	}

	// Voiding restores full stock and preserves audit trail.
	ord, err = st.VoidOrder(ctx, ord.ID, ord.Version, "Customer returned bruised tomatoes", "lead-1")
	if err != nil {
		t.Fatalf("void order: %v", err)
	}
	if ord.Status != domain.StatusVoided || ord.PaymentStatus != domain.PaymentVoided {
		t.Fatalf("expected VOIDED order, got %s/%s", ord.Status, ord.PaymentStatus)
	}
	afterVoid, _ := st.GetProduct(ctx, tomato.ID)
	if afterVoid.StockMilli != initialStock {
		t.Fatalf("expected stock restored to %d, got %d", initialStock, afterVoid.StockMilli)
	}
	audits, err := st.ListAuditEvents(ctx, ord.ID)
	if err != nil || len(audits) < 5 {
		t.Fatalf("expected >= 5 audit events, got %d err=%v", len(audits), err)
	}
}

func TestRestartPersistenceAndHotBackup(t *testing.T) {
	st, dbPath := openTestStore(t)
	ctx := context.Background()

	rice, err := st.GetProductBySKU(ctx, "GRN-S25")
	if err != nil {
		t.Fatalf("lookup GRN-S25: %v", err)
	}
	ord1, _, err := st.CreateOrder(ctx, domain.CreateOrderInput{
		Lane:                "Lane 2",
		VehicleTag:          "Blue Hilux",
		PayNow:              true,
		PaymentMethod:       domain.MethodEWallet,
		PaymentRef:          "GCASH-9981",
		AmountTenderedCents: rice.PriceCents,
		Items:               []domain.CreateOrderItemSpec{{ProductID: rice.ID, QtyMilli: 1000}},
	})
	if err != nil {
		t.Fatalf("create ord1: %v", err)
	}

	// Hot online backup via VACUUM INTO.
	backupPath := filepath.Join(t.TempDir(), "backup.db")
	if err := st.BackupTo(ctx, backupPath); err != nil {
		t.Fatalf("backup: %v", err)
	}

	// Simulate app restart by closing and reopening the same SQLite database.
	if err := st.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	st2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer st2.Close()

	loaded, err := st2.GetOrder(ctx, ord1.ID)
	if err != nil || loaded.QueueNumber != "A-001" || loaded.PaymentRef != "GCASH-9981" {
		t.Fatalf("persisted order mismatch after restart: %+v err=%v", loaded, err)
	}

	// Queue sequence continues cleanly from A-002 after restart.
	ord2, _, err := st2.CreateOrder(ctx, domain.CreateOrderInput{
		Lane:  "Lane 1",
		Items: []domain.CreateOrderItemSpec{{ProductID: rice.ID, QtyMilli: 1000}},
	})
	if err != nil || ord2.QueueNumber != "A-002" {
		t.Fatalf("expected A-002 after restart, got %s err=%v", ord2.QueueNumber, err)
	}

	// Open the hot backup independently and confirm ord1 is intact.
	bkStore, err := Open(backupPath)
	if err != nil {
		t.Fatalf("open backup db: %v", err)
	}
	defer bkStore.Close()
	bkOrd, err := bkStore.GetOrder(ctx, ord1.ID)
	if err != nil || bkOrd.QueueNumber != "A-001" {
		t.Fatalf("backup db missing ord1: %+v err=%v", bkOrd, err)
	}
}

func TestPreorderDeclineRestoresStockAndKillSwitch(t *testing.T) {
	st, _ := openTestStore(t)
	ctx := context.Background()

	mango, err := st.GetProductBySKU(ctx, "FRT-MNG")
	if err != nil {
		t.Fatalf("lookup FRT-MNG: %v", err)
	}
	origStock := mango.StockMilli

	// Customer creates preorder; stock is reserved immediately.
	pre, created, err := st.CreatePreorder(ctx, domain.CreatePreorderInput{
		ClientRequestID: "pre-decline-1",
		CustomerName:    "Jose Rizal",
		PickupSlot:      "ASAP",
		Items:           []domain.CreateOrderItemSpec{{ProductID: mango.ID, QtyMilli: 3000}},
	})
	if err != nil || !created {
		t.Fatalf("create preorder: created=%v err=%v", created, err)
	}
	afterPre, _ := st.GetProduct(ctx, mango.ID)
	if afterPre.StockMilli != origStock-3000 {
		t.Fatalf("expected stock %d after preorder, got %d", origStock-3000, afterPre.StockMilli)
	}

	// Staff declines preorder -> stock restored atomically.
	if _, err := st.TransitionOrderStatus(ctx, pre.ID, domain.StatusCancelled, 1, "preorder-desk", "Out of ripe stock"); err != nil {
		t.Fatalf("decline preorder: %v", err)
	}
	afterDecline, _ := st.GetProduct(ctx, mango.ID)
	if afterDecline.StockMilli != origStock {
		t.Fatalf("expected stock restored to %d, got %d", origStock, afterDecline.StockMilli)
	}

	// Disabling preorders in settings blocks new preorders with ErrPreordersDisabled.
	cfg, _ := st.GetSettings(ctx)
	cfg.PreordersEnabled = false
	if _, err := st.UpdateSettings(ctx, cfg); err != nil {
		t.Fatalf("disable preorders: %v", err)
	}
	if _, _, err := st.CreatePreorder(ctx, domain.CreatePreorderInput{
		CustomerName: "Late Shopper",
		Items:        []domain.CreateOrderItemSpec{{ProductID: mango.ID, QtyMilli: 1000}},
	}); !errors.Is(err, domain.ErrPreordersDisabled) {
		t.Fatalf("expected ErrPreordersDisabled, got %v", err)
	}
}

func TestStarterMeatProductsAndStockHoldQuarantine(t *testing.T) {
	st, _ := openTestStore(t)
	ctx := context.Background()

	// 1. Starter Meat products must be seeded cleanly on new DBs
	liempo, err := st.GetProductBySKU(ctx, "MET-LMP")
	if err != nil {
		t.Fatalf("expected starter meat product MET-LMP: %v", err)
	}
	if liempo.Category != "Meat" || liempo.StockMilli != 45000 || liempo.HoldMilli != 0 {
		t.Fatalf("unexpected starter meat product: %+v", liempo)
	}

	// 2. Hold 35 kg out of 45 kg due to system vs actual count mismatch -> only 10 kg sellable
	held, err := st.SetProductStockHold(ctx, liempo.ID, 35000, "System vs actual count mismatch", "admin")
	if err != nil {
		t.Fatalf("SetProductStockHold failed: %v", err)
	}
	if held.HoldMilli != 35000 || held.AvailableStockMilli() != 10000 {
		t.Fatalf("unexpected held state: %+v", held)
	}

	// 3. Selling 12 kg must be rejected because only 10 kg is sellable while 35 kg is held
	if _, _, err := st.CreateOrder(ctx, domain.CreateOrderInput{
		Lane:  "Lane 1",
		Items: []domain.CreateOrderItemSpec{{ProductID: liempo.ID, QtyMilli: 12000}},
	}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput when ordering into held stock, got %v", err)
	}

	// 4. Selling 5 kg (within 10 kg sellable) succeeds; system stock drops to 40 kg, hold stays 35 kg
	if _, _, err := st.CreateOrder(ctx, domain.CreateOrderInput{
		Lane:  "Lane 1",
		Items: []domain.CreateOrderItemSpec{{ProductID: liempo.ID, QtyMilli: 5000}},
	}); err != nil {
		t.Fatalf("order within available sellable stock should succeed: %v", err)
	}

	// 5. Releasing hold (0) restores full remaining stock to sellable and logs audit movement
	released, err := st.SetProductStockHold(ctx, liempo.ID, 0, "Physical recount verified", "admin")
	if err != nil {
		t.Fatalf("release hold failed: %v", err)
	}
	if released.HoldMilli != 0 || released.AvailableStockMilli() != 40000 {
		t.Fatalf("unexpected released state: %+v", released)
	}

	moves, err := st.ListStockMovements(ctx, 10)
	if err != nil || len(moves) < 2 {
		t.Fatalf("expected stock hold audit movements, got %d err=%v", len(moves), err)
	}
}

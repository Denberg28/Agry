package syncbridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/events"
	"github.com/Denberg28/Agry/internal/store"
)

func TestCloudPreorderBridgePullIdempotencyPushAndOfflineRecovery(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "bridge_test.db"))
	if err != nil {
		t.Fatalf("open local store: %v", err)
	}
	defer st.Close()

	prods, err := st.ListProducts(ctx, false)
	if err != nil || len(prods) == 0 {
		t.Fatalf("list local products: %v", err)
	}
	targetProd := prods[0]
	initialStock := targetProd.StockMilli

	// Mock Cloudflare Worker serving one 4G customer preorder and accepting status pushes.
	var mu sync.Mutex
	remoteOrder := domain.Order{
		ID:            901,
		QueueNumber:   "A-901",
		Source:        "PREORDER",
		CustomerName:  "Maria 4G",
		CustomerPhone: "09171234567",
		VehicleTag:    "ABC-1234",
		PickupSlot:    "10:30 AM",
		ClaimCode:     "AG-7788",
		Status:        domain.StatusPreorder,
		PaymentStatus: domain.PaymentUnpaid,
		PaymentMethod: domain.MethodCash,
		Version:       1,
		Items: []domain.OrderItem{
			{
				ProductID:      999, // intentionally different from local ID to prove SKU matching
				SKU:            targetProd.SKU,
				ProductName:    targetProd.Name,
				Unit:           targetProd.Unit,
				Weighted:       targetProd.Weighted,
				UnitPriceCents: targetProd.PriceCents,
				QtyMilli:       1000,
			},
		},
	}

	const expectedPIN = "8899"
	mockCloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Agry-Pin") != expectedPIN {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid pin"}`))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/orders":
			list := []domain.Order{}
			if remoteOrder.Status == domain.StatusPreorder {
				list = append(list, remoteOrder)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": list})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/orders/901":
			_ = json.NewEncoder(w).Encode(remoteOrder)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/orders/901/status":
			var in struct {
				Status          domain.OrderStatus `json:"status"`
				ExpectedVersion int64              `json:"expected_version"`
				Actor           string             `json:"actor"`
				Reason          string             `json:"reason"`
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if !domain.CanTransition(remoteOrder.Status, in.Status) {
				w.WriteHeader(http.StatusConflict)
				return
			}
			remoteOrder.Status = in.Status
			remoteOrder.Version++
			_ = json.NewEncoder(w).Encode(remoteOrder)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/orders/901/pay":
			remoteOrder.PaymentStatus = domain.PaymentPaid
			remoteOrder.Version++
			_ = json.NewEncoder(w).Encode(remoteOrder)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sync/cloud-push":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "products_synced": 1})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockCloud.Close()

	// 1. Configure bridge in SQLite settings.
	if _, err := st.SaveCloudBridgeConfig(ctx, store.CloudBridgeConfig{
		Enabled:     true,
		CloudURL:    mockCloud.URL,
		CloudPIN:    expectedPIN,
		IntervalSec: 10,
	}, false); err != nil {
		t.Fatalf("save bridge config: %v", err)
	}

	broker := events.NewBroker()
	subCh, unsub := broker.Subscribe()
	defer unsub()

	bridge := New(st, broker, nil)

	// 2. First RunOnce pulls remote preorder, reserves stock, and publishes SSE event.
	stSnap := bridge.RunOnce(ctx)
	if stSnap.State != "online" || stSnap.PulledCount != 1 {
		t.Fatalf("expected online + 1 pulled, got %+v", stSnap)
	}
	select {
	case ev := <-subCh:
		if ev.Type != "order.created" {
			t.Fatalf("unexpected SSE event type %q", ev.Type)
		}
	default:
		t.Fatalf("expected order.created SSE broadcast after cloud preorder import")
	}

	// Verify local stock decreased by 1000 milli-units.
	updatedProd, err := st.GetProduct(ctx, targetProd.ID)
	if err != nil {
		t.Fatalf("get local product: %v", err)
	}
	if updatedProd.StockMilli != initialStock-1000 {
		t.Fatalf("expected stock %d, got %d", initialStock-1000, updatedProd.StockMilli)
	}

	// 3. Second RunOnce is 100% idempotent, and picks up post-submit remote GCash payment!
	mu.Lock()
	remoteOrder.PaymentStatus = domain.PaymentPaid
	remoteOrder.PaymentMethod = domain.MethodGCash
	remoteOrder.PaymentRef = "TEST-GCASH-SYNC99"
	mu.Unlock()

	stSnap = bridge.RunOnce(ctx)
	if stSnap.PulledCount != 1 {
		t.Fatalf("expected idempotent PulledCount=1, got %d", stSnap.PulledCount)
	}

	localOrders, err := st.ListCloudImportedOrders(ctx, 10)
	if err != nil || len(localOrders) != 1 {
		t.Fatalf("expected 1 imported local order, got len=%d err=%v", len(localOrders), err)
	}
	lo := localOrders[0]
	if lo.ClaimCode != "AG-7788" || lo.CustomerName != "Maria 4G" {
		t.Fatalf("unexpected imported order fields: %+v", lo)
	}
	if lo.PaymentStatus != domain.PaymentPaid || lo.PaymentRef != "TEST-GCASH-SYNC99" {
		t.Fatalf("expected post-import remote GCash payment to sync locally, got status=%s ref=%q", lo.PaymentStatus, lo.PaymentRef)
	}

	// 4. Advance local order through Cashier -> Packing -> Ready and confirm status pushes via /status to Cloudflare.
	lo, err = st.TransitionOrderStatus(ctx, lo.ID, domain.StatusQueued, lo.Version, "cashier", "")
	if err != nil {
		t.Fatalf("transition to QUEUED: %v", err)
	}
	lo, err = st.TransitionOrderStatus(ctx, lo.ID, domain.StatusPacking, lo.Version, "Packing 1", "")
	if err != nil {
		t.Fatalf("transition to PACKING: %v", err)
	}
	lo, err = st.TransitionOrderStatus(ctx, lo.ID, domain.StatusReady, lo.Version, "Packing 1", "")
	if err != nil {
		t.Fatalf("transition to READY: %v", err)
	}

	stSnap = bridge.RunOnce(ctx)
	if stSnap.PushedCount != 1 {
		t.Fatalf("expected PushedCount=1 after status push, got %+v", stSnap)
	}
	mu.Lock()
	gotRemoteStatus := remoteOrder.Status
	mu.Unlock()
	if gotRemoteStatus != domain.StatusReady {
		t.Fatalf("expected remote Cloudflare preorder status READY, got %q", gotRemoteStatus)
	}

	// 4b. Verify Catalog + GCash QR push up to Cloudflare Worker.
	pushRes, err := bridge.PushCatalogAndQR(ctx)
	if err != nil || pushRes["status"] != "ok" {
		t.Fatalf("PushCatalogAndQR failed: res=%+v err=%v", pushRes, err)
	}

	// 5. Simulate internet outage: bridge marks offline_retrying cleanly without panicking.
	mockCloud.Close()
	stSnap = bridge.RunOnce(ctx)
	if stSnap.State != "offline_retrying" || stSnap.ConsecutiveErr < 1 {
		t.Fatalf("expected offline_retrying on network outage, got %+v", stSnap)
	}
}

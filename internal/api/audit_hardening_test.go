package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Denberg28/Agry/internal/config"
	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/events"
	"github.com/Denberg28/Agry/internal/store"
)

// TestAuditHardeningLANPinGuards verifies H1: when AGRY_LAN_PIN is configured,
// sensitive operational GET routes (/network/*, /cloud-sync/*, /payments/*) require X-Agry-Pin
// while public customer endpoints (/payment-qr, /preorder/catalog) stay accessible.
func TestAuditHardeningLANPinGuards(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "agry.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	srv := NewServer(config.Config{
		ListenAddr: "0.0.0.0:8787",
		LANPin:     "916460",
	}, st, events.NewBroker(), nil)
	ts := httptest.NewServer(srv)
	defer ts.Close()

	protected := []string{
		"/api/v1/network/status",
		"/api/v1/cloud-sync/status",
		"/api/v1/payments/providers",
	}
	for _, path := range protected {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 without PIN on %s, got %d", path, resp.StatusCode)
		}

		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		req.Header.Set("X-Agry-Pin", "916460")
		resp2, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s with PIN: %v", path, err)
		}
		resp2.Body.Close()
		if resp2.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 with valid PIN on %s, got %d", path, resp2.StatusCode)
		}
	}

	// Public customer endpoints must remain accessible without staff PIN
	for _, pub := range []string{"/api/v1/payment-qr", "/api/v1/preorder/catalog", "/api/v1/splash"} {
		resp, err := http.Get(ts.URL + pub)
		if err != nil {
			t.Fatalf("GET public %s: %v", pub, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 on public route %s without PIN, got %d", pub, resp.StatusCode)
		}
	}
}

// TestAuditHardeningConcurrentPreorderOversellGuard verifies that simultaneous
// customer purchases competing for limited inventory never oversell or drive stock negative.
func TestAuditHardeningConcurrentPreorderOversellGuard(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "agry.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	prod, err := st.CreateProduct(ctx, domain.Product{
		SKU:           "TEST-LAST-1",
		Name:          "Limited Harvest Mango",
		Category:      "Fruits",
		Unit:          "kg",
		PriceCents:    15000,
		Weighted:      true,
		StockMilli:    1000, // Only 1.000 kg available
		LowStockMilli: 500,
		Active:        true,
	})
	if err != nil {
		t.Fatalf("create product: %v", err)
	}

	const buyers = 8
	var wg sync.WaitGroup
	var succeeded atomic.Int32
	var outOfStock atomic.Int32

	for i := 0; i < buyers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, created, cErr := st.CreatePreorder(ctx, domain.CreatePreorderInput{
				ClientRequestID: fmt.Sprintf("race-buyer-%d", idx),
				CustomerName:    fmt.Sprintf("Buyer %d", idx),
				Items:           []domain.CreateOrderItemSpec{{ProductID: prod.ID, QtyMilli: 600}},
			})
			if cErr == nil && created {
				succeeded.Add(1)
			} else if cErr != nil {
				outOfStock.Add(1)
			}
		}(i)
	}
	wg.Wait()

	if succeeded.Load() != 1 {
		t.Fatalf("expected exactly 1 buyer to succeed for 1.0kg stock with 0.6kg orders, got %d", succeeded.Load())
	}
	if outOfStock.Load() != buyers-1 {
		t.Fatalf("expected %d out-of-stock rejections, got %d", buyers-1, outOfStock.Load())
	}

	after, err := st.GetProduct(ctx, prod.ID)
	if err != nil {
		t.Fatalf("get product after race: %v", err)
	}
	if after.StockMilli != 400 {
		t.Fatalf("expected exact remaining stock 400 milli (0.400 kg), got %d", after.StockMilli)
	}
}

// TestAuditHardeningIdempotentConcurrentOrders verifies concurrent retries with
// the same client_request_id create exactly one order and deduct stock exactly once.
func TestAuditHardeningIdempotentConcurrentOrders(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "agry.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	srv := NewServer(config.Config{ListenAddr: "127.0.0.1:8787"}, st, events.NewBroker(), nil)
	ts := httptest.NewServer(srv)
	defer ts.Close()

	prods, err := st.ListProducts(context.Background(), false)
	if err != nil || len(prods) == 0 {
		t.Fatalf("list products: %v", err)
	}
	target := prods[0]
	startStock := target.StockMilli

	payload, _ := json.Marshal(map[string]any{
		"client_request_id": "idem-crash-retry-001",
		"lane":              "Lane 1",
		"vehicle_tag":       "ABC-1234",
		"items":             []map[string]any{{"product_id": target.ID, "qty_milli": 2000}},
	})

	const retries = 6
	var wg sync.WaitGroup
	ids := make([]int64, retries)
	for i := 0; i < retries; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			resp, err := http.Post(ts.URL+"/api/v1/orders", "application/json", bytes.NewReader(payload))
			if err != nil {
				t.Errorf("POST /api/v1/orders #%d: %v", idx, err)
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
				t.Errorf("unexpected status #%d: %d", idx, resp.StatusCode)
				return
			}
			var ord domain.Order
			if err := json.NewDecoder(resp.Body).Decode(&ord); err == nil {
				ids[idx] = ord.ID
			}
		}(i)
	}
	wg.Wait()

	firstID := ids[0]
	if firstID <= 0 {
		t.Fatalf("expected valid order ID, got %d", firstID)
	}
	for i, id := range ids {
		if id != firstID {
			t.Fatalf("idempotency violation: retry %d returned order ID %d != %d", i, id, firstID)
		}
	}

	after, err := st.GetProduct(context.Background(), target.ID)
	if err != nil {
		t.Fatalf("get product: %v", err)
	}
	if after.StockMilli != startStock-2000 {
		t.Fatalf("stock deducted more than once: start=%d expected=%d got=%d", startStock, startStock-2000, after.StockMilli)
	}
}

// TestAuditHardeningCloudPreorderPaymentTransitionSignal verifies M1:
// ImportCloudPreorder only sets paymentSynced=true once when payment transitions UNPAID -> PAID.
func TestAuditHardeningCloudPreorderPaymentTransitionSignal(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "agry.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	prods, _ := st.ListProducts(ctx, false)
	remote := domain.Order{
		ID:            901,
		ClaimCode:     "AG-9901",
		CustomerName:  "Maria Clara",
		PaymentStatus: domain.PaymentUnpaid,
		PaymentMethod: domain.MethodGCash,
		Items: []domain.OrderItem{
			{SKU: prods[0].SKU, ProductName: prods[0].Name, Unit: prods[0].Unit, UnitPriceCents: prods[0].PriceCents, QtyMilli: 1000, LineTotalCents: prods[0].PriceCents},
		},
	}

	// 1. Initial pull (UNPAID) -> created=true, paymentSynced=false
	_, created, paySynced, err := st.ImportCloudPreorder(ctx, remote)
	if err != nil || !created || paySynced {
		t.Fatalf("step 1 expected created=true paySynced=false err=nil, got created=%v paySynced=%v err=%v", created, paySynced, err)
	}

	// 2. Remote customer pays -> created=false, paymentSynced=true
	remote.PaymentStatus = domain.PaymentPaid
	remote.PaymentRef = "GCASH-REF-777"
	_, created, paySynced, err = st.ImportCloudPreorder(ctx, remote)
	if err != nil || created || !paySynced {
		t.Fatalf("step 2 expected created=false paySynced=true err=nil, got created=%v paySynced=%v err=%v", created, paySynced, err)
	}

	// 3. Subsequent poll while still PAID -> created=false, paymentSynced=false (no SSE broadcast storm)
	_, created, paySynced, err = st.ImportCloudPreorder(ctx, remote)
	if err != nil || created || paySynced {
		t.Fatalf("step 3 expected created=false paySynced=false err=nil, got created=%v paySynced=%v err=%v", created, paySynced, err)
	}
}

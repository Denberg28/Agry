package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Denberg28/Agry/internal/config"
	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/events"
	"github.com/Denberg28/Agry/internal/store"
	"github.com/Denberg28/Agry/web"
)

func newTestAPIServer(t *testing.T, lanPin string) (*httptest.Server, *store.Store) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "api_test.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := config.Config{
		ListenAddr: "127.0.0.1:0",
		DBPath:     dbPath,
		LANPin:     lanPin,
	}
	broker := events.NewBroker()
	srv := NewServer(cfg, st, broker, nil)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return ts, st
}

func TestEndToEndDriveThruAPIAndInterop(t *testing.T) {
	ts, _ := newTestAPIServer(t, "")

	// 1. Health endpoint confirms WAL durability and starter products.
	resp, err := http.Get(ts.URL + "/api/v1/health")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("health failed: status=%v err=%v", resp, err)
	}
	var health map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&health)
	resp.Body.Close()
	if health["status"] != "ok" {
		t.Fatalf("unexpected health: %+v", health)
	}

	// 2. Fetch catalog and find a weighted produce item.
	resp, err = http.Get(ts.URL + "/api/v1/products")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("list products failed: %v", err)
	}
	var prodResp struct {
		Products []domain.Product `json:"products"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&prodResp)
	resp.Body.Close()
	if len(prodResp.Products) == 0 {
		t.Fatalf("expected seeded products")
	}
	item := prodResp.Products[0]

	// 3. Create order with idempotency key; replay must return HTTP 200 and same ID.
	payload, _ := json.Marshal(domain.CreateOrderInput{
		ClientRequestID: "api-req-01",
		Lane:            "Lane 1",
		VehicleTag:      "Silver SUV XYZ-789",
		Items:           []domain.CreateOrderItemSpec{{ProductID: item.ID, QtyMilli: 1500}},
	})
	resp, err = http.Post(ts.URL+"/api/v1/orders", "application/json", bytes.NewReader(payload))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create order failed: status=%d err=%v", resp.StatusCode, err)
	}
	var ord domain.Order
	_ = json.NewDecoder(resp.Body).Decode(&ord)
	resp.Body.Close()

	resp2, err := http.Post(ts.URL+"/api/v1/orders", "application/json", bytes.NewReader(payload))
	if err != nil || resp2.StatusCode != http.StatusOK {
		t.Fatalf("idempotent replay expected 200, got %d err=%v", resp2.StatusCode, err)
	}
	var ordReplay domain.Order
	_ = json.NewDecoder(resp2.Body).Decode(&ordReplay)
	resp2.Body.Close()
	if ordReplay.ID != ord.ID {
		t.Fatalf("idempotent replay returned different order ID: %d vs %d", ordReplay.ID, ord.ID)
	}

	// 4. Transition to PACKING, adjust actual weighed produce, mark READY, pay & complete.
	postJSON := func(path string, body any, wantStatus int) domain.Order {
		t.Helper()
		b, _ := json.Marshal(body)
		r, err := http.Post(ts.URL+path, "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		defer r.Body.Close()
		if r.StatusCode != wantStatus {
			t.Fatalf("POST %s: want %d got %d", path, wantStatus, r.StatusCode)
		}
		var out domain.Order
		_ = json.NewDecoder(r.Body).Decode(&out)
		return out
	}

	ord = postJSON("/api/v1/orders/1/status", map[string]any{
		"status": "PACKING", "expected_version": ord.Version,
	}, http.StatusOK)

	// Stale version conflict returns 409.
	postJSON("/api/v1/orders/1/status", map[string]any{
		"status": "READY", "expected_version": ord.Version - 1,
	}, http.StatusConflict)

	ord = postJSON("/api/v1/orders/1/items/1/weight", map[string]any{
		"qty_milli": 2000, "expected_version": ord.Version,
	}, http.StatusOK)

	ord = postJSON("/api/v1/orders/1/status", map[string]any{
		"status": "READY", "expected_version": ord.Version,
	}, http.StatusOK)

	ord = postJSON("/api/v1/orders/1/pay", map[string]any{
		"expected_version":      ord.Version,
		"payment_method":        "CASH",
		"amount_tendered_cents": ord.TotalCents + 5000,
		"complete_after_pay":    true,
	}, http.StatusOK)
	if ord.Status != domain.StatusCompleted || ord.ChangeCents != 5000 {
		t.Fatalf("unexpected completed order: %+v", ord)
	}

	// 5. Thermal receipt endpoint returns formatted plain text.
	recResp, err := http.Get(ts.URL + "/api/v1/orders/1/receipt?format=text&width=42")
	if err != nil || recResp.StatusCode != http.StatusOK {
		t.Fatalf("receipt failed: %v", err)
	}
	var recBuf bytes.Buffer
	_, _ = recBuf.ReadFrom(recResp.Body)
	recResp.Body.Close()
	if !strings.Contains(recBuf.String(), "Silver SUV XYZ-789") || !strings.Contains(recBuf.String(), "TOTAL") {
		t.Fatalf("receipt missing expected lines:\n%s", recBuf.String())
	}

	// 6. Catalog CSV export -> admin-authenticated import round-trip.
	csvResp, err := http.Get(ts.URL + "/api/v1/interop/catalog.csv")
	if err != nil || csvResp.StatusCode != http.StatusOK {
		t.Fatalf("catalog csv export failed: %v", err)
	}
	var csvBuf bytes.Buffer
	_, _ = csvBuf.ReadFrom(csvResp.Body)
	csvResp.Body.Close()
	csvData := csvBuf.String() + "HERB-BAS,Fresh Sweet Basil,Vegetables,bundle,45.00,false,25.000,5.000,true\n"

	// Unauthenticated CSV import must be rejected with 401.
	unauthImp, err := http.Post(ts.URL+"/api/v1/interop/catalog.csv", "text/csv", strings.NewReader(csvData))
	if err != nil || unauthImp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated csv import, got %v err=%v", unauthImp, err)
	}
	unauthImp.Body.Close()

	adminToken := loginAndRotateAdminForTest(t, ts.URL, "", "Harvest2026!")
	impReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/interop/catalog.csv", strings.NewReader(csvData))
	impReq.Header.Set("Content-Type", "text/csv")
	impReq.Header.Set("X-Agry-Admin-Token", adminToken)
	impResp, err := http.DefaultClient.Do(impReq)
	if err != nil || impResp.StatusCode != http.StatusOK {
		t.Fatalf("catalog csv import failed: status=%v err=%v", impResp, err)
	}
	impResp.Body.Close()

	// 7. Orders CSV export & ADMIN-authenticated hot SQLite backup download.
	ordCSV, err := http.Get(ts.URL + "/api/v1/interop/orders.csv")
	if err != nil || ordCSV.StatusCode != http.StatusOK {
		t.Fatalf("orders csv failed: %v", err)
	}
	var ordCSVBuf bytes.Buffer
	_, _ = ordCSVBuf.ReadFrom(ordCSV.Body)
	ordCSV.Body.Close()
	if !strings.Contains(ordCSVBuf.String(), "A-001") {
		t.Fatalf("orders CSV missing queue number A-001")
	}

	// Unauthenticated backup download is rejected with 401.
	unauthBk, err := http.Get(ts.URL + "/api/v1/interop/backup.db")
	if err != nil || unauthBk.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated backup.db, got %v err=%v", unauthBk, err)
	}
	unauthBk.Body.Close()

	bkReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/interop/backup.db", nil)
	bkReq.Header.Set("X-Agry-Admin-Token", adminToken)
	bkResp, err := http.DefaultClient.Do(bkReq)
	if err != nil || bkResp.StatusCode != http.StatusOK {
		t.Fatalf("backup download failed: status=%v err=%v", bkResp, err)
	}
	var bkBuf bytes.Buffer
	_, _ = bkBuf.ReadFrom(bkResp.Body)
	bkResp.Body.Close()
	if !strings.HasPrefix(bkBuf.String(), "SQLite format 3") {
		t.Fatalf("backup download is not a valid SQLite 3 database header")
	}
}

func TestLANPinProtection(t *testing.T) {
	ts, _ := newTestAPIServer(t, "4321")

	// Public catalog and zero-PII customer display queue remain accessible without PIN.
	resp, err := http.Get(ts.URL + "/api/v1/products")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET products should work without PIN: %v", err)
	}
	resp.Body.Close()

	dispResp, err := http.Get(ts.URL + "/api/v1/display/queue")
	if err != nil || dispResp.StatusCode != http.StatusOK {
		t.Fatalf("GET display/queue should work without PIN: %v", err)
	}
	dispResp.Body.Close()

	// Sensitive operational GET endpoints (orders, reports) require LAN PIN when configured.
	ordGet, err := http.Get(ts.URL + "/api/v1/orders")
	if err != nil || ordGet.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on GET /api/v1/orders without LAN PIN, got %v err=%v", ordGet, err)
	}
	ordGet.Body.Close()

	// Mutating request without PIN is rejected with 401.
	body := `{"sku":"TST-PIN","name":"Test Ginger","category":"Root Crops","unit":"kg","price_cents":12000,"weighted":true,"stock_milli":10000,"low_stock_milli":2000,"active":true}`
	resp, err = http.Post(ts.URL+"/api/v1/products", "application/json", strings.NewReader(body))
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without LAN PIN, got %d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()

	// Raw SQLite backup download requires both LAN PIN AND rotated ADMIN session.
	resp, err = http.Get(ts.URL + "/api/v1/interop/backup.db")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on backup.db without LAN PIN, got %d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()

	reqBkPinOnly, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/interop/backup.db", nil)
	reqBkPinOnly.Header.Set("X-Agry-Pin", "4321")
	resp, err = http.DefaultClient.Do(reqBkPinOnly)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on backup.db with LAN PIN only (no ADMIN session), got %d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()

	// Mutating product write & backup download with matching X-Agry-Pin AND rotated ADMIN token succeed.
	adminToken := loginAndRotateAdminForTest(t, ts.URL, "4321", "Harvest2026!")

	reqBk, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/interop/backup.db", nil)
	reqBk.Header.Set("X-Agry-Pin", "4321")
	reqBk.Header.Set("X-Agry-Admin-Token", adminToken)
	resp, err = http.DefaultClient.Do(reqBk)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on backup.db with valid LAN PIN + ADMIN token, got %d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/products", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Agry-Pin", "4321")
	req.Header.Set("X-Agry-Admin-Token", adminToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 with valid LAN PIN + admin token, got %d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()
}

func TestSecurityGuards(t *testing.T) {
	ts, _ := newTestAPIServer(t, "")
	body := `{"sku":"TST-SEC","name":"Sec Test","category":"Produce","unit":"kg","price_cents":5000,"weighted":true,"stock_milli":1000,"low_stock_milli":100,"active":true}`

	// Cross-origin Origin header must be blocked with 403.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/products", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin POST, got %d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()

	// Sec-Fetch-Site: cross-site must be blocked with 403.
	req2, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/products", strings.NewReader(body))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err = http.DefaultClient.Do(req2)
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for Sec-Fetch-Site cross-site POST, got %d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()

	// Malformed date query parameters (both raw semicolon and encoded) must be rejected with 400.
	for _, bad := range []string{"2026-12-14%22;evil", "2026-12-14%22%3Bevil", "not-a-date"} {
		resp, err = http.Get(ts.URL + "/api/v1/interop/orders.csv?date=" + bad)
		if err != nil || resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for malformed date query %q, got %d err=%v", bad, resp.StatusCode, err)
		}
		resp.Body.Close()
	}
}

func TestTabletStationRoutesServed(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "tablet_routes.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	uiFS, err := web.StaticFS()
	if err != nil {
		t.Fatalf("load embedded static fs: %v", err)
	}
	srv := NewServer(config.Config{ListenAddr: "127.0.0.1:0", DBPath: dbPath}, st, events.NewBroker(), uiFS)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	for _, tc := range []struct {
		path   string
		marker string
	}{
		{"/packing", `data-station="packing"`},
		{"/pickup", `data-station="pickup"`},
		{"/kiosk", `Self-Order Kiosk`},
		{"/css/tablet.css", `.tablet-bar`},
		{"/css/kiosk.css", `.kiosk-shell`},
		{"/js/tablet-station.js", `AgriTablet`},
		{"/js/kiosk.js", `Pay at Cashier`},
	} {
		resp, err := http.Get(ts.URL + tc.path)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s failed: status=%v err=%v", tc.path, resp, err)
		}
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		resp.Body.Close()
		if !strings.Contains(buf.String(), tc.marker) {
			t.Fatalf("GET %s response missing marker %s", tc.path, tc.marker)
		}
	}
}

func TestBoothNetworkStatusConfigHeartbeatAndQR(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "booth_net.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv := NewServer(config.Config{
		ListenAddr: "127.0.0.1:0",
		DBPath:     dbPath,
		ConfigFile: filepath.Join(t.TempDir(), "agry.config.json"),
	}, st, events.NewBroker(), nil)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	adminToken := loginAndRotateAdminForTest(t, ts.URL, "", "Harvest2026!")

	// 1. Initial GET /api/v1/network/status returns 6 default booth stations (Kiosk + 2 Packing + 3 Pickup).
	resp, err := http.Get(ts.URL + "/api/v1/network/status")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/network/status failed: status=%v err=%v", resp, err)
	}
	var stBody map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&stBody)
	resp.Body.Close()
	if got := int(stBody["total_stations"].(float64)); got != 6 {
		t.Fatalf("expected 6 default booth stations, got %d", got)
	}

	// 2. PUT /api/v1/network/config requires admin/manager and saves Wi-Fi SSID/password + LAN settings.
	cfgJSON := `{"lan_enabled":true,"wifi_ssid":"AgriBooth_5G","wifi_password":"secret-wifi-pass","wifi_security":"WPA","modem_gateway_ip":"192.168.1.1","preferred_hub_ip":"192.168.1.10","lan_port":8787}`
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/network/config", strings.NewReader(cfgJSON))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Agry-Auth-Token", adminToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/v1/network/config failed: status=%v err=%v", resp, err)
	}
	var saved map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&saved)
	resp.Body.Close()
	if saved["wifi_ssid"] != "AgriBooth_5G" || saved["wifi_password_set"] != true {
		t.Fatalf("unexpected saved booth network config: %+v", saved)
	}
	if _, leaked := saved["wifi_password"]; leaked {
		t.Fatalf("raw wifi_password must never be returned in JSON response")
	}

	// 3. POST /api/v1/network/heartbeat marks Packing 1 ONLINE in /api/v1/network/status.
	hbReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/network/heartbeat", strings.NewReader(`{"station_name":"Packing 1","role":"packing","lane":"All"}`))
	hbReq.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(hbReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/network/heartbeat failed: status=%v err=%v", resp, err)
	}
	resp.Body.Close()

	resp, err = http.Get(ts.URL + "/api/v1/network/status")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/network/status after heartbeat failed: status=%v err=%v", resp, err)
	}
	stBody = map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&stBody)
	resp.Body.Close()
	if got := int(stBody["online_stations"].(float64)); got != 1 {
		t.Fatalf("expected 1 online station after heartbeat, got %d", got)
	}

	// 4. Wi-Fi Join QR and Station Pair QRs (including role=kiosk) return valid offline SVG documents.
	for _, qrPath := range []string{
		"/api/v1/network/wifi-qr.svg",
		"/api/v1/network/station-qr.svg?role=kiosk&station=Order+Kiosk+1&lane=Lane+1",
		"/api/v1/network/station-qr.svg?role=pickup&station=Pickup+Lane+1&lane=Lane+1",
	} {
		resp, err = http.Get(ts.URL + qrPath)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s failed: status=%v err=%v", qrPath, resp, err)
		}
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		resp.Body.Close()
		if !strings.Contains(buf.String(), "<svg") {
			t.Fatalf("GET %s expected SVG payload, got %q", qrPath, buf.String())
		}
	}
}

func TestKioskPublicCatalogSecurityAndCashierOnlySyncedPrint(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "kiosk_print.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv := NewServer(config.Config{ListenAddr: "127.0.0.1:0", DBPath: dbPath}, st, events.NewBroker(), nil)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	// 1. Public kiosk/preorder catalog MUST NOT leak internal cost_cents or hold_reason.
	resp, err := http.Get(ts.URL + "/api/v1/preorder/catalog")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/preorder/catalog failed: status=%v err=%v", resp, err)
	}
	var catBody map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&catBody)
	resp.Body.Close()
	prods, ok := catBody["products"].([]any)
	if !ok || len(prods) == 0 {
		t.Fatalf("expected public products in catalog")
	}
	firstProd := prods[0].(map[string]any)
	if _, leaked := firstProd["cost_cents"]; leaked {
		t.Fatalf("public catalog leaked internal cost_cents: %+v", firstProd)
	}
	if _, leaked := firstProd["hold_reason"]; leaked {
		t.Fatalf("public catalog leaked internal hold_reason: %+v", firstProd)
	}
	prodID := int64(firstProd["id"].(float64))

	// 2. Customer self-order kiosk submits order without auth, paying later at Cashier.
	kioskOrderJSON := `{"client_request_id":"kiosk-test-01","customer_name":"Kiosk (Lane 1)","pickup_slot":"Pay at Cashier","payment_preferred":"CASH","notes":"[SELF-ORDER KIOSK]","items":[{"product_id":` + strconv.FormatInt(prodID, 10) + `,"qty_milli":1000}]}`
	resp, err = http.Post(ts.URL+"/api/v1/preorder/orders", "application/json", strings.NewReader(kioskOrderJSON))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("kiosk order submit failed: status=%v err=%v", resp, err)
	}
	var kioskOrd map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&kioskOrd)
	resp.Body.Close()
	orderID := int64(kioskOrd["id"].(float64))

	// 3. Synced receipt endpoint returns both Cashier receipt text and PACKING SECTION watermark copy.
	resp, err = http.Get(ts.URL + "/api/v1/orders/" + strconv.FormatInt(orderID, 10) + "/receipt?width=32")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET receipt failed: status=%v err=%v", resp, err)
	}
	var rcpt map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&rcpt)
	resp.Body.Close()
	packingText, _ := rcpt["packing_text"].(string)
	if !strings.Contains(packingText, "PACKING SECTION COPY") || !strings.Contains(packingText, "[ ]") {
		t.Fatalf("expected PACKING SECTION COPY watermark and checklist, got:\n%s", packingText)
	}

	// 4. Synced ESC/POS binary (?format=escpos&copy=both) includes inverted watermark header.
	resp, err = http.Get(ts.URL + "/api/v1/orders/" + strconv.FormatInt(orderID, 10) + "/receipt?format=escpos&width=32&copy=both")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET escpos both failed: status=%v err=%v", resp, err)
	}
	var escBuf bytes.Buffer
	_, _ = escBuf.ReadFrom(resp.Body)
	resp.Body.Close()
	if !strings.Contains(escBuf.String(), "PACKING SECTION COPY") {
		t.Fatalf("expected PACKING SECTION COPY in synced ESC/POS stream")
	}

	// 5. Remote LAN station print attempt MUST be rejected with 403 Forbidden (Cashier Area Only).
	rr := httptest.NewRecorder()
	remoteReq := httptest.NewRequest(http.MethodPost, "/api/v1/orders/"+strconv.FormatInt(orderID, 10)+"/print", strings.NewReader(`{"copy":"both"}`))
	remoteReq.RemoteAddr = "192.168.1.45:51234"
	remoteReq.Header.Set("Content-Type", "application/json")
	srv.ServeHTTP(rr, remoteReq)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for remote LAN print attempt, got %d body=%s", rr.Code, rr.Body.String())
	}
}

func TestPaymentQREditorAndOnlineTestPaymentLifecycle(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "payment_qr_test.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	staticFS, err := web.StaticFS()
	if err != nil {
		t.Fatalf("web.StaticFS: %v", err)
	}
	srv := NewServer(config.Config{ListenAddr: "127.0.0.1:0", DBPath: dbPath}, st, events.NewBroker(), staticFS)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	adminToken := loginAndRotateAdminForTest(t, ts.URL, "", "Harvest2026!")

	// 1. Public GET /api/v1/payment-qr returns bundled GCash QR defaults, and static JPEG asset is embedded.
	resp, err := http.Get(ts.URL + "/api/v1/payment-qr")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/payment-qr failed: status=%v err=%v", resp, err)
	}
	var qrCfg map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&qrCfg)
	resp.Body.Close()
	if qrCfg["enabled"] != true || qrCfg["test_payment_enabled"] != true {
		t.Fatalf("expected GCash QR and test payment enabled by default: %+v", qrCfg)
	}
	if qrCfg["image_url"] != "/assets/gcash-qr-default.jpg" {
		t.Fatalf("expected default QR image URL, got %v", qrCfg["image_url"])
	}
	if qrCfg["account_name"] != "MA***U D." {
		t.Fatalf("expected default GCash account name, got %v", qrCfg["account_name"])
	}

	assetResp, err := http.Get(ts.URL + "/assets/gcash-qr-default.jpg")
	if err != nil || assetResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /assets/gcash-qr-default.jpg failed: status=%v err=%v", assetResp, err)
	}
	var imgBuf bytes.Buffer
	_, _ = imgBuf.ReadFrom(assetResp.Body)
	assetResp.Body.Close()
	if imgBuf.Len() < 1000 || imgBuf.Bytes()[0] != 0xFF || imgBuf.Bytes()[1] != 0xD8 {
		t.Fatalf("expected embedded JPEG GCash QR asset, got %d bytes", imgBuf.Len())
	}

	// 2. Unauthenticated PUT /api/v1/payment-qr MUST be rejected with 401.
	unauthReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/payment-qr", strings.NewReader(`{"account_name":"Hacker"}`))
	unauthReq.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(unauthReq)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated payment-qr edit, got status=%v err=%v", resp, err)
	}
	resp.Body.Close()

	// 3. Authenticated Admin PUT /api/v1/payment-qr uploads custom data:image/png QR and edits metadata.
	tinyPNG := "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	editBody := `{"enabled":true,"test_payment_enabled":true,"provider_label":"GCash Merchant QR","account_name":"AGRI STORE PH","mobile_mask":"+63 917 555 0100","instructions":"Scan with GCash or InstaPay","custom_qr_data_url":"` + tinyPNG + `"}`
	editReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/payment-qr", strings.NewReader(editBody))
	editReq.Header.Set("Content-Type", "application/json")
	editReq.Header.Set("X-Agry-Auth-Token", adminToken)
	resp, err = http.DefaultClient.Do(editReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/v1/payment-qr failed: status=%v err=%v", resp, err)
	}
	var updatedQR map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&updatedQR)
	resp.Body.Close()
	if updatedQR["account_name"] != "AGRI STORE PH" || updatedQR["has_custom_image"] != true || updatedQR["image_url"] != tinyPNG {
		t.Fatalf("unexpected updated payment QR config: %+v", updatedQR)
	}

	// 4. Online preorder order + tracker-token-gated GCash Test Payment lifecycle.
	resp, err = http.Get(ts.URL + "/api/v1/preorder/catalog")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET preorder catalog failed: status=%v err=%v", resp, err)
	}
	var cat map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&cat)
	resp.Body.Close()
	prodID := int64(cat["products"].([]any)[0].(map[string]any)["id"].(float64))

	orderJSON := `{"client_request_id":"online-gcash-test-01","customer_name":"Maria Online","customer_phone":"09171234567","pickup_slot":"ASAP","payment_preferred":"GCASH","items":[{"product_id":` + strconv.FormatInt(prodID, 10) + `,"qty_milli":1000}]}`
	resp, err = http.Post(ts.URL+"/api/v1/preorder/orders", "application/json", strings.NewReader(orderJSON))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST preorder failed: status=%v err=%v", resp, err)
	}
	var ord map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&ord)
	resp.Body.Close()
	orderID := int64(ord["id"].(float64))
	trackerToken, _ := ord["tracker_token"].(string)
	if trackerToken == "" {
		t.Fatalf("expected non-empty tracker_token for online preorder")
	}

	// 4a. Missing or invalid tracker token MUST fail with 403 Forbidden.
	badPayReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/preorder/orders/"+strconv.FormatInt(orderID, 10)+"/test-pay", strings.NewReader(`{"reference":"TEST-BAD"}`))
	badPayReq.Header.Set("Content-Type", "application/json")
	badPayReq.Header.Set("X-Agry-Tracker-Token", "wrong-token")
	resp, err = http.DefaultClient.Do(badPayReq)
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for invalid tracker_token test-pay, got status=%v err=%v", resp, err)
	}
	resp.Body.Close()

	// 4b. Valid tracker token marks order PAID with TEST-GCASH-... reference.
	okPayReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/preorder/orders/"+strconv.FormatInt(orderID, 10)+"/test-pay", strings.NewReader(`{"reference":"TEST-GCASH-DEMO99"}`))
	okPayReq.Header.Set("Content-Type", "application/json")
	okPayReq.Header.Set("X-Agry-Tracker-Token", trackerToken)
	resp, err = http.DefaultClient.Do(okPayReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("valid test-pay failed: status=%v err=%v", resp, err)
	}
	var paidOrd map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&paidOrd)
	resp.Body.Close()
	if paidOrd["payment_status"] != "PAID" || paidOrd["payment_method"] != "GCASH" {
		t.Fatalf("expected PAID/GCASH after test-pay, got %+v", paidOrd)
	}
	fullOrd, err := st.GetOrder(t.Context(), orderID)
	if err != nil {
		t.Fatalf("st.GetOrder after test-pay: %v", err)
	}
	if !strings.HasPrefix(fullOrd.PaymentRef, "TEST-GCASH-") {
		t.Fatalf("expected TEST-GCASH- prefix on persisted payment_ref, got %q", fullOrd.PaymentRef)
	}

	// 5. Disabling test_payment_enabled blocks subsequent online test-pay calls with 403.
	disableReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/payment-qr", strings.NewReader(`{"enabled":true,"test_payment_enabled":false}`))
	disableReq.Header.Set("Content-Type", "application/json")
	disableReq.Header.Set("X-Agry-Auth-Token", adminToken)
	resp, err = http.DefaultClient.Do(disableReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("disable test_payment_enabled failed: status=%v err=%v", resp, err)
	}
	resp.Body.Close()

	orderJSON2 := `{"client_request_id":"online-gcash-test-02","customer_name":"Pedro Live","pickup_slot":"ASAP","payment_preferred":"GCASH","items":[{"product_id":` + strconv.FormatInt(prodID, 10) + `,"qty_milli":1000}]}`
	resp, err = http.Post(ts.URL+"/api/v1/preorder/orders", "application/json", strings.NewReader(orderJSON2))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST second preorder failed: status=%v err=%v", resp, err)
	}
	var ord2 map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&ord2)
	resp.Body.Close()
	orderID2 := int64(ord2["id"].(float64))
	trackerToken2, _ := ord2["tracker_token"].(string)

	blockedReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/preorder/orders/"+strconv.FormatInt(orderID2, 10)+"/test-pay", strings.NewReader(`{"reference":"TEST-BLOCKED"}`))
	blockedReq.Header.Set("Content-Type", "application/json")
	blockedReq.Header.Set("X-Agry-Tracker-Token", trackerToken2)
	resp, err = http.DefaultClient.Do(blockedReq)
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when test_payment_enabled is false, got status=%v err=%v", resp, err)
	}
	resp.Body.Close()

	// 6. POST /api/v1/payment-qr/reset restores bundled default GCash QR image.
	resetReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/payment-qr/reset", nil)
	resetReq.Header.Set("X-Agry-Auth-Token", adminToken)
	resp, err = http.DefaultClient.Do(resetReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/payment-qr/reset failed: status=%v err=%v", resp, err)
	}
	var resetQR map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&resetQR)
	resp.Body.Close()
	if resetQR["has_custom_image"] != false || resetQR["image_url"] != "/assets/gcash-qr-default.jpg" {
		t.Fatalf("expected default QR image after reset, got %+v", resetQR)
	}
}

func TestSplashConfigAndEditorLifecycle(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "agry-splash.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	staticFS, err := web.StaticFS()
	if err != nil {
		t.Fatalf("web.StaticFS: %v", err)
	}
	srv := NewServer(config.Config{ListenAddr: "127.0.0.1:0", DBPath: dbPath}, st, events.NewBroker(), staticFS)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	adminToken := loginAndRotateAdminForTest(t, ts.URL, "", "Harvest2026!")

	// 1. Public GET /api/v1/splash returns defaults without auth.
	resp, err := http.Get(ts.URL + "/api/v1/splash")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/splash failed: status=%v err=%v", resp, err)
	}
	var sp map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&sp)
	resp.Body.Close()
	if sp["enabled"] != true || sp["has_custom_image"] != false {
		t.Fatalf("unexpected default splash config: %+v", sp)
	}
	if rems, ok := sp["reminders"].([]any); !ok || len(rems) < 2 {
		t.Fatalf("expected default reminders slice, got %+v", sp["reminders"])
	}

	// 2. Unauthenticated PUT /api/v1/splash MUST fail with 401.
	unauthReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/splash", strings.NewReader(`{"title":"Hacked"}`))
	unauthReq.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(unauthReq)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauth splash update, got status=%v err=%v", resp, err)
	}
	resp.Body.Close()

	// 3. Authenticated Admin PUT updates ads, notifications, reminders, and custom PNG banner.
	tinyPNG := "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	updateBody := `{"enabled":true,"badge":"WEEKEND HARVEST","title":"20% Off Benguet Veggies","subtitle":"Fresh morning drop until 5 PM","notification_text":"Lane 2 Express open for GCash orders","reminders":["Bring insulated bag","Check final scale weight at window"],"cta_label":"Shop Promo Now","duration_sec":7,"show_on_online":true,"show_on_kiosk":true,"show_on_staff":false,"custom_image_data_url":"` + tinyPNG + `"}`
	putReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/splash", strings.NewReader(updateBody))
	putReq.Header.Set("Content-Type", "application/json")
	putReq.Header.Set("X-Agry-Auth-Token", adminToken)
	resp, err = http.DefaultClient.Do(putReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/v1/splash failed: status=%v err=%v", resp, err)
	}
	var updated map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&updated)
	resp.Body.Close()
	if updated["badge"] != "WEEKEND HARVEST" || updated["has_custom_image"] != true || updated["show_on_staff"] != false {
		t.Fatalf("unexpected updated splash response: %+v", updated)
	}
	if int(updated["duration_sec"].(float64)) != 7 {
		t.Fatalf("expected duration_sec=7, got %v", updated["duration_sec"])
	}

	// 4. POST /api/v1/splash/reset restores defaults and clears custom banner.
	resetReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/splash/reset", nil)
	resetReq.Header.Set("X-Agry-Auth-Token", adminToken)
	resp, err = http.DefaultClient.Do(resetReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/splash/reset failed: status=%v err=%v", resp, err)
	}
	var resetSp map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&resetSp)
	resp.Body.Close()
	if resetSp["has_custom_image"] != false || resetSp["badge"] != "FRESH HARVEST PROMO" {
		t.Fatalf("expected default splash after reset, got %+v", resetSp)
	}
}

func TestPreorderWalletCheckoutSessionGCashMayaMariBank(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "agry-wallet-checkout.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	staticFS, err := web.StaticFS()
	if err != nil {
		t.Fatalf("web.StaticFS: %v", err)
	}
	srv := NewServer(config.Config{ListenAddr: "127.0.0.1:0", DBPath: dbPath}, st, events.NewBroker(), staticFS)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	// 1. GET /api/v1/payment-qr includes live_gateway capability summary with GCASH, MAYA, MARIBANK.
	resp, err := http.Get(ts.URL + "/api/v1/payment-qr")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/payment-qr failed: status=%v err=%v", resp, err)
	}
	var qrResp map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&qrResp)
	resp.Body.Close()
	gw, ok := qrResp["live_gateway"].(map[string]any)
	if !ok || gw["available"] != false {
		t.Fatalf("expected live_gateway.available=false when no live keys configured, got %+v", qrResp["live_gateway"])
	}

	// 2. Create a customer preorder and test /checkout-session auth + GCASH/MAYA/MARIBANK static_qr fallback.
	prods, err := st.ListProducts(t.Context(), false)
	if err != nil || len(prods) == 0 {
		t.Fatalf("ListProducts: %v", err)
	}
	orderBody := `{"client_request_id":"wallet-chk-01","customer_name":"Ana Buyer","pickup_slot":"ASAP","payment_preferred":"GCASH","items":[{"product_id":` + strconv.FormatInt(prods[0].ID, 10) + `,"qty_milli":1000}]}`
	resp, err = http.Post(ts.URL+"/api/v1/preorder/orders", "application/json", strings.NewReader(orderBody))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST preorder failed: status=%v err=%v", resp, err)
	}
	var ord map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&ord)
	resp.Body.Close()
	oid := int64(ord["id"].(float64))
	tok := ord["tracker_token"].(string)

	// Bad tracker token MUST be rejected with 403.
	badReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/preorder/orders/"+strconv.FormatInt(oid, 10)+"/checkout-session", strings.NewReader(`{"wallet":"MAYA"}`))
	badReq.Header.Set("Content-Type", "application/json")
	badReq.Header.Set("X-Agry-Tracker-Token", "bad-token")
	resp, err = http.DefaultClient.Do(badReq)
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for invalid tracker_token checkout-session, got status=%v err=%v", resp, err)
	}
	resp.Body.Close()

	// Valid tracker token returns static_qr fallback for GCASH, MAYA, and MARIBANK when no live gateway keys are set.
	for _, w := range []string{"GCASH", "MAYA", "MARIBANK"} {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/preorder/orders/"+strconv.FormatInt(oid, 10)+"/checkout-session", strings.NewReader(`{"wallet":"`+w+`","return_url":"https://agry-pos.agridrivethru.workers.dev/preorder?paid=1"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Agry-Tracker-Token", tok)
		resp, err = http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("checkout-session (%s) failed: status=%v err=%v", w, resp, err)
		}
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		if out["mode"] != "static_qr" || out["wallet"] != w || out["qr_image_url"] != "/assets/gcash-qr-default.jpg" {
			t.Fatalf("unexpected checkout-session response for %s: %+v", w, out)
		}
	}
}

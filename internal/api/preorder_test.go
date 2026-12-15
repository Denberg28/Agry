package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Denberg28/Agry/internal/domain"
)

func TestAndroidPreorderFlowSecurityAndQR(t *testing.T) {
	// Enable LAN PIN so we prove Android customers can preorder without staff PIN,
	// while staff operations remain protected by X-Agry-Pin.
	ts, _ := newTestAPIServer(t, "9876")

	// 1. Android customer loads public preorder catalog without PIN.
	resp, err := http.Get(ts.URL + "/api/v1/preorder/catalog")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET preorder catalog failed: status=%v err=%v", resp, err)
	}
	var cat struct {
		PreordersEnabled bool             `json:"preorders_enabled"`
		PickupSlots      []string         `json:"pickup_slots"`
		Products         []domain.Product `json:"products"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&cat)
	resp.Body.Close()
	if !cat.PreordersEnabled || len(cat.Products) == 0 || len(cat.PickupSlots) == 0 {
		t.Fatalf("unexpected preorder catalog: enabled=%v prods=%d slots=%d", cat.PreordersEnabled, len(cat.Products), len(cat.PickupSlots))
	}

	// 2. Android customer submits a preorder WITHOUT staff LAN PIN.
	body, _ := json.Marshal(domain.CreatePreorderInput{
		ClientRequestID:  "android-pre-001",
		CustomerName:     "Maria Santos",
		CustomerPhone:    "09171234567",
		VehicleTag:       "Blue Vios • NGA-102",
		PickupSlot:       "In 15 mins",
		PaymentPreferred: "EWALLET",
		Notes:            "ripe mangoes please",
		Items:            []domain.CreateOrderItemSpec{{ProductID: cat.Products[0].ID, QtyMilli: 2000}},
	})
	resp, err = http.Post(ts.URL+"/api/v1/preorder/orders", "application/json", bytes.NewReader(body))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST preorder failed: status=%d err=%v", resp.StatusCode, err)
	}
	var track domain.PreorderTrackView
	_ = json.NewDecoder(resp.Body).Decode(&track)
	resp.Body.Close()
	if track.Status != domain.StatusPreorder || !strings.HasPrefix(track.ClaimCode, "AG-") || track.TrackerToken == "" {
		t.Fatalf("unexpected preorder response: %+v", track)
	}

	// 3. Tracking without token or wrong token must be rejected with 403.
	resp, err = http.Get(ts.URL + "/api/v1/preorder/orders/1?token=wrong-token")
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for invalid tracker token, got %d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()

	// 4. Tracking with valid private token succeeds.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/preorder/orders/1", nil)
	req.Header.Set("X-Agry-Tracker-Token", track.TrackerToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with valid tracker token, got %d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()

	// 5. Windows staff accepts preorder (PREORDER -> QUEUED) using staff LAN PIN.
	acceptBody := `{"status":"QUEUED","expected_version":1,"actor":"preorder-desk"}`
	reqAcc, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/orders/1/status", strings.NewReader(acceptBody))
	reqAcc.Header.Set("Content-Type", "application/json")
	reqAcc.Header.Set("X-Agry-Pin", "9876")
	resp, err = http.DefaultClient.Do(reqAcc)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("staff accept preorder failed: status=%d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()

	// 6. Customer tracker now reflects accepted QUEUED status.
	req2, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/preorder/orders/1", nil)
	req2.Header.Set("X-Agry-Tracker-Token", track.TrackerToken)
	resp, err = http.DefaultClient.Do(req2)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("tracker refresh failed: %v", err)
	}
	var updated domain.PreorderTrackView
	_ = json.NewDecoder(resp.Body).Decode(&updated)
	resp.Body.Close()
	if updated.Status != domain.StatusQueued {
		t.Fatalf("expected tracker status QUEUED, got %s", updated.Status)
	}

	// 7. Offline SVG QR code endpoint returns valid SVG XML.
	qrResp, err := http.Get(ts.URL + "/api/v1/interop/preorder-qr.svg")
	if err != nil || qrResp.StatusCode != http.StatusOK {
		t.Fatalf("QR endpoint failed: status=%v err=%v", qrResp, err)
	}
	var qrBuf bytes.Buffer
	_, _ = qrBuf.ReadFrom(qrResp.Body)
	qrResp.Body.Close()
	if !strings.Contains(qrBuf.String(), "<svg") || !strings.Contains(qrBuf.String(), "#0b3321") {
		t.Fatalf("unexpected QR SVG output: %s", qrBuf.String()[:min(120, qrBuf.Len())])
	}

	// 8. Rate limiter returns 429 Too Many Requests after burst threshold (> 10/min).
	hit429 := false
	for i := 0; i < 12; i++ {
		r, err := http.Post(ts.URL+"/api/v1/preorder/orders", "application/json", strings.NewReader(`{"customer_name":"Burst","items":[]}`))
		if err != nil {
			t.Fatalf("burst req %d: %v", i, err)
		}
		r.Body.Close()
		if r.StatusCode == http.StatusTooManyRequests {
			hit429 = true
			break
		}
	}
	if !hit429 {
		t.Fatalf("expected 429 Too Many Requests under preorder burst")
	}
}

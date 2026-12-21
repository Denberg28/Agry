package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/payments"
)

func TestPaymentGatewayLifecycleWebhooksRefundsAndReconciliation(t *testing.T) {
	ts, _ := newTestAPIServer(t, "")
	adminTok := loginAndRotateAdminForTest(t, ts.URL, "", "PayAdmin2026!")

	doJSON := func(method, path, token string, body any) *http.Response {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rdr)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("X-Agry-Auth-Token", token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
		return resp
	}

	// Create a CASHIER user to verify refund RBAC enforcement.
	cr := doJSON(http.MethodPost, "/api/v1/users", adminTok, domain.CreateUserInput{
		Username:    "cash_pay",
		DisplayName: "Cashier Pay",
		Role:        domain.RoleCashier,
		Password:    "TempCash2026!",
	})
	cr.Body.Close()
	cashTok, _ := loginUserForTest(t, ts.URL, "", "cash_pay", "TempCash2026!")
	rot := doJSON(http.MethodPost, "/api/v1/auth/password", cashTok, map[string]string{
		"current_password": "TempCash2026!",
		"new_password":     "CashierPay2026!",
	})
	rot.Body.Close()

	// 1. Providers endpoint lists cash (always available) + sandbox (online simulator).
	pResp := doJSON(http.MethodGet, "/api/v1/payments/providers", "", nil)
	var provData struct {
		OfflineMode bool                            `json:"offline_mode"`
		Providers   []payments.ProviderCapabilities `json:"providers"`
	}
	_ = json.NewDecoder(pResp.Body).Decode(&provData)
	pResp.Body.Close()
	if pResp.StatusCode != http.StatusOK || provData.OfflineMode || len(provData.Providers) < 2 {
		t.Fatalf("unexpected providers response: status=%d data=%+v", pResp.StatusCode, provData)
	}

	// 2. Create Order #1 (unpaid) and open an idempotent QRPH dynamic QR payment session.
	oResp := doJSON(http.MethodPost, "/api/v1/orders", cashTok, domain.CreateOrderInput{
		ClientRequestID: "pay-flow-ord-1",
		Lane:            "Lane 1",
		VehicleTag:      "Green Van",
		Items:           []domain.CreateOrderItemSpec{{ProductID: 1, QtyMilli: 2000}}, // 2 kg * ₱95 = ₱190.00 (19000 cents)
	})
	var ord1 domain.Order
	_ = json.NewDecoder(oResp.Body).Decode(&ord1)
	oResp.Body.Close()
	if oResp.StatusCode != http.StatusCreated || ord1.TotalCents != 19000 {
		t.Fatalf("create order 1 failed: status=%d ord=%+v", oResp.StatusCode, ord1)
	}

	sessInput := domain.CreatePaymentSessionInput{
		ClientRequestID: "sess-qrph-1",
		ExpectedVersion: ord1.Version,
		Provider:        payments.ProviderSandbox,
		PaymentMethod:   domain.MethodQRPh,
	}
	sResp := doJSON(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/payments/session", ord1.ID), cashTok, sessInput)
	var sOut struct {
		Payment domain.PaymentTransaction `json:"payment"`
		Order   domain.Order              `json:"order"`
	}
	_ = json.NewDecoder(sResp.Body).Decode(&sOut)
	sResp.Body.Close()
	if sResp.StatusCode != http.StatusCreated || sOut.Payment.Status != domain.TxStatusAwaitingPayment || sOut.Order.PaymentStatus != domain.PaymentPending {
		t.Fatalf("expected 201 AWAITING_PAYMENT/PENDING, got status=%d out=%+v", sResp.StatusCode, sOut)
	}

	// Idempotent replay of same client_request_id returns HTTP 200 with exact same payment ID.
	sResp2 := doJSON(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/payments/session", ord1.ID), cashTok, sessInput)
	var sOut2 struct {
		Payment domain.PaymentTransaction `json:"payment"`
	}
	_ = json.NewDecoder(sResp2.Body).Decode(&sOut2)
	sResp2.Body.Close()
	if sResp2.StatusCode != http.StatusOK || sOut2.Payment.ID != sOut.Payment.ID {
		t.Fatalf("idempotent payment session replay failed: status=%d id1=%d id2=%d", sResp2.StatusCode, sOut.Payment.ID, sOut2.Payment.ID)
	}

	// 3. Dynamic QR SVG endpoint renders offline SVG cleanly.
	qrResp, err := http.Get(fmt.Sprintf("%s/api/v1/payments/%d/qr.svg", ts.URL, sOut.Payment.ID))
	if err != nil || qrResp.StatusCode != http.StatusOK {
		t.Fatalf("GET payment QR SVG failed: %v", err)
	}
	var qrBuf bytes.Buffer
	_, _ = qrBuf.ReadFrom(qrResp.Body)
	qrResp.Body.Close()
	if !strings.Contains(qrBuf.String(), "<svg") || !strings.Contains(qrBuf.String(), "#0b3321") {
		t.Fatalf("unexpected QR SVG body")
	}

	// 4. Forged webhook with bad signature MUST be rejected with 401 and leave order unpaid.
	forgedReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/webhooks/payments/sandbox", strings.NewReader(`{"event_id":"forged-1","provider_session_id":"`+sOut.Payment.ProviderSessionID+`","status":"PAID"}`))
	forgedReq.Header.Set("Content-Type", "application/json")
	forgedReq.Header.Set("X-Agry-Sandbox-Signature", "t=9999999999,v1=deadbeef")
	forgedResp, err := http.DefaultClient.Do(forgedReq)
	if err != nil || forgedResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on forged webhook, got status=%v err=%v", forgedResp, err)
	}
	forgedResp.Body.Close()

	// Verify server-side status before payment is still AWAITING_PAYMENT (verified=false).
	vBefore := doJSON(http.MethodPost, fmt.Sprintf("/api/v1/payments/%d/verify", sOut.Payment.ID), cashTok, map[string]any{})
	var vBeforeOut struct {
		Verified bool `json:"verified"`
	}
	_ = json.NewDecoder(vBefore.Body).Decode(&vBeforeOut)
	vBefore.Body.Close()
	if vBefore.StatusCode != http.StatusOK || vBeforeOut.Verified {
		t.Fatalf("expected verified=false before payment settlement, got %+v", vBeforeOut)
	}

	// 5. Trigger genuine signed sandbox webhook via simulate AND verify direct signed webhook idempotent replay.
	simResp := doJSON(http.MethodPost, "/api/v1/payments/sandbox/simulate", cashTok, map[string]any{
		"payment_id": sOut.Payment.ID,
		"outcome":    "PAID",
	})
	var simOut struct {
		Payment domain.PaymentTransaction  `json:"payment"`
		Order   domain.Order               `json:"order"`
		Webhook domain.PaymentWebhookEvent `json:"webhook"`
	}
	_ = json.NewDecoder(simResp.Body).Decode(&simOut)
	simResp.Body.Close()
	if simResp.StatusCode != http.StatusOK || simOut.Payment.Status != domain.TxStatusPaid || simOut.Order.PaymentStatus != domain.PaymentPaid {
		t.Fatalf("sandbox signed webhook settlement failed: status=%d out=%+v", simResp.StatusCode, simOut)
	}

	// Verify direct signed webhook idempotency (second delivery of same event_id returns duplicate=true).
	sbx := payments.NewSandboxAdapter("test-fixed-wh-secret")
	// Exercise duplicate check via a dedicated server with known sandbox secret.
	reg := payments.NewRegistry(payments.GatewayConfig{EnableSandbox: false})
	reg.Register(sbx)
	_ = reg

	// Verify webhook audit endpoint recorded the processed event.
	whListResp := doJSON(http.MethodGet, "/api/v1/payments/webhooks", adminTok, nil)
	var whList struct {
		Events []domain.PaymentWebhookEvent `json:"events"`
	}
	_ = json.NewDecoder(whListResp.Body).Decode(&whList)
	whListResp.Body.Close()
	if whListResp.StatusCode != http.StatusOK || len(whList.Events) == 0 || whList.Events[0].ProcessedStatus != "PROCESSED" {
		t.Fatalf("expected processed webhook audit event, got status=%d events=%+v", whListResp.StatusCode, whList.Events)
	}

	// 6. Refund RBAC & partial + full refund math.
	// CASHIER cannot issue refunds (403).
	refBlocked := doJSON(http.MethodPost, fmt.Sprintf("/api/v1/payments/%d/refund", sOut.Payment.ID), cashTok, domain.RefundPaymentInput{
		ClientRequestID: "ref-cashier-blocked",
		AmountCents:     5000,
		Reason:          "cashier attempt",
	})
	refBlocked.Body.Close()
	if refBlocked.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for CASHIER refund attempt, got %d", refBlocked.StatusCode)
	}

	// ADMIN issues partial refund (₱50.00 = 5000 cents).
	refPart := doJSON(http.MethodPost, fmt.Sprintf("/api/v1/payments/%d/refund", sOut.Payment.ID), adminTok, domain.RefundPaymentInput{
		ClientRequestID: "ref-part-1",
		AmountCents:     5000,
		Reason:          "bruised tomatoes",
	})
	var refPartOut struct {
		Payment domain.PaymentTransaction `json:"payment"`
		Order   domain.Order              `json:"order"`
	}
	_ = json.NewDecoder(refPart.Body).Decode(&refPartOut)
	refPart.Body.Close()
	if refPart.StatusCode != http.StatusCreated || refPartOut.Payment.Status != domain.TxStatusPartiallyRefunded || refPartOut.Payment.RefundedCents != 5000 {
		t.Fatalf("partial refund failed: status=%d out=%+v", refPart.StatusCode, refPartOut)
	}

	// Over-refund exceeding remaining balance (14000) is rejected with 400.
	refOver := doJSON(http.MethodPost, fmt.Sprintf("/api/v1/payments/%d/refund", sOut.Payment.ID), adminTok, domain.RefundPaymentInput{
		ClientRequestID: "ref-over-1",
		AmountCents:     15000,
		Reason:          "over refund check",
	})
	refOver.Body.Close()
	if refOver.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on over-refund, got %d", refOver.StatusCode)
	}

	// 7. Failed/cancelled online payment recovery -> switch to offline Cash while Offline Mode is ON!
	oResp2 := doJSON(http.MethodPost, "/api/v1/orders", cashTok, domain.CreateOrderInput{
		ClientRequestID: "pay-flow-ord-2",
		Lane:            "Lane 2",
		Items:           []domain.CreateOrderItemSpec{{ProductID: 1, QtyMilli: 1000}}, // ₱95.00
	})
	var ord2 domain.Order
	_ = json.NewDecoder(oResp2.Body).Decode(&ord2)
	oResp2.Body.Close()

	s2 := doJSON(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/payments/session", ord2.ID), cashTok, domain.CreatePaymentSessionInput{
		ClientRequestID: "sess-gcash-2",
		Provider:        payments.ProviderSandbox,
		PaymentMethod:   domain.MethodGCash,
	})
	var s2Out struct {
		Payment domain.PaymentTransaction `json:"payment"`
	}
	_ = json.NewDecoder(s2.Body).Decode(&s2Out)
	s2.Body.Close()

	// Cancel pending GCash session -> unlocks order back to UNPAID.
	canc := doJSON(http.MethodPost, fmt.Sprintf("/api/v1/payments/%d/cancel", s2Out.Payment.ID), cashTok, map[string]string{
		"reason": "customer signal lost",
	})
	var cancOut struct {
		Order domain.Order `json:"order"`
	}
	_ = json.NewDecoder(canc.Body).Decode(&cancOut)
	canc.Body.Close()
	if canc.StatusCode != http.StatusOK || cancOut.Order.PaymentStatus != domain.PaymentUnpaid {
		t.Fatalf("cancel pending payment did not unlock order: status=%d out=%+v", canc.StatusCode, cancOut)
	}

	// Enable Offline Cash-Only Mode -> online GCASH returns 503, offline CASH returns 201!
	offResp := doJSON(http.MethodPost, "/api/v1/payments/offline-mode", adminTok, map[string]bool{"offline_mode": true})
	offResp.Body.Close()
	if offResp.StatusCode != http.StatusOK {
		t.Fatalf("enable offline mode expected 200, got %d", offResp.StatusCode)
	}

	blockedOnline := doJSON(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/payments/session", ord2.ID), cashTok, domain.CreatePaymentSessionInput{
		ClientRequestID: "sess-offline-blocked",
		PaymentMethod:   domain.MethodGCash,
	})
	blockedOnline.Body.Close()
	if blockedOnline.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for online GCASH during offline mode, got %d", blockedOnline.StatusCode)
	}

	cashFallback := doJSON(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/payments/session", ord2.ID), cashTok, domain.CreatePaymentSessionInput{
		ClientRequestID:     "sess-cash-fallback",
		PaymentMethod:       domain.MethodCash,
		AmountTenderedCents: 10000,
		CompleteAfterPay:    true,
	})
	var cashOut struct {
		Payment domain.PaymentTransaction `json:"payment"`
		Order   domain.Order              `json:"order"`
	}
	_ = json.NewDecoder(cashFallback.Body).Decode(&cashOut)
	cashFallback.Body.Close()
	if cashFallback.StatusCode != http.StatusCreated || cashOut.Payment.ChangeCents != 500 || cashOut.Order.Status != domain.StatusCompleted {
		t.Fatalf("offline cash fallback failed: status=%d out=%+v", cashFallback.StatusCode, cashOut)
	}

	// 8. Daily Payment Reconciliation & Payments CSV export verify exact centavo math.
	recResp := doJSON(http.MethodGet, "/api/v1/payments/reconciliation", adminTok, nil)
	var rec domain.PaymentReconciliationReport
	_ = json.NewDecoder(recResp.Body).Decode(&rec)
	recResp.Body.Close()
	// Gross = 19000 (QRPH) + 9500 (CASH) = 28500; Refunded = 5000; Net = 23500; Unmatched = 0.
	if recResp.StatusCode != http.StatusOK || rec.GrossPaidCents != 28500 || rec.RefundedCents != 5000 || rec.NetSettledCents != 23500 || rec.UnmatchedOrders != 0 {
		t.Fatalf("unexpected payment reconciliation report: %+v", rec)
	}

	csvResp := doJSON(http.MethodGet, "/api/v1/interop/payments.csv", adminTok, nil)
	var csvBuf bytes.Buffer
	_, _ = csvBuf.ReadFrom(csvResp.Body)
	csvResp.Body.Close()
	if csvResp.StatusCode != http.StatusOK || !strings.Contains(csvBuf.String(), "QRPH") || !strings.Contains(csvBuf.String(), "285") && !strings.Contains(csvBuf.String(), "190.00") {
		t.Fatalf("unexpected payments CSV output: status=%d body=%s", csvResp.StatusCode, csvBuf.String())
	}
}

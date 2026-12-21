package payments

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
)

func TestPayMongoAdapterHTTPAndSignedWebhook(t *testing.T) {
	mockGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/checkout_sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"id": "cs_test_12345",
					"attributes": map[string]any{
						"checkout_url":     "https://checkout.paymongo.com/cs_test_12345",
						"reference_number": "AGRY-PM-REF-1",
						"qr_code":          "00020101021226370011ph.ppmi.p2m...",
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/checkout_sessions/cs_test_12345":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"id": "cs_test_12345",
					"attributes": map[string]any{
						"status":           "paid",
						"reference_number": "AGRY-PM-REF-1",
						"payments": []map[string]any{
							{
								"id": "pay_pm_999",
								"attributes": map[string]any{
									"status":  "paid",
									"amount":  19000,
									"paid_at": time.Now().UTC().Unix(),
								},
							},
						},
					},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/refunds":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"id":         "ref_pm_777",
					"attributes": map[string]any{"status": "succeeded"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockGW.Close()

	whSecret := "whsk_test_agry_secret_2026"
	pm := NewPayMongoAdapter("sk_test_key_123", whSecret, mockGW.URL)

	ctx := context.Background()
	sess, err := pm.CreateSession(ctx, CreateSessionRequest{
		IdempotencyKey: "pm-idem-1",
		OrderID:        1,
		QueueNumber:    "A-001",
		AmountCents:    19000,
		Currency:       "PHP",
		PaymentMethod:  domain.MethodQRPh,
	})
	if err != nil {
		t.Fatalf("PayMongo CreateSession failed: %v", err)
	}
	if sess.ProviderSessionID != "cs_test_12345" || sess.QRPayload == "" {
		t.Fatalf("unexpected PayMongo session result: %+v", sess)
	}

	ver, err := pm.VerifyPayment(ctx, domain.PaymentTransaction{
		ProviderSessionID: sess.ProviderSessionID,
		AmountCents:       19000,
	})
	if err != nil || ver.Status != domain.TxStatusPaid || ver.ProviderPaymentID != "pay_pm_999" {
		t.Fatalf("unexpected PayMongo verify result: %+v err=%v", ver, err)
	}

	// Valid Paymongo-Signature passes; tampered or stale timestamp fails with ErrInvalidSignature.
	raw := []byte(`{"data":{"id":"evt_pm_1","attributes":{"type":"checkout_session.payment.paid","data":{"id":"cs_test_12345","attributes":{"reference_number":"AGRY-PM-REF-1","amount":19000,"payments":[{"id":"pay_pm_999","attributes":{"amount":19000}}]}}}}}`)
	nowTS := strconv.FormatInt(time.Now().UTC().Unix(), 10)
	sig := computeHMACSHA256Hex(whSecret, nowTS+"."+string(raw))
	hdrs := http.Header{}
	hdrs.Set("Paymongo-Signature", fmt.Sprintf("t=%s,te=%s,li=", nowTS, sig))

	ev, err := pm.VerifyAndParseWebhook(ctx, hdrs, raw)
	if err != nil || ev.EventID != "evt_pm_1" || ev.Status != domain.TxStatusPaid {
		t.Fatalf("valid PayMongo webhook failed: %+v err=%v", ev, err)
	}

	badHdrs := http.Header{}
	badHdrs.Set("Paymongo-Signature", fmt.Sprintf("t=%s,te=deadbeef,li=", nowTS))
	if _, err := pm.VerifyAndParseWebhook(ctx, badHdrs, raw); err == nil {
		t.Fatalf("expected invalid PayMongo signature to be rejected")
	}

	staleTS := strconv.FormatInt(time.Now().UTC().Add(-15*time.Minute).Unix(), 10)
	staleSig := computeHMACSHA256Hex(whSecret, staleTS+"."+string(raw))
	staleHdrs := http.Header{}
	staleHdrs.Set("Paymongo-Signature", fmt.Sprintf("t=%s,te=%s,li=", staleTS, staleSig))
	if _, err := pm.VerifyAndParseWebhook(ctx, staleHdrs, raw); err == nil {
		t.Fatalf("expected stale timestamp outside replay window to be rejected")
	}

	ref, err := pm.RefundPayment(ctx, RefundRequest{
		IdempotencyKey:    "pm-ref-1",
		ProviderPaymentID: "pay_pm_999",
		AmountCents:       5000,
		Currency:          "PHP",
		Reason:            "damaged mango",
	})
	if err != nil || ref.ProviderRefundID != "ref_pm_777" {
		t.Fatalf("PayMongo RefundPayment failed: %+v err=%v", ref, err)
	}
}

func TestMayaXenditWebhooksAndOfflineModeIsolation(t *testing.T) {
	ctx := context.Background()

	// Maya HMAC-SHA256 webhook verification
	maya := NewMayaAdapter("pk-test", "sk-test", "maya-secret-99", "")
	mayaBody := []byte(`{"id":"maya_pay_1","checkoutId":"maya_chk_1","requestReferenceNumber":"REF-M1","status":"PAYMENT_SUCCESS","isPaid":true}`)
	mHdrs := http.Header{}
	mHdrs.Set("X-Maya-Signature", computeHMACSHA256Hex("maya-secret-99", string(mayaBody)))
	mEv, err := maya.VerifyAndParseWebhook(ctx, mHdrs, mayaBody)
	if err != nil || mEv.Status != domain.TxStatusPaid {
		t.Fatalf("Maya webhook verify failed: %+v err=%v", mEv, err)
	}
	mHdrs.Set("X-Maya-Signature", "forged")
	if _, err := maya.VerifyAndParseWebhook(ctx, mHdrs, mayaBody); err == nil {
		t.Fatalf("expected forged Maya signature to fail")
	}

	// Xendit callback token verification
	xendit := NewXenditAdapter("xnd_development_123", "xendit-cb-tok-88", "")
	xBody := []byte(`{"id":"inv_xd_1","external_id":"REF-X1","status":"PAID","payment_id":"pay_xd_1"}`)
	xHdrs := http.Header{}
	xHdrs.Set("X-Callback-Token", "xendit-cb-tok-88")
	xEv, err := xendit.VerifyAndParseWebhook(ctx, xHdrs, xBody)
	if err != nil || xEv.Status != domain.TxStatusPaid {
		t.Fatalf("Xendit webhook verify failed: %+v err=%v", xEv, err)
	}
	xHdrs.Set("X-Callback-Token", "wrong-token")
	if _, err := xendit.VerifyAndParseWebhook(ctx, xHdrs, xBody); err == nil {
		t.Fatalf("expected invalid Xendit callback token to fail")
	}

	// Registry offline mode disables online providers while preserving offline Cash.
	reg := NewRegistry(GatewayConfig{EnableSandbox: true})
	if _, err := reg.Resolve("", domain.MethodQRPh); err != nil {
		t.Fatalf("expected QRPH to resolve to sandbox while online: %v", err)
	}
	reg.SetOfflineMode(true)
	if _, err := reg.Resolve("", domain.MethodQRPh); err == nil {
		t.Fatalf("expected QRPH to fail while offline mode is active")
	}
	cashProv, err := reg.Resolve("", domain.MethodCash)
	if err != nil || cashProv.Name() != ProviderCash {
		t.Fatalf("expected CASH to remain available offline: prov=%v err=%v", cashProv, err)
	}
}

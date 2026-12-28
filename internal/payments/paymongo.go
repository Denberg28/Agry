package payments

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
)

// PayMongoAdapter implements the Provider interface for PayMongo (GCash, QR Ph, Card, GrabPay/Maya).
// Credentials are supplied strictly via environment variables (AGRY_PAYMONGO_SECRET_KEY,
// AGRY_PAYMONGO_WEBHOOK_SECRET). Never accepts or stores raw card numbers or CVVs.
type PayMongoAdapter struct {
	secretKey     string
	webhookSecret string
	apiBase       string
	httpClient    *http.Client
}

func NewPayMongoAdapter(secretKey, webhookSecret, apiBase string) *PayMongoAdapter {
	base := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if base == "" {
		base = "https://api.paymongo.com"
	}
	return &PayMongoAdapter{
		secretKey:     strings.TrimSpace(secretKey),
		webhookSecret: strings.TrimSpace(webhookSecret),
		apiBase:       base,
		httpClient:    &http.Client{Timeout: 12 * time.Second},
	}
}

func (p *PayMongoAdapter) Name() string {
	return ProviderPayMongo
}

func (p *PayMongoAdapter) Capabilities(offlineMode bool) ProviderCapabilities {
	configured := p.secretKey != ""
	available := configured && !offlineMode
	msg := "Ready (live/test API key configured)"
	if !configured {
		msg = "Not configured (set AGRY_PAYMONGO_SECRET_KEY)"
	} else if offlineMode {
		msg = "Disabled while offline mode is active"
	}
	return ProviderCapabilities{
		Name:             ProviderPayMongo,
		DisplayName:      "PayMongo (QR Ph / GCash / Card)",
		Online:           true,
		Sandbox:          strings.HasPrefix(p.secretKey, "sk_test_"),
		Configured:       configured,
		Available:        available,
		StatusMessage:    msg,
		SupportedMethods: []string{domain.MethodQRPh, domain.MethodGCash, domain.MethodCard, domain.MethodEWallet},
		SupportsQR:       true,
		SupportsRefunds:  true,
		SupportsWebhooks: p.webhookSecret != "",
	}
}

func (p *PayMongoAdapter) authHeader() string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(p.secretKey+":"))
}

func mapPayMongoMethod(method string) []string {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case domain.MethodGCash:
		return []string{"gcash"}
	case domain.MethodQRPh:
		return []string{"qrph"}
	case domain.MethodCard:
		return []string{"card"}
	case domain.MethodEWallet:
		return []string{"gcash", "paymaya", "qrph"}
	default:
		return []string{"qrph", "gcash", "card"}
	}
}

func (p *PayMongoAdapter) CreateSession(ctx context.Context, req CreateSessionRequest) (CreateSessionResult, error) {
	if p.secretKey == "" {
		return CreateSessionResult{}, fmt.Errorf("%w: PayMongo secret key not configured", domain.ErrPaymentUnavailable)
	}
	ref := fmt.Sprintf("AGRY-PM-%d-%s", req.OrderID, randomHex(4))
	currency := strings.ToUpper(strings.TrimSpace(req.Currency))
	if currency == "" {
		currency = "PHP"
	}
	desc := req.Description
	if desc == "" {
		desc = fmt.Sprintf("Agry Order %s", req.QueueNumber)
	}

	attrs := map[string]any{
		"send_email_receipt":   false,
		"show_description":     true,
		"show_line_items":      true,
		"description":          desc,
		"reference_number":     ref,
		"payment_method_types": mapPayMongoMethod(req.PaymentMethod),
		"line_items": []map[string]any{
			{
				"currency": currency,
				"amount":   req.AmountCents,
				"name":     desc,
				"quantity": 1,
			},
		},
	}
	if ret := strings.TrimSpace(req.ReturnURL); ret != "" {
		attrs["success_url"] = ret
		attrs["cancel_url"] = ret
	}
	body := map[string]any{
		"data": map[string]any{
			"attributes": attrs,
		},
	}
	raw, _ := json.Marshal(body)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.apiBase+"/v1/checkout_sessions", bytes.NewReader(raw))
	if err != nil {
		return CreateSessionResult{}, err
	}
	httpReq.Header.Set("Authorization", p.authHeader())
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	if req.IdempotencyKey != "" {
		httpReq.Header.Set("Idempotency-Key", req.IdempotencyKey)
	}

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return CreateSessionResult{}, fmt.Errorf("%w: PayMongo unreachable: %v", domain.ErrPaymentUnavailable, err)
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return CreateSessionResult{}, fmt.Errorf("%w: PayMongo create session HTTP %d", domain.ErrPaymentUnavailable, resp.StatusCode)
	}

	var out struct {
		Data struct {
			ID         string `json:"id"`
			Attributes struct {
				CheckoutURL     string `json:"checkout_url"`
				ReferenceNumber string `json:"reference_number"`
				QRCode          string `json:"qr_code"`
			} `json:"attributes"`
		} `json:"data"`
	}
	if err := json.Unmarshal(respBytes, &out); err != nil || out.Data.ID == "" {
		return CreateSessionResult{}, fmt.Errorf("%w: malformed PayMongo checkout response", domain.ErrPaymentUnavailable)
	}

	qr := strings.TrimSpace(out.Data.Attributes.QRCode)
	if qr == "" {
		qr = strings.TrimSpace(out.Data.Attributes.CheckoutURL)
	}
	if out.Data.Attributes.ReferenceNumber != "" {
		ref = out.Data.Attributes.ReferenceNumber
	}

	return CreateSessionResult{
		Status:            domain.TxStatusAwaitingPayment,
		ProviderSessionID: out.Data.ID,
		ProviderReference: ref,
		CheckoutURL:       out.Data.Attributes.CheckoutURL,
		QRPayload:         qr,
		ExpiresAt:         req.ExpiresAt,
	}, nil
}

func (p *PayMongoAdapter) VerifyPayment(ctx context.Context, tx domain.PaymentTransaction) (VerifyResult, error) {
	if p.secretKey == "" {
		return VerifyResult{}, fmt.Errorf("%w: PayMongo secret key not configured", domain.ErrPaymentUnavailable)
	}
	if strings.TrimSpace(tx.ProviderSessionID) == "" {
		return VerifyResult{}, fmt.Errorf("%w: missing provider_session_id", domain.ErrInvalidInput)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, p.apiBase+"/v1/checkout_sessions/"+tx.ProviderSessionID, nil)
	if err != nil {
		return VerifyResult{}, err
	}
	httpReq.Header.Set("Authorization", p.authHeader())
	httpReq.Header.Set("Accept", "application/json")

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return VerifyResult{}, fmt.Errorf("%w: PayMongo unreachable: %v", domain.ErrPaymentUnavailable, err)
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return VerifyResult{}, fmt.Errorf("%w: PayMongo verify HTTP %d", domain.ErrPaymentUnavailable, resp.StatusCode)
	}

	var out struct {
		Data struct {
			ID         string `json:"id"`
			Attributes struct {
				Status          string `json:"status"`
				ReferenceNumber string `json:"reference_number"`
				Payments        []struct {
					ID         string `json:"id"`
					Attributes struct {
						Status string `json:"status"`
						Amount int64  `json:"amount"`
						PaidAt int64  `json:"paid_at"`
					} `json:"attributes"`
				} `json:"payments"`
			} `json:"attributes"`
		} `json:"data"`
	}
	if err := json.Unmarshal(respBytes, &out); err != nil {
		return VerifyResult{}, fmt.Errorf("%w: malformed PayMongo verify response", domain.ErrPaymentUnavailable)
	}

	for _, pay := range out.Data.Attributes.Payments {
		if strings.EqualFold(pay.Attributes.Status, "paid") {
			paidAt := time.Now().UTC()
			if pay.Attributes.PaidAt > 0 {
				paidAt = time.Unix(pay.Attributes.PaidAt, 0).UTC()
			}
			return VerifyResult{
				Status:            domain.TxStatusPaid,
				ProviderPaymentID: pay.ID,
				ProviderReference: out.Data.Attributes.ReferenceNumber,
				PaidAmountCents:   pay.Attributes.Amount,
				PaidAt:            paidAt,
			}, nil
		}
		if strings.EqualFold(pay.Attributes.Status, "failed") {
			return VerifyResult{
				Status:            domain.TxStatusFailed,
				ProviderPaymentID: pay.ID,
				ProviderReference: out.Data.Attributes.ReferenceNumber,
				FailureReason:     "PayMongo payment failed",
			}, nil
		}
	}

	switch strings.ToLower(strings.TrimSpace(out.Data.Attributes.Status)) {
	case "expired":
		return VerifyResult{Status: domain.TxStatusExpired, FailureReason: "PayMongo checkout session expired"}, nil
	case "paid", "succeeded":
		return VerifyResult{
			Status:            domain.TxStatusPaid,
			ProviderReference: out.Data.Attributes.ReferenceNumber,
			PaidAmountCents:   tx.AmountCents,
			PaidAt:            time.Now().UTC(),
		}, nil
	default:
		return VerifyResult{
			Status:            domain.TxStatusAwaitingPayment,
			ProviderReference: out.Data.Attributes.ReferenceNumber,
		}, nil
	}
}

// VerifyAndParseWebhook validates official PayMongo `Paymongo-Signature` (`t=<ts>,te=<hex>,li=<hex>`)
// using HMAC-SHA256 over `<ts>.<rawBody>` and a 5-minute replay window.
func (p *PayMongoAdapter) VerifyAndParseWebhook(_ context.Context, headers http.Header, rawBody []byte) (WebhookEvent, error) {
	if p.webhookSecret == "" {
		return WebhookEvent{}, fmt.Errorf("%w: PayMongo webhook secret not configured", domain.ErrInvalidSignature)
	}
	sigHdr := strings.TrimSpace(headers.Get("Paymongo-Signature"))
	if sigHdr == "" {
		return WebhookEvent{}, fmt.Errorf("%w: missing Paymongo-Signature header", domain.ErrInvalidSignature)
	}

	var tsStr, teSig, liSig string
	for _, part := range strings.Split(sigHdr, ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		switch strings.TrimSpace(kv[0]) {
		case "t":
			tsStr = strings.TrimSpace(kv[1])
		case "te":
			teSig = strings.TrimSpace(kv[1])
		case "li":
			liSig = strings.TrimSpace(kv[1])
		}
	}
	if tsStr == "" || (teSig == "" && liSig == "") {
		return WebhookEvent{}, fmt.Errorf("%w: malformed Paymongo-Signature header", domain.ErrInvalidSignature)
	}
	if err := validateTimestampWindow(tsStr, 5*time.Minute); err != nil {
		return WebhookEvent{}, err
	}

	expected := computeHMACSHA256Hex(p.webhookSecret, tsStr+"."+string(rawBody))
	matched := false
	for _, cand := range []string{liSig, teSig} {
		if cand != "" && subtle.ConstantTimeCompare([]byte(strings.ToLower(cand)), []byte(strings.ToLower(expected))) == 1 {
			matched = true
			break
		}
	}
	if !matched {
		return WebhookEvent{}, fmt.Errorf("%w: PayMongo HMAC signature mismatch", domain.ErrInvalidSignature)
	}

	var env struct {
		Data struct {
			ID         string `json:"id"`
			Attributes struct {
				Type string `json:"type"`
				Data struct {
					ID         string `json:"id"`
					Attributes struct {
						ReferenceNumber string `json:"reference_number"`
						Amount          int64  `json:"amount"`
						Payments        []struct {
							ID         string `json:"id"`
							Attributes struct {
								Amount int64 `json:"amount"`
								PaidAt int64 `json:"paid_at"`
							} `json:"attributes"`
						} `json:"payments"`
					} `json:"attributes"`
				} `json:"data"`
			} `json:"attributes"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rawBody, &env); err != nil || env.Data.ID == "" {
		return WebhookEvent{}, fmt.Errorf("%w: invalid PayMongo webhook payload", domain.ErrInvalidInput)
	}

	evType := strings.ToLower(strings.TrimSpace(env.Data.Attributes.Type))
	status := domain.TxStatusPending
	switch evType {
	case "checkout_session.payment.paid", "payment.paid":
		status = domain.TxStatusPaid
	case "payment.failed":
		status = domain.TxStatusFailed
	case "checkout_session.expired":
		status = domain.TxStatusExpired
	}

	payID := ""
	amount := env.Data.Attributes.Data.Attributes.Amount
	paidAt := time.Now().UTC()
	if len(env.Data.Attributes.Data.Attributes.Payments) > 0 {
		first := env.Data.Attributes.Data.Attributes.Payments[0]
		payID = first.ID
		if first.Attributes.Amount > 0 {
			amount = first.Attributes.Amount
		}
		if first.Attributes.PaidAt > 0 {
			paidAt = time.Unix(first.Attributes.PaidAt, 0).UTC()
		}
	}

	return WebhookEvent{
		Provider:          ProviderPayMongo,
		EventID:           env.Data.ID,
		EventType:         evType,
		ProviderSessionID: env.Data.Attributes.Data.ID,
		ProviderPaymentID: payID,
		ProviderReference: env.Data.Attributes.Data.Attributes.ReferenceNumber,
		Status:            status,
		AmountCents:       amount,
		PaidAt:            paidAt,
	}, nil
}

func (p *PayMongoAdapter) RefundPayment(ctx context.Context, req RefundRequest) (RefundResult, error) {
	if p.secretKey == "" {
		return RefundResult{}, fmt.Errorf("%w: PayMongo secret key not configured", domain.ErrPaymentUnavailable)
	}
	if strings.TrimSpace(req.ProviderPaymentID) == "" {
		return RefundResult{}, fmt.Errorf("%w: missing provider_payment_id for PayMongo refund", domain.ErrInvalidInput)
	}
	body := map[string]any{
		"data": map[string]any{
			"attributes": map[string]any{
				"amount":     req.AmountCents,
				"payment_id": req.ProviderPaymentID,
				"reason":     "requested_by_customer",
				"notes":      req.Reason,
			},
		},
	}
	raw, _ := json.Marshal(body)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.apiBase+"/v1/refunds", bytes.NewReader(raw))
	if err != nil {
		return RefundResult{}, err
	}
	httpReq.Header.Set("Authorization", p.authHeader())
	httpReq.Header.Set("Content-Type", "application/json")
	if req.IdempotencyKey != "" {
		httpReq.Header.Set("Idempotency-Key", req.IdempotencyKey)
	}

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return RefundResult{}, fmt.Errorf("%w: PayMongo refund unreachable: %v", domain.ErrPaymentUnavailable, err)
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return RefundResult{}, fmt.Errorf("%w: PayMongo refund HTTP %d", domain.ErrPaymentUnavailable, resp.StatusCode)
	}

	var out struct {
		Data struct {
			ID         string `json:"id"`
			Attributes struct {
				Status string `json:"status"`
			} `json:"attributes"`
		} `json:"data"`
	}
	_ = json.Unmarshal(respBytes, &out)
	st := strings.ToUpper(strings.TrimSpace(out.Data.Attributes.Status))
	if st == "" {
		st = "SUCCEEDED"
	}
	return RefundResult{
		ProviderRefundID: out.Data.ID,
		Status:           st,
	}, nil
}

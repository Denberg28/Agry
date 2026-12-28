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

// MayaAdapter implements the Provider interface for Maya Business (QR Ph, Maya Wallet, Cards).
type MayaAdapter struct {
	publicKey     string
	secretKey     string
	webhookSecret string
	apiBase       string
	httpClient    *http.Client
}

func NewMayaAdapter(publicKey, secretKey, webhookSecret, apiBase string) *MayaAdapter {
	base := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if base == "" {
		base = "https://pg-sandbox.paymaya.com"
	}
	return &MayaAdapter{
		publicKey:     strings.TrimSpace(publicKey),
		secretKey:     strings.TrimSpace(secretKey),
		webhookSecret: strings.TrimSpace(webhookSecret),
		apiBase:       base,
		httpClient:    &http.Client{Timeout: 12 * time.Second},
	}
}

func (m *MayaAdapter) Name() string {
	return ProviderMaya
}

func (m *MayaAdapter) Capabilities(offlineMode bool) ProviderCapabilities {
	configured := m.secretKey != "" && m.publicKey != ""
	available := configured && !offlineMode
	msg := "Ready (Maya API keys configured)"
	if !configured {
		msg = "Not configured (set AGRY_MAYA_PUBLIC_KEY and AGRY_MAYA_SECRET_KEY)"
	} else if offlineMode {
		msg = "Disabled while offline mode is active"
	}
	return ProviderCapabilities{
		Name:             ProviderMaya,
		DisplayName:      "Maya (QR Ph / E-Wallet / Card)",
		Online:           true,
		Sandbox:          strings.Contains(m.apiBase, "sandbox"),
		Configured:       configured,
		Available:        available,
		StatusMessage:    msg,
		SupportedMethods: []string{domain.MethodQRPh, domain.MethodEWallet, domain.MethodCard},
		SupportsQR:       true,
		SupportsRefunds:  true,
		SupportsWebhooks: m.webhookSecret != "",
	}
}

func basicKeyHeader(key string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(key+":"))
}

func centsToDecimalString(cents int64) string {
	return fmt.Sprintf("%d.%02d", cents/100, cents%100)
}

func (m *MayaAdapter) CreateSession(ctx context.Context, req CreateSessionRequest) (CreateSessionResult, error) {
	if m.publicKey == "" || m.secretKey == "" {
		return CreateSessionResult{}, fmt.Errorf("%w: Maya keys not configured", domain.ErrPaymentUnavailable)
	}
	ref := fmt.Sprintf("AGRY-MY-%d-%s", req.OrderID, randomHex(4))
	currency := strings.ToUpper(strings.TrimSpace(req.Currency))
	if currency == "" {
		currency = "PHP"
	}

	body := map[string]any{
		"totalAmount": map[string]any{
			"value":    centsToDecimalString(req.AmountCents),
			"currency": currency,
		},
		"requestReferenceNumber": ref,
	}
	if ret := strings.TrimSpace(req.ReturnURL); ret != "" {
		body["redirectUrl"] = map[string]string{
			"success": ret,
			"failure": ret,
			"cancel":  ret,
		}
	}
	raw, _ := json.Marshal(body)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, m.apiBase+"/checkout/v1/checkouts", bytes.NewReader(raw))
	if err != nil {
		return CreateSessionResult{}, err
	}
	httpReq.Header.Set("Authorization", basicKeyHeader(m.publicKey))
	httpReq.Header.Set("Content-Type", "application/json")
	if req.IdempotencyKey != "" {
		httpReq.Header.Set("Request-Reference-Number", req.IdempotencyKey)
	}

	resp, err := m.httpClient.Do(httpReq)
	if err != nil {
		return CreateSessionResult{}, fmt.Errorf("%w: Maya unreachable: %v", domain.ErrPaymentUnavailable, err)
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return CreateSessionResult{}, fmt.Errorf("%w: Maya create checkout HTTP %d", domain.ErrPaymentUnavailable, resp.StatusCode)
	}

	var out struct {
		CheckoutID  string `json:"checkoutId"`
		RedirectURL string `json:"redirectUrl"`
		QRCode      string `json:"qrCode"`
	}
	if err := json.Unmarshal(respBytes, &out); err != nil || out.CheckoutID == "" {
		return CreateSessionResult{}, fmt.Errorf("%w: malformed Maya checkout response", domain.ErrPaymentUnavailable)
	}
	qr := strings.TrimSpace(out.QRCode)
	if qr == "" {
		qr = strings.TrimSpace(out.RedirectURL)
	}
	return CreateSessionResult{
		Status:            domain.TxStatusAwaitingPayment,
		ProviderSessionID: out.CheckoutID,
		ProviderReference: ref,
		CheckoutURL:       out.RedirectURL,
		QRPayload:         qr,
		ExpiresAt:         req.ExpiresAt,
	}, nil
}

func (m *MayaAdapter) VerifyPayment(ctx context.Context, tx domain.PaymentTransaction) (VerifyResult, error) {
	if m.secretKey == "" {
		return VerifyResult{}, fmt.Errorf("%w: Maya secret key not configured", domain.ErrPaymentUnavailable)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, m.apiBase+"/payments/v1/payments/"+tx.ProviderSessionID+"/status", nil)
	if err != nil {
		return VerifyResult{}, err
	}
	httpReq.Header.Set("Authorization", basicKeyHeader(m.secretKey))

	resp, err := m.httpClient.Do(httpReq)
	if err != nil {
		return VerifyResult{}, fmt.Errorf("%w: Maya unreachable: %v", domain.ErrPaymentUnavailable, err)
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return VerifyResult{}, fmt.Errorf("%w: Maya status HTTP %d", domain.ErrPaymentUnavailable, resp.StatusCode)
	}

	var out struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(respBytes, &out); err != nil {
		return VerifyResult{}, fmt.Errorf("%w: malformed Maya status response", domain.ErrPaymentUnavailable)
	}

	switch strings.ToUpper(strings.TrimSpace(out.Status)) {
	case "PAYMENT_SUCCESS", "COMPLETED", "PAID":
		return VerifyResult{
			Status:            domain.TxStatusPaid,
			ProviderPaymentID: out.ID,
			ProviderReference: tx.ProviderReference,
			PaidAmountCents:   tx.AmountCents,
			PaidAt:            time.Now().UTC(),
		}, nil
	case "PAYMENT_EXPIRED", "EXPIRED":
		return VerifyResult{Status: domain.TxStatusExpired, FailureReason: "Maya checkout expired"}, nil
	case "PAYMENT_FAILED", "FAILED", "CANCELLED":
		return VerifyResult{Status: domain.TxStatusFailed, FailureReason: "Maya payment failed"}, nil
	default:
		return VerifyResult{Status: domain.TxStatusAwaitingPayment, ProviderReference: tx.ProviderReference}, nil
	}
}

func (m *MayaAdapter) VerifyAndParseWebhook(_ context.Context, headers http.Header, rawBody []byte) (WebhookEvent, error) {
	if m.webhookSecret == "" {
		return WebhookEvent{}, fmt.Errorf("%w: Maya webhook secret not configured", domain.ErrInvalidSignature)
	}
	sig := strings.TrimSpace(headers.Get("X-Maya-Signature"))
	if sig == "" {
		return WebhookEvent{}, fmt.Errorf("%w: missing X-Maya-Signature header", domain.ErrInvalidSignature)
	}
	expected := computeHMACSHA256Hex(m.webhookSecret, string(rawBody))
	if subtle.ConstantTimeCompare([]byte(strings.ToLower(sig)), []byte(strings.ToLower(expected))) != 1 {
		return WebhookEvent{}, fmt.Errorf("%w: Maya webhook signature mismatch", domain.ErrInvalidSignature)
	}

	var body struct {
		ID                     string `json:"id"`
		CheckoutID             string `json:"checkoutId"`
		RequestReferenceNumber string `json:"requestReferenceNumber"`
		Status                 string `json:"status"`
		IsPaid                 bool   `json:"isPaid"`
	}
	if err := json.Unmarshal(rawBody, &body); err != nil || body.ID == "" {
		return WebhookEvent{}, fmt.Errorf("%w: invalid Maya webhook JSON", domain.ErrInvalidInput)
	}
	status := domain.TxStatusPending
	switch strings.ToUpper(strings.TrimSpace(body.Status)) {
	case "PAYMENT_SUCCESS", "COMPLETED", "PAID":
		status = domain.TxStatusPaid
	case "PAYMENT_EXPIRED", "EXPIRED":
		status = domain.TxStatusExpired
	case "PAYMENT_FAILED", "FAILED":
		status = domain.TxStatusFailed
	}
	if body.IsPaid {
		status = domain.TxStatusPaid
	}
	sessID := body.CheckoutID
	if sessID == "" {
		sessID = body.ID
	}
	return WebhookEvent{
		Provider:          ProviderMaya,
		EventID:           body.ID + ":" + body.Status,
		EventType:         body.Status,
		ProviderSessionID: sessID,
		ProviderPaymentID: body.ID,
		ProviderReference: body.RequestReferenceNumber,
		Status:            status,
		PaidAt:            time.Now().UTC(),
	}, nil
}

func (m *MayaAdapter) RefundPayment(ctx context.Context, req RefundRequest) (RefundResult, error) {
	if m.secretKey == "" {
		return RefundResult{}, fmt.Errorf("%w: Maya secret key not configured", domain.ErrPaymentUnavailable)
	}
	currency := strings.ToUpper(strings.TrimSpace(req.Currency))
	if currency == "" {
		currency = "PHP"
	}
	body := map[string]any{
		"totalAmount": map[string]any{
			"amount":   centsToDecimalString(req.AmountCents),
			"currency": currency,
		},
		"reason": req.Reason,
	}
	raw, _ := json.Marshal(body)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, m.apiBase+"/payments/v1/payments/"+req.ProviderPaymentID+"/refunds", bytes.NewReader(raw))
	if err != nil {
		return RefundResult{}, err
	}
	httpReq.Header.Set("Authorization", basicKeyHeader(m.secretKey))
	httpReq.Header.Set("Content-Type", "application/json")
	if req.IdempotencyKey != "" {
		httpReq.Header.Set("Request-Reference-Number", req.IdempotencyKey)
	}

	resp, err := m.httpClient.Do(httpReq)
	if err != nil {
		return RefundResult{}, fmt.Errorf("%w: Maya refund unreachable: %v", domain.ErrPaymentUnavailable, err)
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return RefundResult{}, fmt.Errorf("%w: Maya refund HTTP %d", domain.ErrPaymentUnavailable, resp.StatusCode)
	}
	var out struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	_ = json.Unmarshal(respBytes, &out)
	st := strings.ToUpper(strings.TrimSpace(out.Status))
	if st == "" || st == "SUCCESS" {
		st = "SUCCEEDED"
	}
	return RefundResult{ProviderRefundID: out.ID, Status: st}, nil
}

package payments

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
)

// XenditAdapter implements the Provider interface for Xendit PH (QR Ph, GCash, E-Wallets, Cards).
type XenditAdapter struct {
	secretKey     string
	callbackToken string
	apiBase       string
	httpClient    *http.Client
}

func NewXenditAdapter(secretKey, callbackToken, apiBase string) *XenditAdapter {
	base := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if base == "" {
		base = "https://api.xendit.co"
	}
	return &XenditAdapter{
		secretKey:     strings.TrimSpace(secretKey),
		callbackToken: strings.TrimSpace(callbackToken),
		apiBase:       base,
		httpClient:    &http.Client{Timeout: 12 * time.Second},
	}
}

func (x *XenditAdapter) Name() string {
	return ProviderXendit
}

func (x *XenditAdapter) Capabilities(offlineMode bool) ProviderCapabilities {
	configured := x.secretKey != ""
	available := configured && !offlineMode
	msg := "Ready (Xendit API key configured)"
	if !configured {
		msg = "Not configured (set AGRY_XENDIT_SECRET_KEY)"
	} else if offlineMode {
		msg = "Disabled while offline mode is active"
	}
	return ProviderCapabilities{
		Name:             ProviderXendit,
		DisplayName:      "Xendit (QR Ph / GCash / Card)",
		Online:           true,
		Sandbox:          strings.HasPrefix(x.secretKey, "xnd_development_"),
		Configured:       configured,
		Available:        available,
		StatusMessage:    msg,
		SupportedMethods: []string{domain.MethodQRPh, domain.MethodGCash, domain.MethodCard, domain.MethodEWallet},
		SupportsQR:       true,
		SupportsRefunds:  true,
		SupportsWebhooks: x.callbackToken != "",
	}
}

func (x *XenditAdapter) CreateSession(ctx context.Context, req CreateSessionRequest) (CreateSessionResult, error) {
	if x.secretKey == "" {
		return CreateSessionResult{}, fmt.Errorf("%w: Xendit secret key not configured", domain.ErrPaymentUnavailable)
	}
	ref := fmt.Sprintf("AGRY-XD-%d-%s", req.OrderID, randomHex(4))
	currency := strings.ToUpper(strings.TrimSpace(req.Currency))
	if currency == "" {
		currency = "PHP"
	}
	// Xendit invoice amount uses whole major units + decimal (JSON number formatted cleanly from centavos).
	amountJSON := json.Number(centsToDecimalString(req.AmountCents))
	body := map[string]any{
		"external_id": ref,
		"amount":      amountJSON,
		"currency":    currency,
		"description": req.Description,
	}
	switch strings.ToUpper(strings.TrimSpace(req.PaymentMethod)) {
	case domain.MethodGCash:
		body["payment_methods"] = []string{"GCASH"}
	case domain.MethodEWallet:
		body["payment_methods"] = []string{"PAYMAYA", "GCASH"}
	case domain.MethodQRPh:
		body["payment_methods"] = []string{"QRPH"}
	}
	if ret := strings.TrimSpace(req.ReturnURL); ret != "" {
		body["success_redirect_url"] = ret
		body["failure_redirect_url"] = ret
	}
	raw, _ := json.Marshal(body)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, x.apiBase+"/v2/invoices", bytes.NewReader(raw))
	if err != nil {
		return CreateSessionResult{}, err
	}
	httpReq.Header.Set("Authorization", basicKeyHeader(x.secretKey))
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := x.httpClient.Do(httpReq)
	if err != nil {
		return CreateSessionResult{}, fmt.Errorf("%w: Xendit unreachable: %v", domain.ErrPaymentUnavailable, err)
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return CreateSessionResult{}, fmt.Errorf("%w: Xendit create invoice HTTP %d", domain.ErrPaymentUnavailable, resp.StatusCode)
	}

	var out struct {
		ID         string `json:"id"`
		ExternalID string `json:"external_id"`
		InvoiceURL string `json:"invoice_url"`
		QRString   string `json:"qr_string"`
	}
	if err := json.Unmarshal(respBytes, &out); err != nil || out.ID == "" {
		return CreateSessionResult{}, fmt.Errorf("%w: malformed Xendit invoice response", domain.ErrPaymentUnavailable)
	}
	qr := strings.TrimSpace(out.QRString)
	if qr == "" {
		qr = strings.TrimSpace(out.InvoiceURL)
	}
	if out.ExternalID != "" {
		ref = out.ExternalID
	}
	return CreateSessionResult{
		Status:            domain.TxStatusAwaitingPayment,
		ProviderSessionID: out.ID,
		ProviderReference: ref,
		CheckoutURL:       out.InvoiceURL,
		QRPayload:         qr,
		ExpiresAt:         req.ExpiresAt,
	}, nil
}

func (x *XenditAdapter) VerifyPayment(ctx context.Context, tx domain.PaymentTransaction) (VerifyResult, error) {
	if x.secretKey == "" {
		return VerifyResult{}, fmt.Errorf("%w: Xendit secret key not configured", domain.ErrPaymentUnavailable)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, x.apiBase+"/v2/invoices/"+tx.ProviderSessionID, nil)
	if err != nil {
		return VerifyResult{}, err
	}
	httpReq.Header.Set("Authorization", basicKeyHeader(x.secretKey))

	resp, err := x.httpClient.Do(httpReq)
	if err != nil {
		return VerifyResult{}, fmt.Errorf("%w: Xendit unreachable: %v", domain.ErrPaymentUnavailable, err)
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return VerifyResult{}, fmt.Errorf("%w: Xendit status HTTP %d", domain.ErrPaymentUnavailable, resp.StatusCode)
	}

	var out struct {
		ID         string `json:"id"`
		ExternalID string `json:"external_id"`
		Status     string `json:"status"`
		PaymentID  string `json:"payment_id"`
	}
	if err := json.Unmarshal(respBytes, &out); err != nil {
		return VerifyResult{}, fmt.Errorf("%w: malformed Xendit invoice response", domain.ErrPaymentUnavailable)
	}
	switch strings.ToUpper(strings.TrimSpace(out.Status)) {
	case "PAID", "SETTLED":
		pid := out.PaymentID
		if pid == "" {
			pid = out.ID
		}
		return VerifyResult{
			Status:            domain.TxStatusPaid,
			ProviderPaymentID: pid,
			ProviderReference: out.ExternalID,
			PaidAmountCents:   tx.AmountCents,
			PaidAt:            time.Now().UTC(),
		}, nil
	case "EXPIRED":
		return VerifyResult{Status: domain.TxStatusExpired, FailureReason: "Xendit invoice expired"}, nil
	default:
		return VerifyResult{Status: domain.TxStatusAwaitingPayment, ProviderReference: out.ExternalID}, nil
	}
}

func (x *XenditAdapter) VerifyAndParseWebhook(_ context.Context, headers http.Header, rawBody []byte) (WebhookEvent, error) {
	if x.callbackToken == "" {
		return WebhookEvent{}, fmt.Errorf("%w: Xendit callback token not configured", domain.ErrInvalidSignature)
	}
	token := strings.TrimSpace(headers.Get("X-Callback-Token"))
	if subtle.ConstantTimeCompare([]byte(token), []byte(x.callbackToken)) != 1 {
		return WebhookEvent{}, fmt.Errorf("%w: invalid X-Callback-Token", domain.ErrInvalidSignature)
	}

	var body struct {
		ID         string `json:"id"`
		ExternalID string `json:"external_id"`
		Status     string `json:"status"`
		PaymentID  string `json:"payment_id"`
	}
	if err := json.Unmarshal(rawBody, &body); err != nil || body.ID == "" {
		return WebhookEvent{}, fmt.Errorf("%w: invalid Xendit webhook JSON", domain.ErrInvalidInput)
	}
	status := domain.TxStatusPending
	switch strings.ToUpper(strings.TrimSpace(body.Status)) {
	case "PAID", "SETTLED":
		status = domain.TxStatusPaid
	case "EXPIRED":
		status = domain.TxStatusExpired
	case "FAILED":
		status = domain.TxStatusFailed
	}
	pid := body.PaymentID
	if pid == "" {
		pid = body.ID
	}
	return WebhookEvent{
		Provider:          ProviderXendit,
		EventID:           body.ID + ":" + body.Status,
		EventType:         "invoice." + strings.ToLower(body.Status),
		ProviderSessionID: body.ID,
		ProviderPaymentID: pid,
		ProviderReference: body.ExternalID,
		Status:            status,
		PaidAt:            time.Now().UTC(),
	}, nil
}

func (x *XenditAdapter) RefundPayment(ctx context.Context, req RefundRequest) (RefundResult, error) {
	if x.secretKey == "" {
		return RefundResult{}, fmt.Errorf("%w: Xendit secret key not configured", domain.ErrPaymentUnavailable)
	}
	currency := strings.ToUpper(strings.TrimSpace(req.Currency))
	if currency == "" {
		currency = "PHP"
	}
	body := map[string]any{
		"invoice_id": req.ProviderPaymentID,
		"amount":     json.Number(centsToDecimalString(req.AmountCents)),
		"currency":   currency,
		"reason":     "REQUESTED_BY_CUSTOMER",
	}
	raw, _ := json.Marshal(body)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, x.apiBase+"/refunds", bytes.NewReader(raw))
	if err != nil {
		return RefundResult{}, err
	}
	httpReq.Header.Set("Authorization", basicKeyHeader(x.secretKey))
	httpReq.Header.Set("Content-Type", "application/json")
	if req.IdempotencyKey != "" {
		httpReq.Header.Set("idempotency-key", req.IdempotencyKey)
	}

	resp, err := x.httpClient.Do(httpReq)
	if err != nil {
		return RefundResult{}, fmt.Errorf("%w: Xendit refund unreachable: %v", domain.ErrPaymentUnavailable, err)
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return RefundResult{}, fmt.Errorf("%w: Xendit refund HTTP %d", domain.ErrPaymentUnavailable, resp.StatusCode)
	}
	var out struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	_ = json.Unmarshal(respBytes, &out)
	st := strings.ToUpper(strings.TrimSpace(out.Status))
	if st == "" {
		st = "SUCCEEDED"
	}
	return RefundResult{ProviderRefundID: out.ID, Status: st}, nil
}

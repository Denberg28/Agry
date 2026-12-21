package payments

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
)

// SandboxAdapter simulates dynamic QR Ph, GCash, Card, and E-Wallet payment flows
// completely locally with cryptographic HMAC-SHA256 webhooks, server-side status checks,
// expiration, failure recovery, and refunds — zero external credentials or internet needed.
type SandboxAdapter struct {
	secret string

	mu       sync.RWMutex
	sessions map[string]sandboxSessionState
}

type sandboxSessionState struct {
	SessionID   string
	PaymentID   string
	Reference   string
	AmountCents int64
	Status      domain.PaymentTxStatus
	Reason      string
	ExpiresAt   time.Time
	PaidAt      time.Time
}

func NewSandboxAdapter(webhookSecret string) *SandboxAdapter {
	sec := strings.TrimSpace(webhookSecret)
	if sec == "" {
		raw := make([]byte, 24)
		_, _ = rand.Read(raw)
		sec = "agry_sbx_" + hex.EncodeToString(raw)
	}
	return &SandboxAdapter{
		secret:   sec,
		sessions: make(map[string]sandboxSessionState),
	}
}

func (s *SandboxAdapter) Name() string {
	return ProviderSandbox
}

func (s *SandboxAdapter) WebhookSecret() string {
	return s.secret
}

func (s *SandboxAdapter) Capabilities(offlineMode bool) ProviderCapabilities {
	if offlineMode {
		return ProviderCapabilities{
			Name:             ProviderSandbox,
			DisplayName:      "Agry Payment Sandbox (QR Ph / GCash / Card)",
			Online:           true,
			Sandbox:          true,
			Configured:       true,
			Available:        false,
			StatusMessage:    "Disabled while offline mode is active",
			SupportedMethods: []string{domain.MethodQRPh, domain.MethodGCash, domain.MethodCard, domain.MethodEWallet},
			SupportsQR:       true,
			SupportsRefunds:  true,
			SupportsWebhooks: true,
		}
	}
	return ProviderCapabilities{
		Name:             ProviderSandbox,
		DisplayName:      "Agry Payment Sandbox (QR Ph / GCash / Card)",
		Online:           true,
		Sandbox:          true,
		Configured:       true,
		Available:        true,
		StatusMessage:    "Sandbox simulator active (signed webhooks + dynamic QR)",
		SupportedMethods: []string{domain.MethodQRPh, domain.MethodGCash, domain.MethodCard, domain.MethodEWallet},
		SupportsQR:       true,
		SupportsRefunds:  true,
		SupportsWebhooks: true,
	}
}

func (s *SandboxAdapter) CreateSession(_ context.Context, req CreateSessionRequest) (CreateSessionResult, error) {
	tok := randomHex(8)
	sessID := "sbx_sess_" + tok
	ref := fmt.Sprintf("AGRY-SBX-%s-%s", strings.ToUpper(req.PaymentMethod), strings.ToUpper(tok[:8]))
	exp := req.ExpiresAt
	if exp.IsZero() {
		exp = time.Now().UTC().Add(DefaultSessionTTL)
	}

	// Deterministic EMVCo-inspired QR Ph / digital wallet payload (rendered offline as SVG).
	qrPayload := fmt.Sprintf("AGRY-QRPH|v=1|prov=sandbox|method=%s|ref=%s|order=%s|amt=%d|cur=%s|exp=%d",
		req.PaymentMethod, ref, req.QueueNumber, req.AmountCents, req.Currency, exp.Unix())

	s.mu.Lock()
	s.sessions[sessID] = sandboxSessionState{
		SessionID:   sessID,
		Reference:   ref,
		AmountCents: req.AmountCents,
		Status:      domain.TxStatusAwaitingPayment,
		ExpiresAt:   exp,
	}
	s.mu.Unlock()

	return CreateSessionResult{
		Status:            domain.TxStatusAwaitingPayment,
		ProviderSessionID: sessID,
		ProviderReference: ref,
		CheckoutURL:       fmt.Sprintf("agry-sandbox://checkout/%s", sessID),
		QRPayload:         qrPayload,
		ExpiresAt:         exp,
	}, nil
}

// MarkSandboxOutcome updates the simulated gateway ledger state and produces a
// cryptographically signed webhook payload + header so QA/UI tests exercise the
// exact same webhook verification pipeline as production gateways.
func (s *SandboxAdapter) BuildSignedWebhook(sessionID, reference string, amountCents int64, targetStatus domain.PaymentTxStatus, reason string) (headerVal string, rawBody []byte, err error) {
	now := time.Now().UTC()
	payID := "sbx_pay_" + randomHex(8)

	s.mu.Lock()
	st, ok := s.sessions[sessionID]
	if !ok {
		st = sandboxSessionState{
			SessionID:   sessionID,
			Reference:   reference,
			AmountCents: amountCents,
		}
	}
	st.Status = targetStatus
	st.Reason = reason
	if targetStatus == domain.TxStatusPaid {
		st.PaymentID = payID
		st.PaidAt = now
	}
	s.sessions[sessionID] = st
	s.mu.Unlock()

	eventType := "payment.updated"
	switch targetStatus {
	case domain.TxStatusPaid:
		eventType = "payment.paid"
	case domain.TxStatusFailed:
		eventType = "payment.failed"
	case domain.TxStatusExpired:
		eventType = "payment.expired"
	}

	payload := map[string]any{
		"event_id":            "sbx_evt_" + randomHex(10),
		"event_type":          eventType,
		"provider_session_id": sessionID,
		"provider_payment_id": st.PaymentID,
		"provider_reference":  st.Reference,
		"status":              string(targetStatus),
		"amount_cents":        st.AmountCents,
		"failure_reason":      reason,
		"paid_at":             "",
	}
	if !st.PaidAt.IsZero() {
		payload["paid_at"] = st.PaidAt.Format(time.RFC3339)
	}
	rawBody, err = json.Marshal(payload)
	if err != nil {
		return "", nil, err
	}

	ts := strconv.FormatInt(now.Unix(), 10)
	sig := computeHMACSHA256Hex(s.secret, ts+"."+string(rawBody))
	return fmt.Sprintf("t=%s,v1=%s", ts, sig), rawBody, nil
}

func (s *SandboxAdapter) VerifyPayment(_ context.Context, tx domain.PaymentTransaction) (VerifyResult, error) {
	now := time.Now().UTC()
	s.mu.RLock()
	st, ok := s.sessions[tx.ProviderSessionID]
	s.mu.RUnlock()

	if !ok {
		// If server restarted while session was pending, check expiry cleanly.
		if tx.ExpiresAt != "" {
			if exp, err := time.Parse(time.RFC3339, tx.ExpiresAt); err == nil && now.After(exp) &&
				(tx.Status == domain.TxStatusPending || tx.Status == domain.TxStatusAwaitingPayment) {
				return VerifyResult{Status: domain.TxStatusExpired, FailureReason: "payment session expired"}, nil
			}
		}
		return VerifyResult{
			Status:            tx.Status,
			ProviderPaymentID: tx.ProviderPaymentID,
			ProviderReference: tx.ProviderReference,
			PaidAmountCents:   tx.AmountCents,
		}, nil
	}

	if (st.Status == domain.TxStatusPending || st.Status == domain.TxStatusAwaitingPayment) && !st.ExpiresAt.IsZero() && now.After(st.ExpiresAt) {
		return VerifyResult{
			Status:            domain.TxStatusExpired,
			ProviderReference: st.Reference,
			FailureReason:     "payment session expired",
		}, nil
	}
	return VerifyResult{
		Status:            st.Status,
		ProviderPaymentID: st.PaymentID,
		ProviderReference: st.Reference,
		PaidAmountCents:   st.AmountCents,
		FailureReason:     st.Reason,
		PaidAt:            st.PaidAt,
	}, nil
}

func (s *SandboxAdapter) VerifyAndParseWebhook(_ context.Context, headers http.Header, rawBody []byte) (WebhookEvent, error) {
	sigHdr := strings.TrimSpace(headers.Get("X-Agry-Sandbox-Signature"))
	tsStr, sigHex := parseKeyValueSignature(sigHdr, "t", "v1")
	if tsStr == "" || sigHex == "" {
		return WebhookEvent{}, fmt.Errorf("%w: missing X-Agry-Sandbox-Signature header", domain.ErrInvalidSignature)
	}
	if err := validateTimestampWindow(tsStr, 5*time.Minute); err != nil {
		return WebhookEvent{}, err
	}
	expected := computeHMACSHA256Hex(s.secret, tsStr+"."+string(rawBody))
	if subtle.ConstantTimeCompare([]byte(strings.ToLower(sigHex)), []byte(strings.ToLower(expected))) != 1 {
		return WebhookEvent{}, fmt.Errorf("%w: sandbox HMAC mismatch", domain.ErrInvalidSignature)
	}

	var body struct {
		EventID           string `json:"event_id"`
		EventType         string `json:"event_type"`
		ProviderSessionID string `json:"provider_session_id"`
		ProviderPaymentID string `json:"provider_payment_id"`
		ProviderReference string `json:"provider_reference"`
		Status            string `json:"status"`
		AmountCents       int64  `json:"amount_cents"`
		FailureReason     string `json:"failure_reason"`
		PaidAt            string `json:"paid_at"`
	}
	if err := json.Unmarshal(rawBody, &body); err != nil {
		return WebhookEvent{}, fmt.Errorf("%w: invalid sandbox webhook JSON", domain.ErrInvalidInput)
	}
	if strings.TrimSpace(body.EventID) == "" || strings.TrimSpace(body.ProviderSessionID) == "" {
		return WebhookEvent{}, fmt.Errorf("%w: webhook missing event_id or provider_session_id", domain.ErrInvalidInput)
	}

	var paidAt time.Time
	if body.PaidAt != "" {
		if parsed, err := time.Parse(time.RFC3339, body.PaidAt); err == nil {
			paidAt = parsed
		}
	}
	return WebhookEvent{
		Provider:          ProviderSandbox,
		EventID:           body.EventID,
		EventType:         body.EventType,
		ProviderSessionID: body.ProviderSessionID,
		ProviderPaymentID: body.ProviderPaymentID,
		ProviderReference: body.ProviderReference,
		Status:            domain.PaymentTxStatus(strings.ToUpper(strings.TrimSpace(body.Status))),
		AmountCents:       body.AmountCents,
		FailureReason:     body.FailureReason,
		PaidAt:            paidAt,
	}, nil
}

func (s *SandboxAdapter) RefundPayment(_ context.Context, req RefundRequest) (RefundResult, error) {
	return RefundResult{
		ProviderRefundID: "sbx_ref_" + randomHex(8),
		Status:           "SUCCEEDED",
	}, nil
}

// Shared cryptographic helpers for payment adapters
func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func computeHMACSHA256Hex(secret, message string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(message))
	return hex.EncodeToString(mac.Sum(nil))
}

func parseKeyValueSignature(header, k1, k2 string) (string, string) {
	var v1, v2 string
	for _, part := range strings.Split(header, ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		k := strings.TrimSpace(kv[0])
		v := strings.TrimSpace(kv[1])
		if k == k1 {
			v1 = v
		} else if k == k2 {
			v2 = v
		}
	}
	return v1, v2
}

func validateTimestampWindow(tsStr string, tolerance time.Duration) error {
	ts, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return fmt.Errorf("%w: invalid signature timestamp", domain.ErrInvalidSignature)
	}
	delta := time.Since(time.Unix(ts, 0))
	if delta < -tolerance || delta > tolerance {
		return fmt.Errorf("%w: webhook signature timestamp outside replay window", domain.ErrInvalidSignature)
	}
	return nil
}

package api

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Denberg28/Agry/internal/config"
	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/interop"
	"github.com/Denberg28/Agry/internal/payments"
	"github.com/Denberg28/Agry/internal/store"
)

// API — Provider-Independent Payment Sessions, Dynamic QR, Signed Webhooks, Refunds & Reconciliation
// Never trusts browser redirects or client-side success flags: online payments only settle
// via server-side VerifyPayment() or cryptographically authenticated signed webhooks.

func (s *Server) handleListPaymentProviders(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"offline_mode": s.payments.IsOfflineMode(),
		"providers":    s.payments.ListCapabilities(),
	})
}

func (s *Server) handleSetPaymentOfflineMode(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	var in struct {
		OfflineMode bool `json:"offline_mode"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid offline mode JSON: "+err.Error())
		return
	}
	s.payments.SetOfflineMode(in.OfflineMode)
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "PAYMENT_OFFLINE_MODE_UPDATED",
		TargetType:    "payments",
		TargetID:      "registry",
		Detail:        fmt.Sprintf("offline_mode=%v", in.OfflineMode),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("settings.updated", 0)
	writeJSON(w, http.StatusOK, map[string]any{
		"offline_mode": s.payments.IsOfflineMode(),
		"providers":    s.payments.ListCapabilities(),
	})
}

func (s *Server) handleCreatePaymentSession(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier)
	if !ok {
		return
	}
	orderID, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}

	var in domain.CreatePaymentSessionInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid payment session JSON: "+err.Error())
		return
	}

	method, err := domain.ValidatePaymentMethod(in.PaymentMethod)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if actor.ID > 0 {
		in.Actor = actor.Username
	}
	idemKey := strings.TrimSpace(in.ClientRequestID)
	if idemKey == "" {
		idemKey = fmt.Sprintf("pay-%d-%d-%s", orderID, time.Now().UTC().UnixNano(), method)
	}

	// Idempotent short-circuit before hitting any external payment provider API.
	if existing, found, err := s.store.FindPaymentByIdempotencyKey(r.Context(), idemKey); err != nil {
		writeDomainError(w, err)
		return
	} else if found {
		ord, oErr := s.store.GetOrder(r.Context(), existing.OrderID)
		if oErr != nil {
			writeDomainError(w, oErr)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"payment": existing, "order": ord})
		return
	}

	ord, err := s.store.GetOrder(r.Context(), orderID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if in.ExpectedVersion > 0 && ord.Version != in.ExpectedVersion {
		writeDomainError(w, domain.ErrConflict)
		return
	}
	if ord.Status == domain.StatusCancelled || ord.Status == domain.StatusVoided {
		writeDomainError(w, fmt.Errorf("%w: cannot pay a %s order", domain.ErrInvalidTransition, ord.Status))
		return
	}
	if ord.PaymentStatus == domain.PaymentPaid {
		writeDomainError(w, domain.ErrPaymentAlreadyPaid)
		return
	}

	provider, err := s.payments.Resolve(in.Provider, method)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	// Validate cash tendered amount up front before creating a cash settlement.
	tendered := in.AmountTenderedCents
	change := int64(0)
	if provider.Name() == payments.ProviderCash {
		if method != domain.MethodCash && tendered == 0 {
			tendered = ord.TotalCents
		}
		if tendered < ord.TotalCents {
			writeDomainError(w, domain.ErrInsufficientPay)
			return
		}
		change = tendered - ord.TotalCents
	} else {
		tendered = 0
		change = 0
	}

	cfg, _ := s.store.GetSettings(r.Context())
	currency := cfg.CurrencyCode
	if strings.TrimSpace(currency) == "" {
		currency = "PHP"
	}

	ttl := payments.DefaultSessionTTL
	if in.ExpirySeconds > 0 {
		candidate := time.Duration(in.ExpirySeconds) * time.Second
		if candidate < payments.MinSessionTTL {
			candidate = payments.MinSessionTTL
		} else if candidate > payments.MaxSessionTTL {
			candidate = payments.MaxSessionTTL
		}
		ttl = candidate
	}
	expiresAt := time.Now().UTC().Add(ttl)

	sessRes, err := provider.CreateSession(r.Context(), payments.CreateSessionRequest{
		IdempotencyKey: idemKey,
		OrderID:        ord.ID,
		QueueNumber:    ord.QueueNumber,
		StoreName:      cfg.StoreName,
		AmountCents:    ord.TotalCents,
		Currency:       currency,
		PaymentMethod:  method,
		Description:    fmt.Sprintf("%s — Order %s", cfg.StoreName, ord.QueueNumber),
		ReturnURL:      strings.TrimSpace(in.ReturnURL),
		ExpiresAt:      expiresAt,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}

	expStr := ""
	if !sessRes.ExpiresAt.IsZero() {
		expStr = sessRes.ExpiresAt.UTC().Format(time.RFC3339)
	}
	paidStr := ""
	if !sessRes.PaidAt.IsZero() {
		paidStr = sessRes.PaidAt.UTC().Format(time.RFC3339)
	}

	savedPay, savedOrd, created, err := s.store.SavePaymentSession(r.Context(), store.PaymentSessionDraft{
		OrderID:             ord.ID,
		ExpectedVersion:     ord.Version,
		IdempotencyKey:      idemKey,
		Provider:            provider.Name(),
		PaymentMethod:       method,
		Status:              sessRes.Status,
		AmountCents:         ord.TotalCents,
		Currency:            currency,
		AmountTenderedCents: tendered,
		ChangeCents:         change,
		CompleteAfterPay:    in.CompleteAfterPay,
		ProviderSessionID:   sessRes.ProviderSessionID,
		ProviderPaymentID:   sessRes.ProviderPaymentID,
		ProviderReference:   sessRes.ProviderReference,
		CheckoutURL:         sessRes.CheckoutURL,
		QRPayload:           sessRes.QRPayload,
		ExpiresAt:           expStr,
		PaidAt:              paidStr,
		Actor:               in.Actor,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}

	if actor.ID > 0 {
		_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
			ActorUserID:   actor.ID,
			ActorUsername: actor.Username,
			ActorRole:     string(actor.Role),
			Action:        "PAYMENT_SESSION_CREATED",
			TargetType:    "payment",
			TargetID:      strconv.FormatInt(savedPay.ID, 10),
			Detail:        fmt.Sprintf("order=%s provider=%s method=%s status=%s amount_cents=%d", savedOrd.QueueNumber, savedPay.Provider, savedPay.PaymentMethod, savedPay.Status, savedPay.AmountCents),
			IPAddr:        clientIP(r),
		})
	}

	if created {
		s.broker.Publish("order.updated", savedOrd.ID)
		writeJSON(w, http.StatusCreated, map[string]any{"payment": savedPay, "order": savedOrd})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"payment": savedPay, "order": savedOrd})
}

func (s *Server) handleListOrderPayments(w http.ResponseWriter, r *http.Request) {
	orderID, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	list, err := s.store.ListOrderPayments(r.Context(), orderID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"payments": list})
}

func (s *Server) handleGetPayment(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	p, err := s.store.GetPaymentTransaction(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) handlePaymentQRSVG(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	p, err := s.store.GetPaymentTransaction(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	payload := strings.TrimSpace(p.QRPayload)
	if payload == "" {
		payload = strings.TrimSpace(p.CheckoutURL)
	}
	if payload == "" {
		writeError(w, http.StatusBadRequest, "this payment transaction does not have a QR payload")
		return
	}
	svg, err := interop.GenerateQRSVG(payload)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "generate payment QR failed")
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(svg))
}

func (s *Server) handleVerifyPayment(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier)
	if !ok {
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var in struct {
		CompleteAfterPay bool `json:"complete_after_pay"`
	}
	if r.Body != nil {
		_ = decodeJSON(w, r, &in)
	}

	tx, err := s.store.GetPaymentTransaction(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	provider, ok := s.payments.Get(tx.Provider)
	if !ok {
		writeDomainError(w, fmt.Errorf("%w: provider %q not registered", domain.ErrPaymentUnavailable, tx.Provider))
		return
	}
	if provider.Capabilities(s.payments.IsOfflineMode()).Online && s.payments.IsOfflineMode() {
		writeDomainError(w, fmt.Errorf("%w: cannot verify online payment while offline mode is active", domain.ErrPaymentUnavailable))
		return
	}

	ver, err := provider.VerifyPayment(r.Context(), tx)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	paidAtStr := ""
	if !ver.PaidAt.IsZero() {
		paidAtStr = ver.PaidAt.UTC().Format(time.RFC3339)
	}
	actorName := "verify-api"
	if actor.ID > 0 {
		actorName = actor.Username
	}
	updatedPay, updatedOrd, err := s.store.ApplyPaymentOutcome(
		r.Context(),
		tx.ID,
		ver.Status,
		ver.ProviderPaymentID,
		ver.ProviderReference,
		ver.FailureReason,
		paidAtStr,
		actorName,
		in.CompleteAfterPay,
	)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	if ver.Status != tx.Status {
		s.broker.Publish("order.updated", updatedOrd.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"payment":  updatedPay,
		"order":    updatedOrd,
		"verified": updatedPay.Status == domain.TxStatusPaid,
	})
}

func (s *Server) handleCancelPayment(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier)
	if !ok {
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var in struct {
		Reason string `json:"reason"`
	}
	if r.Body != nil {
		_ = decodeJSON(w, r, &in)
	}
	actorName := "cashier"
	if actor.ID > 0 {
		actorName = actor.Username
	}
	pay, ord, err := s.store.CancelPendingPayment(r.Context(), id, in.Reason, actorName)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.broker.Publish("order.updated", ord.ID)
	writeJSON(w, http.StatusOK, map[string]any{"payment": pay, "order": ord})
}

func (s *Server) handleRefundPayment(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var in domain.RefundPaymentInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid refund JSON: "+err.Error())
		return
	}
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		writeError(w, http.StatusBadRequest, "refund reason is required")
		return
	}

	tx, err := s.store.GetPaymentTransaction(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if tx.Status != domain.TxStatusPaid && tx.Status != domain.TxStatusPartiallyRefunded {
		writeDomainError(w, fmt.Errorf("%w: only PAID transactions can be refunded (got %s)", domain.ErrInvalidTransition, tx.Status))
		return
	}
	remaining := tx.AmountCents - tx.RefundedCents
	amount := in.AmountCents
	if amount == 0 {
		amount = remaining
	}
	if amount <= 0 || amount > remaining {
		writeDomainError(w, fmt.Errorf("%w: requested %d cents exceeds remaining %d cents", domain.ErrRefundExceedsPaid, amount, remaining))
		return
	}

	idemKey := strings.TrimSpace(in.ClientRequestID)
	if idemKey == "" {
		idemKey = fmt.Sprintf("ref-%d-%d", tx.ID, time.Now().UTC().UnixNano())
	}

	provider, ok := s.payments.Get(tx.Provider)
	if !ok {
		writeDomainError(w, fmt.Errorf("%w: provider %q not registered", domain.ErrPaymentUnavailable, tx.Provider))
		return
	}
	if provider.Capabilities(s.payments.IsOfflineMode()).Online && s.payments.IsOfflineMode() {
		writeDomainError(w, fmt.Errorf("%w: online refund blocked while offline mode is active", domain.ErrPaymentUnavailable))
		return
	}

	refRes, err := provider.RefundPayment(r.Context(), payments.RefundRequest{
		IdempotencyKey:    idemKey,
		PaymentID:         tx.ID,
		ProviderPaymentID: tx.ProviderPaymentID,
		ProviderReference: tx.ProviderReference,
		AmountCents:       amount,
		Currency:          tx.Currency,
		Reason:            reason,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}

	savedRef, savedPay, created, err := s.store.RecordPaymentRefund(
		r.Context(),
		tx.ID,
		idemKey,
		refRes.ProviderRefundID,
		amount,
		reason,
		refRes.Status,
		actor.Username,
	)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "PAYMENT_REFUNDED",
		TargetType:    "payment",
		TargetID:      strconv.FormatInt(tx.ID, 10),
		Detail:        fmt.Sprintf("refund_id=%d amount_cents=%d provider=%s reason=%s", savedRef.ID, amount, tx.Provider, reason),
		IPAddr:        clientIP(r),
	})

	ord, _ := s.store.GetOrder(r.Context(), tx.OrderID)
	if created {
		s.broker.Publish("order.updated", ord.ID)
		writeJSON(w, http.StatusCreated, map[string]any{"refund": savedRef, "payment": savedPay, "order": ord})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"refund": savedRef, "payment": savedPay, "order": ord})
}

func (s *Server) handlePaymentWebhook(w http.ResponseWriter, r *http.Request) {
	providerName := strings.ToLower(strings.TrimSpace(r.PathValue("provider")))
	provider, ok := s.payments.Get(providerName)
	if !ok {
		writeError(w, http.StatusNotFound, "unknown payment provider")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, config.MaxRequestBodyBytes)
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "read webhook body failed")
		return
	}
	sum := sha256.Sum256(rawBody)
	payloadSHA := hex.EncodeToString(sum[:])

	ev, err := provider.VerifyAndParseWebhook(r.Context(), r.Header, rawBody)
	if err != nil {
		_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
			ActorUsername: "webhook:" + providerName,
			Action:        "WEBHOOK_SIGNATURE_INVALID",
			TargetType:    "payment_webhook",
			TargetID:      providerName,
			Detail:        err.Error(),
			IPAddr:        clientIP(r),
		})
		writeDomainError(w, err)
		return
	}

	paidStr := ""
	if !ev.PaidAt.IsZero() {
		paidStr = ev.PaidAt.UTC().Format(time.RFC3339)
	}
	rec, dup, updatedOrderID, err := s.store.RecordAndApplyWebhookEvent(
		r.Context(),
		provider.Name(),
		ev.EventID,
		ev.EventType,
		payloadSHA,
		ev.ProviderSessionID,
		ev.ProviderPaymentID,
		ev.ProviderReference,
		ev.Status,
		ev.FailureReason,
		paidStr,
	)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	if updatedOrderID > 0 {
		s.broker.Publish("order.updated", updatedOrderID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"received":         true,
		"duplicate":        dup,
		"event":            rec,
		"updated_order_id": updatedOrderID,
	})
}

// handleSandboxSimulate triggers a genuine signed sandbox webhook through the exact same
// VerifyAndParseWebhook + RecordAndApplyWebhookEvent pipeline for safe local testing/QA.
func (s *Server) handleSandboxSimulate(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier)
	if !ok {
		return
	}
	p, ok := s.payments.Get(payments.ProviderSandbox)
	if !ok {
		writeError(w, http.StatusForbidden, "sandbox payment simulator is disabled")
		return
	}
	sbx, ok := p.(*payments.SandboxAdapter)
	if !ok {
		writeError(w, http.StatusForbidden, "sandbox payment simulator unavailable")
		return
	}
	if s.payments.IsOfflineMode() {
		writeDomainError(w, fmt.Errorf("%w: sandbox simulator disabled while offline mode is active", domain.ErrPaymentUnavailable))
		return
	}

	var in struct {
		PaymentID int64  `json:"payment_id"`
		Outcome   string `json:"outcome"` // PAID, FAILED, EXPIRED
		Reason    string `json:"reason"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid sandbox simulate JSON: "+err.Error())
		return
	}
	tx, err := s.store.GetPaymentTransaction(r.Context(), in.PaymentID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if tx.Provider != payments.ProviderSandbox {
		writeError(w, http.StatusBadRequest, "only sandbox payment transactions can be simulated")
		return
	}

	target := domain.PaymentTxStatus(strings.ToUpper(strings.TrimSpace(in.Outcome)))
	switch target {
	case domain.TxStatusPaid, domain.TxStatusFailed, domain.TxStatusExpired:
	default:
		writeError(w, http.StatusBadRequest, "outcome must be PAID, FAILED, or EXPIRED")
		return
	}

	sigHeader, rawBody, err := sbx.BuildSignedWebhook(tx.ProviderSessionID, tx.ProviderReference, tx.AmountCents, target, in.Reason)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	hdrs := http.Header{}
	hdrs.Set("X-Agry-Sandbox-Signature", sigHeader)
	ev, err := sbx.VerifyAndParseWebhook(r.Context(), hdrs, rawBody)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	sum := sha256.Sum256(rawBody)
	paidStr := ""
	if !ev.PaidAt.IsZero() {
		paidStr = ev.PaidAt.UTC().Format(time.RFC3339)
	}
	rec, dup, updatedOrderID, err := s.store.RecordAndApplyWebhookEvent(
		r.Context(),
		payments.ProviderSandbox,
		ev.EventID,
		ev.EventType,
		hex.EncodeToString(sum[:]),
		ev.ProviderSessionID,
		ev.ProviderPaymentID,
		ev.ProviderReference,
		ev.Status,
		ev.FailureReason,
		paidStr,
	)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	if actor.ID > 0 {
		_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
			ActorUserID:   actor.ID,
			ActorUsername: actor.Username,
			ActorRole:     string(actor.Role),
			Action:        "SANDBOX_WEBHOOK_SIMULATED",
			TargetType:    "payment",
			TargetID:      strconv.FormatInt(tx.ID, 10),
			Detail:        fmt.Sprintf("outcome=%s event_id=%s", target, ev.EventID),
			IPAddr:        clientIP(r),
		})
	}

	updatedPay, _ := s.store.GetPaymentTransaction(r.Context(), tx.ID)
	updatedOrd, _ := s.store.GetOrder(r.Context(), tx.OrderID)
	if updatedOrderID > 0 {
		s.broker.Publish("order.updated", updatedOrd.ID)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"simulated": true,
		"duplicate": dup,
		"webhook":   rec,
		"payment":   updatedPay,
		"order":     updatedOrd,
	})
}

func (s *Server) handlePaymentReconciliation(w http.ResponseWriter, r *http.Request) {
	if strings.Contains(r.URL.RawQuery, ";") {
		writeError(w, http.StatusBadRequest, "malformed query string")
		return
	}
	date, err := parseOptionalDate(r.URL.Query().Get("date"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	rep, err := s.store.PaymentReconciliationReport(r.Context(), date)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleListWebhookEvents(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager); !ok {
		return
	}
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	events, err := s.store.ListWebhookEvents(r.Context(), limit)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (s *Server) handleExportPaymentsCSV(w http.ResponseWriter, r *http.Request) {
	if strings.Contains(r.URL.RawQuery, ";") {
		writeError(w, http.StatusBadRequest, "malformed query string")
		return
	}
	date, err := parseOptionalDate(r.URL.Query().Get("date"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	rep, err := s.store.PaymentReconciliationReport(r.Context(), date)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"agry-payments-%s.csv\"", rep.BusinessDate))
	w.Header().Set("Cache-Control", "no-store")
	_ = interop.WritePaymentsCSV(w, rep.Transactions)
}

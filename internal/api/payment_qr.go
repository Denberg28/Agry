package api

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/payments"
	"github.com/Denberg28/Agry/internal/store"
)

// API — Editable Merchant GCash / Maya / MariBank QR & Online Ordering Checkout Session Endpoints
// Serves the active QR Ph / wallet config to Online Ordering APKs, /preorder, and Cashier POS,
// lets Admin/Manager update or reset the QR anytime via the QR Editor, creates live gateway
// checkout sessions (PayMongo / Maya / Xendit) when configured so wallets jump straight to
// Payment Confirm, and supports tracker-token-gated sandbox Test Payments when enabled.

func (s *Server) liveGatewaySummary(r *http.Request) map[string]any {
	var availableProviders []string
	primary := ""
	if s.payments != nil {
		for _, cap := range s.payments.ListCapabilities() {
			if cap.Online && cap.Name != payments.ProviderSandbox && cap.Configured && cap.Available {
				availableProviders = append(availableProviders, cap.Name)
				if primary == "" {
					primary = cap.Name
				}
			}
		}
	}
	return map[string]any{
		"available":         primary != "",
		"primary_provider":  primary,
		"providers":         availableProviders,
		"supported_wallets": []string{"GCASH", "MAYA", "MARIBANK"},
	}
}

func paymentQRResponsePayload(cfg store.PaymentQRConfig, liveGateway map[string]any) map[string]any {
	out := map[string]any{
		"enabled":              cfg.Enabled,
		"provider_label":       cfg.ProviderLabel,
		"account_name":         cfg.AccountName,
		"mobile_mask":          cfg.MobileMask,
		"instructions":         cfg.Instructions,
		"test_payment_enabled": cfg.TestPaymentEnabled,
		"image_url":            cfg.EffectiveImageURL(),
		"default_image_url":    store.DefaultPaymentQRImagePath,
		"has_custom_image":     strings.TrimSpace(cfg.CustomQRDataURL) != "",
		"updated_at":           cfg.UpdatedAt,
	}
	if liveGateway != nil {
		out["live_gateway"] = liveGateway
	}
	return out
}

func (s *Server) handleGetPaymentQR(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.store.GetPaymentQRConfig(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, paymentQRResponsePayload(cfg, s.liveGatewaySummary(r)))
}

func (s *Server) handleUpdatePaymentQR(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	var in struct {
		Enabled            bool   `json:"enabled"`
		ProviderLabel      string `json:"provider_label"`
		AccountName        string `json:"account_name"`
		MobileMask         string `json:"mobile_mask"`
		Instructions       string `json:"instructions"`
		TestPaymentEnabled bool   `json:"test_payment_enabled"`
		CustomQRDataURL    string `json:"custom_qr_data_url"`
		ClearCustomImage   bool   `json:"clear_custom_image"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid payment QR config JSON: "+err.Error())
		return
	}
	saved, err := s.store.SavePaymentQRConfig(r.Context(), store.PaymentQRConfig{
		Enabled:            in.Enabled,
		ProviderLabel:      in.ProviderLabel,
		AccountName:        in.AccountName,
		MobileMask:         in.MobileMask,
		Instructions:       in.Instructions,
		TestPaymentEnabled: in.TestPaymentEnabled,
		CustomQRDataURL:    in.CustomQRDataURL,
	}, !in.ClearCustomImage)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "PAYMENT_QR_UPDATED",
		TargetType:    "payment_qr",
		TargetID:      "gcash",
		Detail:        fmt.Sprintf("enabled=%v label=%q account=%q test_mode=%v custom_img=%v", saved.Enabled, saved.ProviderLabel, saved.AccountName, saved.TestPaymentEnabled, strings.TrimSpace(saved.CustomQRDataURL) != ""),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("settings.updated", 0)
	writeJSON(w, http.StatusOK, paymentQRResponsePayload(saved, s.liveGatewaySummary(r)))
}

func (s *Server) handleResetPaymentQR(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	saved, err := s.store.ResetPaymentQRImage(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "PAYMENT_QR_RESET",
		TargetType:    "payment_qr",
		TargetID:      "gcash",
		Detail:        "restored bundled default GCash QR image",
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("settings.updated", 0)
	writeJSON(w, http.StatusOK, paymentQRResponsePayload(saved, s.liveGatewaySummary(r)))
}

func (s *Server) handlePreorderTestPay(w http.ResponseWriter, r *http.Request) {
	if !s.preorderLimiter.allow(clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "too many test payment attempts; please wait a moment")
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	token := strings.TrimSpace(r.Header.Get("X-Agry-Tracker-Token"))
	var body struct {
		TrackerToken string `json:"tracker_token"`
		Reference    string `json:"reference"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSON(w, r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid test payment JSON: "+err.Error())
			return
		}
	}
	if token == "" {
		token = strings.TrimSpace(body.TrackerToken)
	}
	view, err := s.store.MarkPreorderTestPaid(r.Context(), id, token, body.Reference)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.broker.Publish("order.updated", view.ID)
	writeJSON(w, http.StatusOK, view)
}

func normalizePreorderWallet(raw string) (wallet string, method string) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "MAYA", "PAYMAYA", "EWALLET":
		return "MAYA", domain.MethodEWallet
	case "MARIBANK", "SEABANK", "QRPH":
		return "MARIBANK", domain.MethodQRPh
	default:
		return "GCASH", domain.MethodGCash
	}
}

// handlePreorderCheckoutSession creates a live gateway checkout session (PayMongo / Maya / Xendit)
// for a customer's GCash, Maya, or MariBank online order when a real merchant API key is configured,
// or cleanly returns mode="static_qr" when operating in free static Merchant QR Ph mode.
func (s *Server) handlePreorderCheckoutSession(w http.ResponseWriter, r *http.Request) {
	if !s.preorderLimiter.allow(clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "too many payment attempts; please wait a moment")
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var body struct {
		TrackerToken string `json:"tracker_token"`
		Wallet       string `json:"wallet"`
		ReturnURL    string `json:"return_url"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSON(w, r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid checkout session JSON: "+err.Error())
			return
		}
	}
	token := strings.TrimSpace(r.Header.Get("X-Agry-Tracker-Token"))
	if token == "" {
		token = strings.TrimSpace(body.TrackerToken)
	}
	ord, err := s.store.GetPreorderByToken(r.Context(), id, token)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if ord.PaymentStatus == domain.PaymentPaid {
		writeJSON(w, http.StatusOK, map[string]any{
			"mode":         "already_paid",
			"order_id":     ord.ID,
			"amount_cents": ord.TotalCents,
		})
		return
	}

	wallet, method := normalizePreorderWallet(body.Wallet)
	qrCfg, _ := s.store.GetPaymentQRConfig(r.Context())

	// Select a configured live payment gateway (never silently route customer online checkout to local mock sandbox)
	var chosen payments.Provider
	if s.payments != nil && !s.payments.IsOfflineMode() {
		orderPref := []string{payments.ProviderPayMongo, payments.ProviderXendit, payments.ProviderMaya}
		if wallet == "MAYA" {
			orderPref = []string{payments.ProviderMaya, payments.ProviderPayMongo, payments.ProviderXendit}
		}
		for _, provName := range orderPref {
			p, err := s.payments.Resolve(provName, method)
			if err == nil && p != nil {
				chosen = p
				break
			}
		}
	}

	if chosen == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"mode":           "static_qr",
			"wallet":         wallet,
			"order_id":       ord.ID,
			"claim_code":     ord.ClaimCode,
			"amount_cents":   ord.TotalCents,
			"qr_image_url":   qrCfg.EffectiveImageURL(),
			"provider_label": qrCfg.ProviderLabel,
			"account_name":   qrCfg.AccountName,
			"mobile_mask":    qrCfg.MobileMask,
			"instructions":   qrCfg.Instructions,
		})
		return
	}

	settings, _ := s.store.GetSettings(r.Context())
	currency := settings.CurrencyCode
	if currency == "" {
		currency = "PHP"
	}
	retURL := strings.TrimSpace(body.ReturnURL)
	if retURL != "" && !strings.HasPrefix(retURL, "http://") && !strings.HasPrefix(retURL, "https://") {
		retURL = ""
	}
	idemKey := fmt.Sprintf("pre-chk-%d-%s-%d", ord.ID, wallet, time.Now().Unix()/30)
	if existingTx, found, fErr := s.store.FindPaymentByIdempotencyKey(r.Context(), idemKey); fErr == nil && found && strings.TrimSpace(existingTx.CheckoutURL) != "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"mode":         "gateway",
			"wallet":       wallet,
			"provider":     existingTx.Provider,
			"payment_id":   existingTx.ID,
			"order_id":     ord.ID,
			"claim_code":   ord.ClaimCode,
			"amount_cents": ord.TotalCents,
			"checkout_url": existingTx.CheckoutURL,
			"qr_payload":   existingTx.QRPayload,
			"status":       existingTx.Status,
		})
		return
	}
	sessRes, err := chosen.CreateSession(r.Context(), payments.CreateSessionRequest{
		IdempotencyKey: idemKey,
		OrderID:        ord.ID,
		QueueNumber:    ord.QueueNumber,
		StoreName:      settings.StoreName,
		AmountCents:    ord.TotalCents,
		Currency:       currency,
		PaymentMethod:  method,
		Description:    fmt.Sprintf("Agri Drive Thru Order %s (%s)", ord.ClaimCode, wallet),
		ReturnURL:      retURL,
		ExpiresAt:      time.Now().UTC().Add(payments.DefaultSessionTTL),
	})
	if err != nil || strings.TrimSpace(sessRes.CheckoutURL) == "" {
		// Graceful fallback to Merchant QR Ph so customer checkout is never blocked
		writeJSON(w, http.StatusOK, map[string]any{
			"mode":           "static_qr",
			"wallet":         wallet,
			"order_id":       ord.ID,
			"claim_code":     ord.ClaimCode,
			"amount_cents":   ord.TotalCents,
			"qr_image_url":   qrCfg.EffectiveImageURL(),
			"provider_label": qrCfg.ProviderLabel,
			"account_name":   qrCfg.AccountName,
			"mobile_mask":    qrCfg.MobileMask,
			"instructions":   qrCfg.Instructions,
			"gateway_notice": "Live gateway temporarily unavailable; showing Merchant QR Ph.",
		})
		return
	}

	savedTx, _, _, err := s.store.SavePaymentSession(r.Context(), store.PaymentSessionDraft{
		OrderID:           ord.ID,
		IdempotencyKey:    idemKey,
		Provider:          chosen.Name(),
		PaymentMethod:     method,
		Status:            sessRes.Status,
		AmountCents:       ord.TotalCents,
		Currency:          currency,
		ProviderSessionID: sessRes.ProviderSessionID,
		ProviderPaymentID: sessRes.ProviderPaymentID,
		ProviderReference: sessRes.ProviderReference,
		CheckoutURL:       sessRes.CheckoutURL,
		QRPayload:         sessRes.QRPayload,
		ExpiresAt:         sessRes.ExpiresAt.Format(time.RFC3339),
		Actor:             "online:" + wallet,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.broker.Publish("order.updated", ord.ID)
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":         "gateway",
		"wallet":       wallet,
		"provider":     chosen.Name(),
		"payment_id":   savedTx.ID,
		"order_id":     ord.ID,
		"claim_code":   ord.ClaimCode,
		"amount_cents": ord.TotalCents,
		"checkout_url": savedTx.CheckoutURL,
		"qr_payload":   savedTx.QRPayload,
		"status":       savedTx.Status,
	})
}

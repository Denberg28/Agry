package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/store"
)

// API — Editable Merchant GCash QR & Online Ordering Test Payment Endpoints
// Serves the active GCash QR image to Online Ordering APKs, /preorder, and Cashier POS,
// lets Admin/Manager update or reset the QR anytime via the QR Editor, and supports
// tracker-token-gated sandbox Test Payments when Test Payment Mode is enabled.

func paymentQRResponsePayload(cfg store.PaymentQRConfig) map[string]any {
	return map[string]any{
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
}

func (s *Server) handleGetPaymentQR(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.store.GetPaymentQRConfig(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, paymentQRResponsePayload(cfg))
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
	writeJSON(w, http.StatusOK, paymentQRResponsePayload(saved))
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
	writeJSON(w, http.StatusOK, paymentQRResponsePayload(saved))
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

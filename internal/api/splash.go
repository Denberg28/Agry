package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/store"
)

// API — Customizable Launch Splash Screen (Ads, Notifications & Reminders)
// Serves the active splash promo/reminder overlay to Online Order APK, Kiosk APK,
// Packing/Pickup Tablets, Customer Display, and Cashier POS, with Admin/Manager editing.

func splashResponsePayload(cfg store.SplashConfig) map[string]any {
	return map[string]any{
		"enabled":           cfg.Enabled,
		"badge":             cfg.Badge,
		"title":             cfg.Title,
		"subtitle":          cfg.Subtitle,
		"notification_text": cfg.NotificationText,
		"reminders":         cfg.Reminders,
		"cta_label":         cfg.CTALabel,
		"duration_sec":      cfg.DurationSec,
		"show_on_online":    cfg.ShowOnOnline,
		"show_on_kiosk":     cfg.ShowOnKiosk,
		"show_on_staff":     cfg.ShowOnStaff,
		"image_url":         strings.TrimSpace(cfg.CustomImageData),
		"has_custom_image":  strings.TrimSpace(cfg.CustomImageData) != "",
		"updated_at":        cfg.UpdatedAt,
	}
}

func (s *Server) handleGetSplash(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.store.GetSplashConfig(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, splashResponsePayload(cfg))
}

func (s *Server) handleUpdateSplash(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	var in struct {
		Enabled          bool     `json:"enabled"`
		Badge            string   `json:"badge"`
		Title            string   `json:"title"`
		Subtitle         string   `json:"subtitle"`
		NotificationText string   `json:"notification_text"`
		Reminders        []string `json:"reminders"`
		CTALabel         string   `json:"cta_label"`
		DurationSec      int      `json:"duration_sec"`
		ShowOnOnline     bool     `json:"show_on_online"`
		ShowOnKiosk      bool     `json:"show_on_kiosk"`
		ShowOnStaff      bool     `json:"show_on_staff"`
		CustomImageData  string   `json:"custom_image_data_url"`
		ClearCustomImage bool     `json:"clear_custom_image"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid splash config JSON: "+err.Error())
		return
	}
	saved, err := s.store.SaveSplashConfig(r.Context(), store.SplashConfig{
		Enabled:          in.Enabled,
		Badge:            in.Badge,
		Title:            in.Title,
		Subtitle:         in.Subtitle,
		NotificationText: in.NotificationText,
		Reminders:        in.Reminders,
		CTALabel:         in.CTALabel,
		DurationSec:      in.DurationSec,
		ShowOnOnline:     in.ShowOnOnline,
		ShowOnKiosk:      in.ShowOnKiosk,
		ShowOnStaff:      in.ShowOnStaff,
		CustomImageData:  in.CustomImageData,
	}, !in.ClearCustomImage)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "SPLASH_CONFIG_UPDATED",
		TargetType:    "splash",
		TargetID:      "launch",
		Detail:        fmt.Sprintf("enabled=%v title=%q duration=%ds custom_img=%v", saved.Enabled, saved.Title, saved.DurationSec, strings.TrimSpace(saved.CustomImageData) != ""),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("settings.updated", 0)
	writeJSON(w, http.StatusOK, splashResponsePayload(saved))
}

func (s *Server) handleResetSplash(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	saved, err := s.store.ResetSplashConfig(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "SPLASH_CONFIG_RESET",
		TargetType:    "splash",
		TargetID:      "launch",
		Detail:        "restored default splash ad & reminders",
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("settings.updated", 0)
	writeJSON(w, http.StatusOK, splashResponsePayload(saved))
}

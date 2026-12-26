package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/Denberg28/Agry/internal/domain"
)

// Store — Customizable Launch Splash Screen (Advertisements, Notifications & Reminders)
// Lazada/Shopee style launch overlay persisted in the existing settings KV table (splash_* keys,
// zero schema migration) and synced across Windows Cashier, Online Ordering APK, Kiosk & Tablets.

const (
	MaxSplashImageDataURLLen = 650000 // ~480 KB base64 image limit to keep SQLite & D1 fast
	MaxSplashReminders       = 6
)

// SplashConfig holds customizable promo banner, notification strip, reminders, and timing.
type SplashConfig struct {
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
	CustomImageData  string   `json:"custom_image_data_url,omitempty"`
	UpdatedAt        string   `json:"updated_at"`
}

// DefaultSplashConfig returns the out-of-the-box Agri Drive Thru promo & reminder splash config.
func DefaultSplashConfig() SplashConfig {
	return SplashConfig{
		Enabled:          true,
		Badge:            "FRESH HARVEST PROMO",
		Title:            "Welcome to Agri Drive Thru!",
		Subtitle:         "Fresh farm produce, Benguet veggies, rice & quality meat — packed fast for your drive-thru pickup.",
		NotificationText: "Same-day Drive-Thru Pickup open daily · Pay via GCash QR or Cash at Window",
		Reminders: []string{
			"Keep your Pickup Code (AG-XXXX) ready at the Drive-Thru Window",
			"Weighted produce & meat (kg) adjust to exact packed scale weight",
			"Tap Open GCash App to save our QR to Gallery & copy exact order total",
		},
		CTALabel:        "Start Ordering →",
		DurationSec:     5,
		ShowOnOnline:    true,
		ShowOnKiosk:     true,
		ShowOnStaff:     true,
		CustomImageData: "",
		UpdatedAt:       "",
	}
}

// Normalize validates and clamps SplashConfig fields cleanly.
func (c SplashConfig) Normalize() (SplashConfig, error) {
	out := c
	out.Badge = trimMax(out.Badge, 36)
	if out.Badge == "" {
		out.Badge = "ANNOUNCEMENT"
	}
	out.Title = trimMax(out.Title, 90)
	if out.Title == "" {
		out.Title = "Welcome to Agri Drive Thru!"
	}
	out.Subtitle = trimMax(out.Subtitle, 240)
	out.NotificationText = trimMax(out.NotificationText, 180)
	out.CTALabel = trimMax(out.CTALabel, 32)
	if out.CTALabel == "" {
		out.CTALabel = "Continue →"
	}
	if out.DurationSec < 2 {
		out.DurationSec = 2
	}
	if out.DurationSec > 20 {
		out.DurationSec = 20
	}

	cleanRem := make([]string, 0, len(out.Reminders))
	for _, r := range out.Reminders {
		line := trimMax(r, 140)
		if line != "" {
			cleanRem = append(cleanRem, line)
			if len(cleanRem) >= MaxSplashReminders {
				break
			}
		}
	}
	out.Reminders = cleanRem

	out.CustomImageData = strings.TrimSpace(out.CustomImageData)
	if out.CustomImageData != "" {
		if len(out.CustomImageData) > MaxSplashImageDataURLLen {
			return out, fmt.Errorf("%w: uploaded splash banner image is too large (max ~450 KB)", domain.ErrInvalidInput)
		}
		validPrefix := strings.HasPrefix(out.CustomImageData, "data:image/png;base64,") ||
			strings.HasPrefix(out.CustomImageData, "data:image/jpeg;base64,") ||
			strings.HasPrefix(out.CustomImageData, "data:image/webp;base64,")
		if !validPrefix {
			return out, fmt.Errorf("%w: splash banner image must be PNG, JPEG, or WebP data URL", domain.ErrInvalidInput)
		}
	}
	return out, nil
}

// GetSplashConfig reads the active Launch Splash Screen configuration from SQLite settings.
func (s *Store) GetSplashConfig(ctx context.Context) (SplashConfig, error) {
	cfg := DefaultSplashConfig()
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings WHERE key LIKE 'splash_%';`)
	if err != nil {
		return cfg, err
	}
	defer rows.Close()

	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return cfg, err
		}
		switch k {
		case "splash_enabled":
			cfg.Enabled = v == "1" || strings.EqualFold(v, "true")
		case "splash_badge":
			if strings.TrimSpace(v) != "" {
				cfg.Badge = v
			}
		case "splash_title":
			if strings.TrimSpace(v) != "" {
				cfg.Title = v
			}
		case "splash_subtitle":
			cfg.Subtitle = v
		case "splash_notification":
			cfg.NotificationText = v
		case "splash_reminders_json":
			var parsed []string
			if json.Unmarshal([]byte(v), &parsed) == nil {
				cfg.Reminders = parsed
			}
		case "splash_cta_label":
			if strings.TrimSpace(v) != "" {
				cfg.CTALabel = v
			}
		case "splash_duration_sec":
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
				cfg.DurationSec = n
			}
		case "splash_show_online":
			cfg.ShowOnOnline = v == "1" || strings.EqualFold(v, "true")
		case "splash_show_kiosk":
			cfg.ShowOnKiosk = v == "1" || strings.EqualFold(v, "true")
		case "splash_show_staff":
			cfg.ShowOnStaff = v == "1" || strings.EqualFold(v, "true")
		case "splash_custom_image":
			cfg.CustomImageData = v
		case "splash_updated_at":
			cfg.UpdatedAt = v
		}
	}
	if err := rows.Err(); err != nil {
		return cfg, err
	}
	if norm, err := cfg.Normalize(); err == nil {
		return norm, nil
	}
	return cfg, nil
}

// SaveSplashConfig persists Launch Splash Screen settings atomically.
func (s *Store) SaveSplashConfig(ctx context.Context, in SplashConfig, keepExistingImage bool) (SplashConfig, error) {
	if keepExistingImage && strings.TrimSpace(in.CustomImageData) == "" {
		if prev, err := s.GetSplashConfig(ctx); err == nil {
			in.CustomImageData = prev.CustomImageData
		}
	}
	norm, err := in.Normalize()
	if err != nil {
		return SplashConfig{}, err
	}
	norm.UpdatedAt = s.nowUTC()
	remJSON, _ := json.Marshal(norm.Reminders)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SplashConfig{}, err
	}
	defer func() { _ = tx.Rollback() }()

	pairs := map[string]string{
		"splash_enabled":        strconv.FormatBool(norm.Enabled),
		"splash_badge":          norm.Badge,
		"splash_title":          norm.Title,
		"splash_subtitle":       norm.Subtitle,
		"splash_notification":   norm.NotificationText,
		"splash_reminders_json": string(remJSON),
		"splash_cta_label":      norm.CTALabel,
		"splash_duration_sec":   strconv.Itoa(norm.DurationSec),
		"splash_show_online":    strconv.FormatBool(norm.ShowOnOnline),
		"splash_show_kiosk":     strconv.FormatBool(norm.ShowOnKiosk),
		"splash_show_staff":     strconv.FormatBool(norm.ShowOnStaff),
		"splash_custom_image":   norm.CustomImageData,
		"splash_updated_at":     norm.UpdatedAt,
	}
	for k, v := range pairs {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO settings (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value;
		`, k, v); err != nil {
			return SplashConfig{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return SplashConfig{}, err
	}
	return norm, nil
}

// ResetSplashConfig restores the default promo splash content and clears any uploaded banner image.
func (s *Store) ResetSplashConfig(ctx context.Context) (SplashConfig, error) {
	return s.SaveSplashConfig(ctx, DefaultSplashConfig(), false)
}

package store

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
)

// Store — Editable Merchant GCash / QR Ph Payment QR & Sandbox Test-Payment Config
// Persisted inside the existing settings KV table (pay_qr_* keys — zero schema bump)
// so Windows Cashier POS, Online Ordering APK, and Cloudflare Workers stay in parity.

const (
	DefaultPaymentQRImagePath = "/assets/gcash-qr-default.jpg"
	MaxPaymentQRDataURLLen    = 650000 // ~480 KB base64 image limit to keep SQLite & D1 fast
)

// PaymentQRConfig holds the merchant's GCash / QR Ph display image, labels, and test-payment toggle.
type PaymentQRConfig struct {
	Enabled            bool   `json:"enabled"`
	ProviderLabel      string `json:"provider_label"`
	AccountName        string `json:"account_name"`
	MobileMask         string `json:"mobile_mask"`
	Instructions       string `json:"instructions"`
	TestPaymentEnabled bool   `json:"test_payment_enabled"`
	CustomQRDataURL    string `json:"custom_qr_data_url,omitempty"`
	UpdatedAt          string `json:"updated_at"`
}

// DefaultPaymentQRConfig returns the initial GCash QR settings pre-bound to the bundled QR image.
func DefaultPaymentQRConfig() PaymentQRConfig {
	return PaymentQRConfig{
		Enabled:            true,
		ProviderLabel:      "GCash / InstaPay QR Ph",
		AccountName:        "MA***U D.",
		MobileMask:         "+63 945 889 ••••",
		Instructions:       "Scan with GCash, Maya, or any InstaPay app and enter the exact Order Total. Enter your GCash Ref # below, or tap Test Payment when demo mode is enabled.",
		TestPaymentEnabled: true,
		CustomQRDataURL:    "",
		UpdatedAt:          "",
	}
}

// EffectiveImageURL returns the uploaded custom QR data URL or falls back to the bundled default GCash QR.
func (c PaymentQRConfig) EffectiveImageURL() string {
	if strings.TrimSpace(c.CustomQRDataURL) != "" {
		return strings.TrimSpace(c.CustomQRDataURL)
	}
	return DefaultPaymentQRImagePath
}

// Normalize validates and bounds-checks PaymentQRConfig fields.
func (c PaymentQRConfig) Normalize() (PaymentQRConfig, error) {
	out := c
	out.ProviderLabel = trimMax(out.ProviderLabel, 64)
	if out.ProviderLabel == "" {
		out.ProviderLabel = "GCash / InstaPay QR Ph"
	}
	out.AccountName = trimMax(out.AccountName, 64)
	out.MobileMask = trimMax(out.MobileMask, 48)
	out.Instructions = trimMax(out.Instructions, 320)
	out.CustomQRDataURL = strings.TrimSpace(out.CustomQRDataURL)
	if out.CustomQRDataURL != "" {
		if len(out.CustomQRDataURL) > MaxPaymentQRDataURLLen {
			return out, fmt.Errorf("%w: uploaded QR image is too large (max ~450 KB)", domain.ErrInvalidInput)
		}
		validPrefix := strings.HasPrefix(out.CustomQRDataURL, "data:image/png;base64,") ||
			strings.HasPrefix(out.CustomQRDataURL, "data:image/jpeg;base64,") ||
			strings.HasPrefix(out.CustomQRDataURL, "data:image/webp;base64,")
		if !validPrefix {
			return out, fmt.Errorf("%w: custom QR image must be a base64 PNG, JPEG, or WebP data URL", domain.ErrInvalidInput)
		}
	}
	return out, nil
}

// GetPaymentQRConfig loads the merchant's GCash QR configuration from SQLite settings.
func (s *Store) GetPaymentQRConfig(ctx context.Context) (PaymentQRConfig, error) {
	cfg := DefaultPaymentQRConfig()
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings WHERE key LIKE 'pay_qr_%';`)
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
		case "pay_qr_enabled":
			cfg.Enabled = v == "1" || strings.EqualFold(v, "true")
		case "pay_qr_provider_label":
			if strings.TrimSpace(v) != "" {
				cfg.ProviderLabel = v
			}
		case "pay_qr_account_name":
			cfg.AccountName = v
		case "pay_qr_mobile_mask":
			cfg.MobileMask = v
		case "pay_qr_instructions":
			cfg.Instructions = v
		case "pay_qr_test_enabled":
			cfg.TestPaymentEnabled = v == "1" || strings.EqualFold(v, "true")
		case "pay_qr_custom_data_url":
			cfg.CustomQRDataURL = v
		case "pay_qr_updated_at":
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

// SavePaymentQRConfig persists updated GCash QR settings atomically.
func (s *Store) SavePaymentQRConfig(ctx context.Context, in PaymentQRConfig, keepExistingImage bool) (PaymentQRConfig, error) {
	if keepExistingImage && strings.TrimSpace(in.CustomQRDataURL) == "" {
		if prev, err := s.GetPaymentQRConfig(ctx); err == nil {
			in.CustomQRDataURL = prev.CustomQRDataURL
		}
	}
	norm, err := in.Normalize()
	if err != nil {
		return PaymentQRConfig{}, err
	}
	norm.UpdatedAt = s.nowUTC()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PaymentQRConfig{}, err
	}
	defer func() { _ = tx.Rollback() }()

	pairs := map[string]string{
		"pay_qr_enabled":         strconv.FormatBool(norm.Enabled),
		"pay_qr_provider_label":  norm.ProviderLabel,
		"pay_qr_account_name":    norm.AccountName,
		"pay_qr_mobile_mask":     norm.MobileMask,
		"pay_qr_instructions":    norm.Instructions,
		"pay_qr_test_enabled":    strconv.FormatBool(norm.TestPaymentEnabled),
		"pay_qr_custom_data_url": norm.CustomQRDataURL,
		"pay_qr_updated_at":      norm.UpdatedAt,
	}
	for k, v := range pairs {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO settings (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value;
		`, k, v); err != nil {
			return PaymentQRConfig{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return PaymentQRConfig{}, err
	}
	return norm, nil
}

// ResetPaymentQRImage restores the bundled default GCash QR image while keeping labels intact.
func (s *Store) ResetPaymentQRImage(ctx context.Context) (PaymentQRConfig, error) {
	cur, err := s.GetPaymentQRConfig(ctx)
	if err != nil {
		return PaymentQRConfig{}, err
	}
	cur.CustomQRDataURL = ""
	return s.SavePaymentQRConfig(ctx, cur, false)
}

// MarkPreorderTestPaid settles an online customer preorder using a clearly labeled sandbox
// TEST-GCASH-* reference when Admin has enabled Test Payment Mode in the QR Editor.
// Strictly gated by the order's private tracker_token so third parties cannot tamper with orders.
func (s *Store) MarkPreorderTestPaid(ctx context.Context, orderID int64, trackerToken, refNote string) (domain.PreorderTrackView, error) {
	qrCfg, err := s.GetPaymentQRConfig(ctx)
	if err != nil {
		return domain.PreorderTrackView{}, err
	}
	if !qrCfg.TestPaymentEnabled {
		return domain.PreorderTrackView{}, fmt.Errorf("%w: test payment mode is disabled in GCash QR settings", domain.ErrForbidden)
	}
	tok := strings.TrimSpace(trackerToken)
	if tok == "" {
		return domain.PreorderTrackView{}, domain.ErrForbidden
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.PreorderTrackView{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var (
		status        string
		paymentStatus string
		dbToken       string
		totalCents    int64
		version       int
	)
	err = tx.QueryRowContext(ctx, `
		SELECT status, payment_status, tracker_token, total_cents, version
		FROM orders WHERE id = ?;
	`, orderID).Scan(&status, &paymentStatus, &dbToken, &totalCents, &version)
	if err == sql.ErrNoRows {
		return domain.PreorderTrackView{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.PreorderTrackView{}, err
	}
	if dbToken == "" || subtle.ConstantTimeCompare([]byte(dbToken), []byte(tok)) != 1 {
		return domain.PreorderTrackView{}, domain.ErrForbidden
	}
	if domain.OrderStatus(status) == domain.StatusCancelled || domain.OrderStatus(status) == domain.StatusVoided {
		return domain.PreorderTrackView{}, fmt.Errorf("%w: cannot pay a cancelled or voided order", domain.ErrInvalidTransition)
	}
	if domain.PaymentStatus(paymentStatus) == domain.PaymentPaid {
		// Idempotent replay: already paid
		_ = tx.Rollback()
		existing, gerr := s.GetOrder(ctx, orderID)
		if gerr != nil {
			return domain.PreorderTrackView{}, gerr
		}
		return toPreorderTrackView(existing, false), nil
	}

	cleanRef := trimMax(refNote, 48)
	if cleanRef == "" || !strings.HasPrefix(strings.ToUpper(cleanRef), "TEST-") {
		cleanRef = fmt.Sprintf("TEST-GCASH-%s", time.Now().UTC().Format("150405"))
	}
	now := s.nowUTC()
	res, err := tx.ExecContext(ctx, `
		UPDATE orders
		SET payment_status = ?, payment_method = ?, payment_ref = ?,
		    amount_tendered_cents = total_cents, change_cents = 0,
		    version = version + 1, updated_at = ?
		WHERE id = ? AND version = ?;
	`, domain.PaymentPaid, domain.MethodGCash, cleanRef, now, orderID, version)
	if err != nil {
		return domain.PreorderTrackView{}, err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return domain.PreorderTrackView{}, domain.ErrConflict
	}

	if err := insertAuditTx(ctx, tx, orderID, "PREORDER_TEST_PAID", "online-test-pay",
		fmt.Sprintf("method=GCASH ref=%s amount_cents=%d (SANDBOX TEST PAYMENT)", cleanRef, totalCents), now); err != nil {
		return domain.PreorderTrackView{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.PreorderTrackView{}, err
	}
	updated, err := s.GetOrder(ctx, orderID)
	if err != nil {
		return domain.PreorderTrackView{}, err
	}
	return toPreorderTrackView(updated, false), nil
}

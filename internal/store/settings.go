package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/Denberg28/Agry/internal/domain"
)

// Store — Persistent store settings
// Reads operator-configured store metadata, tax rate, and drive-thru SLA targets,
// falling back to domain.DefaultSettings() for any unset key.
func (s *Store) GetSettings(ctx context.Context) (domain.Settings, error) {
	cfg := domain.DefaultSettings()

	rows, err := s.db.QueryContext(ctx, "SELECT key, value FROM settings;")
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
		case "store_name":
			if strings.TrimSpace(v) != "" {
				cfg.StoreName = v
			}
		case "branch_code":
			if strings.TrimSpace(v) != "" {
				cfg.BranchCode = strings.ToUpper(strings.TrimSpace(v))
			}
		case "store_address":
			cfg.StoreAddress = v
		case "currency_code":
			if strings.TrimSpace(v) != "" {
				cfg.CurrencyCode = v
			}
		case "currency_symbol":
			if strings.TrimSpace(v) != "" {
				cfg.CurrencySymbol = v
			}
		case "tax_rate_bps":
			if parsed, err := strconv.ParseInt(v, 10, 64); err == nil && parsed >= 0 && parsed <= domain.MaxTaxRateBps {
				cfg.TaxRateBps = parsed
			}
		case "sla_warn_sec":
			if parsed, err := strconv.ParseInt(v, 10, 64); err == nil && parsed >= 30 {
				cfg.SLAWarnSec = parsed
			}
		case "sla_crit_sec":
			if parsed, err := strconv.ParseInt(v, 10, 64); err == nil && parsed >= 60 {
				cfg.SLACritSec = parsed
			}
		case "receipt_footer":
			cfg.ReceiptFooter = v
		case "receipt_template":
			var tpl domain.ReceiptTemplate
			if err := json.Unmarshal([]byte(v), &tpl); err == nil {
				norm := tpl.Normalize()
				cfg.ReceiptTemplate = &norm
			}
		case "lanes":
			var lanes []string
			if err := json.Unmarshal([]byte(v), &lanes); err == nil && len(lanes) > 0 {
				cfg.Lanes = lanes
			}
		case "preorders_enabled":
			if parsed, err := strconv.ParseBool(v); err == nil {
				cfg.PreordersEnabled = parsed
			}
		case "pickup_slots":
			var slots []string
			if err := json.Unmarshal([]byte(v), &slots); err == nil && len(slots) > 0 {
				cfg.PickupSlots = slots
			}
		}
	}
	if cfg.ReceiptTemplate == nil {
		defTpl := domain.DefaultReceiptTemplate()
		cfg.ReceiptTemplate = &defTpl
	}
	return cfg, rows.Err()
}

// UpdateSettings validates and atomically persists store settings.
func (s *Store) UpdateSettings(ctx context.Context, in domain.Settings) (domain.Settings, error) {
	in.StoreName = strings.TrimSpace(in.StoreName)
	in.BranchCode = strings.ToUpper(strings.TrimSpace(in.BranchCode))
	in.StoreAddress = strings.TrimSpace(in.StoreAddress)
	in.CurrencyCode = strings.ToUpper(strings.TrimSpace(in.CurrencyCode))
	in.CurrencySymbol = strings.TrimSpace(in.CurrencySymbol)
	in.ReceiptFooter = strings.TrimSpace(in.ReceiptFooter)

	if in.StoreName == "" {
		return in, fmt.Errorf("%w: store_name is required", domain.ErrInvalidInput)
	}
	if in.BranchCode == "" {
		in.BranchCode = "MAIN"
	}
	if len(in.BranchCode) > 24 {
		in.BranchCode = in.BranchCode[:24]
	}
	if in.CurrencyCode == "" {
		in.CurrencyCode = "PHP"
	}
	if in.CurrencySymbol == "" {
		in.CurrencySymbol = "₱"
	}
	if in.TaxRateBps < 0 || in.TaxRateBps > domain.MaxTaxRateBps {
		return in, fmt.Errorf("%w: tax_rate_bps must be between 0 and %d", domain.ErrInvalidInput, domain.MaxTaxRateBps)
	}
	if in.SLAWarnSec < 30 {
		in.SLAWarnSec = 180
	}
	if in.SLACritSec <= in.SLAWarnSec {
		in.SLACritSec = in.SLAWarnSec + 120
	}

	cleanedLanes := make([]string, 0, len(in.Lanes))
	for _, lane := range in.Lanes {
		if l := strings.TrimSpace(lane); l != "" {
			cleanedLanes = append(cleanedLanes, l)
		}
	}
	if len(cleanedLanes) == 0 {
		cleanedLanes = domain.DefaultSettings().Lanes
	}
	in.Lanes = cleanedLanes

	cleanedSlots := make([]string, 0, len(in.PickupSlots))
	for _, slot := range in.PickupSlots {
		if sl := strings.TrimSpace(slot); sl != "" {
			cleanedSlots = append(cleanedSlots, sl)
		}
	}
	if len(cleanedSlots) == 0 {
		cleanedSlots = domain.DefaultSettings().PickupSlots
	}
	in.PickupSlots = cleanedSlots

	// Preserve existing receipt_template when callers update general store settings without it.
	if in.ReceiptTemplate == nil {
		if cur, err := s.GetSettings(ctx); err == nil && cur.ReceiptTemplate != nil {
			cp := cur.ReceiptTemplate.Normalize()
			in.ReceiptTemplate = &cp
		} else {
			defTpl := domain.DefaultReceiptTemplate()
			in.ReceiptTemplate = &defTpl
		}
	} else {
		norm := in.ReceiptTemplate.Normalize()
		in.ReceiptTemplate = &norm
	}

	lanesJSON, err := json.Marshal(in.Lanes)
	if err != nil {
		return in, err
	}
	slotsJSON, err := json.Marshal(in.PickupSlots)
	if err != nil {
		return in, err
	}
	tplJSON, err := json.Marshal(in.ReceiptTemplate)
	if err != nil {
		return in, err
	}

	pairs := map[string]string{
		"store_name":        in.StoreName,
		"branch_code":       in.BranchCode,
		"store_address":     in.StoreAddress,
		"currency_code":     in.CurrencyCode,
		"currency_symbol":   in.CurrencySymbol,
		"tax_rate_bps":      strconv.FormatInt(in.TaxRateBps, 10),
		"sla_warn_sec":      strconv.FormatInt(in.SLAWarnSec, 10),
		"sla_crit_sec":      strconv.FormatInt(in.SLACritSec, 10),
		"receipt_footer":    in.ReceiptFooter,
		"receipt_template":  string(tplJSON),
		"lanes":             string(lanesJSON),
		"preorders_enabled": strconv.FormatBool(in.PreordersEnabled),
		"pickup_slots":      string(slotsJSON),
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return in, err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value;
	`)
	if err != nil {
		return in, err
	}
	defer stmt.Close()

	for k, v := range pairs {
		if _, err := stmt.ExecContext(ctx, k, v); err != nil {
			return in, err
		}
	}
	if err := tx.Commit(); err != nil {
		return in, err
	}
	return in, nil
}

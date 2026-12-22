package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/hardware"
)

// Store — Persistent local POS hardware configuration (settings key-value table)
// Stores printer, RJ11 cash drawer, and weighing scale configuration using hw_* keys
// inside the existing settings table so no SQLite schema version bump is required.
func (s *Store) GetHardwareConfig(ctx context.Context) (hardware.Config, error) {
	cfg := hardware.DefaultConfig()
	if s == nil || s.db == nil {
		return cfg, nil
	}

	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings WHERE key LIKE 'hw_%';`)
	if err != nil {
		return cfg, err
	}
	defer rows.Close()

	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return cfg, err
		}
		v = strings.TrimSpace(v)
		switch k {
		case "hw_printer_mode":
			if v != "" {
				cfg.PrinterMode = v
			}
		case "hw_printer_target":
			cfg.PrinterTarget = v
		case "hw_printer_width":
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				cfg.PrinterWidth = n
			}
		case "hw_drawer_enabled":
			if b, err := strconv.ParseBool(v); err == nil {
				cfg.DrawerEnabled = b
			}
		case "hw_scale_mode":
			if v != "" {
				cfg.ScaleMode = v
			}
		case "hw_scale_target":
			cfg.ScaleTarget = v
		case "hw_scale_baud":
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				cfg.ScaleBaud = n
			}
		case "hw_scale_max_age_ms":
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				cfg.ScaleMaxAgeMs = n
			}
		}
	}
	if err := rows.Err(); err != nil {
		return cfg, err
	}
	validated, err := cfg.Validate()
	if err != nil {
		return hardware.DefaultConfig(), nil
	}
	return validated, nil
}

// SaveHardwareConfig validates and atomically persists peripheral configuration.
func (s *Store) SaveHardwareConfig(ctx context.Context, in hardware.Config) (hardware.Config, error) {
	validated, err := in.Validate()
	if err != nil {
		return hardware.Config{}, fmt.Errorf("%w: %v", domain.ErrInvalidInput, err)
	}

	pairs := map[string]string{
		"hw_printer_mode":     validated.PrinterMode,
		"hw_printer_target":   validated.PrinterTarget,
		"hw_printer_width":    strconv.Itoa(validated.PrinterWidth),
		"hw_drawer_enabled":   strconv.FormatBool(validated.DrawerEnabled),
		"hw_scale_mode":       validated.ScaleMode,
		"hw_scale_target":     validated.ScaleTarget,
		"hw_scale_baud":       strconv.Itoa(validated.ScaleBaud),
		"hw_scale_max_age_ms": strconv.Itoa(validated.ScaleMaxAgeMs),
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return validated, err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value;
	`)
	if err != nil {
		return validated, err
	}
	defer stmt.Close()

	for k, v := range pairs {
		if _, err := stmt.ExecContext(ctx, k, v); err != nil {
			return validated, err
		}
	}
	if err := tx.Commit(); err != nil {
		return validated, err
	}
	return validated, nil
}

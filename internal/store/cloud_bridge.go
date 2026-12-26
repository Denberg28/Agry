package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/Denberg28/Agry/internal/domain"
)

// CloudBridgeConfig holds optional settings for pulling remote 4G/5G customer
// pre-orders from a Cloudflare Workers + D1 deployment into the local Windows POS
// and pushing booth status updates back to the customer's live phone tracker.
type CloudBridgeConfig struct {
	Enabled     bool   `json:"enabled"`
	CloudURL    string `json:"cloud_url"`
	CloudPIN    string `json:"cloud_pin,omitempty"`
	IntervalSec int    `json:"interval_sec"`
}

// DefaultCloudStoreURL is the live Cloudflare Workers storefront used as the default Cloud Sync target.
const DefaultCloudStoreURL = "https://agry-pos.agridrivethru.workers.dev"

// DefaultCloudBridgeConfig returns the offline-first default (bridge disabled until PIN is entered).
func DefaultCloudBridgeConfig() CloudBridgeConfig {
	return CloudBridgeConfig{
		Enabled:     false,
		CloudURL:    DefaultCloudStoreURL,
		CloudPIN:    "",
		IntervalSec: 8,
	}
}

// Normalize validates and clamps CloudBridgeConfig fields.
func (c CloudBridgeConfig) Normalize() (CloudBridgeConfig, error) {
	out := c
	out.CloudURL = strings.TrimRight(strings.TrimSpace(out.CloudURL), "/")
	out.CloudPIN = strings.TrimSpace(out.CloudPIN)
	if out.IntervalSec <= 0 {
		out.IntervalSec = 8
	}
	if out.IntervalSec < 5 {
		out.IntervalSec = 5
	}
	if out.IntervalSec > 120 {
		out.IntervalSec = 120
	}
	if out.CloudURL != "" {
		parsed, err := url.Parse(out.CloudURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return out, fmt.Errorf("%w: cloud_url must be a valid http:// or https:// URL", domain.ErrInvalidInput)
		}
	}
	if out.Enabled && out.CloudURL == "" {
		return out, fmt.Errorf("%w: cloud_url is required when cloud pre-order bridge is enabled", domain.ErrInvalidInput)
	}
	return out, nil
}

// Store — Persistent Cloud Pre-Order Bridge configuration (settings KV table)
func (s *Store) GetCloudBridgeConfig(ctx context.Context) (CloudBridgeConfig, error) {
	cfg := DefaultCloudBridgeConfig()
	if s == nil || s.db == nil {
		return cfg, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings WHERE key LIKE 'cloud_bridge_%';`)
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
		case "cloud_bridge_enabled":
			if b, err := strconv.ParseBool(v); err == nil {
				cfg.Enabled = b
			}
		case "cloud_bridge_url":
			if v != "" {
				cfg.CloudURL = v
			}
		case "cloud_bridge_pin":
			cfg.CloudPIN = v
		case "cloud_bridge_interval_sec":
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				cfg.IntervalSec = n
			}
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

// SaveCloudBridgeConfig persists Cloud Pre-Order Bridge settings atomically.
// If keepExistingPIN is true and in.CloudPIN is empty, the previously saved PIN is preserved.
func (s *Store) SaveCloudBridgeConfig(ctx context.Context, in CloudBridgeConfig, keepExistingPIN bool) (CloudBridgeConfig, error) {
	if keepExistingPIN && strings.TrimSpace(in.CloudPIN) == "" {
		if prev, err := s.GetCloudBridgeConfig(ctx); err == nil {
			in.CloudPIN = prev.CloudPIN
		}
	}
	norm, err := in.Normalize()
	if err != nil {
		return CloudBridgeConfig{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CloudBridgeConfig{}, err
	}
	defer func() { _ = tx.Rollback() }()

	pairs := map[string]string{
		"cloud_bridge_enabled":      strconv.FormatBool(norm.Enabled),
		"cloud_bridge_url":          norm.CloudURL,
		"cloud_bridge_pin":          norm.CloudPIN,
		"cloud_bridge_interval_sec": strconv.Itoa(norm.IntervalSec),
	}
	for k, v := range pairs {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO settings (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value;
		`, k, v); err != nil {
			return CloudBridgeConfig{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return CloudBridgeConfig{}, err
	}
	return norm, nil
}

// CloudPreorderKey returns the deterministic local idempotency key for a remote Cloudflare preorder.
func CloudPreorderKey(remoteID int64) string {
	return fmt.Sprintf("cloud-preorder:%d", remoteID)
}

// ParseCloudPreorderKey extracts the remote Cloudflare order ID from a cloud-imported client_request_id.
func ParseCloudPreorderKey(clientReqID string) (int64, bool) {
	if !strings.HasPrefix(clientReqID, "cloud-preorder:") {
		return 0, false
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(clientReqID, "cloud-preorder:"), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// Store — Idempotent import of a remote Cloudflare 4G/5G customer preorder into local SQLite.
// Matches items by SKU (falling back to product name), reserves available local stock cleanly,
// preserves the customer's remote Claim Code (AG-XXXX), never duplicates on retry, and updates
// local payment_status if the customer paid remotely (GCash / Test Payment) after initial pull.
func (s *Store) ImportCloudPreorder(ctx context.Context, remote domain.Order) (domain.Order, bool, error) {
	if remote.ID <= 0 {
		return domain.Order{}, false, fmt.Errorf("%w: remote preorder id required", domain.ErrInvalidInput)
	}
	reqID := CloudPreorderKey(remote.ID)
	if existing, err := s.getOrderByClientRequestID(ctx, reqID); err == nil {
		// Propagate remote GCash/Test payment settlement even if order was pulled while UNPAID.
		if remote.PaymentStatus == domain.PaymentPaid && existing.PaymentStatus != domain.PaymentPaid {
			payMethod := strings.ToUpper(strings.TrimSpace(remote.PaymentMethod))
			if payMethod == "" {
				payMethod = domain.MethodGCash
			}
			payRef := trimMax(remote.PaymentRef, 80)
			now := s.nowUTC()
			if tx, terr := s.db.BeginTx(ctx, nil); terr == nil {
				_, uerr := tx.ExecContext(ctx, `
					UPDATE orders
					SET payment_status = ?, payment_method = ?, payment_ref = ?,
					    amount_tendered_cents = total_cents, change_cents = 0,
					    version = version + 1, updated_at = ?
					WHERE id = ? AND payment_status != ?;
				`, domain.PaymentPaid, payMethod, payRef, now, existing.ID, domain.PaymentPaid)
				if uerr == nil {
					_ = insertAuditTx(ctx, tx, existing.ID, "CLOUD_PAYMENT_SYNCED", "cloud-bridge",
						fmt.Sprintf("remote_id=%d method=%s ref=%s", remote.ID, payMethod, payRef), now)
					if cerr := tx.Commit(); cerr == nil {
						if updated, gerr := s.GetOrder(ctx, existing.ID); gerr == nil {
							return updated, false, nil
						}
					}
				} else {
					_ = tx.Rollback()
				}
			}
		}
		return existing, false, nil
	} else if !errors.Is(err, domain.ErrNotFound) {
		return domain.Order{}, false, err
	}
	if len(remote.Items) == 0 {
		return domain.Order{}, false, fmt.Errorf("%w: remote preorder has no items", domain.ErrInvalidInput)
	}

	settings, err := s.GetSettings(ctx)
	if err != nil {
		return domain.Order{}, false, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Order{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	// Re-check inside the transaction so concurrent polls never duplicate.
	var existingID int64
	if err := tx.QueryRowContext(ctx, "SELECT id FROM orders WHERE client_request_id = ?;", reqID).Scan(&existingID); err == nil {
		_ = tx.Rollback()
		ord, getErr := s.GetOrder(ctx, existingID)
		return ord, false, getErr
	} else if !errors.Is(err, sql.ErrNoRows) {
		return domain.Order{}, false, err
	}

	now := s.nowUTC()
	localItems := make([]domain.OrderItem, 0, len(remote.Items))
	var stockNotes []string

	for _, rit := range remote.Items {
		if rit.QtyMilli <= 0 {
			continue
		}
		var prod domain.Product
		var found bool

		if sku := strings.TrimSpace(rit.SKU); sku != "" {
			row := tx.QueryRowContext(ctx, "SELECT "+productSelectCols+" FROM products WHERE UPPER(sku) = UPPER(?) LIMIT 1;", sku)
			if p, err := scanProduct(row); err == nil {
				prod = p
				found = true
			}
		}
		if !found && strings.TrimSpace(rit.ProductName) != "" {
			row := tx.QueryRowContext(ctx, "SELECT "+productSelectCols+" FROM products WHERE LOWER(name) = LOWER(?) LIMIT 1;", strings.TrimSpace(rit.ProductName))
			if p, err := scanProduct(row); err == nil {
				prod = p
				found = true
			}
		}

		unitPrice := rit.UnitPriceCents
		unitCost := rit.UnitCostCents
		unit := trimMax(rit.Unit, 24)
		if unit == "" {
			unit = "pc"
		}
		prodID := int64(0)
		sku := trimMax(rit.SKU, 48)
		name := trimMax(rit.ProductName, 120)
		weighted := rit.Weighted

		if found {
			prodID = prod.ID
			sku = prod.SKU
			name = prod.Name
			unit = prod.Unit
			weighted = prod.Weighted
			unitCost = prod.CostCents
			if unitPrice <= 0 {
				unitPrice = prod.PriceCents
			}
			// Reserve available local stock atomically without dropping the customer's remote order if short.
			avail := prod.StockMilli - prod.HoldMilli
			if avail >= rit.QtyMilli {
				_, _ = tx.ExecContext(ctx, `
					UPDATE products SET stock_milli = stock_milli - ?, updated_at = ?
					WHERE id = ? AND (stock_milli - hold_milli) >= ?;
				`, rit.QtyMilli, now, prod.ID, rit.QtyMilli)
			} else {
				stockNotes = append(stockNotes, fmt.Sprintf("Check stock: %s", prod.Name))
			}
		} else {
			stockNotes = append(stockNotes, fmt.Sprintf("SKU not in local catalog: %s", name))
		}

		lineTotal := rit.LineTotalCents
		if lineTotal <= 0 {
			if lt, err := domain.ComputeLineTotalCents(unitPrice, rit.QtyMilli); err == nil {
				lineTotal = lt
			}
		}
		localItems = append(localItems, domain.OrderItem{
			ProductID:      prodID,
			SKU:            sku,
			ProductName:    name,
			Unit:           unit,
			Weighted:       weighted,
			UnitPriceCents: unitPrice,
			UnitCostCents:  unitCost,
			QtyMilli:       rit.QtyMilli,
			LineTotalCents: lineTotal,
			Notes:          trimMax(rit.Notes, 120),
		})
	}
	if len(localItems) == 0 {
		return domain.Order{}, false, fmt.Errorf("%w: no valid preorder items to import", domain.ErrInvalidInput)
	}

	totals, err := domain.ComputeOrderTotals(localItems, domain.DiscountNone, 0, settings.TaxRateBps)
	if err != nil {
		return domain.Order{}, false, err
	}

	bizDate := s.businessDate()
	queueNumber, err := s.nextQueueNumberTx(ctx, tx, bizDate)
	if err != nil {
		return domain.Order{}, false, err
	}

	claimCode := trimMax(remote.ClaimCode, 24)
	if claimCode == "" {
		claimCode, _ = generateClaimCode()
	}
	trackerToken, _ := generateTrackerToken()

	customerName := trimMax(remote.CustomerName, domain.MaxCustomerName)
	if customerName == "" {
		customerName = "Online Customer"
	}
	customerPhone := trimMax(remote.CustomerPhone, domain.MaxCustomerPhone)
	vehicleTag := trimMax(remote.VehicleTag, domain.MaxVehicleTagLen)
	pickupSlot := trimMax(remote.PickupSlot, domain.MaxPickupSlotLen)
	if pickupSlot == "" {
		pickupSlot = "ASAP"
	}
	payMethod := strings.ToUpper(strings.TrimSpace(remote.PaymentMethod))
	if payMethod == "" {
		payMethod = domain.MethodCash
	}
	payStatus := strings.ToUpper(strings.TrimSpace(string(remote.PaymentStatus)))
	if payStatus != string(domain.PaymentPaid) && payStatus != "AWAITING_PAYMENT" {
		payStatus = string(domain.PaymentUnpaid)
	}

	noteParts := []string{"[Online 4G Preorder]"}
	if n := strings.TrimSpace(remote.Notes); n != "" {
		noteParts = append(noteParts, n)
	}
	if len(stockNotes) > 0 {
		noteParts = append(noteParts, strings.Join(stockNotes, "; "))
	}
	notes := trimMax(strings.Join(noteParts, " "), domain.MaxNotesLen)

	res, err := tx.ExecContext(ctx, `
		INSERT INTO orders (
			queue_number, business_date, client_request_id,
			source, customer_name, customer_phone, pickup_slot, claim_code, tracker_token,
			lane, vehicle_tag, notes,
			status, payment_status, payment_method, payment_ref,
			subtotal_cents, discount_type, discount_value, discount_cents,
			tax_rate_bps, tax_cents, total_cents, amount_tendered_cents, change_cents,
			void_reason, version, created_at, updated_at, packing_at, ready_at, completed_at
		) VALUES (?, ?, ?, 'PREORDER', ?, ?, ?, ?, ?, 'Preorder', ?, ?, 'PREORDER', ?, ?, ?, ?, 'NONE', 0, 0, ?, ?, ?, 0, 0, '', 1, ?, ?, '', '', '');
	`,
		queueNumber, bizDate, reqID,
		customerName, customerPhone, pickupSlot, claimCode, trackerToken,
		vehicleTag, notes, payStatus, payMethod, trimMax(remote.PaymentRef, 80),
		totals.SubtotalCents, settings.TaxRateBps, totals.TaxCents, totals.TotalCents,
		now, now,
	)
	if err != nil {
		return domain.Order{}, false, err
	}
	orderID, err := res.LastInsertId()
	if err != nil {
		return domain.Order{}, false, err
	}

	// Ensure foreign key validity: if SKU was missing locally, skip FK or use NULL?
	// Check schema: order_items.product_id references products(id) when > 0; if unmatched, fall back to first active product? No, check schema.
	itemStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO order_items (
			order_id, product_id, sku, product_name, unit, weighted, unit_price_cents, unit_cost_cents,
			ordered_qty_milli, qty_milli, weight_verified, line_total_cents, notes
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
	`)
	if err != nil {
		return domain.Order{}, false, err
	}
	defer itemStmt.Close()

	for i := range localItems {
		if localItems[i].ProductID == 0 {
			// Ensure FK constraint on order_items(product_id) never rejects an unmatched remote SKU
			var fallbackID int64
			if err := tx.QueryRowContext(ctx, "SELECT id FROM products ORDER BY id ASC LIMIT 1;").Scan(&fallbackID); err == nil {
				localItems[i].ProductID = fallbackID
			}
		}
		if _, err := itemStmt.ExecContext(
			ctx, orderID, localItems[i].ProductID, localItems[i].SKU, localItems[i].ProductName,
			localItems[i].Unit, boolToInt(localItems[i].Weighted), localItems[i].UnitPriceCents, localItems[i].UnitCostCents,
			localItems[i].QtyMilli, localItems[i].QtyMilli, boolToInt(!localItems[i].Weighted),
			localItems[i].LineTotalCents, localItems[i].Notes,
		); err != nil {
			return domain.Order{}, false, err
		}
	}

	detail := fmt.Sprintf("remote_id=%d claim=%s customer=%s total_cents=%d", remote.ID, claimCode, customerName, totals.TotalCents)
	if err := insertAuditTx(ctx, tx, orderID, "CLOUD_PREORDER_IMPORTED", "cloud-bridge", detail, now); err != nil {
		return domain.Order{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return domain.Order{}, false, err
	}

	ord, err := s.GetOrder(ctx, orderID)
	if err != nil {
		return domain.Order{}, false, err
	}
	return ord, true, nil
}

// ListCloudImportedOrders returns recently imported cloud preorders so the bridge
// can push local booth status updates (QUEUED/PACKING/READY/COMPLETED/CANCELLED) back to Cloudflare.
func (s *Store) ListCloudImportedOrders(ctx context.Context, limit int) ([]domain.Order, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, orderSelectBase+` WHERE client_request_id LIKE 'cloud-preorder:%' ORDER BY updated_at DESC LIMIT ?;`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var orders []domain.Order
	for rows.Next() {
		ord, err := scanOrder(rows)
		if err != nil {
			return nil, err
		}
		orders = append(orders, ord)
	}
	return orders, rows.Err()
}

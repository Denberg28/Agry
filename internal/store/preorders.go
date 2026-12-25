package store

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/Denberg28/Agry/internal/domain"
)

// Store — Customer preorder creation (Android mobile storefront)
// Creates an unapproved PREORDER ticket, enforces active + in-stock availability,
// reserves stock atomically, and issues a short Pickup Claim Code (AG-XXXX) plus
// a high-entropy private tracker_token for live customer status tracking.
func (s *Store) CreatePreorder(ctx context.Context, in domain.CreatePreorderInput) (domain.PreorderTrackView, bool, error) {
	settings, err := s.GetSettings(ctx)
	if err != nil {
		return domain.PreorderTrackView{}, false, err
	}
	if !settings.PreordersEnabled {
		return domain.PreorderTrackView{}, false, domain.ErrPreordersDisabled
	}

	reqID := strings.TrimSpace(in.ClientRequestID)
	if reqID != "" {
		if existing, err := s.getOrderByClientRequestID(ctx, reqID); err == nil {
			return toPreorderTrackView(existing, true), false, nil
		} else if !errors.Is(err, domain.ErrNotFound) {
			return domain.PreorderTrackView{}, false, err
		}
	}

	customerName := trimMax(in.CustomerName, domain.MaxCustomerName)
	customerPhone := trimMax(in.CustomerPhone, domain.MaxCustomerPhone)
	vehicleTag := trimMax(in.VehicleTag, domain.MaxVehicleTagLen)
	notes := trimMax(in.Notes, domain.MaxNotesLen)
	pickupSlot := trimMax(in.PickupSlot, domain.MaxPickupSlotLen)

	if customerName == "" {
		return domain.PreorderTrackView{}, false, fmt.Errorf("%w: customer_name is required", domain.ErrInvalidInput)
	}
	if len(in.Items) == 0 || len(in.Items) > 50 {
		return domain.PreorderTrackView{}, false, fmt.Errorf("%w: preorder requires 1..50 items", domain.ErrInvalidInput)
	}
	if pickupSlot == "" {
		if len(settings.PickupSlots) > 0 {
			pickupSlot = settings.PickupSlots[0]
		} else {
			pickupSlot = "ASAP"
		}
	}

	payPref := strings.ToUpper(strings.TrimSpace(in.PaymentPreferred))
	if payPref != "" {
		if validated, err := domain.ValidatePaymentMethod(payPref); err == nil {
			payPref = validated
		} else {
			payPref = domain.MethodCash
		}
	} else {
		payPref = domain.MethodCash
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.PreorderTrackView{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	if reqID != "" {
		var existingID int64
		err := tx.QueryRowContext(ctx, "SELECT id FROM orders WHERE client_request_id = ?;", reqID).Scan(&existingID)
		if err == nil {
			_ = tx.Rollback()
			existing, getErr := s.GetOrder(ctx, existingID)
			return toPreorderTrackView(existing, true), false, getErr
		} else if !errors.Is(err, sql.ErrNoRows) {
			return domain.PreorderTrackView{}, false, err
		}
	}

	now := s.nowUTC()
	items := make([]domain.OrderItem, 0, len(in.Items))
	for _, spec := range in.Items {
		if spec.ProductID <= 0 {
			return domain.PreorderTrackView{}, false, fmt.Errorf("%w: invalid product_id", domain.ErrInvalidInput)
		}
		row := tx.QueryRowContext(ctx, "SELECT "+productSelectCols+" FROM products WHERE id = ?;", spec.ProductID)
		prod, err := scanProduct(row)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.PreorderTrackView{}, false, fmt.Errorf("%w: product %d not found", domain.ErrNotFound, spec.ProductID)
		}
		if err != nil {
			return domain.PreorderTrackView{}, false, err
		}
		if !prod.Active {
			return domain.PreorderTrackView{}, false, fmt.Errorf("%w: %s is unavailable", domain.ErrInvalidInput, prod.Name)
		}
		if prod.AvailableStockMilli() < spec.QtyMilli {
			return domain.PreorderTrackView{}, false, fmt.Errorf("%w: %s", domain.ErrOutOfStock, prod.Name)
		}

		lineTotal, err := domain.ComputeLineTotalCents(prod.PriceCents, spec.QtyMilli)
		if err != nil {
			return domain.PreorderTrackView{}, false, err
		}

		decRes, err := tx.ExecContext(ctx, `
			UPDATE products SET stock_milli = stock_milli - ?, updated_at = ?
			WHERE id = ? AND active = 1 AND (stock_milli - hold_milli) >= ?;
		`, spec.QtyMilli, now, prod.ID, spec.QtyMilli)
		if err != nil {
			return domain.PreorderTrackView{}, false, err
		}
		if n, _ := decRes.RowsAffected(); n == 0 {
			return domain.PreorderTrackView{}, false, fmt.Errorf("%w: %s", domain.ErrOutOfStock, prod.Name)
		}

		items = append(items, domain.OrderItem{
			ProductID:      prod.ID,
			SKU:            prod.SKU,
			ProductName:    prod.Name,
			Unit:           prod.Unit,
			Weighted:       prod.Weighted,
			UnitPriceCents: prod.PriceCents,
			UnitCostCents:  prod.CostCents,
			QtyMilli:       spec.QtyMilli,
			LineTotalCents: lineTotal,
			Notes:          trimMax(spec.Notes, 120),
		})
	}

	totals, err := domain.ComputeOrderTotals(items, domain.DiscountNone, 0, settings.TaxRateBps)
	if err != nil {
		return domain.PreorderTrackView{}, false, err
	}

	bizDate := s.businessDate()
	queueNumber, err := s.nextQueueNumberTx(ctx, tx, bizDate)
	if err != nil {
		return domain.PreorderTrackView{}, false, err
	}

	claimCode, err := generateClaimCode()
	if err != nil {
		return domain.PreorderTrackView{}, false, err
	}
	trackerToken, err := generateTrackerToken()
	if err != nil {
		return domain.PreorderTrackView{}, false, err
	}

	var reqIDParam any
	if reqID != "" {
		reqIDParam = reqID
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO orders (
			queue_number, business_date, client_request_id,
			source, customer_name, customer_phone, pickup_slot, claim_code, tracker_token,
			lane, vehicle_tag, notes,
			status, payment_status, payment_method, payment_ref,
			subtotal_cents, discount_type, discount_value, discount_cents,
			tax_rate_bps, tax_cents, total_cents, amount_tendered_cents, change_cents,
			void_reason, version, created_at, updated_at, packing_at, ready_at, completed_at
		) VALUES (?, ?, ?, 'PREORDER', ?, ?, ?, ?, ?, 'Preorder', ?, ?, 'PREORDER', 'UNPAID', ?, '', ?, 'NONE', 0, 0, ?, ?, ?, 0, 0, '', 1, ?, ?, '', '', '');
	`,
		queueNumber, bizDate, reqIDParam,
		customerName, customerPhone, pickupSlot, claimCode, trackerToken,
		vehicleTag, notes, payPref,
		totals.SubtotalCents, settings.TaxRateBps, totals.TaxCents, totals.TotalCents,
		now, now,
	)
	if err != nil {
		return domain.PreorderTrackView{}, false, err
	}
	orderID, err := res.LastInsertId()
	if err != nil {
		return domain.PreorderTrackView{}, false, err
	}

	itemStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO order_items (
			order_id, product_id, sku, product_name, unit, weighted, unit_price_cents, unit_cost_cents,
			ordered_qty_milli, qty_milli, weight_verified, line_total_cents, notes
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
	`)
	if err != nil {
		return domain.PreorderTrackView{}, false, err
	}
	defer itemStmt.Close()

	for i := range items {
		if _, err := itemStmt.ExecContext(
			ctx, orderID, items[i].ProductID, items[i].SKU, items[i].ProductName,
			items[i].Unit, boolToInt(items[i].Weighted), items[i].UnitPriceCents, items[i].UnitCostCents,
			items[i].QtyMilli, items[i].QtyMilli, boolToInt(!items[i].Weighted),
			items[i].LineTotalCents, items[i].Notes,
		); err != nil {
			return domain.PreorderTrackView{}, false, err
		}
	}

	detail := fmt.Sprintf("claim=%s customer=%s slot=%s pref=%s total_cents=%d", claimCode, customerName, pickupSlot, payPref, totals.TotalCents)
	if err := insertAuditTx(ctx, tx, orderID, "PREORDER_RECEIVED", "android-customer", detail, now); err != nil {
		return domain.PreorderTrackView{}, false, err
	}

	if err := tx.Commit(); err != nil {
		return domain.PreorderTrackView{}, false, err
	}

	ord, err := s.GetOrder(ctx, orderID)
	if err != nil {
		return domain.PreorderTrackView{}, false, err
	}
	return toPreorderTrackView(ord, true), true, nil
}

// GetPreorderByToken returns a single customer's live preorder status only when
// the supplied private tracker token matches in constant time.
func (s *Store) GetPreorderByToken(ctx context.Context, orderID int64, token string) (domain.PreorderTrackView, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return domain.PreorderTrackView{}, domain.ErrForbiddenToken
	}
	ord, err := s.GetOrder(ctx, orderID)
	if err != nil {
		return domain.PreorderTrackView{}, err
	}
	if ord.TrackerToken == "" || subtle.ConstantTimeCompare([]byte(token), []byte(ord.TrackerToken)) != 1 {
		return domain.PreorderTrackView{}, domain.ErrForbiddenToken
	}
	return toPreorderTrackView(ord, false), nil
}

func toPreorderTrackView(o domain.Order, includeToken bool) domain.PreorderTrackView {
	v := domain.PreorderTrackView{
		ID:            o.ID,
		QueueNumber:   o.QueueNumber,
		ClaimCode:     o.ClaimCode,
		CustomerName:  o.CustomerName,
		VehicleTag:    o.VehicleTag,
		PickupSlot:    o.PickupSlot,
		Status:        o.Status,
		PaymentStatus: o.PaymentStatus,
		PaymentMethod: o.PaymentMethod,
		SubtotalCents: o.SubtotalCents,
		DiscountCents: o.DiscountCents,
		TaxCents:      o.TaxCents,
		TotalCents:    o.TotalCents,
		VoidReason:    o.VoidReason,
		CreatedAt:     o.CreatedAt,
		UpdatedAt:     o.UpdatedAt,
		Items:         o.Items,
	}
	if includeToken {
		v.TrackerToken = o.TrackerToken
	}
	return v
}

func generateClaimCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(9000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("AG-%04d", 1000+n.Int64()), nil
}

func generateTrackerToken() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

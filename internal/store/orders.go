package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/Denberg28/Agry/internal/domain"
)

// OrderFilter controls which drive-thru tickets ListOrders returns.
type OrderFilter struct {
	BusinessDate string
	ActiveOnly   bool
	Status       domain.OrderStatus
	Lane         string
	Query        string
	Limit        int
}

// Store — Idempotent transactional order creation
// Creates a drive-thru ticket, allocates the next daily queue number (A-001...),
// deducts product stock, computes exact totals from authoritative DB prices,
// optionally settles payment, and logs an audit event in one ACID transaction.
func (s *Store) CreateOrder(ctx context.Context, in domain.CreateOrderInput) (domain.Order, bool, error) {
	reqID := strings.TrimSpace(in.ClientRequestID)
	if reqID != "" {
		if existing, err := s.getOrderByClientRequestID(ctx, reqID); err == nil {
			return existing, false, nil
		} else if !errors.Is(err, domain.ErrNotFound) {
			return domain.Order{}, false, err
		}
	}

	if len(in.Items) == 0 || len(in.Items) > domain.MaxItemsPerOrder {
		return domain.Order{}, false, fmt.Errorf("%w: order requires 1..%d items", domain.ErrInvalidInput, domain.MaxItemsPerOrder)
	}
	in.Lane = strings.TrimSpace(in.Lane)
	if in.Lane == "" {
		in.Lane = "Lane 1"
	}
	in.VehicleTag = trimMax(in.VehicleTag, domain.MaxVehicleTagLen)
	in.Notes = trimMax(in.Notes, domain.MaxNotesLen)
	actor := normalizeActor(in.Actor, "order-window")

	settings, err := s.GetSettings(ctx)
	if err != nil {
		return domain.Order{}, false, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Order{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	// Re-check idempotency inside the write transaction to guard concurrent retries.
	if reqID != "" {
		var existingID int64
		err := tx.QueryRowContext(ctx, "SELECT id FROM orders WHERE client_request_id = ?;", reqID).Scan(&existingID)
		if err == nil {
			_ = tx.Rollback()
			existing, getErr := s.GetOrder(ctx, existingID)
			return existing, false, getErr
		} else if !errors.Is(err, sql.ErrNoRows) {
			return domain.Order{}, false, err
		}
	}

	// Build authoritative line items from product catalog prices and deduct stock.
	items := make([]domain.OrderItem, 0, len(in.Items))
	for _, spec := range in.Items {
		if spec.ProductID <= 0 {
			return domain.Order{}, false, fmt.Errorf("%w: invalid product_id", domain.ErrInvalidInput)
		}
		row := tx.QueryRowContext(ctx, "SELECT "+productSelectCols+" FROM products WHERE id = ?;", spec.ProductID)
		prod, err := scanProduct(row)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Order{}, false, fmt.Errorf("%w: product %d not found", domain.ErrNotFound, spec.ProductID)
		}
		if err != nil {
			return domain.Order{}, false, err
		}
		if !prod.Active {
			return domain.Order{}, false, fmt.Errorf("%w: product %s is inactive", domain.ErrInvalidInput, prod.SKU)
		}
		if prod.HoldMilli > 0 {
			avail := prod.AvailableStockMilli()
			if spec.QtyMilli > avail {
				return domain.Order{}, false, fmt.Errorf(
					"%w: %s has only %.3f %s available (%.3f %s on hold)",
					domain.ErrInvalidInput, prod.Name,
					float64(avail)/1000.0, prod.Unit,
					float64(prod.HoldMilli)/1000.0, prod.Unit,
				)
			}
		}

		lineTotal, err := domain.ComputeLineTotalCents(prod.PriceCents, spec.QtyMilli)
		if err != nil {
			return domain.Order{}, false, err
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE products SET stock_milli = stock_milli - ?, updated_at = ? WHERE id = ?;
		`, spec.QtyMilli, s.nowUTC(), prod.ID); err != nil {
			return domain.Order{}, false, err
		}

		items = append(items, domain.OrderItem{
			ProductID:       prod.ID,
			SKU:             prod.SKU,
			ProductName:     prod.Name,
			Unit:            prod.Unit,
			Weighted:        prod.Weighted,
			UnitPriceCents:  prod.PriceCents,
			UnitCostCents:   prod.CostCents,
			OrderedQtyMilli: spec.QtyMilli,
			QtyMilli:        spec.QtyMilli,
			WeightVerified:  !prod.Weighted,
			LineTotalCents:  lineTotal,
			Notes:           trimMax(spec.Notes, 120),
		})
	}

	discountType := strings.ToUpper(strings.TrimSpace(in.DiscountType))
	if discountType == "" {
		discountType = domain.DiscountNone
	}
	totals, err := domain.ComputeOrderTotals(items, discountType, in.DiscountValue, settings.TaxRateBps)
	if err != nil {
		return domain.Order{}, false, err
	}

	status := domain.StatusQueued
	payStatus := domain.PaymentUnpaid
	payMethod := ""
	payRef := ""
	var tendered, change int64
	completedAt := ""
	now := s.nowUTC()

	if in.PayNow {
		m, err := domain.ValidatePaymentMethod(in.PaymentMethod)
		if err != nil {
			return domain.Order{}, false, err
		}
		payMethod = m
		payRef = trimMax(in.PaymentRef, 80)
		tendered = in.AmountTenderedCents
		if payMethod != domain.MethodCash && tendered == 0 {
			tendered = totals.TotalCents
		}
		if tendered < totals.TotalCents {
			return domain.Order{}, false, domain.ErrInsufficientPay
		}
		change = tendered - totals.TotalCents
		payStatus = domain.PaymentPaid
		if in.CompleteImmediately {
			status = domain.StatusCompleted
			completedAt = now
		}
	} else if in.CompleteImmediately {
		return domain.Order{}, false, domain.ErrUnpaidOrder
	}

	bizDate := s.businessDate()
	queueNumber, err := s.nextQueueNumberTx(ctx, tx, bizDate)
	if err != nil {
		return domain.Order{}, false, err
	}

	var reqIDParam any
	if reqID != "" {
		reqIDParam = reqID
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO orders (
			queue_number, business_date, client_request_id, lane, vehicle_tag, notes,
			status, payment_status, payment_method, payment_ref,
			subtotal_cents, discount_type, discount_value, discount_cents,
			tax_rate_bps, tax_cents, total_cents, amount_tendered_cents, change_cents,
			void_reason, version, created_at, updated_at, packing_at, ready_at, completed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', 1, ?, ?, '', '', ?);
	`,
		queueNumber, bizDate, reqIDParam, in.Lane, in.VehicleTag, in.Notes,
		string(status), string(payStatus), payMethod, payRef,
		totals.SubtotalCents, discountType, in.DiscountValue, totals.DiscountCents,
		settings.TaxRateBps, totals.TaxCents, totals.TotalCents, tendered, change,
		now, now, completedAt,
	)
	if err != nil {
		return domain.Order{}, false, err
	}
	orderID, err := res.LastInsertId()
	if err != nil {
		return domain.Order{}, false, err
	}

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

	for i := range items {
		items[i].OrderID = orderID
		r, err := itemStmt.ExecContext(
			ctx, orderID, items[i].ProductID, items[i].SKU, items[i].ProductName,
			items[i].Unit, boolToInt(items[i].Weighted), items[i].UnitPriceCents, items[i].UnitCostCents,
			items[i].OrderedQtyMilli, items[i].QtyMilli, boolToInt(items[i].WeightVerified),
			items[i].LineTotalCents, items[i].Notes,
		)
		if err != nil {
			return domain.Order{}, false, err
		}
		items[i].ID, _ = r.LastInsertId()
	}

	if payStatus == domain.PaymentPaid {
		idem := fmt.Sprintf("order-paynow-%d", orderID)
		if err := insertDirectPaymentTx(ctx, tx, orderID, bizDate, idem, payMethod, payRef, settings.CurrencyCode, totals.TotalCents, tendered, change, actor, now); err != nil {
			return domain.Order{}, false, err
		}
	}

	auditDetail := fmt.Sprintf("queue=%s lane=%s status=%s payment=%s total_cents=%d", queueNumber, in.Lane, status, payStatus, totals.TotalCents)
	if err := insertAuditTx(ctx, tx, orderID, "ORDER_CREATED", actor, auditDetail, now); err != nil {
		return domain.Order{}, false, err
	}

	if err := tx.Commit(); err != nil {
		return domain.Order{}, false, err
	}

	created, err := s.GetOrder(ctx, orderID)
	return created, true, err
}

func (s *Store) nextQueueNumberTx(ctx context.Context, tx *sql.Tx, bizDate string) (string, error) {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO daily_counters (business_date, last_seq) VALUES (?, 1)
		ON CONFLICT(business_date) DO UPDATE SET last_seq = last_seq + 1;
	`, bizDate); err != nil {
		return "", err
	}
	var seq int
	if err := tx.QueryRowContext(ctx, "SELECT last_seq FROM daily_counters WHERE business_date = ?;", bizDate).Scan(&seq); err != nil {
		return "", err
	}
	return fmt.Sprintf("A-%03d", seq), nil
}

// GetOrder loads a single order and its line items by ID.
func (s *Store) GetOrder(ctx context.Context, id int64) (domain.Order, error) {
	row := s.db.QueryRowContext(ctx, orderSelectBase+" WHERE id = ?;", id)
	ord, err := scanOrder(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ord, domain.ErrNotFound
	}
	if err != nil {
		return ord, err
	}
	items, err := s.listOrderItems(ctx, ord.ID)
	if err != nil {
		return ord, err
	}
	ord.Items = items
	return ord, nil
}

// FindOrderByControlCode resolves a scanned receipt barcode (*X...*), SI number (00-000042),
// Queue Number (A-042), or Claim Code (AG-1234) and validates the deterministic control checksum.
func (s *Store) FindOrderByControlCode(ctx context.Context, rawCode string, tpl domain.ReceiptTemplate) (domain.Order, string, bool, error) {
	clean := strings.TrimSpace(rawCode)
	if clean == "" {
		return domain.Order{}, "", false, fmt.Errorf("%w: lookup code is required", domain.ErrInvalidInput)
	}
	stripped := strings.ToUpper(strings.Trim(clean, "* "))

	// 1. Control barcode (*XYYMMDDSSSSSSCC*) — extract ID and verify tamper checksum
	if id, ok := domain.ParseOrderIDFromControlCode(stripped, tpl); ok {
		ord, err := s.GetOrder(ctx, id)
		if err != nil {
			return domain.Order{}, "barcode", false, err
		}
		expected := domain.ComputeOrderControlCode(ord, tpl)
		return ord, "barcode", strings.EqualFold(expected, stripped), nil
	}

	// 2. Sales Invoice number (e.g. "00-000042" or "SI: 00-000042")
	if id, ok := domain.ParseOrderIDFromSI(clean, tpl); ok {
		if ord, err := s.GetOrder(ctx, id); err == nil {
			return ord, "si", true, nil
		}
	}

	// 3. Claim code (AG-XXXX) or Queue number (A-001) — most recent match
	var matchedID int64
	err := s.db.QueryRowContext(ctx, `
		SELECT id FROM orders
		WHERE UPPER(claim_code) = UPPER(?) OR UPPER(queue_number) = UPPER(?)
		ORDER BY id DESC LIMIT 1;
	`, stripped, stripped).Scan(&matchedID)
	if err == nil {
		ord, getErr := s.GetOrder(ctx, matchedID)
		return ord, "queue_or_claim", true, getErr
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return domain.Order{}, "", false, err
	}
	return domain.Order{}, "", false, domain.ErrNotFound
}

func (s *Store) getOrderByClientRequestID(ctx context.Context, reqID string) (domain.Order, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, "SELECT id FROM orders WHERE client_request_id = ?;", reqID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Order{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Order{}, err
	}
	return s.GetOrder(ctx, id)
}

// ListOrders returns matching orders with their line items hydrated.
func (s *Store) ListOrders(ctx context.Context, f OrderFilter) ([]domain.Order, error) {
	var where []string
	var args []any

	if f.BusinessDate != "" {
		where = append(where, "business_date = ?")
		args = append(args, f.BusinessDate)
	}
	if f.ActiveOnly {
		where = append(where, "status IN ('QUEUED', 'PACKING', 'READY')")
	} else if f.Status != "" {
		where = append(where, "status = ?")
		args = append(args, string(f.Status))
	}
	if l := strings.TrimSpace(f.Lane); l != "" {
		where = append(where, "lane = ?")
		args = append(args, l)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + strings.ToLower(q) + "%"
		where = append(where, "(LOWER(queue_number) LIKE ? OR LOWER(vehicle_tag) LIKE ? OR LOWER(claim_code) LIKE ? OR LOWER(customer_name) LIKE ?)")
		args = append(args, like, like, like, like)
	}

	query := orderSelectBase
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	if f.ActiveOnly {
		query += " ORDER BY id ASC"
	} else {
		query += " ORDER BY id DESC"
	}
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	query += fmt.Sprintf(" LIMIT %d;", limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	orders := make([]domain.Order, 0, 32)
	for rows.Next() {
		ord, err := scanOrder(rows)
		if err != nil {
			return nil, err
		}
		orders = append(orders, ord)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if len(orders) == 0 {
		return orders, nil
	}

	// Single query to hydrate order_items across all matched orders (eliminates N+1 reads).
	placeholders := make([]string, len(orders))
	itemArgs := make([]any, len(orders))
	for i := range orders {
		placeholders[i] = "?"
		itemArgs[i] = orders[i].ID
	}
	itemRows, err := s.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT id, order_id, product_id, sku, product_name, unit, weighted, unit_price_cents, unit_cost_cents,
		       ordered_qty_milli, qty_milli, weight_verified, line_total_cents, notes
		FROM order_items WHERE order_id IN (%s) ORDER BY id ASC;
	`, strings.Join(placeholders, ",")), itemArgs...)
	if err != nil {
		return nil, err
	}
	defer itemRows.Close()

	allItems, err := scanOrderItems(itemRows)
	if err != nil {
		return nil, err
	}
	byOrder := make(map[int64][]domain.OrderItem, len(orders))
	for _, it := range allItems {
		byOrder[it.OrderID] = append(byOrder[it.OrderID], it)
	}
	for i := range orders {
		orders[i].Items = byOrder[orders[i].ID]
		if orders[i].Items == nil {
			orders[i].Items = []domain.OrderItem{}
		}
	}
	return orders, nil
}

// Store — State machine transitions with optimistic locking
// Enforces domain.CanTransition, payment gating for COMPLETED, and stock restoration
// on CANCELLED so drive-thru lanes stay consistent across concurrent stations.
func (s *Store) TransitionOrderStatus(ctx context.Context, id int64, target domain.OrderStatus, expectedVersion int64, actor, reason string) (domain.Order, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Order{}, err
	}
	defer func() { _ = tx.Rollback() }()

	ord, err := scanOrder(tx.QueryRowContext(ctx, orderSelectBase+" WHERE id = ?;", id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Order{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Order{}, err
	}
	if expectedVersion > 0 && ord.Version != expectedVersion {
		return domain.Order{}, domain.ErrConflict
	}
	if !domain.CanTransition(ord.Status, target) {
		return domain.Order{}, fmt.Errorf("%w: %s -> %s", domain.ErrInvalidTransition, ord.Status, target)
	}
	if target == domain.StatusCompleted && ord.PaymentStatus != domain.PaymentPaid {
		return domain.Order{}, domain.ErrUnpaidOrder
	}

	now := s.nowUTC()
	packingAt := ord.PackingAt
	readyAt := ord.ReadyAt
	completedAt := ord.CompletedAt
	voidReason := ord.VoidReason
	assignedPacker := ord.AssignedPacker
	assignedAt := ord.AssignedAt
	abandonedAt := ord.AbandonedAt
	exceptionType := ord.ExceptionType

	switch target {
	case domain.StatusPacking:
		if packingAt == "" {
			packingAt = now
		}
		if assignedPacker == "" && strings.TrimSpace(actor) != "" {
			assignedPacker = trimMax(actor, 48)
			assignedAt = now
		}
	case domain.StatusReady:
		if readyAt == "" {
			readyAt = now
		}
	case domain.StatusCompleted:
		completedAt = now
	case domain.StatusCancelled:
		voidReason = trimMax(reason, domain.MaxVoidReasonLen)
		if err := restoreOrderStockTx(ctx, tx, ord.ID, now); err != nil {
			return domain.Order{}, err
		}
	case domain.StatusAbandoned:
		voidReason = trimMax(reason, domain.MaxVoidReasonLen)
		abandonedAt = now
		if exceptionType == "" {
			exceptionType = domain.ExceptionAbandoned
		}
		if err := restoreOrderStockTx(ctx, tx, ord.ID, now); err != nil {
			return domain.Order{}, err
		}
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE orders
		SET status = ?, packing_at = ?, ready_at = ?, completed_at = ?, void_reason = ?,
		    assigned_packer = ?, assigned_at = ?, abandoned_at = ?, exception_type = ?,
		    version = version + 1, updated_at = ?
		WHERE id = ? AND version = ?;
	`, string(target), packingAt, readyAt, completedAt, voidReason,
		assignedPacker, assignedAt, abandonedAt, exceptionType,
		now, ord.ID, ord.Version)
	if err != nil {
		return domain.Order{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.Order{}, domain.ErrConflict
	}

	detail := fmt.Sprintf("%s -> %s", ord.Status, target)
	if voidReason != "" {
		detail += " reason=" + voidReason
	}
	if err := insertAuditTx(ctx, tx, ord.ID, "STATUS_CHANGED", normalizeActor(actor, "station"), detail, now); err != nil {
		return domain.Order{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.Order{}, err
	}
	return s.GetOrder(ctx, ord.ID)
}

// Store — Packing-bay actual weight adjustment
// Updates a weighed agricultural item's actual weighed quantity, adjusts product stock
// by the exact delta, and recalculates order totals atomically.
func (s *Store) UpdateOrderItemWeight(ctx context.Context, orderID, itemID, newQtyMilli, expectedVersion int64, actor string) (domain.Order, error) {
	if newQtyMilli <= 0 || newQtyMilli > domain.MaxQtyMilli {
		return domain.Order{}, fmt.Errorf("%w: weight/quantity must be > 0", domain.ErrInvalidInput)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Order{}, err
	}
	defer func() { _ = tx.Rollback() }()

	ord, err := scanOrder(tx.QueryRowContext(ctx, orderSelectBase+" WHERE id = ?;", orderID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Order{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Order{}, err
	}
	if expectedVersion > 0 && ord.Version != expectedVersion {
		return domain.Order{}, domain.ErrConflict
	}
	if ord.Status != domain.StatusQueued && ord.Status != domain.StatusPacking {
		return domain.Order{}, fmt.Errorf("%w: weights can only be adjusted while QUEUED or PACKING", domain.ErrInvalidTransition)
	}

	items, err := listOrderItemsTx(ctx, tx, orderID)
	if err != nil {
		return domain.Order{}, err
	}

	idx := -1
	for i := range items {
		if items[i].ID == itemID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return domain.Order{}, domain.ErrNotFound
	}

	oldQty := items[idx].QtyMilli
	newLineTotal, err := domain.ComputeLineTotalCents(items[idx].UnitPriceCents, newQtyMilli)
	if err != nil {
		return domain.Order{}, err
	}
	items[idx].QtyMilli = newQtyMilli
	items[idx].LineTotalCents = newLineTotal

	totals, err := domain.ComputeOrderTotals(items, ord.DiscountType, ord.DiscountValue, ord.TaxRateBps)
	if err != nil {
		return domain.Order{}, err
	}

	newChange := ord.ChangeCents
	if ord.PaymentStatus == domain.PaymentPaid {
		if totals.TotalCents > ord.AmountTenderedCents {
			return domain.Order{}, fmt.Errorf("%w: adjusted weight total exceeds prepaid tender; void or adjust order", domain.ErrInsufficientPay)
		}
		newChange = ord.AmountTenderedCents - totals.TotalCents
	}

	now := s.nowUTC()
	if _, err := tx.ExecContext(ctx, `
		UPDATE order_items SET qty_milli = ?, line_total_cents = ?, weight_verified = 1 WHERE id = ? AND order_id = ?;
	`, newQtyMilli, newLineTotal, itemID, orderID); err != nil {
		return domain.Order{}, err
	}

	// Adjust inventory by exact delta (positive delta deducts more stock, negative returns stock).
	deltaMilli := newQtyMilli - oldQty
	if deltaMilli != 0 {
		if _, err := tx.ExecContext(ctx, `
			UPDATE products SET stock_milli = stock_milli - ?, updated_at = ? WHERE id = ?;
		`, deltaMilli, now, items[idx].ProductID); err != nil {
			return domain.Order{}, err
		}
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE orders
		SET subtotal_cents = ?, discount_cents = ?, tax_cents = ?, total_cents = ?,
		    change_cents = ?, version = version + 1, updated_at = ?
		WHERE id = ? AND version = ?;
	`, totals.SubtotalCents, totals.DiscountCents, totals.TaxCents, totals.TotalCents, newChange, now, ord.ID, ord.Version)
	if err != nil {
		return domain.Order{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.Order{}, domain.ErrConflict
	}

	detail := fmt.Sprintf("item=%s qty_milli %d -> %d total_cents=%d", items[idx].SKU, oldQty, newQtyMilli, totals.TotalCents)
	if err := insertAuditTx(ctx, tx, ord.ID, "WEIGHT_ADJUSTED", normalizeActor(actor, "packing-bay"), detail, now); err != nil {
		return domain.Order{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.Order{}, err
	}
	return s.GetOrder(ctx, ord.ID)
}

// PayOrder records settlement at the Order or Pickup window and computes exact change.
func (s *Store) PayOrder(ctx context.Context, id int64, in domain.PayOrderInput) (domain.Order, error) {
	method, err := domain.ValidatePaymentMethod(in.PaymentMethod)
	if err != nil {
		return domain.Order{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Order{}, err
	}
	defer func() { _ = tx.Rollback() }()

	ord, err := scanOrder(tx.QueryRowContext(ctx, orderSelectBase+" WHERE id = ?;", id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Order{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Order{}, err
	}
	if in.ExpectedVersion > 0 && ord.Version != in.ExpectedVersion {
		return domain.Order{}, domain.ErrConflict
	}
	if ord.Status == domain.StatusCancelled || ord.Status == domain.StatusVoided {
		return domain.Order{}, fmt.Errorf("%w: cannot pay a %s order", domain.ErrInvalidTransition, ord.Status)
	}
	if ord.PaymentStatus == domain.PaymentPaid {
		return domain.Order{}, fmt.Errorf("%w: order is already paid", domain.ErrInvalidTransition)
	}

	tendered := in.AmountTenderedCents
	if method != domain.MethodCash && tendered == 0 {
		tendered = ord.TotalCents
	}
	if tendered < ord.TotalCents {
		return domain.Order{}, domain.ErrInsufficientPay
	}
	change := tendered - ord.TotalCents
	now := s.nowUTC()

	nextStatus := ord.Status
	completedAt := ord.CompletedAt
	if in.CompleteAfterPay {
		if ord.Status == domain.StatusReady || ord.Status == domain.StatusQueued {
			nextStatus = domain.StatusCompleted
			completedAt = now
		} else {
			return domain.Order{}, fmt.Errorf("%w: cannot complete from %s", domain.ErrInvalidTransition, ord.Status)
		}
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE orders
		SET status = ?, payment_status = 'PAID', payment_method = ?, payment_ref = ?,
		    amount_tendered_cents = ?, change_cents = ?, completed_at = ?,
		    version = version + 1, updated_at = ?
		WHERE id = ? AND version = ?;
	`, string(nextStatus), method, trimMax(in.PaymentRef, 80), tendered, change, completedAt, now, ord.ID, ord.Version)
	if err != nil {
		return domain.Order{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.Order{}, domain.ErrConflict
	}

	payIdem := fmt.Sprintf("order-pay-%d-v%d", ord.ID, ord.Version)
	if err := insertDirectPaymentTx(ctx, tx, ord.ID, ord.BusinessDate, payIdem, method, trimMax(in.PaymentRef, 80), "PHP", ord.TotalCents, tendered, change, in.Actor, now); err != nil {
		return domain.Order{}, err
	}

	detail := fmt.Sprintf("method=%s total_cents=%d tendered=%d change=%d status=%s", method, ord.TotalCents, tendered, change, nextStatus)
	if err := insertAuditTx(ctx, tx, ord.ID, "ORDER_PAID", normalizeActor(in.Actor, "pickup-window"), detail, now); err != nil {
		return domain.Order{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.Order{}, err
	}
	return s.GetOrder(ctx, ord.ID)
}

// VoidOrder marks a completed order VOIDED with a mandatory audit reason and restores stock.
func (s *Store) VoidOrder(ctx context.Context, id int64, expectedVersion int64, reason, actor string) (domain.Order, error) {
	reason = trimMax(reason, domain.MaxVoidReasonLen)
	if reason == "" {
		return domain.Order{}, fmt.Errorf("%w: void reason is required", domain.ErrInvalidInput)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Order{}, err
	}
	defer func() { _ = tx.Rollback() }()

	ord, err := scanOrder(tx.QueryRowContext(ctx, orderSelectBase+" WHERE id = ?;", id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Order{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Order{}, err
	}
	if expectedVersion > 0 && ord.Version != expectedVersion {
		return domain.Order{}, domain.ErrConflict
	}
	if !domain.CanTransition(ord.Status, domain.StatusVoided) {
		return domain.Order{}, fmt.Errorf("%w: only COMPLETED orders can be voided (got %s)", domain.ErrInvalidTransition, ord.Status)
	}

	now := s.nowUTC()
	if err := restoreOrderStockTx(ctx, tx, ord.ID, now); err != nil {
		return domain.Order{}, err
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE orders
		SET status = 'VOIDED', payment_status = 'VOIDED', void_reason = ?,
		    version = version + 1, updated_at = ?
		WHERE id = ? AND version = ?;
	`, reason, now, ord.ID, ord.Version)
	if err != nil {
		return domain.Order{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.Order{}, domain.ErrConflict
	}

	if err := insertAuditTx(ctx, tx, ord.ID, "ORDER_VOIDED", normalizeActor(actor, "supervisor"), "reason="+reason, now); err != nil {
		return domain.Order{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.Order{}, err
	}
	return s.GetOrder(ctx, ord.ID)
}

// ListAuditEvents returns the immutable audit log for a single order.
func (s *Store) ListAuditEvents(ctx context.Context, orderID int64) ([]domain.AuditEvent, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, order_id, action, actor, detail, created_at
		FROM audit_events WHERE order_id = ? ORDER BY id ASC;
	`, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	events := make([]domain.AuditEvent, 0, 8)
	for rows.Next() {
		var ev domain.AuditEvent
		if err := rows.Scan(&ev.ID, &ev.OrderID, &ev.Action, &ev.Actor, &ev.Detail, &ev.CreatedAt); err != nil {
			return nil, err
		}
		events = append(events, ev)
	}
	return events, rows.Err()
}

// DailyReport aggregates revenue, tender breakdown, and top agri products for a business date.
func (s *Store) DailyReport(ctx context.Context, businessDate string) (domain.DailyReport, error) {
	if strings.TrimSpace(businessDate) == "" {
		businessDate = s.businessDate()
	}

	rep := domain.DailyReport{
		BusinessDate:    businessDate,
		ByPaymentMethod: map[string]int64{},
		TopProducts:     []domain.ProductSalesStat{},
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT status, payment_status, payment_method, subtotal_cents, discount_cents, tax_cents, total_cents
		FROM orders WHERE business_date = ?;
	`, businessDate)
	if err != nil {
		return rep, err
	}
	defer rows.Close()

	for rows.Next() {
		var status, payStatus, method string
		var subtotal, disc, tax, total int64
		if err := rows.Scan(&status, &payStatus, &method, &subtotal, &disc, &tax, &total); err != nil {
			return rep, err
		}
		rep.TotalOrders++
		switch domain.OrderStatus(status) {
		case domain.StatusCompleted:
			rep.CompletedOrders++
			rep.GrossSalesCents += subtotal
			rep.DiscountsCents += disc
			rep.TaxCents += tax
			rep.NetSalesCents += total
			if method != "" {
				rep.ByPaymentMethod[method] += total
			}
		case domain.StatusQueued, domain.StatusPacking, domain.StatusReady:
			rep.ActiveOrders++
			if domain.PaymentStatus(payStatus) == domain.PaymentPaid && method != "" {
				rep.ByPaymentMethod[method] += total
			}
		case domain.StatusCancelled:
			rep.CancelledOrders++
		case domain.StatusVoided:
			rep.VoidedOrders++
			rep.VoidedSalesCents += total
		case domain.StatusAbandoned:
			rep.AbandonedOrders++
		}
	}
	if err := rows.Err(); err != nil {
		return rep, err
	}

	topRows, err := s.db.QueryContext(ctx, `
		SELECT oi.sku, oi.product_name, oi.unit, SUM(oi.qty_milli) AS total_qty, SUM(oi.line_total_cents) AS total_rev
		FROM order_items oi
		JOIN orders o ON o.id = oi.order_id
		WHERE o.business_date = ? AND o.status = 'COMPLETED'
		GROUP BY oi.sku, oi.product_name, oi.unit
		ORDER BY total_rev DESC
		LIMIT 15;
	`, businessDate)
	if err != nil {
		return rep, err
	}
	defer topRows.Close()

	for topRows.Next() {
		var st domain.ProductSalesStat
		if err := topRows.Scan(&st.SKU, &st.ProductName, &st.Unit, &st.QtyMilli, &st.RevenueCents); err != nil {
			return rep, err
		}
		rep.TopProducts = append(rep.TopProducts, st)
	}
	return rep, topRows.Err()
}

func restoreOrderStockTx(ctx context.Context, tx *sql.Tx, orderID int64, now string) error {
	items, err := listOrderItemsTx(ctx, tx, orderID)
	if err != nil {
		return err
	}
	for _, it := range items {
		if _, err := tx.ExecContext(ctx, `
			UPDATE products SET stock_milli = stock_milli + ?, updated_at = ? WHERE id = ?;
		`, it.QtyMilli, now, it.ProductID); err != nil {
			return err
		}
	}
	return nil
}

func insertAuditTx(ctx context.Context, tx *sql.Tx, orderID int64, action, actor, detail, createdAt string) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO audit_events (order_id, action, actor, detail, created_at)
		VALUES (?, ?, ?, ?, ?);
	`, orderID, action, actor, detail, createdAt)
	return err
}

const orderSelectBase = `
	SELECT id, queue_number, business_date, COALESCE(client_request_id, ''),
	       source, customer_name, customer_phone, pickup_slot, claim_code, tracker_token,
	       lane, vehicle_tag, notes,
	       status, payment_status, payment_method, payment_ref,
	       subtotal_cents, discount_type, discount_value, discount_cents,
	       tax_rate_bps, tax_cents, total_cents, amount_tendered_cents, change_cents,
	       void_reason, assigned_packer, assigned_at,
	       pickup_verified_by, pickup_verified_at, pickup_verification_method,
	       abandoned_at, exception_type,
	       version, created_at, updated_at, packing_at, ready_at, completed_at
	FROM orders
`

func scanOrder(r rowScanner) (domain.Order, error) {
	var o domain.Order
	var status, payStatus string
	err := r.Scan(
		&o.ID, &o.QueueNumber, &o.BusinessDate, &o.ClientRequestID,
		&o.Source, &o.CustomerName, &o.CustomerPhone, &o.PickupSlot, &o.ClaimCode, &o.TrackerToken,
		&o.Lane, &o.VehicleTag, &o.Notes,
		&status, &payStatus, &o.PaymentMethod, &o.PaymentRef,
		&o.SubtotalCents, &o.DiscountType, &o.DiscountValue, &o.DiscountCents,
		&o.TaxRateBps, &o.TaxCents, &o.TotalCents, &o.AmountTenderedCents, &o.ChangeCents,
		&o.VoidReason, &o.AssignedPacker, &o.AssignedAt,
		&o.PickupVerifiedBy, &o.PickupVerifiedAt, &o.PickupVerificationMethod,
		&o.AbandonedAt, &o.ExceptionType,
		&o.Version, &o.CreatedAt, &o.UpdatedAt, &o.PackingAt, &o.ReadyAt, &o.CompletedAt,
	)
	o.Status = domain.OrderStatus(status)
	o.PaymentStatus = domain.PaymentStatus(payStatus)
	return o, err
}

func (s *Store) listOrderItems(ctx context.Context, orderID int64) ([]domain.OrderItem, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, order_id, product_id, sku, product_name, unit, weighted, unit_price_cents, unit_cost_cents,
		       ordered_qty_milli, qty_milli, weight_verified, line_total_cents, notes
		FROM order_items WHERE order_id = ? ORDER BY id ASC;
	`, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanOrderItems(rows)
}

func listOrderItemsTx(ctx context.Context, tx *sql.Tx, orderID int64) ([]domain.OrderItem, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT id, order_id, product_id, sku, product_name, unit, weighted, unit_price_cents, unit_cost_cents,
		       ordered_qty_milli, qty_milli, weight_verified, line_total_cents, notes
		FROM order_items WHERE order_id = ? ORDER BY id ASC;
	`, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanOrderItems(rows)
}

func scanOrderItems(rows *sql.Rows) ([]domain.OrderItem, error) {
	items := make([]domain.OrderItem, 0, 8)
	for rows.Next() {
		var it domain.OrderItem
		var weighted, verified int
		if err := rows.Scan(
			&it.ID, &it.OrderID, &it.ProductID, &it.SKU, &it.ProductName, &it.Unit,
			&weighted, &it.UnitPriceCents, &it.UnitCostCents, &it.OrderedQtyMilli, &it.QtyMilli,
			&verified, &it.LineTotalCents, &it.Notes,
		); err != nil {
			return nil, err
		}
		it.Weighted = weighted != 0
		it.WeightVerified = verified != 0
		if it.OrderedQtyMilli == 0 {
			it.OrderedQtyMilli = it.QtyMilli
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

func trimMax(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}

func normalizeActor(actor, fallback string) string {
	actor = trimMax(actor, 48)
	if actor == "" {
		return fallback
	}
	return actor
}

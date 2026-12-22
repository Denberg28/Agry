package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
)

// Store — Phase 4 Agricultural Inventory Management & Business Reporting
// Suppliers, Purchase Orders & Receiving, Lot/Batch + Expiry Tracking (FEFO),
// Spoilage/Wastage/Adjustments with mandatory reasons, Physical Stocktake,
// Inventory Valuation, and Philippine-time Profitability / Business Reports.

// ============================================================================
// Suppliers
// ============================================================================

func (s *Store) ListSuppliers(ctx context.Context, includeInactive bool) ([]domain.Supplier, error) {
	q := `SELECT id, code, name, contact_name, phone, address, notes, active, created_at, updated_at FROM suppliers`
	if !includeInactive {
		q += " WHERE active = 1"
	}
	q += " ORDER BY name ASC;"
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]domain.Supplier, 0, 16)
	for rows.Next() {
		sup, err := scanSupplier(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sup)
	}
	return out, rows.Err()
}

func (s *Store) CreateSupplier(ctx context.Context, in domain.Supplier) (domain.Supplier, error) {
	in.Code = domain.NormalizeSKU(in.Code)
	in.Name = sanitizePlainText(in.Name, 100)
	in.ContactName = sanitizePlainText(in.ContactName, 80)
	in.Phone = sanitizePlainText(in.Phone, 32)
	in.Address = sanitizePlainText(in.Address, 200)
	in.Notes = sanitizePlainText(in.Notes, domain.MaxNotesLen)
	if in.Name == "" {
		return domain.Supplier{}, fmt.Errorf("%w: supplier name is required", domain.ErrInvalidInput)
	}
	if in.Code == "" {
		in.Code = fmt.Sprintf("SUP-%s", s.nowFn().In(phLocation).Format("060102150405"))
	}
	if len(in.Code) > 32 || containsControlChars(in.Code) {
		return domain.Supplier{}, fmt.Errorf("%w: supplier code must be 1..32 printable characters", domain.ErrInvalidInput)
	}
	now := s.nowUTC()
	in.Active = true
	in.CreatedAt = now
	in.UpdatedAt = now

	res, err := s.db.ExecContext(ctx, `
		INSERT INTO suppliers (code, name, contact_name, phone, address, notes, active, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?);
	`, in.Code, in.Name, in.ContactName, in.Phone, in.Address, in.Notes, now, now)
	if err != nil {
		if isUniqueViolation(err) {
			return domain.Supplier{}, fmt.Errorf("%w: supplier code %s already exists", domain.ErrConflict, in.Code)
		}
		return domain.Supplier{}, err
	}
	in.ID, err = res.LastInsertId()
	return in, err
}

func (s *Store) UpdateSupplier(ctx context.Context, in domain.Supplier) (domain.Supplier, error) {
	if in.ID <= 0 {
		return domain.Supplier{}, fmt.Errorf("%w: invalid supplier id", domain.ErrInvalidInput)
	}
	in.Code = domain.NormalizeSKU(in.Code)
	in.Name = sanitizePlainText(in.Name, 100)
	in.ContactName = sanitizePlainText(in.ContactName, 80)
	in.Phone = sanitizePlainText(in.Phone, 32)
	in.Address = sanitizePlainText(in.Address, 200)
	in.Notes = sanitizePlainText(in.Notes, domain.MaxNotesLen)
	if in.Name == "" || in.Code == "" {
		return domain.Supplier{}, fmt.Errorf("%w: supplier code and name are required", domain.ErrInvalidInput)
	}
	now := s.nowUTC()
	res, err := s.db.ExecContext(ctx, `
		UPDATE suppliers
		SET code = ?, name = ?, contact_name = ?, phone = ?, address = ?, notes = ?, active = ?, updated_at = ?
		WHERE id = ?;
	`, in.Code, in.Name, in.ContactName, in.Phone, in.Address, in.Notes, boolToInt(in.Active), now, in.ID)
	if err != nil {
		if isUniqueViolation(err) {
			return domain.Supplier{}, fmt.Errorf("%w: supplier code %s already exists", domain.ErrConflict, in.Code)
		}
		return domain.Supplier{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.Supplier{}, domain.ErrNotFound
	}
	row := s.db.QueryRowContext(ctx, `SELECT id, code, name, contact_name, phone, address, notes, active, created_at, updated_at FROM suppliers WHERE id = ?;`, in.ID)
	return scanSupplier(row)
}

func scanSupplier(r rowScanner) (domain.Supplier, error) {
	var sup domain.Supplier
	var active int
	err := r.Scan(&sup.ID, &sup.Code, &sup.Name, &sup.ContactName, &sup.Phone, &sup.Address, &sup.Notes, &active, &sup.CreatedAt, &sup.UpdatedAt)
	sup.Active = active != 0
	return sup, err
}

// ============================================================================
// Purchase Orders & Supplier Receiving (with Lot/Batch + Expiry + Moving-Avg Cost)
// ============================================================================

func (s *Store) CreatePurchaseOrder(ctx context.Context, in domain.CreatePOInput) (domain.PurchaseOrder, error) {
	if in.SupplierID <= 0 {
		return domain.PurchaseOrder{}, fmt.Errorf("%w: supplier_id is required", domain.ErrInvalidInput)
	}
	if len(in.Items) == 0 || len(in.Items) > domain.MaxBatchStockItems {
		return domain.PurchaseOrder{}, fmt.Errorf("%w: purchase order requires 1..%d items", domain.ErrInvalidInput, domain.MaxBatchStockItems)
	}
	expDate, err := validateOptionalYYYYMMDD(in.ExpectedDate)
	if err != nil {
		return domain.PurchaseOrder{}, err
	}
	poNum := domain.NormalizeSKU(in.PONumber)
	if poNum == "" {
		poNum = fmt.Sprintf("PO-%s", s.nowFn().In(phLocation).Format("20060102-150405"))
	}
	notes := sanitizePlainText(in.Notes, domain.MaxNotesLen)
	createdBy := normalizeActor(in.CreatedBy, "manager")

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.PurchaseOrder{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var supplierName string
	if err := tx.QueryRowContext(ctx, "SELECT name FROM suppliers WHERE id = ?;", in.SupplierID).Scan(&supplierName); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.PurchaseOrder{}, fmt.Errorf("%w: supplier %d not found", domain.ErrNotFound, in.SupplierID)
		}
		return domain.PurchaseOrder{}, err
	}

	items := make([]domain.PurchaseOrderItem, 0, len(in.Items))
	var totalCost int64
	for _, spec := range in.Items {
		if spec.ProductID <= 0 {
			return domain.PurchaseOrder{}, fmt.Errorf("%w: invalid product_id", domain.ErrInvalidInput)
		}
		prod, err := scanProduct(tx.QueryRowContext(ctx, "SELECT "+productSelectCols+" FROM products WHERE id = ?;", spec.ProductID))
		if errors.Is(err, sql.ErrNoRows) {
			return domain.PurchaseOrder{}, fmt.Errorf("%w: product %d not found", domain.ErrNotFound, spec.ProductID)
		}
		if err != nil {
			return domain.PurchaseOrder{}, err
		}
		qtyMilli := spec.OrderedQtyMilli
		if qtyMilli <= 0 && spec.PackCount > 0 && prod.PackSizeMilli > 0 {
			qtyMilli = spec.PackCount * prod.PackSizeMilli
		}
		if qtyMilli <= 0 || qtyMilli > domain.MaxQtyMilli {
			return domain.PurchaseOrder{}, fmt.Errorf("%w: ordered_qty_milli must be > 0 (or provide pack_count when pack_size_milli is set)", domain.ErrInvalidInput)
		}
		unitCost := spec.UnitCostCents
		if unitCost < 0 || unitCost > domain.MaxPriceCents {
			return domain.PurchaseOrder{}, fmt.Errorf("%w: unit_cost_cents out of bounds", domain.ErrInvalidInput)
		}
		if unitCost == 0 {
			unitCost = prod.CostCents
		}
		lineCost, err := domain.ComputeLineTotalCents(unitCost, qtyMilli)
		if err != nil {
			return domain.PurchaseOrder{}, err
		}
		itemExp, err := validateOptionalYYYYMMDD(spec.ExpiryDate)
		if err != nil {
			return domain.PurchaseOrder{}, err
		}
		totalCost += lineCost
		items = append(items, domain.PurchaseOrderItem{
			ProductID:       prod.ID,
			SKU:             prod.SKU,
			ProductName:     prod.Name,
			Unit:            prod.Unit,
			OrderedQtyMilli: qtyMilli,
			UnitCostCents:   unitCost,
			LineCostCents:   lineCost,
			LotCode:         sanitizePlainText(spec.LotCode, 48),
			ExpiryDate:      itemExp,
		})
	}

	now := s.nowUTC()
	res, err := tx.ExecContext(ctx, `
		INSERT INTO purchase_orders (
			po_number, supplier_id, supplier_name, status, expected_date,
			total_cost_cents, received_cost_cents, notes, created_by, created_at, updated_at
		) VALUES (?, ?, ?, 'ORDERED', ?, ?, 0, ?, ?, ?, ?);
	`, poNum, in.SupplierID, supplierName, expDate, totalCost, notes, createdBy, now, now)
	if err != nil {
		if isUniqueViolation(err) {
			return domain.PurchaseOrder{}, fmt.Errorf("%w: po_number %s already exists", domain.ErrConflict, poNum)
		}
		return domain.PurchaseOrder{}, err
	}
	poID, err := res.LastInsertId()
	if err != nil {
		return domain.PurchaseOrder{}, err
	}

	for _, it := range items {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO purchase_order_items (
				po_id, product_id, sku, product_name, unit, ordered_qty_milli,
				received_qty_milli, unit_cost_cents, line_cost_cents, lot_code, expiry_date
			) VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?);
		`, poID, it.ProductID, it.SKU, it.ProductName, it.Unit, it.OrderedQtyMilli,
			it.UnitCostCents, it.LineCostCents, it.LotCode, it.ExpiryDate); err != nil {
			return domain.PurchaseOrder{}, err
		}
	}

	if err := tx.Commit(); err != nil {
		return domain.PurchaseOrder{}, err
	}
	return s.GetPurchaseOrder(ctx, poID)
}

func (s *Store) ReceivePurchaseOrder(ctx context.Context, poID int64, in domain.ReceivePOInput) (domain.PurchaseOrder, error) {
	if len(in.Items) == 0 {
		return domain.PurchaseOrder{}, fmt.Errorf("%w: at least one received PO line item is required", domain.ErrInvalidInput)
	}
	actor := normalizeActor(in.Actor, "manager")
	notes := sanitizePlainText(in.Notes, domain.MaxNotesLen)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.PurchaseOrder{}, err
	}
	defer func() { _ = tx.Rollback() }()

	po, err := scanPurchaseOrder(tx.QueryRowContext(ctx, poSelectBase+" WHERE id = ?;", poID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.PurchaseOrder{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.PurchaseOrder{}, err
	}
	if po.Status == domain.POStatusReceived || po.Status == domain.POStatusCancelled {
		return domain.PurchaseOrder{}, fmt.Errorf("%w: cannot receive a %s purchase order", domain.ErrInvalidTransition, po.Status)
	}

	poItems, err := listPOItemsTx(ctx, tx, poID)
	if err != nil {
		return domain.PurchaseOrder{}, err
	}
	itemByID := make(map[int64]domain.PurchaseOrderItem, len(poItems))
	for _, it := range poItems {
		itemByID[it.ID] = it
	}

	now := s.nowUTC()
	batchRef := fmt.Sprintf("PO-%s", po.PONumber)
	bRes, err := tx.ExecContext(ctx, `
		INSERT INTO stock_batches (client_request_id, batch_ref, supplier, notes, actor, item_count, created_at)
		VALUES (NULL, ?, ?, ?, ?, ?, ?);
	`, batchRef, po.SupplierName, notes, actor, len(in.Items), now)
	if err != nil {
		return domain.PurchaseOrder{}, err
	}
	batchID, _ := bRes.LastInsertId()

	var deltaReceivedCost int64
	for _, spec := range in.Items {
		if spec.ReceivedQtyMilli <= 0 || spec.ReceivedQtyMilli > domain.MaxQtyMilli {
			return domain.PurchaseOrder{}, fmt.Errorf("%w: received_qty_milli must be > 0", domain.ErrInvalidInput)
		}
		poIt, ok := itemByID[spec.POItemID]
		if !ok {
			return domain.PurchaseOrder{}, fmt.Errorf("%w: po_item_id %d not found on PO %d", domain.ErrNotFound, spec.POItemID, poID)
		}
		unitCost := spec.UnitCostCents
		if unitCost < 0 || unitCost > domain.MaxPriceCents {
			return domain.PurchaseOrder{}, fmt.Errorf("%w: unit_cost_cents out of bounds", domain.ErrInvalidInput)
		}
		if unitCost == 0 {
			unitCost = poIt.UnitCostCents
		}
		lotCode := sanitizePlainText(spec.LotCode, 48)
		if lotCode == "" {
			lotCode = poIt.LotCode
		}
		if lotCode == "" {
			lotCode = fmt.Sprintf("LOT-%s-%s", s.nowFn().In(phLocation).Format("060102"), poIt.SKU)
		}
		expDate, err := validateOptionalYYYYMMDD(spec.ExpiryDate)
		if err != nil {
			return domain.PurchaseOrder{}, err
		}
		if expDate == "" {
			expDate = poIt.ExpiryDate
		}

		// Read current product stock & cost to compute exact moving-average cost.
		var beforeMilli, curCost int64
		if err := tx.QueryRowContext(ctx, "SELECT stock_milli, cost_cents FROM products WHERE id = ?;", poIt.ProductID).Scan(&beforeMilli, &curCost); err != nil {
			return domain.PurchaseOrder{}, err
		}
		afterMilli := beforeMilli + spec.ReceivedQtyMilli
		if afterMilli > domain.MaxStockMilli {
			return domain.PurchaseOrder{}, fmt.Errorf("%w: resulting stock exceeds maximum limit", domain.ErrInvalidInput)
		}
		nextCost := unitCost
		if beforeMilli > 0 && curCost > 0 && unitCost > 0 && afterMilli > 0 {
			// Weighted moving average in exact integer centavos (no floats).
			curVal, _ := domain.ComputeLineTotalCents(curCost, beforeMilli)
			rcvVal, _ := domain.ComputeLineTotalCents(unitCost, spec.ReceivedQtyMilli)
			nextCost = ((curVal+rcvVal)*1000 + afterMilli/2) / afterMilli
		} else if unitCost == 0 {
			nextCost = curCost
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE products SET stock_milli = ?, cost_cents = ?, updated_at = ? WHERE id = ?;
		`, afterMilli, nextCost, now, poIt.ProductID); err != nil {
			return domain.PurchaseOrder{}, err
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE purchase_order_items
			SET received_qty_milli = received_qty_milli + ?, unit_cost_cents = ?, lot_code = ?, expiry_date = ?
			WHERE id = ?;
		`, spec.ReceivedQtyMilli, unitCost, lotCode, expDate, poIt.ID); err != nil {
			return domain.PurchaseOrder{}, err
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO inventory_lots (
				product_id, sku, product_name, unit, supplier_id, supplier_name, po_id,
				lot_code, received_qty_milli, remaining_qty_milli, unit_cost_cents,
				received_at, expiry_date, status, notes
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'ACTIVE', ?);
		`, poIt.ProductID, poIt.SKU, poIt.ProductName, poIt.Unit, po.SupplierID, po.SupplierName, po.ID,
			lotCode, spec.ReceivedQtyMilli, spec.ReceivedQtyMilli, unitCost, now, expDate, notes); err != nil {
			return domain.PurchaseOrder{}, err
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO stock_movements (
				batch_id, product_id, sku, product_name, unit, mode,
				delta_milli, before_milli, after_milli, created_at
			) VALUES (?, ?, ?, ?, ?, 'ADD', ?, ?, ?, ?);
		`, batchID, poIt.ProductID, poIt.SKU, poIt.ProductName, poIt.Unit,
			spec.ReceivedQtyMilli, beforeMilli, afterMilli, now); err != nil {
			return domain.PurchaseOrder{}, err
		}

		rcvLineCost, err := domain.ComputeLineTotalCents(unitCost, spec.ReceivedQtyMilli)
		if err != nil {
			return domain.PurchaseOrder{}, err
		}
		deltaReceivedCost += rcvLineCost
	}

	// Recompute PO status (RECEIVED when all lines meet or exceed ordered_qty_milli, else PARTIAL).
	updatedItems, err := listPOItemsTx(ctx, tx, poID)
	if err != nil {
		return domain.PurchaseOrder{}, err
	}
	allReceived := true
	for _, it := range updatedItems {
		if it.ReceivedQtyMilli < it.OrderedQtyMilli {
			allReceived = false
			break
		}
	}
	nextStatus := domain.POStatusPartial
	receivedAt := po.ReceivedAt
	if allReceived {
		nextStatus = domain.POStatusReceived
		receivedAt = now
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE purchase_orders
		SET status = ?, received_cost_cents = received_cost_cents + ?, received_at = ?, updated_at = ?
		WHERE id = ?;
	`, nextStatus, deltaReceivedCost, receivedAt, now, poID); err != nil {
		return domain.PurchaseOrder{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.PurchaseOrder{}, err
	}
	return s.GetPurchaseOrder(ctx, poID)
}

func (s *Store) CancelPurchaseOrder(ctx context.Context, poID int64) (domain.PurchaseOrder, error) {
	po, err := s.GetPurchaseOrder(ctx, poID)
	if err != nil {
		return domain.PurchaseOrder{}, err
	}
	if po.Status == domain.POStatusReceived || po.Status == domain.POStatusPartial {
		return domain.PurchaseOrder{}, fmt.Errorf("%w: cannot cancel a PO with received deliveries", domain.ErrInvalidTransition)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE purchase_orders SET status = 'CANCELLED', updated_at = ? WHERE id = ?;", s.nowUTC(), poID); err != nil {
		return domain.PurchaseOrder{}, err
	}
	return s.GetPurchaseOrder(ctx, poID)
}

func (s *Store) GetPurchaseOrder(ctx context.Context, poID int64) (domain.PurchaseOrder, error) {
	po, err := scanPurchaseOrder(s.db.QueryRowContext(ctx, poSelectBase+" WHERE id = ?;", poID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.PurchaseOrder{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.PurchaseOrder{}, err
	}
	rows, err := s.db.QueryContext(ctx, poItemSelectBase+" WHERE po_id = ? ORDER BY id ASC;", poID)
	if err != nil {
		return domain.PurchaseOrder{}, err
	}
	defer rows.Close()
	items, err := scanPOItems(rows)
	if err != nil {
		return domain.PurchaseOrder{}, err
	}
	po.Items = items
	return po, nil
}

func (s *Store) ListPurchaseOrders(ctx context.Context, status string, supplierID int64, limit int) ([]domain.PurchaseOrder, error) {
	var where []string
	var args []any
	if st := strings.ToUpper(strings.TrimSpace(status)); st != "" {
		where = append(where, "status = ?")
		args = append(args, st)
	}
	if supplierID > 0 {
		where = append(where, "supplier_id = ?")
		args = append(args, supplierID)
	}
	q := poSelectBase
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q += fmt.Sprintf(" ORDER BY id DESC LIMIT %d;", limit)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	pos := make([]domain.PurchaseOrder, 0, 16)
	for rows.Next() {
		po, err := scanPurchaseOrder(rows)
		if err != nil {
			return nil, err
		}
		pos = append(pos, po)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(pos) == 0 {
		return pos, nil
	}

	// Single query to hydrate PO line items (zero N+1).
	ph := make([]string, len(pos))
	idArgs := make([]any, len(pos))
	for i := range pos {
		ph[i] = "?"
		idArgs[i] = pos[i].ID
	}
	iRows, err := s.db.QueryContext(ctx, poItemSelectBase+fmt.Sprintf(" WHERE po_id IN (%s) ORDER BY id ASC;", strings.Join(ph, ",")), idArgs...)
	if err != nil {
		return nil, err
	}
	defer iRows.Close()
	allItems, err := scanPOItems(iRows)
	if err != nil {
		return nil, err
	}
	byPO := make(map[int64][]domain.PurchaseOrderItem, len(pos))
	for _, it := range allItems {
		byPO[it.POID] = append(byPO[it.POID], it)
	}
	for i := range pos {
		pos[i].Items = byPO[pos[i].ID]
		if pos[i].Items == nil {
			pos[i].Items = []domain.PurchaseOrderItem{}
		}
	}
	return pos, nil
}

// ============================================================================
// Lots, Expiry Alerts, Spoilage/Wastage Adjustments & Physical Stocktake
// ============================================================================

func (s *Store) ListInventoryLots(ctx context.Context, productID int64, status string, expiringDays int) ([]domain.InventoryLot, error) {
	var where []string
	var args []any
	if productID > 0 {
		where = append(where, "product_id = ?")
		args = append(args, productID)
	}
	if st := strings.ToUpper(strings.TrimSpace(status)); st != "" {
		where = append(where, "status = ?")
		args = append(args, st)
	}
	if expiringDays > 0 {
		cutoff := s.nowFn().In(phLocation).AddDate(0, 0, expiringDays).Format("2006-01-02")
		where = append(where, "expiry_date <> '' AND expiry_date <= ? AND status = 'ACTIVE'")
		args = append(args, cutoff)
	}
	q := `SELECT id, product_id, sku, product_name, unit, supplier_id, supplier_name, po_id,
	             lot_code, received_qty_milli, remaining_qty_milli, unit_cost_cents,
	             received_at, expiry_date, status, notes
	      FROM inventory_lots`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY CASE WHEN expiry_date = '' THEN '9999-12-31' ELSE expiry_date END ASC, id DESC LIMIT 200;"

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]domain.InventoryLot, 0, 16)
	for rows.Next() {
		var l domain.InventoryLot
		if err := rows.Scan(
			&l.ID, &l.ProductID, &l.SKU, &l.ProductName, &l.Unit, &l.SupplierID, &l.SupplierName, &l.POID,
			&l.LotCode, &l.ReceivedQtyMilli, &l.RemainingQtyMilli, &l.UnitCostCents,
			&l.ReceivedAt, &l.ExpiryDate, &l.Status, &l.Notes,
		); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *Store) RecordInventoryAdjustment(ctx context.Context, in domain.InventoryAdjustmentInput) (domain.InventoryAdjustment, error) {
	if in.ProductID <= 0 {
		return domain.InventoryAdjustment{}, fmt.Errorf("%w: product_id is required", domain.ErrInvalidInput)
	}
	adjType := strings.ToUpper(strings.TrimSpace(in.AdjustmentType))
	switch adjType {
	case domain.AdjSpoilage, domain.AdjWastage, domain.AdjDamage, domain.AdjShrinkage, domain.AdjStocktake, domain.AdjCorrection:
	default:
		return domain.InventoryAdjustment{}, fmt.Errorf("%w: unsupported adjustment_type %q", domain.ErrInvalidInput, in.AdjustmentType)
	}
	if in.DeltaMilli == 0 || in.DeltaMilli < -domain.MaxQtyMilli || in.DeltaMilli > domain.MaxQtyMilli {
		return domain.InventoryAdjustment{}, fmt.Errorf("%w: delta_milli must be non-zero and within bounds", domain.ErrInvalidInput)
	}
	// Loss types (spoilage/wastage/damage/shrinkage) are always negative deductions.
	if (adjType == domain.AdjSpoilage || adjType == domain.AdjWastage || adjType == domain.AdjDamage || adjType == domain.AdjShrinkage) && in.DeltaMilli > 0 {
		in.DeltaMilli = -in.DeltaMilli
	}
	reason := trimMax(in.Reason, domain.MaxVoidReasonLen)
	if reason == "" {
		return domain.InventoryAdjustment{}, fmt.Errorf("%w: mandatory adjustment reason is required", domain.ErrInvalidInput)
	}
	actor := normalizeActor(in.Actor, "manager")

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.InventoryAdjustment{}, err
	}
	defer func() { _ = tx.Rollback() }()

	prod, err := scanProduct(tx.QueryRowContext(ctx, "SELECT "+productSelectCols+" FROM products WHERE id = ?;", in.ProductID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.InventoryAdjustment{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.InventoryAdjustment{}, err
	}

	afterMilli := prod.StockMilli + in.DeltaMilli
	if afterMilli < -domain.MaxStockMilli || afterMilli > domain.MaxStockMilli {
		return domain.InventoryAdjustment{}, fmt.Errorf("%w: adjusted stock out of bounds", domain.ErrInvalidInput)
	}

	now := s.nowUTC()
	bizDate := s.businessDate()
	unitCost := prod.CostCents
	lotCode := ""

	if in.LotID > 0 {
		var lotRem, lotCost, lotProdID int64
		if err := tx.QueryRowContext(ctx, "SELECT product_id, lot_code, remaining_qty_milli, unit_cost_cents FROM inventory_lots WHERE id = ?;", in.LotID).
			Scan(&lotProdID, &lotCode, &lotRem, &lotCost); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return domain.InventoryAdjustment{}, fmt.Errorf("%w: lot %d not found", domain.ErrNotFound, in.LotID)
			}
			return domain.InventoryAdjustment{}, err
		}
		if lotProdID != prod.ID {
			return domain.InventoryAdjustment{}, fmt.Errorf("%w: lot %d does not belong to product %s", domain.ErrInvalidInput, in.LotID, prod.SKU)
		}
		if lotCost > 0 {
			unitCost = lotCost
		}
		nextLotRem := lotRem + in.DeltaMilli
		if nextLotRem < 0 {
			nextLotRem = 0
		}
		nextLotStatus := domain.LotStatusActive
		if nextLotRem == 0 {
			if adjType == domain.AdjSpoilage || adjType == domain.AdjWastage || adjType == domain.AdjDamage {
				nextLotStatus = domain.LotStatusDisposed
			} else {
				nextLotStatus = domain.LotStatusDepleted
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE inventory_lots SET remaining_qty_milli = ?, status = ? WHERE id = ?;", nextLotRem, nextLotStatus, in.LotID); err != nil {
			return domain.InventoryAdjustment{}, err
		}
	}

	if _, err := tx.ExecContext(ctx, "UPDATE products SET stock_milli = ?, updated_at = ? WHERE id = ?;", afterMilli, now, prod.ID); err != nil {
		return domain.InventoryAdjustment{}, err
	}

	absQty := in.DeltaMilli
	if absQty < 0 {
		absQty = -absQty
	}
	costAbs, err := domain.ComputeLineTotalCents(unitCost, absQty)
	if err != nil {
		return domain.InventoryAdjustment{}, err
	}
	costImpact := costAbs
	if in.DeltaMilli < 0 {
		costImpact = -costAbs
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO inventory_adjustments (
			business_date, product_id, sku, product_name, unit, lot_id, lot_code,
			adjustment_type, delta_milli, before_milli, after_milli,
			unit_cost_cents, cost_impact_cents, reason, actor, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
	`, bizDate, prod.ID, prod.SKU, prod.Name, prod.Unit, in.LotID, lotCode,
		adjType, in.DeltaMilli, prod.StockMilli, afterMilli,
		unitCost, costImpact, reason, actor, now)
	if err != nil {
		return domain.InventoryAdjustment{}, err
	}
	adjID, _ := res.LastInsertId()

	if err := tx.Commit(); err != nil {
		return domain.InventoryAdjustment{}, err
	}

	return domain.InventoryAdjustment{
		ID:              adjID,
		BusinessDate:    bizDate,
		ProductID:       prod.ID,
		SKU:             prod.SKU,
		ProductName:     prod.Name,
		Unit:            prod.Unit,
		LotID:           in.LotID,
		LotCode:         lotCode,
		AdjustmentType:  adjType,
		DeltaMilli:      in.DeltaMilli,
		BeforeMilli:     prod.StockMilli,
		AfterMilli:      afterMilli,
		UnitCostCents:   unitCost,
		CostImpactCents: costImpact,
		Reason:          reason,
		Actor:           actor,
		CreatedAt:       now,
	}, nil
}

func (s *Store) ListInventoryAdjustments(ctx context.Context, fromDate, toDate, adjType string, limit int) ([]domain.InventoryAdjustment, error) {
	var where []string
	var args []any
	if strings.TrimSpace(fromDate) != "" {
		where = append(where, "business_date >= ?")
		args = append(args, strings.TrimSpace(fromDate))
	}
	if strings.TrimSpace(toDate) != "" {
		where = append(where, "business_date <= ?")
		args = append(args, strings.TrimSpace(toDate))
	}
	if t := strings.ToUpper(strings.TrimSpace(adjType)); t != "" {
		where = append(where, "adjustment_type = ?")
		args = append(args, t)
	}
	q := `SELECT id, business_date, product_id, sku, product_name, unit, lot_id, lot_code,
	             adjustment_type, delta_milli, before_milli, after_milli,
	             unit_cost_cents, cost_impact_cents, reason, actor, created_at
	      FROM inventory_adjustments`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	if limit <= 0 || limit > 250 {
		limit = 100
	}
	q += fmt.Sprintf(" ORDER BY id DESC LIMIT %d;", limit)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]domain.InventoryAdjustment, 0, 16)
	for rows.Next() {
		var a domain.InventoryAdjustment
		if err := rows.Scan(
			&a.ID, &a.BusinessDate, &a.ProductID, &a.SKU, &a.ProductName, &a.Unit, &a.LotID, &a.LotCode,
			&a.AdjustmentType, &a.DeltaMilli, &a.BeforeMilli, &a.AfterMilli,
			&a.UnitCostCents, &a.CostImpactCents, &a.Reason, &a.Actor, &a.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CommitStocktake applies physical stock counts atomically across multiple products
// and logs every non-zero variance into inventory_adjustments and stock_movements.
func (s *Store) CommitStocktake(ctx context.Context, in domain.StocktakeInput) ([]domain.InventoryAdjustment, error) {
	reason := trimMax(in.Reason, domain.MaxVoidReasonLen)
	if reason == "" {
		return nil, fmt.Errorf("%w: stocktake reason/label is required", domain.ErrInvalidInput)
	}
	if len(in.Items) == 0 || len(in.Items) > domain.MaxBatchStockItems {
		return nil, fmt.Errorf("%w: stocktake requires 1..%d items", domain.ErrInvalidInput, domain.MaxBatchStockItems)
	}
	actor := normalizeActor(in.Actor, "manager")

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	now := s.nowUTC()
	bizDate := s.businessDate()
	bRes, err := tx.ExecContext(ctx, `
		INSERT INTO stock_batches (client_request_id, batch_ref, supplier, notes, actor, item_count, created_at)
		VALUES (NULL, ?, 'PHYSICAL_STOCKTAKE', ?, ?, ?, ?);
	`, fmt.Sprintf("STK-%s", s.nowFn().In(phLocation).Format("20060102-150405")), reason, actor, len(in.Items), now)
	if err != nil {
		return nil, err
	}
	batchID, _ := bRes.LastInsertId()

	adjustments := make([]domain.InventoryAdjustment, 0, len(in.Items))
	for _, line := range in.Items {
		if line.ProductID <= 0 || line.CountedMilli < 0 || line.CountedMilli > domain.MaxStockMilli {
			return nil, fmt.Errorf("%w: invalid stocktake product_id or counted_milli", domain.ErrInvalidInput)
		}
		prod, err := scanProduct(tx.QueryRowContext(ctx, "SELECT "+productSelectCols+" FROM products WHERE id = ?;", line.ProductID))
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: product %d not found", domain.ErrNotFound, line.ProductID)
		}
		if err != nil {
			return nil, err
		}
		delta := line.CountedMilli - prod.StockMilli
		if _, err := tx.ExecContext(ctx, "UPDATE products SET stock_milli = ?, updated_at = ? WHERE id = ?;", line.CountedMilli, now, prod.ID); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO stock_movements (batch_id, product_id, sku, product_name, unit, mode, delta_milli, before_milli, after_milli, created_at)
			VALUES (?, ?, ?, ?, ?, 'SET', ?, ?, ?, ?);
		`, batchID, prod.ID, prod.SKU, prod.Name, prod.Unit, delta, prod.StockMilli, line.CountedMilli, now); err != nil {
			return nil, err
		}
		absQty := delta
		if absQty < 0 {
			absQty = -absQty
		}
		var costImpact int64
		if absQty > 0 {
			c, err := domain.ComputeLineTotalCents(prod.CostCents, absQty)
			if err != nil {
				return nil, err
			}
			costImpact = c
			if delta < 0 {
				costImpact = -c
			}
		}
		aRes, err := tx.ExecContext(ctx, `
			INSERT INTO inventory_adjustments (
				business_date, product_id, sku, product_name, unit, lot_id, lot_code,
				adjustment_type, delta_milli, before_milli, after_milli,
				unit_cost_cents, cost_impact_cents, reason, actor, created_at
			) VALUES (?, ?, ?, ?, ?, 0, '', 'STOCKTAKE', ?, ?, ?, ?, ?, ?, ?, ?);
		`, bizDate, prod.ID, prod.SKU, prod.Name, prod.Unit, delta, prod.StockMilli, line.CountedMilli,
			prod.CostCents, costImpact, reason, actor, now)
		if err != nil {
			return nil, err
		}
		adjID, _ := aRes.LastInsertId()
		adjustments = append(adjustments, domain.InventoryAdjustment{
			ID:              adjID,
			BusinessDate:    bizDate,
			ProductID:       prod.ID,
			SKU:             prod.SKU,
			ProductName:     prod.Name,
			Unit:            prod.Unit,
			AdjustmentType:  domain.AdjStocktake,
			DeltaMilli:      delta,
			BeforeMilli:     prod.StockMilli,
			AfterMilli:      line.CountedMilli,
			UnitCostCents:   prod.CostCents,
			CostImpactCents: costImpact,
			Reason:          reason,
			Actor:           actor,
			CreatedAt:       now,
		})
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return adjustments, nil
}

// ============================================================================
// Inventory Valuation & Philippine-Time Business Reporting
// ============================================================================

func (s *Store) InventoryValuationReport(ctx context.Context, expiringDays int) (domain.InventoryValuationReport, error) {
	if expiringDays <= 0 {
		expiringDays = 7
	}
	cfg, err := s.GetSettings(ctx)
	if err != nil {
		return domain.InventoryValuationReport{}, err
	}
	products, err := s.ListProducts(ctx, false)
	if err != nil {
		return domain.InventoryValuationReport{}, err
	}
	today := s.businessDate()
	expLots, err := s.ListInventoryLots(ctx, 0, domain.LotStatusActive, expiringDays)
	if err != nil {
		return domain.InventoryValuationReport{}, err
	}

	rep := domain.InventoryValuationReport{
		BranchCode:   cfg.BranchCode,
		StoreName:    cfg.StoreName,
		AsOfDate:     today,
		TotalSKUs:    len(products),
		Products:     make([]domain.ProductValuationRow, 0, len(products)),
		ExpiringLots: expLots,
	}
	for _, l := range expLots {
		if l.ExpiryDate != "" && l.ExpiryDate < today {
			rep.ExpiredLotsCount++
		} else {
			rep.ExpiringSoonCount++
		}
	}

	for _, p := range products {
		var costVal, retailVal int64
		if p.StockMilli > 0 {
			costVal, _ = domain.ComputeLineTotalCents(p.CostCents, p.StockMilli)
			retailVal, _ = domain.ComputeLineTotalCents(p.PriceCents, p.StockMilli)
		}
		isLow := p.LowStockMilli > 0 && p.StockMilli <= p.LowStockMilli
		if isLow {
			rep.LowStockCount++
		}
		rep.TotalCostValueCents += costVal
		rep.TotalRetailValueCents += retailVal
		rep.Products = append(rep.Products, domain.ProductValuationRow{
			ProductID:        p.ID,
			SKU:              p.SKU,
			Name:             p.Name,
			Category:         p.Category,
			Unit:             p.Unit,
			StockMilli:       p.StockMilli,
			LowStockMilli:    p.LowStockMilli,
			ReorderQtyMilli:  p.ReorderQtyMilli,
			CostCents:        p.CostCents,
			PriceCents:       p.PriceCents,
			CostValueCents:   costVal,
			RetailValueCents: retailVal,
			LowStock:         isLow,
		})
	}
	rep.PotentialMarginCents = rep.TotalRetailValueCents - rep.TotalCostValueCents
	return rep, nil
}

func (s *Store) BusinessReport(ctx context.Context, fromDate, toDate string) (domain.BusinessReport, error) {
	today := s.businessDate()
	if strings.TrimSpace(fromDate) == "" {
		fromDate = today
	}
	if strings.TrimSpace(toDate) == "" {
		toDate = fromDate
	}
	cfg, err := s.GetSettings(ctx)
	if err != nil {
		return domain.BusinessReport{}, err
	}

	rep := domain.BusinessReport{
		BranchCode:        cfg.BranchCode,
		StoreName:         cfg.StoreName,
		FromDate:          fromDate,
		ToDate:            toDate,
		ByPaymentMethod:   map[string]int64{},
		ProductProfit:     []domain.ProductProfitRow{},
		SupplierPurchases: []domain.SupplierPurchaseSummary{},
		RecentWastage:     []domain.InventoryAdjustment{},
	}

	// 1. Orders summary across PHT business_date range.
	oRows, err := s.db.QueryContext(ctx, `
		SELECT status, payment_method, subtotal_cents, discount_cents, tax_cents, total_cents
		FROM orders WHERE business_date >= ? AND business_date <= ?;
	`, fromDate, toDate)
	if err != nil {
		return rep, err
	}
	for oRows.Next() {
		var status, method string
		var sub, disc, tax, total int64
		if err := oRows.Scan(&status, &method, &sub, &disc, &tax, &total); err != nil {
			oRows.Close()
			return rep, err
		}
		switch domain.OrderStatus(status) {
		case domain.StatusCompleted:
			rep.CompletedOrders++
			rep.GrossSalesCents += sub
			rep.DiscountsCents += disc
			rep.TaxCents += tax
			rep.NetSalesCents += total
			if method != "" {
				rep.ByPaymentMethod[method] += total
			}
		case domain.StatusVoided:
			rep.VoidedOrders++
			rep.VoidedSalesCents += total
		case domain.StatusCancelled:
			rep.CancelledOrders++
		case domain.StatusAbandoned:
			rep.AbandonedOrders++
		}
	}
	oRows.Close()

	// 2. Per-product profitability using immutable order_items.unit_cost_cents snapshot.
	pRows, err := s.db.QueryContext(ctx, `
		SELECT oi.sku, oi.product_name, oi.unit,
		       SUM(oi.qty_milli) AS qty_milli,
		       SUM(oi.line_total_cents) AS rev_cents,
		       SUM((oi.unit_cost_cents * oi.qty_milli + 500) / 1000) AS cogs_cents
		FROM order_items oi
		JOIN orders o ON o.id = oi.order_id
		WHERE o.business_date >= ? AND o.business_date <= ? AND o.status = 'COMPLETED'
		GROUP BY oi.sku, oi.product_name, oi.unit
		ORDER BY rev_cents DESC;
	`, fromDate, toDate)
	if err != nil {
		return rep, err
	}
	for pRows.Next() {
		var r domain.ProductProfitRow
		if err := pRows.Scan(&r.SKU, &r.ProductName, &r.Unit, &r.QtySoldMilli, &r.RevenueCents, &r.COGSCents); err != nil {
			pRows.Close()
			return rep, err
		}
		r.ProfitCents = r.RevenueCents - r.COGSCents
		if r.RevenueCents > 0 {
			r.MarginBps = (r.ProfitCents*10000 + r.RevenueCents/2) / r.RevenueCents
		}
		rep.COGSCents += r.COGSCents
		rep.ProductProfit = append(rep.ProductProfit, r)
	}
	pRows.Close()
	rep.GrossProfitCents = rep.NetSalesCents - rep.COGSCents
	if rep.NetSalesCents > 0 {
		rep.MarginBps = (rep.GrossProfitCents*10000 + rep.NetSalesCents/2) / rep.NetSalesCents
	}

	// 3. Refunds summary tied to orders within business_date range.
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(r.amount_cents), 0)
		FROM payment_refunds r
		JOIN orders o ON o.id = r.order_id
		WHERE r.status = 'SUCCEEDED' AND o.business_date >= ? AND o.business_date <= ?;
	`, fromDate, toDate).Scan(&rep.RefundCount, &rep.RefundedCents); err != nil {
		return rep, err
	}

	// 4. Spoilage / Wastage / Damage / Shrinkage summary.
	wRows, err := s.ListInventoryAdjustments(ctx, fromDate, toDate, "", 100)
	if err != nil {
		return rep, err
	}
	for _, a := range wRows {
		if a.AdjustmentType == domain.AdjSpoilage || a.AdjustmentType == domain.AdjWastage || a.AdjustmentType == domain.AdjDamage || a.AdjustmentType == domain.AdjShrinkage {
			rep.WastageCount++
			if a.CostImpactCents < 0 {
				rep.WastageCostCents += -a.CostImpactCents
			} else {
				rep.WastageCostCents += a.CostImpactCents
			}
			rep.RecentWastage = append(rep.RecentWastage, a)
		}
	}

	// 5. Supplier Purchase History summary using exact Philippine Standard Time (UTC+8) bounds.
	poStartUTC, poEndUTC := phtDateRangeToUTCBounds(fromDate, toDate)
	sRows, err := s.db.QueryContext(ctx, `
		SELECT supplier_id, supplier_name, COUNT(*) AS po_cnt,
		       COALESCE(SUM(total_cost_cents), 0), COALESCE(SUM(received_cost_cents), 0),
		       COALESCE(MAX(received_at), '')
		FROM purchase_orders
		WHERE status <> 'CANCELLED'
		  AND created_at >= ? AND created_at < ?
		GROUP BY supplier_id, supplier_name
		ORDER BY received_cost_cents DESC, po_cnt DESC;
	`, poStartUTC, poEndUTC)
	if err != nil {
		return rep, err
	}
	for sRows.Next() {
		var sp domain.SupplierPurchaseSummary
		if err := sRows.Scan(&sp.SupplierID, &sp.SupplierName, &sp.POCount, &sp.TotalCostCents, &sp.ReceivedCostCents, &sp.LastReceivedAt); err != nil {
			sRows.Close()
			return rep, err
		}
		rep.SupplierPurchases = append(rep.SupplierPurchases, sp)
	}
	sRows.Close()

	return rep, nil
}

const poSelectBase = `
	SELECT id, po_number, supplier_id, supplier_name, status, expected_date,
	       total_cost_cents, received_cost_cents, notes, created_by, created_at, updated_at, received_at
	FROM purchase_orders
`

const poItemSelectBase = `
	SELECT id, po_id, product_id, sku, product_name, unit, ordered_qty_milli,
	       received_qty_milli, unit_cost_cents, line_cost_cents, lot_code, expiry_date
	FROM purchase_order_items
`

func scanPurchaseOrder(r rowScanner) (domain.PurchaseOrder, error) {
	var po domain.PurchaseOrder
	err := r.Scan(
		&po.ID, &po.PONumber, &po.SupplierID, &po.SupplierName, &po.Status, &po.ExpectedDate,
		&po.TotalCostCents, &po.ReceivedCostCents, &po.Notes, &po.CreatedBy, &po.CreatedAt, &po.UpdatedAt, &po.ReceivedAt,
	)
	return po, err
}

func listPOItemsTx(ctx context.Context, tx *sql.Tx, poID int64) ([]domain.PurchaseOrderItem, error) {
	rows, err := tx.QueryContext(ctx, poItemSelectBase+" WHERE po_id = ? ORDER BY id ASC;", poID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanPOItems(rows)
}

func scanPOItems(rows *sql.Rows) ([]domain.PurchaseOrderItem, error) {
	out := make([]domain.PurchaseOrderItem, 0, 8)
	for rows.Next() {
		var it domain.PurchaseOrderItem
		if err := rows.Scan(
			&it.ID, &it.POID, &it.ProductID, &it.SKU, &it.ProductName, &it.Unit, &it.OrderedQtyMilli,
			&it.ReceivedQtyMilli, &it.UnitCostCents, &it.LineCostCents, &it.LotCode, &it.ExpiryDate,
		); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func validateOptionalYYYYMMDD(raw string) (string, error) {
	d := strings.TrimSpace(raw)
	if d == "" {
		return "", nil
	}
	if len(d) != 10 {
		return "", fmt.Errorf("%w: date %q must use YYYY-MM-DD", domain.ErrInvalidInput, raw)
	}
	if _, err := time.Parse("2006-01-02", d); err != nil {
		return "", fmt.Errorf("%w: date %q must use YYYY-MM-DD", domain.ErrInvalidInput, raw)
	}
	return d, nil
}

// phtDateRangeToUTCBounds converts inclusive Philippine YYYY-MM-DD dates into
// half-open UTC RFC3339 timestamps [startUTC, endExclusiveUTC) for indexed created_at queries.
func phtDateRangeToUTCBounds(fromDate, toDate string) (string, string) {
	startT, err1 := time.ParseInLocation("2006-01-02", fromDate, phLocation)
	endT, err2 := time.ParseInLocation("2006-01-02", toDate, phLocation)
	if err1 != nil || err2 != nil {
		return fromDate + "T00:00:00Z", toDate + "T23:59:59Z"
	}
	return startT.UTC().Format(time.RFC3339), endT.AddDate(0, 0, 1).UTC().Format(time.RFC3339)
}

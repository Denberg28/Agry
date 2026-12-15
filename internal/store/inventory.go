package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/Denberg28/Agry/internal/domain"
)

// Store — Batch Stock Acceptance & Inventory Audit Log
// Atomically applies multiple stock deliveries ("ADD") or stocktake overrides ("SET")
// in one ACID transaction with client_request_id idempotency so power cuts or double-clicks
// never double-count incoming agricultural deliveries.
func (s *Store) ReceiveStockBatch(ctx context.Context, in domain.StockReceiveInput) (domain.StockReceiveResult, bool, error) {
	reqID := strings.TrimSpace(in.ClientRequestID)
	if reqID != "" {
		if existing, err := s.getStockBatchByClientRequestID(ctx, reqID); err == nil {
			return existing, false, nil
		} else if !errors.Is(err, domain.ErrNotFound) {
			return domain.StockReceiveResult{}, false, err
		}
	}

	if len(in.Items) == 0 || len(in.Items) > domain.MaxBatchStockItems {
		return domain.StockReceiveResult{}, false, fmt.Errorf("%w: stock batch requires 1..%d items", domain.ErrInvalidInput, domain.MaxBatchStockItems)
	}

	batchRef := sanitizePlainText(in.BatchRef, 48)
	if batchRef == "" {
		batchRef = fmt.Sprintf("RCV-%s", s.nowFn().Format("20060102-150405"))
	}
	supplier := sanitizePlainText(in.Supplier, domain.MaxSupplierLen)
	notes := sanitizePlainText(in.Notes, domain.MaxNotesLen)
	actor := normalizeActor(in.Actor, "admin")

	seen := make(map[int64]struct{}, len(in.Items))
	for i := range in.Items {
		it := &in.Items[i]
		if it.ProductID <= 0 {
			return domain.StockReceiveResult{}, false, fmt.Errorf("%w: item %d has invalid product_id", domain.ErrInvalidInput, i+1)
		}
		if _, dup := seen[it.ProductID]; dup {
			return domain.StockReceiveResult{}, false, fmt.Errorf("%w: duplicate product_id %d in the same stock batch", domain.ErrInvalidInput, it.ProductID)
		}
		seen[it.ProductID] = struct{}{}

		it.Mode = strings.ToUpper(strings.TrimSpace(it.Mode))
		if it.Mode == "" {
			it.Mode = "ADD"
		}
		switch it.Mode {
		case "ADD":
			if it.QtyMilli <= 0 || it.QtyMilli > domain.MaxQtyMilli {
				return domain.StockReceiveResult{}, false, fmt.Errorf("%w: received quantity for product %d must be > 0", domain.ErrInvalidInput, it.ProductID)
			}
		case "SET":
			if it.QtyMilli < 0 || it.QtyMilli > domain.MaxStockMilli {
				return domain.StockReceiveResult{}, false, fmt.Errorf("%w: exact stock count for product %d out of bounds", domain.ErrInvalidInput, it.ProductID)
			}
		default:
			return domain.StockReceiveResult{}, false, fmt.Errorf("%w: unsupported stock mode %q (use ADD or SET)", domain.ErrInvalidInput, it.Mode)
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.StockReceiveResult{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	if reqID != "" {
		var existingID int64
		err := tx.QueryRowContext(ctx, "SELECT id FROM stock_batches WHERE client_request_id = ?;", reqID).Scan(&existingID)
		if err == nil {
			_ = tx.Rollback()
			existing, getErr := s.getStockBatch(ctx, existingID)
			return existing, false, getErr
		} else if !errors.Is(err, sql.ErrNoRows) {
			return domain.StockReceiveResult{}, false, err
		}
	}

	now := s.nowUTC()
	var reqIDParam any
	if reqID != "" {
		reqIDParam = reqID
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO stock_batches (client_request_id, batch_ref, supplier, notes, actor, item_count, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?);
	`, reqIDParam, batchRef, supplier, notes, actor, len(in.Items), now)
	if err != nil {
		return domain.StockReceiveResult{}, false, err
	}
	batchID, err := res.LastInsertId()
	if err != nil {
		return domain.StockReceiveResult{}, false, err
	}

	movements := make([]domain.StockMovement, 0, len(in.Items))
	for _, it := range in.Items {
		var sku, name, unit string
		var beforeMilli int64
		err := tx.QueryRowContext(ctx, `
			SELECT sku, name, unit, stock_milli FROM products WHERE id = ?;
		`, it.ProductID).Scan(&sku, &name, &unit, &beforeMilli)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.StockReceiveResult{}, false, fmt.Errorf("%w: product %d not found", domain.ErrNotFound, it.ProductID)
		}
		if err != nil {
			return domain.StockReceiveResult{}, false, err
		}

		var afterMilli, deltaMilli int64
		if it.Mode == "ADD" {
			afterMilli = beforeMilli + it.QtyMilli
			deltaMilli = it.QtyMilli
		} else {
			afterMilli = it.QtyMilli
			deltaMilli = afterMilli - beforeMilli
		}
		if afterMilli < 0 || afterMilli > domain.MaxStockMilli {
			return domain.StockReceiveResult{}, false, fmt.Errorf("%w: resulting stock for %s out of valid range (0..%d)", domain.ErrInvalidInput, sku, domain.MaxStockMilli/1000)
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE products SET stock_milli = ?, updated_at = ? WHERE id = ?;
		`, afterMilli, now, it.ProductID); err != nil {
			return domain.StockReceiveResult{}, false, err
		}

		mRes, err := tx.ExecContext(ctx, `
			INSERT INTO stock_movements (
				batch_id, product_id, sku, product_name, unit, mode,
				delta_milli, before_milli, after_milli, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
		`, batchID, it.ProductID, sku, name, unit, it.Mode, deltaMilli, beforeMilli, afterMilli, now)
		if err != nil {
			return domain.StockReceiveResult{}, false, err
		}
		moveID, _ := mRes.LastInsertId()
		movements = append(movements, domain.StockMovement{
			ID:          moveID,
			BatchID:     batchID,
			BatchRef:    batchRef,
			Supplier:    supplier,
			Notes:       notes,
			Actor:       actor,
			ProductID:   it.ProductID,
			SKU:         sku,
			ProductName: name,
			Unit:        unit,
			Mode:        it.Mode,
			DeltaMilli:  deltaMilli,
			BeforeMilli: beforeMilli,
			AfterMilli:  afterMilli,
			CreatedAt:   now,
		})
	}

	if err := tx.Commit(); err != nil {
		return domain.StockReceiveResult{}, false, err
	}

	return domain.StockReceiveResult{
		BatchID:   batchID,
		BatchRef:  batchRef,
		Supplier:  supplier,
		Notes:     notes,
		Actor:     actor,
		ItemCount: len(movements),
		CreatedAt: now,
		Movements: movements,
	}, true, nil
}

// ListStockMovements returns the most recent batch stock acceptance & adjustment movements.
func (s *Store) ListStockMovements(ctx context.Context, limit int) ([]domain.StockMovement, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.id, m.batch_id, b.batch_ref, b.supplier, b.notes, b.actor,
		       m.product_id, m.sku, m.product_name, m.unit, m.mode,
		       m.delta_milli, m.before_milli, m.after_milli, m.created_at
		FROM stock_movements m
		JOIN stock_batches b ON b.id = m.batch_id
		ORDER BY m.id DESC
		LIMIT ?;
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]domain.StockMovement, 0, limit)
	for rows.Next() {
		var mv domain.StockMovement
		if err := rows.Scan(
			&mv.ID, &mv.BatchID, &mv.BatchRef, &mv.Supplier, &mv.Notes, &mv.Actor,
			&mv.ProductID, &mv.SKU, &mv.ProductName, &mv.Unit, &mv.Mode,
			&mv.DeltaMilli, &mv.BeforeMilli, &mv.AfterMilli, &mv.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, mv)
	}
	return out, rows.Err()
}

func (s *Store) getStockBatchByClientRequestID(ctx context.Context, reqID string) (domain.StockReceiveResult, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, "SELECT id FROM stock_batches WHERE client_request_id = ?;", reqID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.StockReceiveResult{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.StockReceiveResult{}, err
	}
	return s.getStockBatch(ctx, id)
}

func (s *Store) getStockBatch(ctx context.Context, batchID int64) (domain.StockReceiveResult, error) {
	var res domain.StockReceiveResult
	err := s.db.QueryRowContext(ctx, `
		SELECT id, batch_ref, supplier, notes, actor, item_count, created_at
		FROM stock_batches WHERE id = ?;
	`, batchID).Scan(&res.BatchID, &res.BatchRef, &res.Supplier, &res.Notes, &res.Actor, &res.ItemCount, &res.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return res, domain.ErrNotFound
	}
	if err != nil {
		return res, err
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, batch_id, product_id, sku, product_name, unit, mode,
		       delta_milli, before_milli, after_milli, created_at
		FROM stock_movements WHERE batch_id = ? ORDER BY id ASC;
	`, batchID)
	if err != nil {
		return res, err
	}
	defer rows.Close()

	for rows.Next() {
		var mv domain.StockMovement
		if err := rows.Scan(
			&mv.ID, &mv.BatchID, &mv.ProductID, &mv.SKU, &mv.ProductName, &mv.Unit, &mv.Mode,
			&mv.DeltaMilli, &mv.BeforeMilli, &mv.AfterMilli, &mv.CreatedAt,
		); err != nil {
			return res, err
		}
		mv.BatchRef = res.BatchRef
		mv.Supplier = res.Supplier
		mv.Notes = res.Notes
		mv.Actor = res.Actor
		res.Movements = append(res.Movements, mv)
	}
	return res, rows.Err()
}

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/Denberg28/Agry/internal/domain"
)

const productSelectCols = `id, sku, name, category, unit, price_cents, cost_cents, weighted, stock_milli, hold_milli, low_stock_milli, reorder_qty_milli, pack_unit, pack_size_milli, active, updated_at`

// Store — Product catalog CRUD and CSV/JSON bulk upsert
// Owns all agricultural catalog records, SKU normalization, unit conversions, and stock tracking.
func (s *Store) ListProducts(ctx context.Context, includeInactive bool) ([]domain.Product, error) {
	query := "SELECT " + productSelectCols + " FROM products"
	if !includeInactive {
		query += " WHERE active = 1"
	}
	query += " ORDER BY category ASC, name ASC;"

	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]domain.Product, 0, 32)
	for rows.Next() {
		p, err := scanProduct(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetProduct returns one catalog item by numeric ID.
func (s *Store) GetProduct(ctx context.Context, id int64) (domain.Product, error) {
	row := s.db.QueryRowContext(ctx, "SELECT "+productSelectCols+" FROM products WHERE id = ?;", id)
	p, err := scanProduct(row)
	if errors.Is(err, sql.ErrNoRows) {
		return p, domain.ErrNotFound
	}
	return p, err
}

// GetProductBySKU looks up a product by normalized SKU for barcode/scale scans.
func (s *Store) GetProductBySKU(ctx context.Context, sku string) (domain.Product, error) {
	norm := domain.NormalizeSKU(sku)
	row := s.db.QueryRowContext(ctx, "SELECT "+productSelectCols+" FROM products WHERE sku = ?;", norm)
	p, err := scanProduct(row)
	if errors.Is(err, sql.ErrNoRows) {
		return p, domain.ErrNotFound
	}
	return p, err
}

// CreateProduct validates and inserts a new agricultural product.
func (s *Store) CreateProduct(ctx context.Context, p domain.Product) (domain.Product, error) {
	if err := sanitizeProduct(&p); err != nil {
		return p, err
	}
	p.UpdatedAt = s.nowUTC()

	res, err := s.db.ExecContext(ctx, `
		INSERT INTO products (
			sku, name, category, unit, price_cents, cost_cents, weighted,
			stock_milli, hold_milli, low_stock_milli, reorder_qty_milli, pack_unit, pack_size_milli, active, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
	`, p.SKU, p.Name, p.Category, p.Unit, p.PriceCents, p.CostCents, boolToInt(p.Weighted),
		p.StockMilli, p.HoldMilli, p.LowStockMilli, p.ReorderQtyMilli, p.PackUnit, p.PackSizeMilli, boolToInt(p.Active), p.UpdatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return p, fmt.Errorf("%w: %s", domain.ErrDuplicateSKU, p.SKU)
		}
		return p, err
	}
	p.ID, err = res.LastInsertId()
	return p, err
}

// UpdateProduct updates an existing catalog entry by ID.
func (s *Store) UpdateProduct(ctx context.Context, p domain.Product) (domain.Product, error) {
	if p.ID <= 0 {
		return p, fmt.Errorf("%w: invalid product id", domain.ErrInvalidInput)
	}
	if err := sanitizeProduct(&p); err != nil {
		return p, err
	}
	p.UpdatedAt = s.nowUTC()

	res, err := s.db.ExecContext(ctx, `
		UPDATE products
		SET sku = ?, name = ?, category = ?, unit = ?, price_cents = ?, cost_cents = ?, weighted = ?,
		    stock_milli = ?, hold_milli = ?, low_stock_milli = ?, reorder_qty_milli = ?,
		    pack_unit = ?, pack_size_milli = ?, active = ?, updated_at = ?
		WHERE id = ?;
	`, p.SKU, p.Name, p.Category, p.Unit, p.PriceCents, p.CostCents, boolToInt(p.Weighted),
		p.StockMilli, p.HoldMilli, p.LowStockMilli, p.ReorderQtyMilli, p.PackUnit, p.PackSizeMilli, boolToInt(p.Active), p.UpdatedAt, p.ID)
	if err != nil {
		if isUniqueViolation(err) {
			return p, fmt.Errorf("%w: %s", domain.ErrDuplicateSKU, p.SKU)
		}
		return p, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return p, domain.ErrNotFound
	}
	return p, nil
}

// SetProductStockHold quarantines or releases a portion of stock when system and physical counts mismatch.
func (s *Store) SetProductStockHold(ctx context.Context, productID, holdMilli int64, reason, actor string) (domain.Product, error) {
	if productID <= 0 {
		return domain.Product{}, fmt.Errorf("%w: invalid product id", domain.ErrInvalidInput)
	}
	if holdMilli < 0 || holdMilli > domain.MaxStockMilli {
		return domain.Product{}, fmt.Errorf("%w: hold_milli out of bounds", domain.ErrInvalidInput)
	}
	cleanReason := sanitizePlainText(reason, 200)
	if cleanReason == "" {
		return domain.Product{}, fmt.Errorf("%w: reason is required to change stock hold", domain.ErrInvalidInput)
	}
	cleanActor := sanitizePlainText(actor, 64)
	if cleanActor == "" {
		cleanActor = "admin"
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Product{}, err
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRowContext(ctx, "SELECT "+productSelectCols+" FROM products WHERE id = ?;", productID)
	prod, err := scanProduct(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Product{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Product{}, err
	}
	if holdMilli > 0 && prod.StockMilli >= 0 && holdMilli > prod.StockMilli {
		return domain.Product{}, fmt.Errorf(
			"%w: hold quantity (%.3f %s) cannot exceed system stock (%.3f %s)",
			domain.ErrInvalidInput, float64(holdMilli)/1000.0, prod.Unit, float64(prod.StockMilli)/1000.0, prod.Unit,
		)
	}

	now := s.nowUTC()
	if _, err := tx.ExecContext(ctx, `
		UPDATE products SET hold_milli = ?, updated_at = ? WHERE id = ?;
	`, holdMilli, now, prod.ID); err != nil {
		return domain.Product{}, err
	}

	actionLabel := fmt.Sprintf("STOCK HOLD (%.3f -> %.3f %s): %s", float64(prod.HoldMilli)/1000.0, float64(holdMilli)/1000.0, prod.Unit, cleanReason)
	if holdMilli == 0 {
		actionLabel = fmt.Sprintf("STOCK HOLD RELEASED (was %.3f %s): %s", float64(prod.HoldMilli)/1000.0, prod.Unit, cleanReason)
	}
	bRes, err := tx.ExecContext(ctx, `
		INSERT INTO stock_batches (batch_ref, supplier, notes, actor, item_count, created_at)
		VALUES ('HOLD', '', ?, ?, 1, ?);
	`, actionLabel, cleanActor, now)
	if err != nil {
		return domain.Product{}, err
	}
	batchID, _ := bRes.LastInsertId()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO stock_movements (
			batch_id, product_id, sku, product_name, unit, mode,
			delta_milli, before_milli, after_milli, created_at
		) VALUES (?, ?, ?, ?, ?, 'HOLD', ?, ?, ?, ?);
	`, batchID, prod.ID, prod.SKU, prod.Name, prod.Unit, holdMilli-prod.HoldMilli, prod.HoldMilli, holdMilli, now); err != nil {
		return domain.Product{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.Product{}, err
	}
	prod.HoldMilli = holdMilli
	prod.UpdatedAt = now
	return prod, nil
}

// DeleteProductResult reports whether a product was hard-deleted or safely archived.
type DeleteProductResult struct {
	ProductID int64  `json:"product_id"`
	Deleted   bool   `json:"deleted"`
	Archived  bool   `json:"archived"`
	Message   string `json:"message"`
}

// DeleteProduct removes a product safely while preserving historical order receipts, POs, and lot trails.
func (s *Store) DeleteProduct(ctx context.Context, id int64) (DeleteProductResult, error) {
	if id <= 0 {
		return DeleteProductResult{}, fmt.Errorf("%w: invalid product id", domain.ErrInvalidInput)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DeleteProductResult{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var sku, name string
	if err := tx.QueryRowContext(ctx, "SELECT sku, name FROM products WHERE id = ?;", id).Scan(&sku, &name); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return DeleteProductResult{}, domain.ErrNotFound
		}
		return DeleteProductResult{}, err
	}

	refTables := []string{"order_items", "stock_movements", "purchase_order_items", "inventory_lots", "inventory_adjustments"}
	totalRefs := 0
	for _, tbl := range refTables {
		var c int
		if err := tx.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE product_id = ?;", tbl), id).Scan(&c); err != nil {
			return DeleteProductResult{}, err
		}
		totalRefs += c
	}

	if totalRefs == 0 {
		if _, err := tx.ExecContext(ctx, "DELETE FROM products WHERE id = ?;", id); err != nil {
			return DeleteProductResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return DeleteProductResult{}, err
		}
		return DeleteProductResult{
			ProductID: id,
			Deleted:   true,
			Archived:  false,
			Message:   fmt.Sprintf("Removed %s (%s) from catalog.", name, sku),
		}, nil
	}

	if _, err := tx.ExecContext(ctx, "UPDATE products SET active = 0, updated_at = ? WHERE id = ?;", s.nowUTC(), id); err != nil {
		return DeleteProductResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return DeleteProductResult{}, err
	}
	return DeleteProductResult{
		ProductID: id,
		Deleted:   false,
		Archived:  true,
		Message:   fmt.Sprintf("Archived %s (%s): hidden from POS & Preorder while preserving %d historical record(s).", name, sku, totalRefs),
	}, nil
}

// UpsertProductsBulk atomically inserts or updates products matched by SKU.
// Used by CSV/JSON catalog interop import so external spreadsheets sync cleanly.
func (s *Store) UpsertProductsBulk(ctx context.Context, products []domain.Product) (int, error) {
	if len(products) == 0 {
		return 0, fmt.Errorf("%w: no products to import", domain.ErrInvalidInput)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO products (sku, name, category, unit, price_cents, cost_cents, weighted, stock_milli, low_stock_milli, active, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(sku) DO UPDATE SET
			name = excluded.name,
			category = excluded.category,
			unit = excluded.unit,
			price_cents = excluded.price_cents,
			cost_cents = CASE WHEN excluded.cost_cents > 0 THEN excluded.cost_cents ELSE products.cost_cents END,
			weighted = excluded.weighted,
			stock_milli = excluded.stock_milli,
			low_stock_milli = excluded.low_stock_milli,
			active = excluded.active,
			updated_at = excluded.updated_at;
	`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()

	now := s.nowUTC()
	count := 0
	for i := range products {
		p := products[i]
		if err := sanitizeProduct(&p); err != nil {
			return 0, fmt.Errorf("row %d (%s): %w", i+1, p.SKU, err)
		}
		if _, err := stmt.ExecContext(
			ctx, p.SKU, p.Name, p.Category, p.Unit, p.PriceCents, p.CostCents,
			boolToInt(p.Weighted), p.StockMilli, p.LowStockMilli, boolToInt(p.Active), now,
		); err != nil {
			return 0, fmt.Errorf("upsert %s: %w", p.SKU, err)
		}
		count++
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}

func sanitizeProduct(p *domain.Product) error {
	p.SKU = domain.NormalizeSKU(p.SKU)
	p.Name = sanitizePlainText(p.Name, 100)
	p.Category = sanitizePlainText(p.Category, 60)
	p.Unit = strings.ToLower(sanitizePlainText(p.Unit, 24))
	p.PackUnit = strings.ToLower(sanitizePlainText(p.PackUnit, 24))

	if p.SKU == "" || len(p.SKU) > 32 || containsControlChars(p.SKU) {
		return fmt.Errorf("%w: SKU must be 1..32 printable characters", domain.ErrInvalidInput)
	}
	if p.Name == "" || len(p.Name) > 100 {
		return fmt.Errorf("%w: product name must be 1..100 characters", domain.ErrInvalidInput)
	}
	if p.Category == "" {
		p.Category = "Produce"
	}
	if p.Unit == "" {
		p.Unit = "kg"
	}
	if p.PriceCents < 0 || p.PriceCents > domain.MaxPriceCents {
		return fmt.Errorf("%w: price_cents out of bounds", domain.ErrInvalidInput)
	}
	if p.CostCents < 0 || p.CostCents > domain.MaxPriceCents {
		return fmt.Errorf("%w: cost_cents out of bounds", domain.ErrInvalidInput)
	}
	if p.StockMilli < -domain.MaxStockMilli || p.StockMilli > domain.MaxStockMilli {
		return fmt.Errorf("%w: stock_milli out of bounds", domain.ErrInvalidInput)
	}
	if p.HoldMilli < 0 || p.HoldMilli > domain.MaxStockMilli {
		return fmt.Errorf("%w: hold_milli out of bounds", domain.ErrInvalidInput)
	}
	if p.LowStockMilli < 0 || p.LowStockMilli > domain.MaxStockMilli {
		p.LowStockMilli = 0
	}
	if p.ReorderQtyMilli < 0 || p.ReorderQtyMilli > domain.MaxStockMilli {
		p.ReorderQtyMilli = 0
	}
	if p.PackSizeMilli < 0 || p.PackSizeMilli > domain.MaxQtyMilli {
		return fmt.Errorf("%w: pack_size_milli out of bounds", domain.ErrInvalidInput)
	}
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanProduct(r rowScanner) (domain.Product, error) {
	var p domain.Product
	var weighted, active int
	err := r.Scan(
		&p.ID, &p.SKU, &p.Name, &p.Category, &p.Unit, &p.PriceCents, &p.CostCents,
		&weighted, &p.StockMilli, &p.HoldMilli, &p.LowStockMilli, &p.ReorderQtyMilli,
		&p.PackUnit, &p.PackSizeMilli, &active, &p.UpdatedAt,
	)
	p.Weighted = weighted != 0
	p.Active = active != 0
	return p, err
}

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") || strings.Contains(msg, "constraint failed")
}

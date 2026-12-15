package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/Denberg28/Agry/internal/domain"
)

// Store — Product catalog CRUD and CSV/JSON bulk upsert
// Owns all agricultural catalog records, SKU normalization, and stock tracking.
func (s *Store) ListProducts(ctx context.Context, includeInactive bool) ([]domain.Product, error) {
	query := `
		SELECT id, sku, name, category, unit, price_cents, weighted, stock_milli, low_stock_milli, active, updated_at
		FROM products
	`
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
	row := s.db.QueryRowContext(ctx, `
		SELECT id, sku, name, category, unit, price_cents, weighted, stock_milli, low_stock_milli, active, updated_at
		FROM products WHERE id = ?;
	`, id)
	p, err := scanProduct(row)
	if errors.Is(err, sql.ErrNoRows) {
		return p, domain.ErrNotFound
	}
	return p, err
}

// GetProductBySKU looks up a product by normalized SKU for barcode/scale scans.
func (s *Store) GetProductBySKU(ctx context.Context, sku string) (domain.Product, error) {
	norm := domain.NormalizeSKU(sku)
	row := s.db.QueryRowContext(ctx, `
		SELECT id, sku, name, category, unit, price_cents, weighted, stock_milli, low_stock_milli, active, updated_at
		FROM products WHERE sku = ?;
	`, norm)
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
		INSERT INTO products (sku, name, category, unit, price_cents, weighted, stock_milli, low_stock_milli, active, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
	`, p.SKU, p.Name, p.Category, p.Unit, p.PriceCents, boolToInt(p.Weighted), p.StockMilli, p.LowStockMilli, boolToInt(p.Active), p.UpdatedAt)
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
		SET sku = ?, name = ?, category = ?, unit = ?, price_cents = ?, weighted = ?,
		    stock_milli = ?, low_stock_milli = ?, active = ?, updated_at = ?
		WHERE id = ?;
	`, p.SKU, p.Name, p.Category, p.Unit, p.PriceCents, boolToInt(p.Weighted), p.StockMilli, p.LowStockMilli, boolToInt(p.Active), p.UpdatedAt, p.ID)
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

// DeleteProductResult reports whether a product was hard-deleted or safely archived.
type DeleteProductResult struct {
	ProductID int64  `json:"product_id"`
	Deleted   bool   `json:"deleted"`
	Archived  bool   `json:"archived"`
	Message   string `json:"message"`
}

// DeleteProduct removes a product safely while preserving historical order receipts.
// Products never referenced by order_items are hard-deleted; products referenced by
// past orders are archived (active = 0) so POS & Preorder hide them without breaking FK integrity.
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

	var orderRefCount, stockRefCount int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM order_items WHERE product_id = ?;", id).Scan(&orderRefCount); err != nil {
		return DeleteProductResult{}, err
	}
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM stock_movements WHERE product_id = ?;", id).Scan(&stockRefCount); err != nil {
		return DeleteProductResult{}, err
	}
	totalRefs := orderRefCount + stockRefCount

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
		INSERT INTO products (sku, name, category, unit, price_cents, weighted, stock_milli, low_stock_milli, active, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(sku) DO UPDATE SET
			name = excluded.name,
			category = excluded.category,
			unit = excluded.unit,
			price_cents = excluded.price_cents,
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
			ctx, p.SKU, p.Name, p.Category, p.Unit, p.PriceCents,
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
	if p.StockMilli < -domain.MaxStockMilli || p.StockMilli > domain.MaxStockMilli {
		return fmt.Errorf("%w: stock_milli out of bounds", domain.ErrInvalidInput)
	}
	if p.LowStockMilli < 0 || p.LowStockMilli > domain.MaxStockMilli {
		p.LowStockMilli = 0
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
		&p.ID, &p.SKU, &p.Name, &p.Category, &p.Unit, &p.PriceCents,
		&weighted, &p.StockMilli, &p.LowStockMilli, &active, &p.UpdatedAt,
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

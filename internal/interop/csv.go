package interop

import (
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/Denberg28/Agry/internal/domain"
)

// Interop — Catalog CSV columns
// Stable RFC 4180 schema for spreadsheet/ERP synchronization (Excel, LibreOffice).
var CatalogCSVHeader = []string{
	"sku",
	"name",
	"category",
	"unit",
	"price",
	"weighted",
	"stock",
	"low_stock",
	"active",
}

// WriteCatalogCSV serializes agricultural products using human-readable decimal
// prices (e.g. 95.00) and quantities (e.g. 80.000).
func WriteCatalogCSV(w io.Writer, products []domain.Product) error {
	cw := csv.NewWriter(w)
	if err := cw.Write(CatalogCSVHeader); err != nil {
		return err
	}
	for _, p := range products {
		row := []string{
			safeCSVText(p.SKU),
			safeCSVText(p.Name),
			safeCSVText(p.Category),
			safeCSVText(p.Unit),
			FormatCentsPlain(p.PriceCents),
			strconv.FormatBool(p.Weighted),
			FormatMilliPlain(p.StockMilli),
			FormatMilliPlain(p.LowStockMilli),
			strconv.FormatBool(p.Active),
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// ParseCatalogCSV reads a CSV catalog stream into validated domain.Product rows.
func ParseCatalogCSV(r io.Reader) ([]domain.Product, error) {
	cr := csv.NewReader(r)
	cr.TrimLeadingSpace = true

	header, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("%w: cannot read CSV header: %v", domain.ErrInvalidInput, err)
	}
	colIdx := make(map[string]int, len(header))
	for i, h := range header {
		key := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, "\ufeff")))
		colIdx[key] = i
	}
	for _, req := range []string{"sku", "name", "price"} {
		if _, ok := colIdx[req]; !ok {
			return nil, fmt.Errorf("%w: missing required CSV column %q", domain.ErrInvalidInput, req)
		}
	}

	get := func(rec []string, name string) string {
		idx, ok := colIdx[name]
		if !ok || idx >= len(rec) {
			return ""
		}
		return strings.TrimSpace(rec[idx])
	}

	products := make([]domain.Product, 0, 32)
	rowNum := 1
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: CSV row %d: %v", domain.ErrInvalidInput, rowNum+1, err)
		}
		rowNum++

		sku := get(rec, "sku")
		name := get(rec, "name")
		if sku == "" && name == "" {
			continue
		}

		priceCents, err := ParseDecimalCents(get(rec, "price"))
		if err != nil {
			return nil, fmt.Errorf("%w: row %d price: %v", domain.ErrInvalidInput, rowNum, err)
		}

		weighted := parseBoolDefault(get(rec, "weighted"), false)
		active := parseBoolDefault(get(rec, "active"), true)

		stockMilli := int64(0)
		if raw := get(rec, "stock"); raw != "" {
			stockMilli, err = ParseDecimalMilli(raw)
			if err != nil {
				return nil, fmt.Errorf("%w: row %d stock: %v", domain.ErrInvalidInput, rowNum, err)
			}
		}

		lowStockMilli := int64(5000)
		if raw := get(rec, "low_stock"); raw != "" {
			lowStockMilli, err = ParseDecimalMilli(raw)
			if err != nil {
				return nil, fmt.Errorf("%w: row %d low_stock: %v", domain.ErrInvalidInput, rowNum, err)
			}
		}

		products = append(products, domain.Product{
			SKU:           sku,
			Name:          name,
			Category:      get(rec, "category"),
			Unit:          get(rec, "unit"),
			PriceCents:    priceCents,
			Weighted:      weighted,
			StockMilli:    stockMilli,
			LowStockMilli: lowStockMilli,
			Active:        active,
		})
	}
	return products, nil
}

// Interop — Daily Orders CSV export
// Produces one row per order with itemized summary for accounting spreadsheets.
func WriteOrdersCSV(w io.Writer, orders []domain.Order) error {
	cw := csv.NewWriter(w)
	header := []string{
		"order_id",
		"queue_number",
		"source",
		"claim_code",
		"customer_name",
		"pickup_slot",
		"business_date",
		"created_at",
		"completed_at",
		"lane",
		"vehicle_tag",
		"status",
		"payment_status",
		"payment_method",
		"payment_ref",
		"subtotal",
		"discount",
		"tax",
		"total",
		"tendered",
		"change",
		"void_reason",
		"items_summary",
	}
	if err := cw.Write(header); err != nil {
		return err
	}

	for _, o := range orders {
		parts := make([]string, 0, len(o.Items))
		for _, it := range o.Items {
			parts = append(parts, fmt.Sprintf("%s %s %s", FormatMilliTrim(it.QtyMilli), it.Unit, it.ProductName))
		}
		row := []string{
			strconv.FormatInt(o.ID, 10),
			o.QueueNumber,
			safeCSVText(o.Source),
			safeCSVText(o.ClaimCode),
			safeCSVText(o.CustomerName),
			safeCSVText(o.PickupSlot),
			o.BusinessDate,
			o.CreatedAt,
			o.CompletedAt,
			safeCSVText(o.Lane),
			safeCSVText(o.VehicleTag),
			string(o.Status),
			string(o.PaymentStatus),
			o.PaymentMethod,
			safeCSVText(o.PaymentRef),
			FormatCentsPlain(o.SubtotalCents),
			FormatCentsPlain(o.DiscountCents),
			FormatCentsPlain(o.TaxCents),
			FormatCentsPlain(o.TotalCents),
			FormatCentsPlain(o.AmountTenderedCents),
			FormatCentsPlain(o.ChangeCents),
			safeCSVText(o.VoidReason),
			safeCSVText(strings.Join(parts, "; ")),
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// WritePaymentsCSV exports daily payment ledger transactions for accounting/reconciliation.
func WritePaymentsCSV(w io.Writer, txs []domain.PaymentTransaction) error {
	cw := csv.NewWriter(w)
	header := []string{
		"payment_id",
		"order_id",
		"queue_number",
		"business_date",
		"provider",
		"payment_method",
		"status",
		"currency",
		"amount",
		"refunded",
		"net_settled",
		"tendered",
		"change",
		"provider_session_id",
		"provider_payment_id",
		"provider_reference",
		"failure_reason",
		"paid_at",
		"created_by",
		"created_at",
	}
	if err := cw.Write(header); err != nil {
		return err
	}
	for _, tx := range txs {
		net := int64(0)
		if tx.Status == domain.TxStatusPaid || tx.Status == domain.TxStatusPartiallyRefunded || tx.Status == domain.TxStatusRefunded {
			net = tx.AmountCents - tx.RefundedCents
		}
		row := []string{
			strconv.FormatInt(tx.ID, 10),
			strconv.FormatInt(tx.OrderID, 10),
			safeCSVText(tx.QueueNumber),
			tx.BusinessDate,
			safeCSVText(tx.Provider),
			safeCSVText(tx.PaymentMethod),
			string(tx.Status),
			tx.Currency,
			FormatCentsPlain(tx.AmountCents),
			FormatCentsPlain(tx.RefundedCents),
			FormatCentsPlain(net),
			FormatCentsPlain(tx.AmountTenderedCents),
			FormatCentsPlain(tx.ChangeCents),
			safeCSVText(tx.ProviderSessionID),
			safeCSVText(tx.ProviderPaymentID),
			safeCSVText(tx.ProviderReference),
			safeCSVText(tx.FailureReason),
			tx.PaidAt,
			safeCSVText(tx.CreatedBy),
			tx.CreatedAt,
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// WriteShiftsCSV exports cashier shift cash-drawer reconciliations for Excel/LibreOffice.
func WriteShiftsCSV(w io.Writer, shifts []domain.CashierShift) error {
	cw := csv.NewWriter(w)
	header := []string{
		"shift_id",
		"business_date",
		"station_name",
		"lane",
		"cashier_username",
		"status",
		"opening_float",
		"cash_sales",
		"cash_refunds",
		"non_cash_sales",
		"paid_in",
		"paid_out",
		"cash_drop",
		"expected_cash",
		"counted_cash",
		"variance",
		"order_count",
		"opened_at",
		"closed_at",
		"closed_by",
		"opening_notes",
		"closing_notes",
	}
	if err := cw.Write(header); err != nil {
		return err
	}
	for _, sh := range shifts {
		row := []string{
			strconv.FormatInt(sh.ID, 10),
			sh.BusinessDate,
			safeCSVText(sh.StationName),
			safeCSVText(sh.Lane),
			safeCSVText(sh.CashierUsername),
			sh.Status,
			FormatCentsPlain(sh.OpeningFloatCents),
			FormatCentsPlain(sh.CashSalesCents),
			FormatCentsPlain(sh.CashRefundsCents),
			FormatCentsPlain(sh.NonCashSalesCents),
			FormatCentsPlain(sh.PaidInCents),
			FormatCentsPlain(sh.PaidOutCents),
			FormatCentsPlain(sh.CashDropCents),
			FormatCentsPlain(sh.ExpectedCashCents),
			FormatCentsPlain(sh.CountedCashCents),
			FormatCentsPlain(sh.VarianceCents),
			strconv.Itoa(sh.OrderCount),
			sh.OpenedAt,
			sh.ClosedAt,
			safeCSVText(sh.ClosedBy),
			safeCSVText(sh.OpeningNotes),
			safeCSVText(sh.ClosingNotes),
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// Interop — CSV formula injection protection
// Neutralizes leading spreadsheet trigger characters (=, +, -, @, tab, CR) on text
// fields so Windows Excel never executes untrusted vehicle notes or void reasons.
func safeCSVText(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	default:
		return s
	}
}

// FormatCentsPlain formats integer minor units as exact 2-decimal text (e.g. "125.50").
func FormatCentsPlain(cents int64) string {
	sign := ""
	if cents < 0 {
		sign = "-"
		cents = -cents
	}
	return fmt.Sprintf("%s%d.%02d", sign, cents/100, cents%100)
}

// FormatMilliPlain formats milli-units with 3 decimal places (e.g. "2.250").
func FormatMilliPlain(milli int64) string {
	sign := ""
	if milli < 0 {
		sign = "-"
		milli = -milli
	}
	return fmt.Sprintf("%s%d.%03d", sign, milli/1000, milli%1000)
}

// FormatMilliTrim trims trailing zeroes for clean receipts and CSV summaries ("2.25", "1").
func FormatMilliTrim(milli int64) string {
	s := FormatMilliPlain(milli)
	s = strings.TrimRight(s, "0")
	return strings.TrimRight(s, ".")
}

// ParseDecimalCents converts a decimal string like "145.50" into exact integer cents.
func ParseDecimalCents(raw string) (int64, error) {
	f, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("invalid currency number %q", raw)
	}
	return int64(math.Round(f * 100)), nil
}

// ParseDecimalMilli converts a decimal string like "2.25" into exact milli-units.
func ParseDecimalMilli(raw string) (int64, error) {
	f, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("invalid quantity number %q", raw)
	}
	return int64(math.Round(f * 1000)), nil
}

func parseBoolDefault(raw string, def bool) bool {
	if raw == "" {
		return def
	}
	b, err := strconv.ParseBool(strings.ToLower(raw))
	if err != nil {
		return def
	}
	return b
}

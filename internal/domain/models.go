package domain

// Domain — Order lifecycle statuses
// Keep these string values stable; they are persisted in SQLite, exported in CSV,
// and rendered across Order POS, Packing Queue, Pickup Window, and Customer Display.
type OrderStatus string

const (
	StatusQueued    OrderStatus = "QUEUED"
	StatusPacking   OrderStatus = "PACKING"
	StatusReady     OrderStatus = "READY"
	StatusCompleted OrderStatus = "COMPLETED"
	StatusCancelled OrderStatus = "CANCELLED"
	StatusVoided    OrderStatus = "VOIDED"
)

// Domain — Payment states and methods
// PaymentStatus is independent from preparation status so drive-thru vehicles can
// order at Window 1 (UNPAID) and settle at Window 2 (PAID), or prepay immediately.
type PaymentStatus string

const (
	PaymentUnpaid PaymentStatus = "UNPAID"
	PaymentPaid   PaymentStatus = "PAID"
	PaymentVoided PaymentStatus = "VOIDED"
)

const (
	MethodCash    = "CASH"
	MethodEWallet = "EWALLET"
	MethodCard    = "CARD"
	MethodVoucher = "VOUCHER"
)

const (
	DiscountNone    = "NONE"
	DiscountFlat    = "FLAT"
	DiscountPercent = "PERCENT"
)

// Product represents an agricultural catalog item priced per 1.000 unit.
type Product struct {
	ID            int64  `json:"id"`
	SKU           string `json:"sku"`
	Name          string `json:"name"`
	Category      string `json:"category"`
	Unit          string `json:"unit"`
	PriceCents    int64  `json:"price_cents"`
	Weighted      bool   `json:"weighted"`
	StockMilli    int64  `json:"stock_milli"`
	LowStockMilli int64  `json:"low_stock_milli"`
	Active        bool   `json:"active"`
	UpdatedAt     string `json:"updated_at"`
}

// OrderItem represents a single product line on a drive-thru ticket.
// QtyMilli uses 1000 = 1.000 kg (or 1 piece/sack/tray) for exact integer weight math.
type OrderItem struct {
	ID             int64  `json:"id"`
	OrderID        int64  `json:"order_id"`
	ProductID      int64  `json:"product_id"`
	SKU            string `json:"sku"`
	ProductName    string `json:"product_name"`
	Unit           string `json:"unit"`
	Weighted       bool   `json:"weighted"`
	UnitPriceCents int64  `json:"unit_price_cents"`
	QtyMilli       int64  `json:"qty_milli"`
	LineTotalCents int64  `json:"line_total_cents"`
	Notes          string `json:"notes"`
}

// Order represents a complete drive-thru order ticket with optimistic concurrency.
type Order struct {
	ID                  int64         `json:"id"`
	QueueNumber         string        `json:"queue_number"`
	BusinessDate        string        `json:"business_date"`
	ClientRequestID     string        `json:"client_request_id,omitempty"`
	Lane                string        `json:"lane"`
	VehicleTag          string        `json:"vehicle_tag"`
	Notes               string        `json:"notes"`
	Status              OrderStatus   `json:"status"`
	PaymentStatus       PaymentStatus `json:"payment_status"`
	PaymentMethod       string        `json:"payment_method"`
	PaymentRef          string        `json:"payment_ref"`
	SubtotalCents       int64         `json:"subtotal_cents"`
	DiscountType        string        `json:"discount_type"`
	DiscountValue       int64         `json:"discount_value"`
	DiscountCents       int64         `json:"discount_cents"`
	TaxRateBps          int64         `json:"tax_rate_bps"`
	TaxCents            int64         `json:"tax_cents"`
	TotalCents          int64         `json:"total_cents"`
	AmountTenderedCents int64         `json:"amount_tendered_cents"`
	ChangeCents         int64         `json:"change_cents"`
	VoidReason          string        `json:"void_reason,omitempty"`
	Version             int64         `json:"version"`
	CreatedAt           string        `json:"created_at"`
	UpdatedAt           string        `json:"updated_at"`
	PackingAt           string        `json:"packing_at,omitempty"`
	ReadyAt             string        `json:"ready_at,omitempty"`
	CompletedAt         string        `json:"completed_at,omitempty"`
	Items               []OrderItem   `json:"items"`
}

// Settings stores operator-editable store details, tax rate, and drive-thru SLA targets.
type Settings struct {
	StoreName      string   `json:"store_name"`
	StoreAddress   string   `json:"store_address"`
	CurrencyCode   string   `json:"currency_code"`
	CurrencySymbol string   `json:"currency_symbol"`
	TaxRateBps     int64    `json:"tax_rate_bps"`
	SLAWarnSec     int64    `json:"sla_warn_sec"`
	SLACritSec     int64    `json:"sla_crit_sec"`
	ReceiptFooter  string   `json:"receipt_footer"`
	Lanes          []string `json:"lanes"`
}

// AuditEvent records an immutable trail entry for every order mutation.
type AuditEvent struct {
	ID        int64  `json:"id"`
	OrderID   int64  `json:"order_id"`
	Action    string `json:"action"`
	Actor     string `json:"actor"`
	Detail    string `json:"detail"`
	CreatedAt string `json:"created_at"`
}

// CreateOrderInput carries validated fields to open a new drive-thru ticket.
type CreateOrderInput struct {
	ClientRequestID     string                `json:"client_request_id"`
	Lane                string                `json:"lane"`
	VehicleTag          string                `json:"vehicle_tag"`
	Notes               string                `json:"notes"`
	DiscountType        string                `json:"discount_type"`
	DiscountValue       int64                 `json:"discount_value"`
	PayNow              bool                  `json:"pay_now"`
	CompleteImmediately bool                  `json:"complete_immediately"`
	PaymentMethod       string                `json:"payment_method"`
	PaymentRef          string                `json:"payment_ref"`
	AmountTenderedCents int64                 `json:"amount_tendered_cents"`
	Actor               string                `json:"actor"`
	Items               []CreateOrderItemSpec `json:"items"`
}

// CreateOrderItemSpec identifies one catalog item and its initial ordered qty/weight.
type CreateOrderItemSpec struct {
	ProductID int64  `json:"product_id"`
	QtyMilli  int64  `json:"qty_milli"`
	Notes     string `json:"notes"`
}

// PayOrderInput captures settlement details at the Order or Pickup window.
type PayOrderInput struct {
	ExpectedVersion     int64  `json:"expected_version"`
	PaymentMethod       string `json:"payment_method"`
	PaymentRef          string `json:"payment_ref"`
	AmountTenderedCents int64  `json:"amount_tendered_cents"`
	CompleteAfterPay    bool   `json:"complete_after_pay"`
	Actor               string `json:"actor"`
}

// DailyReport summarizes shift/day sales, order states, and top agri items.
type DailyReport struct {
	BusinessDate     string             `json:"business_date"`
	TotalOrders      int                `json:"total_orders"`
	CompletedOrders  int                `json:"completed_orders"`
	ActiveOrders     int                `json:"active_orders"`
	CancelledOrders  int                `json:"cancelled_orders"`
	VoidedOrders     int                `json:"voided_orders"`
	GrossSalesCents  int64              `json:"gross_sales_cents"`
	DiscountsCents   int64              `json:"discounts_cents"`
	TaxCents         int64              `json:"tax_cents"`
	NetSalesCents    int64              `json:"net_sales_cents"`
	VoidedSalesCents int64              `json:"voided_sales_cents"`
	ByPaymentMethod  map[string]int64   `json:"by_payment_method"`
	TopProducts      []ProductSalesStat `json:"top_products"`
}

// ProductSalesStat aggregates volume and revenue per agri product for reporting.
type ProductSalesStat struct {
	SKU          string `json:"sku"`
	ProductName  string `json:"product_name"`
	Unit         string `json:"unit"`
	QtyMilli     int64  `json:"qty_milli"`
	RevenueCents int64  `json:"revenue_cents"`
}

// DefaultSettings returns the authoritative initial settings for a new installation.
func DefaultSettings() Settings {
	return Settings{
		StoreName:      "Agry Drive-Thru Market",
		StoreAddress:   "Local Farm-to-Car Agri Hub",
		CurrencyCode:   "PHP",
		CurrencySymbol: "₱",
		TaxRateBps:     0,
		SLAWarnSec:     180,
		SLACritSec:     360,
		ReceiptFooter:  "Fresh harvest, fair price. Thank you for driving through!",
		Lanes:          []string{"Lane 1", "Lane 2", "Walk-up"},
	}
}

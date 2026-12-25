package domain

import (
	"fmt"
	"strings"
)

// Domain — Order lifecycle statuses
// Keep these string values stable; they are persisted in SQLite, exported in CSV,
// and rendered across Order POS, Packing Queue, Pickup Window, and Customer Display.
type OrderStatus string

const (
	StatusPreorder  OrderStatus = "PREORDER"
	StatusQueued    OrderStatus = "QUEUED"
	StatusPacking   OrderStatus = "PACKING"
	StatusReady     OrderStatus = "READY"
	StatusCompleted OrderStatus = "COMPLETED"
	StatusCancelled OrderStatus = "CANCELLED"
	StatusVoided    OrderStatus = "VOIDED"
	StatusAbandoned OrderStatus = "ABANDONED"
)

const (
	SourceOnsite   = "ONSITE"
	SourcePreorder = "PREORDER"
)

// Domain — Payment states and methods
// PaymentStatus is independent from preparation status so drive-thru vehicles can
// order at Window 1 (UNPAID) and settle at Window 2 (PAID), or prepay immediately.
type PaymentStatus string

const (
	PaymentUnpaid            PaymentStatus = "UNPAID"
	PaymentPending           PaymentStatus = "PENDING"
	PaymentPaid              PaymentStatus = "PAID"
	PaymentPartiallyRefunded PaymentStatus = "PARTIALLY_REFUNDED"
	PaymentRefunded          PaymentStatus = "REFUNDED"
	PaymentFailed            PaymentStatus = "FAILED"
	PaymentExpired           PaymentStatus = "EXPIRED"
	PaymentVoided            PaymentStatus = "VOIDED"
)

const (
	MethodCash    = "CASH"
	MethodGCash   = "GCASH"
	MethodQRPh    = "QRPH"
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
	ID              int64  `json:"id"`
	SKU             string `json:"sku"`
	Name            string `json:"name"`
	Category        string `json:"category"`
	Unit            string `json:"unit"`
	PriceCents      int64  `json:"price_cents"`
	CostCents       int64  `json:"cost_cents"`
	Weighted        bool   `json:"weighted"`
	StockMilli      int64  `json:"stock_milli"`
	HoldMilli       int64  `json:"hold_milli"`
	LowStockMilli   int64  `json:"low_stock_milli"`
	ReorderQtyMilli int64  `json:"reorder_qty_milli"`
	PackUnit        string `json:"pack_unit,omitempty"`
	PackSizeMilli   int64  `json:"pack_size_milli,omitempty"`
	Active          bool   `json:"active"`
	UpdatedAt       string `json:"updated_at"`
}

// AvailableStockMilli returns sellable stock after subtracting any quarantined/held mismatch stock.
func (p Product) AvailableStockMilli() int64 {
	avail := p.StockMilli - p.HoldMilli
	if avail < 0 {
		return 0
	}
	return avail
}

// OrderItem represents a single product line on a drive-thru ticket.
// QtyMilli uses 1000 = 1.000 kg (or 1 piece/sack/tray) for exact integer weight math.
type OrderItem struct {
	ID              int64  `json:"id"`
	OrderID         int64  `json:"order_id"`
	ProductID       int64  `json:"product_id"`
	SKU             string `json:"sku"`
	ProductName     string `json:"product_name"`
	Unit            string `json:"unit"`
	Weighted        bool   `json:"weighted"`
	UnitPriceCents  int64  `json:"unit_price_cents"`
	UnitCostCents   int64  `json:"unit_cost_cents"`
	OrderedQtyMilli int64  `json:"ordered_qty_milli"`
	QtyMilli        int64  `json:"qty_milli"`
	WeightVerified  bool   `json:"weight_verified"`
	LineTotalCents  int64  `json:"line_total_cents"`
	Notes           string `json:"notes"`
}

// Order represents a complete drive-thru order ticket with optimistic concurrency.
type Order struct {
	ID                       int64         `json:"id"`
	QueueNumber              string        `json:"queue_number"`
	BusinessDate             string        `json:"business_date"`
	ClientRequestID          string        `json:"client_request_id,omitempty"`
	Source                   string        `json:"source"`
	CustomerName             string        `json:"customer_name,omitempty"`
	CustomerPhone            string        `json:"customer_phone,omitempty"`
	PickupSlot               string        `json:"pickup_slot,omitempty"`
	ClaimCode                string        `json:"claim_code,omitempty"`
	TrackerToken             string        `json:"-"`
	Lane                     string        `json:"lane"`
	VehicleTag               string        `json:"vehicle_tag"`
	Notes                    string        `json:"notes"`
	Status                   OrderStatus   `json:"status"`
	PaymentStatus            PaymentStatus `json:"payment_status"`
	PaymentMethod            string        `json:"payment_method"`
	PaymentRef               string        `json:"payment_ref"`
	SubtotalCents            int64         `json:"subtotal_cents"`
	DiscountType             string        `json:"discount_type"`
	DiscountValue            int64         `json:"discount_value"`
	DiscountCents            int64         `json:"discount_cents"`
	TaxRateBps               int64         `json:"tax_rate_bps"`
	TaxCents                 int64         `json:"tax_cents"`
	TotalCents               int64         `json:"total_cents"`
	AmountTenderedCents      int64         `json:"amount_tendered_cents"`
	ChangeCents              int64         `json:"change_cents"`
	VoidReason               string        `json:"void_reason,omitempty"`
	AssignedPacker           string        `json:"assigned_packer,omitempty"`
	AssignedAt               string        `json:"assigned_at,omitempty"`
	PickupVerifiedBy         string        `json:"pickup_verified_by,omitempty"`
	PickupVerifiedAt         string        `json:"pickup_verified_at,omitempty"`
	PickupVerificationMethod string        `json:"pickup_verification_method,omitempty"`
	AbandonedAt              string        `json:"abandoned_at,omitempty"`
	ExceptionType            string        `json:"exception_type,omitempty"`
	Version                  int64         `json:"version"`
	CreatedAt                string        `json:"created_at"`
	UpdatedAt                string        `json:"updated_at"`
	PackingAt                string        `json:"packing_at,omitempty"`
	ReadyAt                  string        `json:"ready_at,omitempty"`
	CompletedAt              string        `json:"completed_at,omitempty"`
	Items                    []OrderItem   `json:"items"`
}

// Settings stores operator-editable store details, branch code, tax rate, preorder slots, and SLA targets.
// ReceiptTemplate controls customizable receipt entries, reference retail layout
// (SN, MIN, PTU, SI, VAT breakdown, Cashier/Bagger, Trx, 1D control barcode), and 58mm/80mm paper fit.
type ReceiptTemplate struct {
	HeaderTitle       string `json:"header_title"`
	OperatedBy        string `json:"operated_by"`
	HeaderSub         string `json:"header_sub"`
	TINLine           string `json:"tin_line"`
	HeaderExtra       string `json:"header_extra"`
	SerialNumber      string `json:"serial_number"`       // SN: terminal serial number
	MINNumber         string `json:"min_number"`          // MIN: optional machine identification #
	PTUNumber         string `json:"ptu_number"`          // PTU #: optional permit to use #
	SIPrefix          string `json:"si_prefix"`           // SI prefix (e.g. "00-")
	SIStartNumber     int64  `json:"si_start_number"`     // Starting SI sequence offset (default 1)
	PaperWidth        int    `json:"paper_width"`         // 32 (58mm RP21) or 42 (80mm), range 24..48
	FontSizePt        int    `json:"font_size_pt"`        // Browser print font size in pt (6..12, default 8)
	FeedLines         int    `json:"feed_lines"`          // Trailing blank lines after footer (0..6, default 2)
	ShowQueueLane     bool   `json:"show_queue_lane"`     // Queue & Lane line
	ShowOrderID       bool   `json:"show_order_id"`       // Order # line
	ShowVehicle       bool   `json:"show_vehicle"`        // Vehicle tag/plate line
	ShowCustomer      bool   `json:"show_customer"`       // Customer name / pickup slot
	ShowStatus        bool   `json:"show_status"`         // Order & Payment status line
	ShowTime          bool   `json:"show_time"`           // Compact timestamp line
	ShowUnitPrice     bool   `json:"show_unit_price"`     // Qty x Price / tabular unit price breakdown
	ShowPayment       bool   `json:"show_payment"`        // Paid / Change / Ref lines
	ShowCustomerBlank bool   `json:"show_customer_blank"` // Blank NAME / TIN / ADDRESS customer lines
	ShowVATBreakdown  bool   `json:"show_vat_breakdown"`  // VATABLE / VAT / EXEMPT / ZERO RATED lines
	ShowCashier       bool   `json:"show_cashier"`        // Cashier (from shift opening) & Bagger/Checker
	ShowTrxDetails    bool   `json:"show_trx_details"`    // Trx code, PHT timestamp & repeated SI line
	ProviderBlock     string `json:"provider_block"`      // Optional editable provider/accreditation footer block
	FooterText        string `json:"footer_text"`         // Optional override for Store Settings receipt_footer
	FooterExtra       string `json:"footer_extra"`        // Optional 2nd footer / disclaimer line
	ShowBarcode       bool   `json:"show_barcode"`        // Bottom SALE + 1D scannable control barcode
}

// DefaultReceiptTemplate returns compact defaults following the Philippine retail reference layout
// tuned for 58mm RP21 printers. Optional BIR/provider fields remain blank until configured by the merchant.
func DefaultReceiptTemplate() ReceiptTemplate {
	return ReceiptTemplate{
		SIPrefix:          "00-",
		SIStartNumber:     1,
		PaperWidth:        32,
		FontSizePt:        8,
		FeedLines:         2,
		ShowQueueLane:     true,
		ShowOrderID:       true,
		ShowVehicle:       true,
		ShowCustomer:      true,
		ShowStatus:        false,
		ShowTime:          true,
		ShowUnitPrice:     true,
		ShowPayment:       true,
		ShowCustomerBlank: true,
		ShowVATBreakdown:  true,
		ShowCashier:       true,
		ShowTrxDetails:    true,
		FooterText:        "This serves as your SALES INVOICE. Thank you, Come again",
		ShowBarcode:       true,
	}
}

// Normalize clamps paper width, font size, SI sequence, and feed lines to safe physical thermal bounds.
func (t ReceiptTemplate) Normalize() ReceiptTemplate {
	t.HeaderTitle = strings.TrimSpace(t.HeaderTitle)
	t.OperatedBy = strings.TrimSpace(t.OperatedBy)
	t.HeaderSub = strings.TrimSpace(t.HeaderSub)
	t.TINLine = strings.TrimSpace(t.TINLine)
	t.HeaderExtra = strings.TrimSpace(t.HeaderExtra)
	t.SerialNumber = strings.TrimSpace(t.SerialNumber)
	t.MINNumber = strings.TrimSpace(t.MINNumber)
	t.PTUNumber = strings.TrimSpace(t.PTUNumber)
	t.SIPrefix = strings.TrimSpace(t.SIPrefix)
	if t.SIPrefix == "" {
		t.SIPrefix = "00-"
	}
	if t.SIStartNumber < 1 {
		t.SIStartNumber = 1
	}
	t.ProviderBlock = strings.TrimSpace(t.ProviderBlock)
	t.FooterText = strings.TrimSpace(t.FooterText)
	t.FooterExtra = strings.TrimSpace(t.FooterExtra)
	if t.PaperWidth < 24 || t.PaperWidth > 48 {
		t.PaperWidth = 32
	}
	if t.FontSizePt < 6 || t.FontSizePt > 12 {
		t.FontSizePt = 8
	}
	if t.FeedLines < 0 || t.FeedLines > 6 {
		t.FeedLines = 2
	}
	return t
}

// FormatSINumber formats the sequential Sales Invoice number (e.g. "00-000042") for an order.
func FormatSINumber(orderID int64, tpl ReceiptTemplate) string {
	norm := tpl.Normalize()
	seq := norm.SIStartNumber + orderID - 1
	if seq < 1 {
		seq = 1
	}
	return fmt.Sprintf("%s%06d", norm.SIPrefix, seq)
}

// ComputeOrderControlCode generates a deterministic, tamper-evident 15-character control barcode
// ("X" + YYMMDD + 6-digit SI sequence + 2-digit weighted checksum over orderID, totalCents, date).
func ComputeOrderControlCode(order Order, tpl ReceiptTemplate) string {
	norm := tpl.Normalize()
	seq := norm.SIStartNumber + order.ID - 1
	if seq < 1 {
		seq = 1
	}
	dateDigits := "000000"
	cleanDate := strings.ReplaceAll(strings.TrimSpace(order.BusinessDate), "-", "")
	if len(cleanDate) == 8 {
		dateDigits = cleanDate[2:8]
	} else if len(order.CreatedAt) >= 10 {
		cd := strings.ReplaceAll(order.CreatedAt[:10], "-", "")
		if len(cd) == 8 {
			dateDigits = cd[2:8]
		}
	}
	// Deterministic integer checksum binds order ID, total_cents, and business date (no float).
	sum := (order.ID*31 + order.TotalCents*17 + seq*13) % 97
	if sum < 0 {
		sum = -sum
	}
	for i := 0; i < len(dateDigits); i++ {
		sum = (sum*7 + int64(dateDigits[i])) % 97
	}
	return fmt.Sprintf("X%s%06d%02d", dateDigits, seq%1000000, sum)
}

// ParseOrderIDFromControlCode extracts the order ID encoded in a scanned control barcode
// (accepts optional surrounding asterisks such as "*X26122500004219*").
func ParseOrderIDFromControlCode(raw string, tpl ReceiptTemplate) (int64, bool) {
	code := strings.ToUpper(strings.Trim(strings.TrimSpace(raw), "* "))
	if len(code) != 15 || code[0] != 'X' {
		return 0, false
	}
	for i := 1; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return 0, false
		}
	}
	var seq int64
	for i := 7; i < 13; i++ {
		seq = seq*10 + int64(code[i]-'0')
	}
	norm := tpl.Normalize()
	id := seq - norm.SIStartNumber + 1
	if id <= 0 {
		return 0, false
	}
	return id, true
}

// ParseOrderIDFromSI parses a Sales Invoice string (e.g. "00-000042") back into an order ID.
func ParseOrderIDFromSI(raw string, tpl ReceiptTemplate) (int64, bool) {
	s := strings.TrimSpace(raw)
	norm := tpl.Normalize()
	if strings.HasPrefix(strings.ToUpper(s), "SI:") {
		s = strings.TrimSpace(s[3:])
	}
	if norm.SIPrefix != "" && strings.HasPrefix(s, norm.SIPrefix) {
		s = strings.TrimPrefix(s, norm.SIPrefix)
	}
	if s == "" || len(s) > 10 {
		return 0, false
	}
	var seq int64
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		seq = seq*10 + int64(s[i]-'0')
	}
	id := seq - norm.SIStartNumber + 1
	if id <= 0 {
		return 0, false
	}
	return id, true
}

// Settings holds operator-configurable store parameters persisted in SQLite.
type Settings struct {
	StoreName        string           `json:"store_name"`
	BranchCode       string           `json:"branch_code"`
	StoreAddress     string           `json:"store_address"`
	CurrencyCode     string           `json:"currency_code"`
	CurrencySymbol   string           `json:"currency_symbol"`
	TaxRateBps       int64            `json:"tax_rate_bps"`
	SLAWarnSec       int64            `json:"sla_warn_sec"`
	SLACritSec       int64            `json:"sla_crit_sec"`
	ReceiptFooter    string           `json:"receipt_footer"`
	ReceiptTemplate  *ReceiptTemplate `json:"receipt_template,omitempty"`
	Lanes            []string         `json:"lanes"`
	PreordersEnabled bool             `json:"preorders_enabled"`
	PickupSlots      []string         `json:"pickup_slots"`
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

// CreateOrderInput carries validated fields to open a new onsite drive-thru ticket.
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

// CreatePreorderInput carries validated fields submitted from an Android customer phone.
type CreatePreorderInput struct {
	ClientRequestID  string                `json:"client_request_id"`
	CustomerName     string                `json:"customer_name"`
	CustomerPhone    string                `json:"customer_phone"`
	VehicleTag       string                `json:"vehicle_tag"`
	PickupSlot       string                `json:"pickup_slot"`
	PaymentPreferred string                `json:"payment_preferred"`
	Notes            string                `json:"notes"`
	Items            []CreateOrderItemSpec `json:"items"`
}

// PreorderTrackView is the privacy-scoped live status view returned to an Android customer.
type PreorderTrackView struct {
	ID            int64         `json:"id"`
	QueueNumber   string        `json:"queue_number"`
	ClaimCode     string        `json:"claim_code"`
	TrackerToken  string        `json:"tracker_token,omitempty"`
	CustomerName  string        `json:"customer_name"`
	VehicleTag    string        `json:"vehicle_tag"`
	PickupSlot    string        `json:"pickup_slot"`
	Status        OrderStatus   `json:"status"`
	PaymentStatus PaymentStatus `json:"payment_status"`
	PaymentMethod string        `json:"payment_method"`
	SubtotalCents int64         `json:"subtotal_cents"`
	DiscountCents int64         `json:"discount_cents"`
	TaxCents      int64         `json:"tax_cents"`
	TotalCents    int64         `json:"total_cents"`
	VoidReason    string        `json:"void_reason,omitempty"`
	CreatedAt     string        `json:"created_at"`
	UpdatedAt     string        `json:"updated_at"`
	Items         []OrderItem   `json:"items"`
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
	AbandonedOrders  int                `json:"abandoned_orders"`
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

// StockReceiveItem represents one line in a multi-item stock acceptance or stocktake batch.
type StockReceiveItem struct {
	ProductID int64  `json:"product_id"`
	Mode      string `json:"mode"` // "ADD" (receive delivery) or "SET" (exact physical count)
	QtyMilli  int64  `json:"qty_milli"`
}

// StockReceiveInput accepts multiple product stock updates atomically and idempotently.
type StockReceiveInput struct {
	ClientRequestID string             `json:"client_request_id"`
	BatchRef        string             `json:"batch_ref"`
	Supplier        string             `json:"supplier"`
	Notes           string             `json:"notes"`
	Actor           string             `json:"actor"`
	Items           []StockReceiveItem `json:"items"`
}

// StockMovement records one immutable audit entry from a batch stock acceptance/adjustment.
type StockMovement struct {
	ID          int64  `json:"id"`
	BatchID     int64  `json:"batch_id"`
	BatchRef    string `json:"batch_ref"`
	Supplier    string `json:"supplier"`
	Notes       string `json:"notes"`
	Actor       string `json:"actor"`
	ProductID   int64  `json:"product_id"`
	SKU         string `json:"sku"`
	ProductName string `json:"product_name"`
	Unit        string `json:"unit"`
	Mode        string `json:"mode"`
	DeltaMilli  int64  `json:"delta_milli"`
	BeforeMilli int64  `json:"before_milli"`
	AfterMilli  int64  `json:"after_milli"`
	CreatedAt   string `json:"created_at"`
}

// StockReceiveResult summarizes a committed stock receiving batch.
type StockReceiveResult struct {
	BatchID   int64           `json:"batch_id"`
	BatchRef  string          `json:"batch_ref"`
	Supplier  string          `json:"supplier"`
	Notes     string          `json:"notes"`
	Actor     string          `json:"actor"`
	ItemCount int             `json:"item_count"`
	CreatedAt string          `json:"created_at"`
	Movements []StockMovement `json:"movements"`
}

// DBIntegrityReport summarizes SQLite health, integrity_check, FK check, and automatic backup state.
type DBIntegrityReport struct {
	OK               bool     `json:"ok"`
	IntegrityCheck   string   `json:"integrity_check"`
	ForeignKeyIssues int      `json:"foreign_key_issues"`
	JournalMode      string   `json:"journal_mode"`
	SynchronousMode  int      `json:"synchronous_mode"`
	SchemaVersion    int      `json:"schema_version"`
	DBSizeBytes      int64    `json:"db_size_bytes"`
	WALSizeBytes     int64    `json:"wal_size_bytes"`
	LatestAutoBackup string   `json:"latest_auto_backup"`
	AutoBackupCount  int      `json:"auto_backup_count"`
	CheckedAtUTC     string   `json:"checked_at_utc"`
	Warnings         []string `json:"warnings,omitempty"`
}

// UserRole defines least-privilege station and management permissions.
type UserRole string

const (
	RoleAdmin   UserRole = "ADMIN"
	RoleManager UserRole = "MANAGER"
	RoleCashier UserRole = "CASHIER"
	RolePacking UserRole = "PACKING"
)

// User represents an individual Agry staff or administrator account (password hash never serialized).
type User struct {
	ID                 int64    `json:"id"`
	Username           string   `json:"username"`
	DisplayName        string   `json:"display_name"`
	Role               UserRole `json:"role"`
	Active             bool     `json:"active"`
	MustChangePassword bool     `json:"must_change_password"`
	PasswordVersion    int64    `json:"password_version"`
	FailedLoginCount   int      `json:"failed_login_count"`
	LockedUntil        string   `json:"locked_until,omitempty"`
	LastLoginAt        string   `json:"last_login_at,omitempty"`
	CreatedAt          string   `json:"created_at"`
	UpdatedAt          string   `json:"updated_at"`
}

// CreateUserInput creates a new individual staff account (Admin-only).
type CreateUserInput struct {
	Username    string   `json:"username"`
	DisplayName string   `json:"display_name"`
	Role        UserRole `json:"role"`
	Password    string   `json:"password"`
}

// UpdateUserInput updates an existing staff account's display name, role, or active flag.
type UpdateUserInput struct {
	DisplayName string   `json:"display_name"`
	Role        UserRole `json:"role"`
	Active      bool     `json:"active"`
}

// SystemAuditEvent records immutable security, administrative, and inventory/financial events.
type SystemAuditEvent struct {
	ID            int64  `json:"id"`
	ActorUserID   int64  `json:"actor_user_id"`
	ActorUsername string `json:"actor_username"`
	ActorRole     string `json:"actor_role"`
	Action        string `json:"action"`
	TargetType    string `json:"target_type"`
	TargetID      string `json:"target_id"`
	Detail        string `json:"detail"`
	IPAddr        string `json:"ip_addr"`
	CreatedAt     string `json:"created_at"`
}

// PaymentTxStatus tracks the independent lifecycle of one payment attempt/session.
// Never store raw card numbers, CVVs, or sensitive card authentication data.
type PaymentTxStatus string

const (
	TxStatusPending           PaymentTxStatus = "PENDING"
	TxStatusAwaitingPayment   PaymentTxStatus = "AWAITING_PAYMENT"
	TxStatusPaid              PaymentTxStatus = "PAID"
	TxStatusFailed            PaymentTxStatus = "FAILED"
	TxStatusExpired           PaymentTxStatus = "EXPIRED"
	TxStatusCancelled         PaymentTxStatus = "CANCELLED"
	TxStatusPartiallyRefunded PaymentTxStatus = "PARTIALLY_REFUNDED"
	TxStatusRefunded          PaymentTxStatus = "REFUNDED"
)

// PaymentTransaction represents a single immutable-audit payment session or settlement attempt.
type PaymentTransaction struct {
	ID                  int64           `json:"id"`
	OrderID             int64           `json:"order_id"`
	QueueNumber         string          `json:"queue_number,omitempty"`
	BusinessDate        string          `json:"business_date"`
	IdempotencyKey      string          `json:"idempotency_key"`
	Provider            string          `json:"provider"`
	PaymentMethod       string          `json:"payment_method"`
	Status              PaymentTxStatus `json:"status"`
	AmountCents         int64           `json:"amount_cents"`
	RefundedCents       int64           `json:"refunded_cents"`
	Currency            string          `json:"currency"`
	AmountTenderedCents int64           `json:"amount_tendered_cents"`
	ChangeCents         int64           `json:"change_cents"`
	ProviderSessionID   string          `json:"provider_session_id,omitempty"`
	ProviderPaymentID   string          `json:"provider_payment_id,omitempty"`
	ProviderReference   string          `json:"provider_reference,omitempty"`
	CheckoutURL         string          `json:"checkout_url,omitempty"`
	QRPayload           string          `json:"qr_payload,omitempty"`
	FailureReason       string          `json:"failure_reason,omitempty"`
	ExpiresAt           string          `json:"expires_at,omitempty"`
	PaidAt              string          `json:"paid_at,omitempty"`
	CreatedBy           string          `json:"created_by"`
	CreatedAt           string          `json:"created_at"`
	UpdatedAt           string          `json:"updated_at"`
	Refunds             []PaymentRefund `json:"refunds,omitempty"`
}

// PaymentRefund tracks a full or partial refund/reversal tied to a paid transaction.
type PaymentRefund struct {
	ID               int64  `json:"id"`
	PaymentID        int64  `json:"payment_id"`
	OrderID          int64  `json:"order_id"`
	IdempotencyKey   string `json:"idempotency_key"`
	Provider         string `json:"provider"`
	ProviderRefundID string `json:"provider_refund_id,omitempty"`
	AmountCents      int64  `json:"amount_cents"`
	Reason           string `json:"reason"`
	Status           string `json:"status"` // SUCCEEDED, PENDING, FAILED
	Actor            string `json:"actor"`
	CreatedAt        string `json:"created_at"`
	UpdatedAt        string `json:"updated_at"`
}

// PaymentWebhookEvent records every received gateway webhook for idempotent deduplication.
type PaymentWebhookEvent struct {
	ID              int64  `json:"id"`
	Provider        string `json:"provider"`
	ProviderEventID string `json:"provider_event_id"`
	EventType       string `json:"event_type"`
	SignatureValid  bool   `json:"signature_valid"`
	PaymentID       int64  `json:"payment_id"`
	OrderID         int64  `json:"order_id"`
	PayloadSHA256   string `json:"payload_sha256"`
	ProcessedStatus string `json:"processed_status"` // PROCESSED, DUPLICATE, IGNORED, FAILED
	Detail          string `json:"detail"`
	ReceivedAt      string `json:"received_at"`
	ProcessedAt     string `json:"processed_at"`
}

// CreatePaymentSessionInput requests a new provider-backed payment session for an order.
type CreatePaymentSessionInput struct {
	ClientRequestID     string `json:"client_request_id"`
	ExpectedVersion     int64  `json:"expected_version"`
	Provider            string `json:"provider"`       // cash, sandbox, paymongo, maya, xendit
	PaymentMethod       string `json:"payment_method"` // CASH, GCASH, QRPH, CARD, EWALLET, VOUCHER
	AmountTenderedCents int64  `json:"amount_tendered_cents"`
	CompleteAfterPay    bool   `json:"complete_after_pay"`
	ExpirySeconds       int64  `json:"expiry_seconds"`
	ReturnURL           string `json:"return_url"`
	Actor               string `json:"actor"`
}

// RefundPaymentInput requests a full or partial refund with mandatory reason.
type RefundPaymentInput struct {
	ClientRequestID string `json:"client_request_id"`
	AmountCents     int64  `json:"amount_cents"` // 0 = full remaining refundable balance
	Reason          string `json:"reason"`
	Actor           string `json:"actor"`
}

// ProviderReconciliationRow aggregates daily payment settlement for one provider + method pair.
type ProviderReconciliationRow struct {
	Provider        string `json:"provider"`
	PaymentMethod   string `json:"payment_method"`
	PaidCount       int    `json:"paid_count"`
	PendingCount    int    `json:"pending_count"`
	FailedCount     int    `json:"failed_count"`
	ExpiredCount    int    `json:"expired_count"`
	GrossPaidCents  int64  `json:"gross_paid_cents"`
	RefundedCents   int64  `json:"refunded_cents"`
	NetSettledCents int64  `json:"net_settled_cents"`
}

// PaymentReconciliationReport provides daily Philippine-time payment gateway settlement totals.
type PaymentReconciliationReport struct {
	BusinessDate        string                      `json:"business_date"`
	TotalTransactions   int                         `json:"total_transactions"`
	PaidTransactions    int                         `json:"paid_transactions"`
	PendingTransactions int                         `json:"pending_transactions"`
	FailedTransactions  int                         `json:"failed_transactions"`
	ExpiredTransactions int                         `json:"expired_transactions"`
	GrossPaidCents      int64                       `json:"gross_paid_cents"`
	RefundedCents       int64                       `json:"refunded_cents"`
	NetSettledCents     int64                       `json:"net_settled_cents"`
	UnmatchedOrders     int                         `json:"unmatched_orders"`
	ByProviderMethod    []ProviderReconciliationRow `json:"by_provider_method"`
	Transactions        []PaymentTransaction        `json:"transactions"`
}

// Domain — Drive-through operational mutations & cashier shifts (Phase 3)

const (
	VerifyMethodClaimCode  = "CLAIM_CODE"
	VerifyMethodVehicleTag = "VEHICLE_TAG"
	VerifyMethodOrderNo    = "ORDER_NO"
	VerifyMethodBarcode    = "BARCODE"

	ExceptionAbandoned  = "ABANDONED"
	ExceptionNoShow     = "NO_SHOW"
	ExceptionIncomplete = "INCOMPLETE"

	ShiftStatusOpen   = "OPEN"
	ShiftStatusClosed = "CLOSED"

	DrawerPaidIn   = "PAID_IN"
	DrawerPaidOut  = "PAID_OUT"
	DrawerCashDrop = "CASH_DROP"
)

// AssignOrderInput updates packing assignment, lane routing, or vehicle identification.
type AssignOrderInput struct {
	ExpectedVersion int64  `json:"expected_version"`
	AssignedPacker  string `json:"assigned_packer"`
	ClearPacker     bool   `json:"clear_packer"`
	Lane            string `json:"lane"`
	VehicleTag      string `json:"vehicle_tag"`
	Actor           string `json:"actor"`
}

// RecallOrderInput returns a READY/PACKING order to an earlier stage with mandatory audit reason.
type RecallOrderInput struct {
	ExpectedVersion int64       `json:"expected_version"`
	TargetStatus    OrderStatus `json:"target_status"` // PACKING or QUEUED
	Lane            string      `json:"lane"`
	AssignedPacker  string      `json:"assigned_packer"`
	Reason          string      `json:"reason"`
	Actor           string      `json:"actor"`
}

// VerifyPickupInput validates customer handoff via claim code, vehicle tag, or queue number.
type VerifyPickupInput struct {
	ExpectedVersion int64  `json:"expected_version"`
	Method          string `json:"method"` // CLAIM_CODE, VEHICLE_TAG, ORDER_NO
	Code            string `json:"code"`
	CompleteOrder   bool   `json:"complete_order"`
	Actor           string `json:"actor"`
}

// AbandonOrderInput handles abandoned, no-show, or incomplete drive-thru orders with stock choice.
type AbandonOrderInput struct {
	ExpectedVersion int64  `json:"expected_version"`
	ExceptionType   string `json:"exception_type"` // ABANDONED, NO_SHOW, INCOMPLETE
	Reason          string `json:"reason"`
	RestoreStock    *bool  `json:"restore_stock"` // nil defaults to true
	Actor           string `json:"actor"`
}

// LaneQueueSummary summarizes live queue depth per configured drive-through lane.
type LaneQueueSummary struct {
	Lane    string `json:"lane"`
	Queued  int    `json:"queued"`
	Packing int    `json:"packing"`
	Ready   int    `json:"ready"`
	Total   int    `json:"total"`
}

// CashDrawerMovement records one manual cash-in, payout, or safe drop within a cashier shift.
type CashDrawerMovement struct {
	ID           int64  `json:"id"`
	ShiftID      int64  `json:"shift_id"`
	MovementType string `json:"movement_type"` // PAID_IN, PAID_OUT, CASH_DROP
	AmountCents  int64  `json:"amount_cents"`
	Reason       string `json:"reason"`
	Actor        string `json:"actor"`
	CreatedAt    string `json:"created_at"`
}

// CashierShift tracks a cashier's drawer lifecycle and exact centavo cash reconciliation.
type CashierShift struct {
	ID                int64                `json:"id"`
	BusinessDate      string               `json:"business_date"`
	StationName       string               `json:"station_name"`
	Lane              string               `json:"lane"`
	CashierUserID     int64                `json:"cashier_user_id"`
	CashierUsername   string               `json:"cashier_username"`
	Status            string               `json:"status"` // OPEN, CLOSED
	OpeningFloatCents int64                `json:"opening_float_cents"`
	CashSalesCents    int64                `json:"cash_sales_cents"`
	CashRefundsCents  int64                `json:"cash_refunds_cents"`
	NonCashSalesCents int64                `json:"non_cash_sales_cents"`
	PaidInCents       int64                `json:"paid_in_cents"`
	PaidOutCents      int64                `json:"paid_out_cents"`
	CashDropCents     int64                `json:"cash_drop_cents"`
	ExpectedCashCents int64                `json:"expected_cash_cents"`
	CountedCashCents  int64                `json:"counted_cash_cents"`
	VarianceCents     int64                `json:"variance_cents"`
	OrderCount        int                  `json:"order_count"`
	OpeningNotes      string               `json:"opening_notes"`
	ClosingNotes      string               `json:"closing_notes"`
	OpenedAt          string               `json:"opened_at"`
	ClosedAt          string               `json:"closed_at,omitempty"`
	ClosedBy          string               `json:"closed_by,omitempty"`
	Movements         []CashDrawerMovement `json:"movements,omitempty"`
}

// OpenShiftInput starts a new cashier drawer shift.
type OpenShiftInput struct {
	StationName       string `json:"station_name"`
	Lane              string `json:"lane"`
	OpeningFloatCents int64  `json:"opening_float_cents"`
	OpeningNotes      string `json:"opening_notes"`
	CashierUserID     int64  `json:"-"`
	CashierUsername   string `json:"cashier_username"`
}

// CashDrawerMovementInput records a paid-in, paid-out, or cash drop on an open shift.
type CashDrawerMovementInput struct {
	MovementType string `json:"movement_type"` // PAID_IN, PAID_OUT, CASH_DROP
	AmountCents  int64  `json:"amount_cents"`
	Reason       string `json:"reason"`
	Actor        string `json:"actor"`
}

// CloseShiftInput closes an open shift with physical counted cash and computes variance.
type CloseShiftInput struct {
	CountedCashCents int64  `json:"counted_cash_cents"`
	ClosingNotes     string `json:"closing_notes"`
	ClosedBy         string `json:"closed_by"`
}

// Domain — Phase 4 Agricultural Inventory Management & Business Reporting

const (
	POStatusDraft     = "DRAFT"
	POStatusOrdered   = "ORDERED"
	POStatusPartial   = "PARTIAL"
	POStatusReceived  = "RECEIVED"
	POStatusCancelled = "CANCELLED"

	LotStatusActive   = "ACTIVE"
	LotStatusDepleted = "DEPLETED"
	LotStatusExpired  = "EXPIRED"
	LotStatusDisposed = "DISPOSED"

	AdjSpoilage   = "SPOILAGE"
	AdjWastage    = "WASTAGE"
	AdjDamage     = "DAMAGE"
	AdjShrinkage  = "SHRINKAGE"
	AdjStocktake  = "STOCKTAKE"
	AdjCorrection = "CORRECTION"
)

// Supplier represents an agricultural farm, trader, or wholesale vendor.
type Supplier struct {
	ID          int64  `json:"id"`
	Code        string `json:"code"`
	Name        string `json:"name"`
	ContactName string `json:"contact_name"`
	Phone       string `json:"phone"`
	Address     string `json:"address"`
	Notes       string `json:"notes"`
	Active      bool   `json:"active"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// PurchaseOrderItem represents one ordered/received line item on a supplier purchase order.
type PurchaseOrderItem struct {
	ID               int64  `json:"id"`
	POID             int64  `json:"po_id"`
	ProductID        int64  `json:"product_id"`
	SKU              string `json:"sku"`
	ProductName      string `json:"product_name"`
	Unit             string `json:"unit"`
	OrderedQtyMilli  int64  `json:"ordered_qty_milli"`
	ReceivedQtyMilli int64  `json:"received_qty_milli"`
	UnitCostCents    int64  `json:"unit_cost_cents"`
	LineCostCents    int64  `json:"line_cost_cents"`
	LotCode          string `json:"lot_code,omitempty"`
	ExpiryDate       string `json:"expiry_date,omitempty"`
}

// PurchaseOrder tracks a farm/wholesale procurement order and receiving lifecycle.
type PurchaseOrder struct {
	ID                int64               `json:"id"`
	PONumber          string              `json:"po_number"`
	SupplierID        int64               `json:"supplier_id"`
	SupplierName      string              `json:"supplier_name"`
	Status            string              `json:"status"`
	ExpectedDate      string              `json:"expected_date,omitempty"`
	TotalCostCents    int64               `json:"total_cost_cents"`
	ReceivedCostCents int64               `json:"received_cost_cents"`
	Notes             string              `json:"notes"`
	CreatedBy         string              `json:"created_by"`
	CreatedAt         string              `json:"created_at"`
	UpdatedAt         string              `json:"updated_at"`
	ReceivedAt        string              `json:"received_at,omitempty"`
	Items             []PurchaseOrderItem `json:"items"`
}

// CreatePOItemInput specifies one item line when creating a supplier purchase order.
// PackCount > 0 converts using the product's pack_size_milli (e.g., 2 sacks * 25 kg = 50 kg).
type CreatePOItemInput struct {
	ProductID       int64  `json:"product_id"`
	OrderedQtyMilli int64  `json:"ordered_qty_milli"`
	PackCount       int64  `json:"pack_count,omitempty"`
	UnitCostCents   int64  `json:"unit_cost_cents"`
	LotCode         string `json:"lot_code,omitempty"`
	ExpiryDate      string `json:"expiry_date,omitempty"`
}

// CreatePOInput creates a new supplier purchase order.
type CreatePOInput struct {
	SupplierID   int64               `json:"supplier_id"`
	PONumber     string              `json:"po_number,omitempty"`
	ExpectedDate string              `json:"expected_date,omitempty"`
	Notes        string              `json:"notes"`
	CreatedBy    string              `json:"created_by,omitempty"`
	Items        []CreatePOItemInput `json:"items"`
}

// ReceivePOItemInput specifies actual accepted quantity, unit cost, lot code, and expiry on receiving.
type ReceivePOItemInput struct {
	POItemID         int64  `json:"po_item_id"`
	ReceivedQtyMilli int64  `json:"received_qty_milli"`
	UnitCostCents    int64  `json:"unit_cost_cents,omitempty"`
	LotCode          string `json:"lot_code,omitempty"`
	ExpiryDate       string `json:"expiry_date,omitempty"`
}

// ReceivePOInput receives/accepts partial or full supplier PO items into stock and lot ledger.
type ReceivePOInput struct {
	Notes string               `json:"notes"`
	Actor string               `json:"actor,omitempty"`
	Items []ReceivePOItemInput `json:"items"`
}

// InventoryLot tracks a received agricultural batch with optional expiry date (FEFO).
type InventoryLot struct {
	ID                int64  `json:"id"`
	ProductID         int64  `json:"product_id"`
	SKU               string `json:"sku"`
	ProductName       string `json:"product_name"`
	Unit              string `json:"unit"`
	SupplierID        int64  `json:"supplier_id"`
	SupplierName      string `json:"supplier_name"`
	POID              int64  `json:"po_id"`
	LotCode           string `json:"lot_code"`
	ReceivedQtyMilli  int64  `json:"received_qty_milli"`
	RemainingQtyMilli int64  `json:"remaining_qty_milli"`
	UnitCostCents     int64  `json:"unit_cost_cents"`
	ReceivedAt        string `json:"received_at"`
	ExpiryDate        string `json:"expiry_date,omitempty"`
	Status            string `json:"status"`
	Notes             string `json:"notes"`
}

// InventoryAdjustment records spoilage, wastage, damage, shrinkage, stocktake, or correction.
type InventoryAdjustment struct {
	ID              int64  `json:"id"`
	BusinessDate    string `json:"business_date"`
	ProductID       int64  `json:"product_id"`
	SKU             string `json:"sku"`
	ProductName     string `json:"product_name"`
	Unit            string `json:"unit"`
	LotID           int64  `json:"lot_id,omitempty"`
	LotCode         string `json:"lot_code,omitempty"`
	AdjustmentType  string `json:"adjustment_type"`
	DeltaMilli      int64  `json:"delta_milli"`
	BeforeMilli     int64  `json:"before_milli"`
	AfterMilli      int64  `json:"after_milli"`
	UnitCostCents   int64  `json:"unit_cost_cents"`
	CostImpactCents int64  `json:"cost_impact_cents"`
	Reason          string `json:"reason"`
	Actor           string `json:"actor"`
	CreatedAt       string `json:"created_at"`
}

// InventoryAdjustmentInput records a mandatory-reason wastage, spoilage, or manual stock adjustment.
type InventoryAdjustmentInput struct {
	ProductID      int64  `json:"product_id"`
	LotID          int64  `json:"lot_id,omitempty"`
	AdjustmentType string `json:"adjustment_type"` // SPOILAGE, WASTAGE, DAMAGE, SHRINKAGE, CORRECTION
	DeltaMilli     int64  `json:"delta_milli"`     // negative for loss/wastage, positive for gain
	Reason         string `json:"reason"`
	Actor          string `json:"actor,omitempty"`
}

// StocktakeLineInput records physical count for one product during a stocktake session.
type StocktakeLineInput struct {
	ProductID    int64 `json:"product_id"`
	CountedMilli int64 `json:"counted_milli"`
}

// StocktakeInput commits an atomic physical inventory stocktake across multiple products.
type StocktakeInput struct {
	Reason string               `json:"reason"`
	Actor  string               `json:"actor,omitempty"`
	Items  []StocktakeLineInput `json:"items"`
}

// ProductValuationRow summarizes exact cost and retail valuation for one active product.
type ProductValuationRow struct {
	ProductID        int64  `json:"product_id"`
	SKU              string `json:"sku"`
	Name             string `json:"name"`
	Category         string `json:"category"`
	Unit             string `json:"unit"`
	StockMilli       int64  `json:"stock_milli"`
	LowStockMilli    int64  `json:"low_stock_milli"`
	ReorderQtyMilli  int64  `json:"reorder_qty_milli"`
	CostCents        int64  `json:"cost_cents"`
	PriceCents       int64  `json:"price_cents"`
	CostValueCents   int64  `json:"cost_value_cents"`
	RetailValueCents int64  `json:"retail_value_cents"`
	LowStock         bool   `json:"low_stock"`
}

// InventoryValuationReport summarizes total stock cost/retail value, reorder alerts, and expiring lots.
type InventoryValuationReport struct {
	BranchCode            string                `json:"branch_code"`
	StoreName             string                `json:"store_name"`
	AsOfDate              string                `json:"as_of_date"`
	TotalSKUs             int                   `json:"total_skus"`
	LowStockCount         int                   `json:"low_stock_count"`
	ExpiringSoonCount     int                   `json:"expiring_soon_count"`
	ExpiredLotsCount      int                   `json:"expired_lots_count"`
	TotalCostValueCents   int64                 `json:"total_cost_value_cents"`
	TotalRetailValueCents int64                 `json:"total_retail_value_cents"`
	PotentialMarginCents  int64                 `json:"potential_margin_cents"`
	Products              []ProductValuationRow `json:"products"`
	ExpiringLots          []InventoryLot        `json:"expiring_lots"`
}

// ProductProfitRow aggregates revenue, COGS, and gross profit per SKU over a date range.
type ProductProfitRow struct {
	SKU          string `json:"sku"`
	ProductName  string `json:"product_name"`
	Unit         string `json:"unit"`
	QtySoldMilli int64  `json:"qty_sold_milli"`
	RevenueCents int64  `json:"revenue_cents"`
	COGSCents    int64  `json:"cogs_cents"`
	ProfitCents  int64  `json:"profit_cents"`
	MarginBps    int64  `json:"margin_bps"`
}

// SupplierPurchaseSummary aggregates procurement volume per supplier.
type SupplierPurchaseSummary struct {
	SupplierID        int64  `json:"supplier_id"`
	SupplierName      string `json:"supplier_name"`
	POCount           int    `json:"po_count"`
	TotalCostCents    int64  `json:"total_cost_cents"`
	ReceivedCostCents int64  `json:"received_cost_cents"`
	LastReceivedAt    string `json:"last_received_at,omitempty"`
}

// BusinessReport provides Philippine-time sales, profitability, refund/void, wastage, and supplier analytics.
type BusinessReport struct {
	BranchCode        string                    `json:"branch_code"`
	StoreName         string                    `json:"store_name"`
	FromDate          string                    `json:"from_date"`
	ToDate            string                    `json:"to_date"`
	CompletedOrders   int                       `json:"completed_orders"`
	VoidedOrders      int                       `json:"voided_orders"`
	CancelledOrders   int                       `json:"cancelled_orders"`
	AbandonedOrders   int                       `json:"abandoned_orders"`
	GrossSalesCents   int64                     `json:"gross_sales_cents"`
	DiscountsCents    int64                     `json:"discounts_cents"`
	TaxCents          int64                     `json:"tax_cents"`
	NetSalesCents     int64                     `json:"net_sales_cents"`
	COGSCents         int64                     `json:"cogs_cents"`
	GrossProfitCents  int64                     `json:"gross_profit_cents"`
	MarginBps         int64                     `json:"margin_bps"`
	VoidedSalesCents  int64                     `json:"voided_sales_cents"`
	RefundCount       int                       `json:"refund_count"`
	RefundedCents     int64                     `json:"refunded_cents"`
	WastageCount      int                       `json:"wastage_count"`
	WastageCostCents  int64                     `json:"wastage_cost_cents"`
	ByPaymentMethod   map[string]int64          `json:"by_payment_method"`
	ProductProfit     []ProductProfitRow        `json:"product_profit"`
	SupplierPurchases []SupplierPurchaseSummary `json:"supplier_purchases"`
	RecentWastage     []InventoryAdjustment     `json:"recent_wastage"`
}

// DefaultSettings returns the authoritative initial settings for a new installation.
func DefaultSettings() Settings {
	tpl := DefaultReceiptTemplate()
	return Settings{
		StoreName:        "Agri Drive Thru",
		BranchCode:       "MAIN",
		StoreAddress:     "Drive-Thru Hub",
		CurrencyCode:     "PHP",
		CurrencySymbol:   "₱",
		TaxRateBps:       0,
		SLAWarnSec:       180,
		SLACritSec:       360,
		ReceiptFooter:    "Fresh harvest, fair price. Thank you for driving through!",
		ReceiptTemplate:  &tpl,
		Lanes:            []string{"Lane 1", "Lane 2", "Walk-up"},
		PreordersEnabled: true,
		PickupSlots:      []string{"ASAP", "In 15 mins", "In 30 mins", "In 1 hour", "Today Afternoon"},
	}
}

package domain

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

// Domain — Sentinel errors
// Mapped to deterministic HTTP status codes in internal/api.
var (
	ErrNotFound               = errors.New("record not found")
	ErrConflict               = errors.New("version conflict: record was modified by another station")
	ErrInvalidInput           = errors.New("invalid input")
	ErrInvalidTransition      = errors.New("invalid order state transition")
	ErrUnpaidOrder            = errors.New("order must be paid before completion")
	ErrInsufficientPay        = errors.New("amount tendered is less than order total")
	ErrDuplicateSKU           = errors.New("product SKU already exists")
	ErrPreordersDisabled      = errors.New("customer preorders are currently disabled")
	ErrOutOfStock             = errors.New("item is currently out of stock")
	ErrForbiddenToken         = errors.New("invalid or missing order tracker token")
	ErrUnauthorized           = errors.New("authentication required")
	ErrForbidden              = errors.New("insufficient role permissions")
	ErrPasswordChangeRequired = errors.New("initial password must be changed before continuing")
	ErrAccountLocked          = errors.New("account temporarily locked due to too many failed logins")
	ErrDuplicateUsername      = errors.New("username already exists")
	ErrPaymentUnavailable     = errors.New("online payment provider is currently unavailable")
	ErrInvalidSignature       = errors.New("invalid webhook signature")
	ErrPaymentAlreadyPaid     = errors.New("order or payment is already settled")
	ErrRefundExceedsPaid      = errors.New("refund amount exceeds remaining refundable balance")
	ErrShiftAlreadyOpen       = errors.New("cashier already has an open shift")
	ErrShiftClosed            = errors.New("cashier shift is already closed")
	ErrPickupVerifyFailed     = errors.New("pickup verification code or vehicle mismatch")
)

// Security — Role and strong password validation
// Shared baseline across Go/SQLite and Cloudflare Worker/D1.
func ValidateUserRole(raw UserRole) (UserRole, error) {
	r := UserRole(strings.ToUpper(strings.TrimSpace(string(raw))))
	switch r {
	case RoleAdmin, RoleManager, RoleCashier, RolePacking:
		return r, nil
	default:
		return "", fmt.Errorf("%w: unsupported role %q (use ADMIN, MANAGER, CASHIER, or PACKING)", ErrInvalidInput, raw)
	}
}

func ValidateStrongPassword(username, password string) error {
	if len(password) < 8 || len(password) > 128 {
		return fmt.Errorf("%w: password must be 8..128 characters", ErrInvalidInput)
	}
	if strings.TrimSpace(password) == "" {
		return fmt.Errorf("%w: password cannot be blank", ErrInvalidInput)
	}
	lower := strings.ToLower(strings.TrimSpace(password))
	switch lower {
	case "admin", "admin123", "admin1234", "password", "password1", "password123", "12345678", "123456789", "qwerty123", "welcome1", "agry1234":
		return fmt.Errorf("%w: password is too common; choose a stronger password", ErrInvalidInput)
	}
	if u := strings.ToLower(strings.TrimSpace(username)); u != "" && lower == u {
		return fmt.Errorf("%w: password cannot match username", ErrInvalidInput)
	}
	var hasLetter, hasDigit bool
	for _, r := range password {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			hasLetter = true
		} else if r >= '0' && r <= '9' {
			hasDigit = true
		}
	}
	if !hasLetter || !hasDigit {
		return fmt.Errorf("%w: password must include at least one letter and one number", ErrInvalidInput)
	}
	return nil
}

// POS — Input bounds
// Guardrails preventing oversized tickets, abusive payloads, or integer overflow.
const (
	MaxItemsPerOrder   = 200
	MaxQtyMilli        = 1_000_000_000 // 1,000,000.000 units max per line
	MaxPriceCents      = 1_000_000_000 // 10,000,000.00 max unit price
	MaxTaxRateBps      = 5000          // 50.00% max tax rate
	MaxDiscountBps     = 10000         // 100.00% max percent discount
	MaxVehicleTagLen   = 80
	MaxNotesLen        = 400
	MaxVoidReasonLen   = 240
	MaxCustomerName    = 80
	MaxCustomerPhone   = 32
	MaxPickupSlotLen   = 48
	MaxStockMilli      = 1_000_000_000 // 1,000,000.000 units max on-hand stock
	MaxBatchStockItems = 200
	MaxSupplierLen     = 100
)

// POS — Order state machine
// Authoritative transition table controlling drive-thru ticket movement.
// Edit carefully: Preorders, Packing Queue, and Pickup Window buttons rely on these rules.
func CanTransition(from, to OrderStatus) bool {
	if from == to {
		return false
	}
	switch from {
	case StatusPreorder:
		return to == StatusQueued || to == StatusCancelled
	case StatusQueued:
		return to == StatusPacking || to == StatusReady || to == StatusCompleted || to == StatusCancelled || to == StatusAbandoned
	case StatusPacking:
		return to == StatusQueued || to == StatusReady || to == StatusCancelled || to == StatusAbandoned
	case StatusReady:
		return to == StatusPacking || to == StatusCompleted || to == StatusCancelled || to == StatusAbandoned
	case StatusCompleted:
		return to == StatusVoided
	case StatusCancelled, StatusVoided, StatusAbandoned:
		return false
	default:
		return false
	}
}

// IsActiveStatus reports whether a ticket still belongs on live drive-thru boards.
func IsActiveStatus(s OrderStatus) bool {
	return s == StatusQueued || s == StatusPacking || s == StatusReady
}

// ValidatePaymentMethod ensures settlement uses a supported tender method.
func ValidatePaymentMethod(method string) (string, error) {
	m := strings.ToUpper(strings.TrimSpace(method))
	switch m {
	case MethodCash, MethodGCash, MethodQRPh, MethodEWallet, MethodCard, MethodVoucher:
		return m, nil
	default:
		return "", fmt.Errorf("%w: unsupported payment method %q", ErrInvalidInput, method)
	}
}

// POS — Exact integer pricing arithmetic
// Computes line total from unit price (cents) and quantity/weight (milli-units)
// using round-half-up with overflow protection. Never uses floating point.
func ComputeLineTotalCents(unitPriceCents, qtyMilli int64) (int64, error) {
	if unitPriceCents < 0 || unitPriceCents > MaxPriceCents {
		return 0, fmt.Errorf("%w: unit price out of bounds", ErrInvalidInput)
	}
	if qtyMilli <= 0 || qtyMilli > MaxQtyMilli {
		return 0, fmt.Errorf("%w: quantity/weight must be > 0", ErrInvalidInput)
	}
	if unitPriceCents > 0 && qtyMilli > (math.MaxInt64-500)/unitPriceCents {
		return 0, fmt.Errorf("%w: line total overflow", ErrInvalidInput)
	}
	return (unitPriceCents*qtyMilli + 500) / 1000, nil
}

// OrderTotals groups computed monetary summary fields for a ticket.
type OrderTotals struct {
	SubtotalCents int64
	DiscountCents int64
	TaxCents      int64
	TotalCents    int64
}

// ComputeOrderTotals calculates subtotal, discount, tax, and final payable total.
// Discounts apply before tax; percentage discounts use basis points (1000 = 10.00%).
func ComputeOrderTotals(items []OrderItem, discountType string, discountValue int64, taxRateBps int64) (OrderTotals, error) {
	if taxRateBps < 0 || taxRateBps > MaxTaxRateBps {
		return OrderTotals{}, fmt.Errorf("%w: tax rate out of bounds", ErrInvalidInput)
	}

	var subtotal int64
	for _, it := range items {
		subtotal += it.LineTotalCents
	}

	dt := strings.ToUpper(strings.TrimSpace(discountType))
	if dt == "" {
		dt = DiscountNone
	}

	var discount int64
	switch dt {
	case DiscountNone:
		discount = 0
	case DiscountFlat:
		if discountValue < 0 {
			return OrderTotals{}, fmt.Errorf("%w: flat discount cannot be negative", ErrInvalidInput)
		}
		discount = discountValue
	case DiscountPercent:
		if discountValue < 0 || discountValue > MaxDiscountBps {
			return OrderTotals{}, fmt.Errorf("%w: percent discount must be 0..10000 bps", ErrInvalidInput)
		}
		discount = (subtotal*discountValue + 5000) / 10000
	default:
		return OrderTotals{}, fmt.Errorf("%w: unsupported discount type %q", ErrInvalidInput, discountType)
	}

	if discount > subtotal {
		discount = subtotal
	}
	taxable := subtotal - discount
	tax := (taxable*taxRateBps + 5000) / 10000
	total := taxable + tax

	return OrderTotals{
		SubtotalCents: subtotal,
		DiscountCents: discount,
		TaxCents:      tax,
		TotalCents:    total,
	}, nil
}

// NormalizeSKU standardizes SKU codes for reliable barcode/scale keyboard-wedge matching.
func NormalizeSKU(sku string) string {
	return strings.ToUpper(strings.TrimSpace(sku))
}

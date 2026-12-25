package interop

import (
	"fmt"
	"strings"

	"github.com/Denberg28/Agry/internal/domain"
)

// Interop — Plain-text thermal receipt layout
// Default width 42 columns fits standard 80mm thermal POS printers; pass width=32
// for compact 58mm printers. Deterministic output with zero external dependencies.
func FormatReceiptText(order domain.Order, cfg domain.Settings, width int) string {
	if width < 28 || width > 64 {
		width = 42
	}
	sep := strings.Repeat("-", width)
	eq := strings.Repeat("=", width)

	var b strings.Builder
	writeCenter(&b, cfg.StoreName, width)
	if cfg.StoreAddress != "" {
		writeCenter(&b, cfg.StoreAddress, width)
	}
	b.WriteString(eq + "\n")
	writeKV(&b, "Queue:", order.QueueNumber+" ("+order.Lane+")", width)
	if order.ClaimCode != "" {
		writeKV(&b, "Claim:", order.ClaimCode, width)
	}
	if order.CustomerName != "" {
		writeKV(&b, "Customer:", truncate(order.CustomerName, width-11), width)
	}
	if order.PickupSlot != "" && order.Source == domain.SourcePreorder {
		writeKV(&b, "Pickup:", order.PickupSlot, width)
	}
	if order.VehicleTag != "" {
		writeKV(&b, "Vehicle:", order.VehicleTag, width)
	}
	writeKV(&b, "Order #:", fmt.Sprintf("%d", order.ID), width)
	writeKV(&b, "Status:", string(order.Status)+" / "+string(order.PaymentStatus), width)
	writeKV(&b, "Time:", order.CreatedAt, width)
	b.WriteString(sep + "\n")

	for _, it := range order.Items {
		b.WriteString(truncate(it.ProductName, width) + "\n")
		left := fmt.Sprintf("  %s %s x %s%s", FormatMilliTrim(it.QtyMilli), it.Unit, cfg.CurrencySymbol, FormatCentsPlain(it.UnitPriceCents))
		right := cfg.CurrencySymbol + FormatCentsPlain(it.LineTotalCents)
		writeKV(&b, left, right, width)
		if it.Notes != "" {
			b.WriteString("  * " + truncate(it.Notes, width-4) + "\n")
		}
	}

	b.WriteString(sep + "\n")
	writeKV(&b, "Subtotal", cfg.CurrencySymbol+FormatCentsPlain(order.SubtotalCents), width)
	if order.DiscountCents > 0 {
		writeKV(&b, "Discount", "-"+cfg.CurrencySymbol+FormatCentsPlain(order.DiscountCents), width)
	}
	if order.TaxCents > 0 {
		writeKV(&b, fmt.Sprintf("Tax (%.2f%%)", float64(order.TaxRateBps)/100.0), cfg.CurrencySymbol+FormatCentsPlain(order.TaxCents), width)
	}
	b.WriteString(eq + "\n")
	writeKV(&b, "TOTAL", cfg.CurrencySymbol+FormatCentsPlain(order.TotalCents), width)
	if order.PaymentStatus == domain.PaymentPaid {
		writeKV(&b, "Paid ("+order.PaymentMethod+")", cfg.CurrencySymbol+FormatCentsPlain(order.AmountTenderedCents), width)
		if order.ChangeCents > 0 {
			writeKV(&b, "Change", cfg.CurrencySymbol+FormatCentsPlain(order.ChangeCents), width)
		}
		if order.PaymentRef != "" {
			writeKV(&b, "Ref:", order.PaymentRef, width)
		}
	}
	if order.VoidReason != "" {
		b.WriteString(sep + "\n")
		b.WriteString("VOID/CANCEL: " + order.VoidReason + "\n")
	}
	b.WriteString(sep + "\n")
	if cfg.ReceiptFooter != "" {
		for _, line := range wrapWords(cfg.ReceiptFooter, width) {
			writeCenter(&b, line, width)
		}
	}
	return b.String()
}

func wrapWords(s string, width int) []string {
	words := strings.Fields(s)
	if len(words) == 0 {
		return nil
	}
	var lines []string
	cur := ""
	for _, w := range words {
		if cur == "" {
			cur = w
			continue
		}
		if len([]rune(cur))+1+len([]rune(w)) <= width {
			cur += " " + w
		} else {
			lines = append(lines, cur)
			cur = w
		}
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	return lines
}

func writeCenter(b *strings.Builder, s string, width int) {
	s = strings.TrimSpace(s)
	n := len([]rune(s))
	if n >= width {
		b.WriteString(truncate(s, width) + "\n")
		return
	}
	pad := (width - n) / 2
	b.WriteString(strings.Repeat(" ", pad) + s + "\n")
}

func writeKV(b *strings.Builder, left, right string, width int) {
	space := width - len([]rune(left)) - len([]rune(right))
	if space < 1 {
		b.WriteString(left + " " + right + "\n")
		return
	}
	b.WriteString(left + strings.Repeat(" ", space) + right + "\n")
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 3 {
		return string(r[:max])
	}
	return string(r[:max-3]) + "..."
}

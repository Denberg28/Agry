package interop

import (
	"fmt"
	"strings"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
)

// Interop — Plain-text thermal receipt layout (58mm RP21 & 80mm compatible)
// Default width 32 columns maximizes 58mm thermal rolls (48mm print head); pass width=42
// for 80mm thermal printers. Honors all ReceiptTemplate toggles & custom entries.
func FormatReceiptText(order domain.Order, cfg domain.Settings, width int) string {
	tpl := domain.DefaultReceiptTemplate()
	if cfg.ReceiptTemplate != nil {
		tpl = cfg.ReceiptTemplate.Normalize()
	}
	if width <= 0 {
		width = tpl.PaperWidth
	}
	if width < 24 || width > 64 {
		width = 32
	}

	sep := strings.Repeat("-", width)
	eq := strings.Repeat("=", width)

	headerTitle := tpl.HeaderTitle
	if headerTitle == "" {
		headerTitle = cfg.StoreName
	}
	headerSub := tpl.HeaderSub
	if headerSub == "" {
		headerSub = cfg.StoreAddress
	}

	var b strings.Builder
	if headerTitle != "" {
		for _, line := range wrapWords(headerTitle, width) {
			writeCenter(&b, line, width)
		}
	}
	if headerSub != "" {
		for _, line := range wrapWords(headerSub, width) {
			writeCenter(&b, line, width)
		}
	}
	if tpl.HeaderExtra != "" {
		for _, rawLine := range strings.Split(tpl.HeaderExtra, "\n") {
			rawLine = strings.TrimSpace(rawLine)
			if rawLine == "" {
				continue
			}
			for _, line := range wrapWords(rawLine, width) {
				writeCenter(&b, line, width)
			}
		}
	}

	b.WriteString(eq + "\n")
	if tpl.ShowQueueLane {
		val := order.QueueNumber
		if order.Lane != "" {
			val += " (" + order.Lane + ")"
		}
		writeKV(&b, "Queue:", val, width)
	}
	if order.ClaimCode != "" {
		writeKV(&b, "Claim:", order.ClaimCode, width)
	}
	if tpl.ShowCustomer && order.CustomerName != "" {
		writeKV(&b, "Customer:", truncate(order.CustomerName, maxInt(8, width-10)), width)
	}
	if tpl.ShowCustomer && order.PickupSlot != "" && order.Source == domain.SourcePreorder {
		writeKV(&b, "Pickup:", order.PickupSlot, width)
	}
	if tpl.ShowVehicle && order.VehicleTag != "" {
		writeKV(&b, "Vehicle:", truncate(order.VehicleTag, maxInt(8, width-9)), width)
	}
	if tpl.ShowOrderID {
		writeKV(&b, "Order #:", fmt.Sprintf("%d", order.ID), width)
	}
	if tpl.ShowStatus {
		writeKV(&b, "Status:", string(order.Status)+"/"+string(order.PaymentStatus), width)
	}
	if tpl.ShowTime && order.CreatedAt != "" {
		writeKV(&b, "Time:", formatCompactReceiptTime(order.CreatedAt), width)
	}
	b.WriteString(sep + "\n")

	for _, it := range order.Items {
		right := cfg.CurrencySymbol + FormatCentsPlain(it.LineTotalCents)
		if tpl.ShowUnitPrice {
			b.WriteString(truncate(it.ProductName, width) + "\n")
			left := fmt.Sprintf(" %s %s x %s%s", FormatMilliTrim(it.QtyMilli), it.Unit, cfg.CurrencySymbol, FormatCentsPlain(it.UnitPriceCents))
			writeKV(&b, left, right, width)
		} else {
			// Compact single-line paper-saving item layout: "2kg Mangoes    P330.00"
			qtyPrefix := FormatMilliTrim(it.QtyMilli) + it.Unit + " "
			maxName := maxInt(6, width-len([]rune(right))-1-len([]rune(qtyPrefix)))
			writeKV(&b, qtyPrefix+truncate(it.ProductName, maxName), right, width)
		}
		if it.Notes != "" {
			b.WriteString(" * " + truncate(it.Notes, maxInt(6, width-3)) + "\n")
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
	if tpl.ShowPayment && order.PaymentStatus == domain.PaymentPaid {
		writeKV(&b, "Paid ("+order.PaymentMethod+")", cfg.CurrencySymbol+FormatCentsPlain(order.AmountTenderedCents), width)
		if order.ChangeCents > 0 {
			writeKV(&b, "Change", cfg.CurrencySymbol+FormatCentsPlain(order.ChangeCents), width)
		}
		if order.PaymentRef != "" {
			writeKV(&b, "Ref:", truncate(order.PaymentRef, maxInt(8, width-5)), width)
		}
	}
	if order.VoidReason != "" {
		b.WriteString(sep + "\n")
		b.WriteString("VOID: " + truncate(order.VoidReason, maxInt(8, width-6)) + "\n")
	}

	footerMain := tpl.FooterText
	if footerMain == "" {
		footerMain = cfg.ReceiptFooter
	}
	if footerMain != "" || tpl.FooterExtra != "" {
		b.WriteString(sep + "\n")
		if footerMain != "" {
			for _, rawLine := range strings.Split(footerMain, "\n") {
				rawLine = strings.TrimSpace(rawLine)
				if rawLine == "" {
					continue
				}
				for _, line := range wrapWords(rawLine, width) {
					writeCenter(&b, line, width)
				}
			}
		}
		if tpl.FooterExtra != "" {
			for _, rawLine := range strings.Split(tpl.FooterExtra, "\n") {
				rawLine = strings.TrimSpace(rawLine)
				if rawLine == "" {
					continue
				}
				for _, line := range wrapWords(rawLine, width) {
					writeCenter(&b, line, width)
				}
			}
		}
	}
	return b.String()
}

func formatCompactReceiptTime(raw string) string {
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t, err = time.Parse(time.RFC3339, raw)
	}
	if err != nil {
		return truncate(raw, 20)
	}
	// Format in Philippine Standard Time (UTC+8) compactly: "12/25/26 12:21PM" (16 chars — fits 58mm!)
	pht := time.FixedZone("PHT", 8*3600)
	return t.In(pht).Format("01/02/06 03:04PM")
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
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
	lr := []rune(left)
	rr := []rune(right)
	space := width - len(lr) - len(rr)
	if space < 1 {
		// Prevent right-side clipping on narrow 58mm rolls by trimming left label if needed.
		availLeft := width - len(rr) - 1
		if availLeft >= 4 && len(lr) > availLeft {
			left = truncate(left, availLeft)
			space = width - len([]rune(left)) - len(rr)
		}
		if space < 1 {
			b.WriteString(left + " " + right + "\n")
			return
		}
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

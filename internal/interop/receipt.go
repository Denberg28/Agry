package interop

import (
	"fmt"
	"strings"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
)

// ReceiptMeta carries per-receipt runtime metadata captured from the active cashier shift
// and packing assignment (not stored inside static store settings).
type ReceiptMeta struct {
	CashierName string
	BaggerName  string
	// SuppressTextBarcodeCode omits the ASCII *CODE* line when the thermal printer
	// is about to emit a native hardware ESC/POS 1D barcode with HRI text below it.
	SuppressTextBarcodeCode bool
}

// ExtractBaggerFromShiftNotes parses an optional "[Bagger: Name]" tag saved during shift opening.
func ExtractBaggerFromShiftNotes(notes string) string {
	idx := strings.Index(notes, "[Bagger:")
	if idx < 0 {
		return ""
	}
	rest := notes[idx+len("[Bagger:"):]
	end := strings.Index(rest, "]")
	if end < 0 {
		return strings.TrimSpace(rest)
	}
	return strings.TrimSpace(rest[:end])
}

// Interop — Plain-text thermal receipt layout (58mm RP21 & 80mm compatible)
// Follows Philippine retail Sales Invoice hierarchy (Header, SN/MIN/PTU/SI, Tabular Items,
// Totals & Payment, Customer Fill-In, VAT Breakdown, Cashier/Bagger, Trx/SI, Provider,
// Statement, and SALE + 1D Control Barcode).
func FormatReceiptText(order domain.Order, cfg domain.Settings, width int) string {
	return FormatReceiptTextWithMeta(order, cfg, width, ReceiptMeta{})
}

// FormatReceiptTextWithMeta renders a thermal receipt incorporating active shift Cashier/Bagger metadata.
func FormatReceiptTextWithMeta(order domain.Order, cfg domain.Settings, width int, meta ReceiptMeta) string {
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
	siNumber := domain.FormatSINumber(order.ID, tpl)
	controlCode := domain.ComputeOrderControlCode(order, tpl)

	headerTitle := tpl.HeaderTitle
	if headerTitle == "" {
		headerTitle = cfg.StoreName
	}
	headerSub := tpl.HeaderSub
	if headerSub == "" {
		headerSub = cfg.StoreAddress
	}

	var b strings.Builder

	// 1. Centered Store / Business Header
	if headerTitle != "" {
		for _, line := range wrapWords(headerTitle, width) {
			writeCenter(&b, line, width)
		}
	}
	if tpl.OperatedBy != "" {
		opLine := tpl.OperatedBy
		if !strings.HasPrefix(strings.ToLower(opLine), "oprtd") && !strings.HasPrefix(strings.ToLower(opLine), "operated") {
			opLine = "Oprtd by: " + opLine
		}
		for _, line := range wrapWords(opLine, width) {
			writeCenter(&b, line, width)
		}
	}
	if headerSub != "" {
		for _, line := range wrapWords(headerSub, width) {
			writeCenter(&b, line, width)
		}
	}
	if tpl.TINLine != "" {
		for _, line := range wrapWords(tpl.TINLine, width) {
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

	// 2. Terminal & Document Control Block (SN, MIN, PTU #, SI)
	hasTermBlock := tpl.SerialNumber != "" || tpl.MINNumber != "" || tpl.PTUNumber != ""
	if hasTermBlock {
		b.WriteString("\n")
		if tpl.SerialNumber != "" {
			sn := tpl.SerialNumber
			if !strings.HasPrefix(strings.ToUpper(sn), "SN:") {
				sn = "SN:" + sn
			}
			for _, line := range wrapWords(sn, width) {
				writeCenter(&b, line, width)
			}
		}
		if tpl.MINNumber != "" {
			mn := tpl.MINNumber
			if !strings.HasPrefix(strings.ToUpper(mn), "MIN:") {
				mn = "MIN:" + mn
			}
			for _, line := range wrapWords(mn, width) {
				writeCenter(&b, line, width)
			}
		}
		if tpl.PTUNumber != "" {
			ptu := tpl.PTUNumber
			if !strings.HasPrefix(strings.ToUpper(ptu), "PTU") {
				ptu = "PTU #: " + ptu
			}
			for _, line := range wrapWords(ptu, width) {
				writeCenter(&b, line, width)
			}
		}
	}
	if tpl.ShowTrxDetails {
		writeKV(&b, "SI:", siNumber, width)
	}

	b.WriteString(eq + "\n")

	// 3. Optional Drive-Thru Operational Header Lines
	hasDriveThruMeta := false
	if tpl.ShowQueueLane {
		val := order.QueueNumber
		if order.Lane != "" {
			val += " (" + order.Lane + ")"
		}
		writeKV(&b, "Queue:", val, width)
		hasDriveThruMeta = true
	}
	if order.ClaimCode != "" {
		writeKV(&b, "Claim:", order.ClaimCode, width)
		hasDriveThruMeta = true
	}
	if tpl.ShowCustomer && order.CustomerName != "" {
		writeKV(&b, "Customer:", truncate(order.CustomerName, maxInt(8, width-10)), width)
		hasDriveThruMeta = true
	}
	if tpl.ShowCustomer && order.PickupSlot != "" && order.Source == domain.SourcePreorder {
		writeKV(&b, "Pickup:", order.PickupSlot, width)
		hasDriveThruMeta = true
	}
	if tpl.ShowVehicle && order.VehicleTag != "" {
		writeKV(&b, "Vehicle:", truncate(order.VehicleTag, maxInt(8, width-9)), width)
		hasDriveThruMeta = true
	}
	if tpl.ShowOrderID {
		writeKV(&b, "Order #:", fmt.Sprintf("%d", order.ID), width)
		hasDriveThruMeta = true
	}
	if tpl.ShowStatus {
		writeKV(&b, "Status:", string(order.Status)+"/"+string(order.PaymentStatus), width)
		hasDriveThruMeta = true
	}
	if tpl.ShowTime && order.CreatedAt != "" {
		writeKV(&b, "Time:", formatCompactReceiptTime(order.CreatedAt), width)
		hasDriveThruMeta = true
	}
	if hasDriveThruMeta {
		b.WriteString(sep + "\n")
	}

	// 4. Item Lines (Reference supermarket columns + total Items Purchased count)
	vatFlag := ""
	if order.TaxRateBps > 0 {
		vatFlag = "V"
	}
	var itemCount int64
	for _, it := range order.Items {
		if !it.Weighted && it.QtyMilli%1000 == 0 && it.QtyMilli > 0 {
			itemCount += it.QtyMilli / 1000
		} else {
			itemCount++
		}
		right := cfg.CurrencySymbol + FormatCentsPlain(it.LineTotalCents) + vatFlag
		if tpl.ShowUnitPrice {
			// Crisp 2-line detail guarantees zero truncation on 32-col 58mm RP21 rolls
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
	writeKV(&b, "Items Purchased:", fmt.Sprintf("%d", itemCount), width)
	writeKV(&b, "Sub Total:", cfg.CurrencySymbol+FormatCentsPlain(order.SubtotalCents), width)
	if order.DiscountCents > 0 {
		writeKV(&b, "Discount:", "-"+cfg.CurrencySymbol+FormatCentsPlain(order.DiscountCents), width)
	}
	if order.TaxCents > 0 {
		writeKV(&b, fmt.Sprintf("Tax (%.2f%%):", float64(order.TaxRateBps)/100.0), cfg.CurrencySymbol+FormatCentsPlain(order.TaxCents), width)
	}
	b.WriteString(eq + "\n")
	writeKV(&b, "TOTAL:", cfg.CurrencySymbol+FormatCentsPlain(order.TotalCents), width)
	if tpl.ShowPayment && order.PaymentStatus == domain.PaymentPaid {
		payLabel := "Cash:"
		if order.PaymentMethod != "" && !strings.EqualFold(order.PaymentMethod, domain.MethodCash) {
			payLabel = "Paid (" + order.PaymentMethod + "):"
		}
		writeKV(&b, payLabel, cfg.CurrencySymbol+FormatCentsPlain(order.AmountTenderedCents), width)
		if order.ChangeCents > 0 {
			writeKV(&b, "Change:", cfg.CurrencySymbol+FormatCentsPlain(order.ChangeCents), width)
		}
		if order.PaymentRef != "" {
			writeKV(&b, "Ref:", truncate(order.PaymentRef, maxInt(8, width-5)), width)
		}
	}
	if order.VoidReason != "" {
		b.WriteString(sep + "\n")
		b.WriteString("VOID: " + truncate(order.VoidReason, maxInt(8, width-6)) + "\n")
	}

	// 5. Customer Info Fill-In Lines (NAME / TIN / ADDRESS)
	if tpl.ShowCustomerBlank {
		lineLen := maxInt(8, width-9)
		blankRule := strings.Repeat("_", lineLen)
		b.WriteString("\n")
		writeKV(&b, "NAME:", blankRule, width)
		writeKV(&b, "TIN:", blankRule, width)
		writeKV(&b, "ADDRESS:", blankRule, width)
	}

	// 6. VAT Breakdown Block (Exact integer centavos — zero floating-point drift)
	if tpl.ShowVATBreakdown {
		var vatableCents, vatAmtCents, vatExemptCents int64
		if order.TaxRateBps > 0 {
			vatableCents = order.SubtotalCents - order.DiscountCents
			if vatableCents < 0 {
				vatableCents = 0
			}
			vatAmtCents = order.TaxCents
		} else {
			vatExemptCents = order.TotalCents
		}
		b.WriteString("\n")
		writeKV(&b, "VATABLE SALES", FormatCentsPlain(vatableCents), width)
		writeKV(&b, "VAT AMOUNT", FormatCentsPlain(vatAmtCents), width)
		writeKV(&b, "VAT EXEMPT SALE", FormatCentsPlain(vatExemptCents), width)
		writeKV(&b, "ZERO RATED", FormatCentsPlain(0), width)
	}

	// 7. Cashier (from Shift Opening) & Bagger/Checker Block
	if tpl.ShowCashier {
		cashierName := strings.TrimSpace(meta.CashierName)
		if cashierName == "" {
			cashierName = "Cashier"
		}
		baggerName := strings.TrimSpace(meta.BaggerName)
		if baggerName == "" {
			baggerName = strings.TrimSpace(order.AssignedPacker)
		}
		b.WriteString("\n")
		writeKV(&b, "Cashier:", truncate(cashierName, maxInt(8, width-9)), width)
		if baggerName != "" {
			writeKV(&b, "Bagger/Checker:", truncate(baggerName, maxInt(6, width-16)), width)
		} else {
			writeKV(&b, "Bagger/Checker:", strings.Repeat("_", maxInt(6, width-16)), width)
		}
	}

	// 8. Transaction Reference, PHT Date/Time & Repeated SI Line
	if tpl.ShowTrxDetails {
		b.WriteString("\n")
		writeKV(&b, "Trx:", controlCode, width)
		if order.CreatedAt != "" {
			b.WriteString(truncate(formatReferenceReceiptTime(order.CreatedAt), width) + "\n")
		}
		writeKV(&b, "SI:", siNumber, width)
	}

	// 9. Optional Provider / System Accreditation Info Block
	if tpl.ProviderBlock != "" {
		b.WriteString(eq + "\n")
		for _, rawLine := range strings.Split(tpl.ProviderBlock, "\n") {
			rawLine = strings.TrimSpace(rawLine)
			if rawLine == "" {
				continue
			}
			for _, line := range wrapWords(rawLine, width) {
				writeCenter(&b, line, width)
			}
		}
	}

	// 10. Footer Statement
	footerMain := tpl.FooterText
	if footerMain == "" {
		footerMain = cfg.ReceiptFooter
	}
	if footerMain != "" || tpl.FooterExtra != "" {
		b.WriteString(eq + "\n")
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
		b.WriteString(eq + "\n")
	}

	// 11. Control Barcode Header (SALE / VOID) + fallback human-readable control code
	if tpl.ShowBarcode {
		docKind := "SALE"
		if order.Status == domain.StatusVoided || order.Status == domain.StatusCancelled {
			docKind = string(order.Status)
		}
		b.WriteString(docKind + "\n")
		if !meta.SuppressTextBarcodeCode {
			writeCenter(&b, "*"+controlCode+"*", width)
		}
	}
	return b.String()
}

// FormatPackingSlipTextWithMeta renders a Packing Section copy with repeating
// PACKING SECTION watermark banners, item checkboxes, and control barcode (no prices/VAT).
func FormatPackingSlipTextWithMeta(order domain.Order, cfg domain.Settings, width int, meta ReceiptMeta) string {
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
	siNumber := domain.FormatSINumber(order.ID, tpl)
	controlCode := domain.ComputeOrderControlCode(order, tpl)
	storeName := tpl.HeaderTitle
	if storeName == "" {
		storeName = cfg.StoreName
	}

	var b strings.Builder
	b.WriteString(eq + "\n")
	writeCenter(&b, "*** PACKING SECTION COPY ***", width)
	writeCenter(&b, "INTERNAL PACKING SLIP ONLY", width)
	b.WriteString(eq + "\n")
	if storeName != "" {
		writeCenter(&b, storeName, width)
	}
	writeKV(&b, "QUEUE: "+order.QueueNumber, "["+order.Lane+"]", width)
	if strings.TrimSpace(order.VehicleTag) != "" {
		writeKV(&b, "VEHICLE:", truncate(order.VehicleTag, width-9), width)
	}
	if strings.TrimSpace(order.CustomerName) != "" {
		writeKV(&b, "CUSTOMER:", truncate(order.CustomerName, width-10), width)
	}
	if strings.TrimSpace(order.ClaimCode) != "" {
		writeKV(&b, "CLAIM:", order.ClaimCode, width)
	}
	writeKV(&b, "SI: "+siNumber, formatCompactReceiptTime(order.CreatedAt), width)
	if strings.TrimSpace(meta.CashierName) != "" {
		writeKV(&b, "Cashier:", truncate(meta.CashierName, width-9), width)
	}
	packer := strings.TrimSpace(order.AssignedPacker)
	if packer == "" {
		packer = strings.TrimSpace(meta.BaggerName)
	}
	if packer != "" {
		writeKV(&b, "Packer:", truncate(packer, width-8), width)
	}
	if strings.TrimSpace(order.Notes) != "" {
		for _, line := range wrapWords("NOTE: "+order.Notes, width) {
			b.WriteString(line + "\n")
		}
	}

	b.WriteString(sep + "\n")
	writeCenter(&b, "--- PACKING SECTION ---", width)
	b.WriteString(sep + "\n")

	for _, it := range order.Items {
		qty := fmt.Sprintf("%s %s", FormatMilliTrim(it.QtyMilli), it.Unit)
		tag := ""
		if it.Weighted {
			tag = " [WEIGH]"
		}
		line := fmt.Sprintf("[ ] %s  %s%s", qty, it.ProductName, tag)
		for idx, wrapped := range wrapWords(line, width) {
			if idx == 0 {
				b.WriteString(wrapped + "\n")
			} else {
				b.WriteString("    " + truncate(wrapped, maxInt(4, width-4)) + "\n")
			}
		}
		if strings.TrimSpace(it.SKU) != "" {
			b.WriteString("    SKU: " + truncate(it.SKU, maxInt(4, width-9)) + "\n")
		}
		if strings.TrimSpace(it.Notes) != "" {
			for _, nLine := range wrapWords("Note: "+it.Notes, maxInt(8, width-4)) {
				b.WriteString("    " + nLine + "\n")
			}
		}
	}

	b.WriteString(sep + "\n")
	writeKV(&b, "Items to Pack:", fmt.Sprintf("%d", len(order.Items)), width)
	writeKV(&b, "Payment:", string(order.PaymentStatus), width)
	b.WriteString("\n")
	writeCenter(&b, "PACKING SECTION COPY", width)
	if tpl.ShowBarcode && controlCode != "" && !meta.SuppressTextBarcodeCode {
		writeCenter(&b, controlCode, width)
	}
	b.WriteString(eq + "\n")
	writeCenter(&b, "*** PACKING SECTION COPY ***", width)
	b.WriteString(eq + "\n")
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

func formatReferenceReceiptTime(raw string) string {
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t, err = time.Parse(time.RFC3339, raw)
	}
	if err != nil {
		return truncate(raw, 22)
	}
	// Reference receipt date/time format in PHT: "25/12/2026, 04:05 PM"
	pht := time.FixedZone("PHT", 8*3600)
	return t.In(pht).Format("02/01/2006, 03:04 PM")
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

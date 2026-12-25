package hardware

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/interop"
)

// Hardware — Pure-Go ESC/POS Thermal Receipt & RJ11 Cash Drawer Encoder
// Generates standard Epson ESC/POS raw byte sequences for 80mm (42-col) and 58mm (32-col)
// thermal printers with zero native C dependencies.
var (
	escInit             = []byte{0x1B, 0x40}                   // ESC @ — Initialize printer
	escLeftMarginZero   = []byte{0x1D, 0x4C, 0x00, 0x00}       // GS L 0 0 — Zero left margin (maximize printable width)
	escPrintWidth58mm   = []byte{0x1D, 0x57, 0x80, 0x01}       // GS W 384 — Full 48mm (384-dot) RP21 58mm print head
	escPrintWidth80mm   = []byte{0x1D, 0x57, 0x40, 0x02}       // GS W 576 — Full 72mm (576-dot) 80mm print head
	escLineSpaceCompact = []byte{0x1B, 0x33, 0x1A}             // ESC 3 26 — Compact 26-dot vertical line pitch
	escAlignLeft        = []byte{0x1B, 0x61, 0x00}             // ESC a 0 — Left align
	escAlignCenter      = []byte{0x1B, 0x61, 0x01}             // ESC a 1 — Center align
	escBoldOn           = []byte{0x1B, 0x45, 0x01}             // ESC E 1 — Bold on
	escBoldOff          = []byte{0x1B, 0x45, 0x00}             // ESC E 0 — Bold off
	escDoubleHeightOn   = []byte{0x1D, 0x21, 0x01}             // GS ! 0x01 — Double height (crisp on 58mm without wrap)
	escDoubleSizeOn     = []byte{0x1D, 0x21, 0x11}             // GS ! 0x11 — Double width + height
	escNormalSize       = []byte{0x1D, 0x21, 0x00}             // GS ! 0x00 — Normal font size
	escReverseOn        = []byte{0x1D, 0x42, 0x01}             // GS B 1 — White-on-black inverted watermark banner
	escReverseOff       = []byte{0x1D, 0x42, 0x00}             // GS B 0 — Normal black-on-white text
	escFeed1cm          = []byte{0x1B, 0x4A, 0x50}             // ESC J 80 — Exact 10mm (1cm at 203 dpi) feed below last entry
	escPartialCut       = []byte{0x1D, 0x56, 0x42, 0x00}       // GS V 66 0 — Feed & partial cut (80mm auto-cutters)
	escDrawerKick       = []byte{0x1B, 0x70, 0x00, 0x19, 0xFA} // ESC p 0 25 250 — RJ11 drawer pin 2 pulse
)

// ErrBrowserPrintMode signals the API caller that no direct thermal printer is configured or auto-detected.
var ErrBrowserPrintMode = errors.New("No thermal printer configured or detected. Open Catalog -> Hardware to pick your USB/Bluetooth printer, or use Browser Print.")

var virtualPrinterKeywords = []string{
	"microsoft print to pdf",
	"microsoft xps",
	"onenote",
	"fax",
	"send to",
	"adobe pdf",
	"foxit",
	"cutepdf",
	"anydesk",
	"primopdf",
	"pdfcreator",
}

var thermalPrinterKeywords = []string{
	"rp21",
	"xprinter",
	"xp-58",
	"xp-80",
	"xp58",
	"xp80",
	"pos-58",
	"pos58",
	"pos-80",
	"pos80",
	"58mm",
	"80mm",
	"thermal",
	"receipt",
	"epson",
	"tm-",
	"star ",
	"bixolon",
	"rongta",
	"gprinter",
	"munbyn",
	"zywell",
	"hoin",
	"goojprt",
	"pt-210",
	"mtp-",
}

func isVirtualPrinter(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return true
	}
	for _, kw := range virtualPrinterKeywords {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func isThermalPrinterName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" || isVirtualPrinter(low) {
		return false
	}
	for _, kw := range thermalPrinterKeywords {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// SelectAutoThermalPrinter picks the best installed physical thermal printer on Windows
// (e.g., Xprinter XP-80, RP21, POS-58) while ignoring virtual PDF/XPS/Fax queues.
func SelectAutoThermalPrinter(printers []string, defaultPrinter string) string {
	def := strings.TrimSpace(defaultPrinter)
	if isThermalPrinterName(def) {
		return def
	}
	for _, p := range printers {
		if isThermalPrinterName(p) {
			return strings.TrimSpace(p)
		}
	}
	if def != "" && !isVirtualPrinter(def) {
		return def
	}
	for _, p := range printers {
		if !isVirtualPrinter(p) {
			return strings.TrimSpace(p)
		}
	}
	return ""
}

func resolveDirectPrinter(hwCfg Config) (Config, bool, error) {
	if hwCfg.PrinterMode != PrinterModeBrowser {
		return hwCfg, false, nil
	}
	autoTarget := SelectAutoThermalPrinter(listSystemPrinters(), getDefaultSystemPrinter())
	if autoTarget == "" {
		return hwCfg, false, ErrBrowserPrintMode
	}
	resolved := hwCfg
	resolved.PrinterMode = PrinterModeWinSpool
	resolved.PrinterTarget = autoTarget
	return resolved, true, nil
}

// EncodeOrderESCPOS encodes a drive-thru order receipt as raw ESC/POS bytes.
func EncodeOrderESCPOS(order domain.Order, cfg domain.Settings, width int, kickDrawer bool) []byte {
	return EncodeOrderESCPOSWithMeta(order, cfg, width, kickDrawer, interop.ReceiptMeta{})
}

// EncodeOrderESCPOSWithMeta encodes a receipt with active shift Cashier/Bagger metadata
// and native hardware ESC/POS Code128 1D control barcode at the bottom.
func EncodeOrderESCPOSWithMeta(order domain.Order, cfg domain.Settings, width int, kickDrawer bool, meta interop.ReceiptMeta) []byte {
	tpl := domain.DefaultReceiptTemplate()
	if cfg.ReceiptTemplate != nil {
		tpl = cfg.ReceiptTemplate.Normalize()
	}
	feedLines := tpl.FeedLines
	if width <= 0 {
		width = tpl.PaperWidth
	}
	if width < 24 || width > 64 {
		width = DefaultPrinterWidthCols
	}
	// Replace UTF-8 peso sign with ASCII currency for universal ESC/POS thermal firmware safety.
	// Use compact "P" on 58mm (32-col) rolls like RP21 so item lines never wrap; "PHP " on 80mm.
	asciiCfg := cfg
	if asciiCfg.CurrencySymbol == "₱" {
		if width <= 34 {
			asciiCfg.CurrencySymbol = "P"
		} else {
			asciiCfg.CurrencySymbol = "PHP "
		}
	}
	barcodeCode := ""
	if tpl.ShowBarcode {
		barcodeCode = domain.ComputeOrderControlCode(order, tpl)
		meta.SuppressTextBarcodeCode = true
	}
	body := interop.FormatReceiptTextWithMeta(order, asciiCfg, width, meta)
	return EncodeCustomTextESCPOSWithBarcode(order.QueueNumber, body, barcodeCode, width, kickDrawer, feedLines)
}

// EncodeCustomTextESCPOS encodes operator-customized receipt text as raw ESC/POS bytes
// with zero left margin, full 48mm (384-dot) / 72mm (576-dot) head width, compact vertical
// line pitch, and configurable trailing feed lines (0..6) to maximize paper efficiency.
func EncodeCustomTextESCPOS(queueNumber, text string, width int, kickDrawer bool, feedLines int) []byte {
	return EncodeCustomTextESCPOSWithBarcode(queueNumber, text, "", width, kickDrawer, feedLines)
}

// EncodeCustomTextESCPOSWithBarcode appends an optional native ESC/POS Code128 1D control barcode
// (GS h / GS w / GS H / GS f / GS k 73) centered at the bottom above the 1cm tear-off feed.
func EncodeCustomTextESCPOSWithBarcode(queueNumber, text, barcodeCode string, width int, kickDrawer bool, feedLines int) []byte {
	if width < 24 || width > 64 {
		width = DefaultPrinterWidthCols
	}
	if feedLines < 0 || feedLines > 6 {
		feedLines = 2
	}
	is58 := width <= 34

	var buf bytes.Buffer
	buf.Write(escInit)
	buf.Write(escLeftMarginZero)
	if is58 {
		buf.Write(escPrintWidth58mm)
	} else {
		buf.Write(escPrintWidth80mm)
	}
	buf.Write(escLineSpaceCompact)

	if strings.TrimSpace(queueNumber) != "" {
		buf.Write(escAlignCenter)
		buf.Write(escBoldOn)
		if is58 {
			buf.Write(escDoubleHeightOn)
		} else {
			buf.Write(escDoubleSizeOn)
		}
		buf.WriteString(sanitizeESCPOSWidth(strings.TrimSpace(queueNumber), width) + "\n")
		buf.Write(escNormalSize)
		buf.Write(escBoldOff)
	}
	buf.Write(escAlignLeft)
	cleanBody := strings.TrimRight(text, "\r\n")
	if cleanBody != "" {
		buf.WriteString(sanitizeESCPOSWidth(cleanBody, width) + "\n")
	}

	// Native hardware 1D Code128 control barcode (scannable on 58mm RP21 & 80mm thermal heads)
	cleanCode := strings.TrimSpace(barcodeCode)
	if cleanCode != "" && len(cleanCode) <= 32 {
		buf.Write(escAlignCenter)
		buf.Write([]byte{0x1D, 0x68, 0x38}) // GS h 56 — Bar height 56 dots (~7mm)
		buf.Write([]byte{0x1D, 0x77, 0x02}) // GS w 2  — Narrow module width 2 dots (fits 48mm head cleanly)
		buf.Write([]byte{0x1D, 0x48, 0x02}) // GS H 2  — Print HRI human-readable text below bars
		buf.Write([]byte{0x1D, 0x66, 0x01}) // GS f 1  — Compact Font B for HRI
		payload := "{B" + cleanCode
		buf.Write([]byte{0x1D, 0x6B, 0x49, byte(len(payload))}) // GS k 73 (Code128)
		buf.WriteString(payload)
		buf.WriteByte('\n')
		buf.Write(escAlignLeft)
	}

	// Guaranteed 1cm (10mm = 80 dots at 203 dpi) space below the receipt's last entry
	// for clean manual tear-off on RP21 58mm rolls, plus any extra configured feed lines.
	buf.Write(escFeed1cm)
	if feedLines > 0 {
		buf.WriteString(strings.Repeat("\n", feedLines))
	}
	// Only emit partial-cut command on 80mm auto-cutter rolls; 58mm manual tear-bar printers
	// like RP21 treat GS V 66 0 as an extra blank paper advance.
	if !is58 {
		buf.Write(escPartialCut)
	}
	if kickDrawer {
		buf.Write(escDrawerKick)
	}
	return buf.Bytes()
}

// EncodePackingSlipESCPOSWithMeta encodes a Packing Section thermal slip with an inverted
// bold "PACKING SECTION COPY" watermark banner, item checklist, 1D barcode, and 1cm feed.
func EncodePackingSlipESCPOSWithMeta(order domain.Order, cfg domain.Settings, width int, meta interop.ReceiptMeta) []byte {
	tpl := domain.DefaultReceiptTemplate()
	if cfg.ReceiptTemplate != nil {
		tpl = cfg.ReceiptTemplate.Normalize()
	}
	if width <= 0 {
		width = tpl.PaperWidth
	}
	if width < 24 || width > 64 {
		width = DefaultPrinterWidthCols
	}
	is58 := width <= 34
	metaCopy := meta
	metaCopy.SuppressTextBarcodeCode = true
	body := interop.FormatPackingSlipTextWithMeta(order, cfg, width, metaCopy)
	controlCode := ""
	if tpl.ShowBarcode {
		controlCode = domain.ComputeOrderControlCode(order, tpl)
	}

	var buf bytes.Buffer
	buf.Write(escInit)
	buf.Write(escLeftMarginZero)
	if is58 {
		buf.Write(escPrintWidth58mm)
	} else {
		buf.Write(escPrintWidth80mm)
	}
	buf.Write(escLineSpaceCompact)

	// High-visibility inverted white-on-black PACKING SECTION watermark header
	buf.Write(escAlignCenter)
	buf.Write(escBoldOn)
	buf.Write(escReverseOn)
	buf.Write(escDoubleHeightOn)
	buf.WriteString("  PACKING SECTION COPY  \n")
	buf.Write(escNormalSize)
	buf.Write(escReverseOff)
	buf.Write(escBoldOff)
	buf.Write(escAlignLeft)

	cleanBody := strings.TrimRight(body, "\r\n")
	if cleanBody != "" {
		buf.WriteString(sanitizeESCPOSWidth(cleanBody, width) + "\n")
	}

	if controlCode != "" && len(controlCode) <= 32 {
		buf.Write(escAlignCenter)
		buf.Write([]byte{0x1D, 0x68, 0x38})
		buf.Write([]byte{0x1D, 0x77, 0x02})
		buf.Write([]byte{0x1D, 0x48, 0x02})
		buf.Write([]byte{0x1D, 0x66, 0x01})
		payload := "{B" + controlCode
		buf.Write([]byte{0x1D, 0x6B, 0x49, byte(len(payload))})
		buf.WriteString(payload)
		buf.WriteByte('\n')
		buf.Write(escAlignLeft)
	}

	// Bottom inverted PACKING SECTION watermark + 1cm tear-off feed
	buf.Write(escAlignCenter)
	buf.Write(escBoldOn)
	buf.Write(escReverseOn)
	buf.WriteString("  PACKING SECTION ONLY  \n")
	buf.Write(escReverseOff)
	buf.Write(escBoldOff)
	buf.Write(escAlignLeft)

	buf.Write(escFeed1cm)
	if tpl.FeedLines > 0 {
		buf.WriteString(strings.Repeat("\n", tpl.FeedLines))
	}
	if !is58 {
		buf.Write(escPartialCut)
	}
	return buf.Bytes()
}

// EncodeSyncedReceiptsESCPOSWithMeta encodes Cashier receipt ("cashier"), Packing Section
// watermark copy ("packing"), or both back-to-back in one synced thermal print job ("both").
func EncodeSyncedReceiptsESCPOSWithMeta(order domain.Order, cfg domain.Settings, width int, kickDrawer bool, copyMode string, meta interop.ReceiptMeta) []byte {
	switch strings.ToLower(strings.TrimSpace(copyMode)) {
	case "packing":
		return EncodePackingSlipESCPOSWithMeta(order, cfg, width, meta)
	case "both":
		var buf bytes.Buffer
		buf.Write(EncodeOrderESCPOSWithMeta(order, cfg, width, kickDrawer, meta))
		buf.Write(EncodePackingSlipESCPOSWithMeta(order, cfg, width, meta))
		return buf.Bytes()
	default:
		return EncodeOrderESCPOSWithMeta(order, cfg, width, kickDrawer, meta)
	}
}

// EncodeTestTicketESCPOS generates a deterministic printer alignment & tear/cutter test ticket.
func EncodeTestTicketESCPOS(cfg domain.Settings, width int, kickDrawer bool) []byte {
	feedLines := 2
	if cfg.ReceiptTemplate != nil {
		feedLines = cfg.ReceiptTemplate.Normalize().FeedLines
	}
	if width < 24 || width > 64 {
		width = DefaultPrinterWidthCols
	}
	is58 := width <= 34
	sep := strings.Repeat("=", width)
	ruler := strings.Repeat("1234567890", (width/10)+1)[:width]

	var buf bytes.Buffer
	buf.Write(escInit)
	buf.Write(escLeftMarginZero)
	if is58 {
		buf.Write(escPrintWidth58mm)
	} else {
		buf.Write(escPrintWidth80mm)
	}
	buf.Write(escLineSpaceCompact)
	buf.Write(escAlignCenter)
	buf.Write(escBoldOn)
	if is58 {
		buf.Write(escDoubleHeightOn)
	} else {
		buf.Write(escDoubleSizeOn)
	}
	buf.WriteString("AGRI DRIVE THRU\n")
	buf.Write(escNormalSize)
	buf.Write(escBoldOff)
	buf.WriteString("PRINTER TEST\n")
	buf.WriteString(sanitizeESCPOSWidth(cfg.StoreName, width) + "\n")
	buf.Write(escAlignLeft)
	buf.WriteString(sep + "\n")
	buf.WriteString(fmt.Sprintf("Paper: %s (%d cols)\n", paperLabel(width), width))
	buf.WriteString(fmt.Sprintf("Time:  %s\n", time.Now().UTC().Format("2006-01-02 15:04Z")))
	buf.WriteString("Ruler:\n")
	buf.WriteString(ruler + "\n")
	buf.WriteString(sep + "\n")
	buf.WriteString("ESC/POS Alignment OK\n")
	buf.Write(escFeed1cm)
	if feedLines > 0 {
		buf.WriteString(strings.Repeat("\n", feedLines))
	}
	if !is58 {
		buf.Write(escPartialCut)
	}
	if kickDrawer {
		buf.Write(escDrawerKick)
	}
	return buf.Bytes()
}

// EncodeDrawerKickESCPOS returns the raw RJ11 cash drawer pulse sequence.
func EncodeDrawerKickESCPOS() []byte {
	out := make([]byte, len(escDrawerKick))
	copy(out, escDrawerKick)
	return out
}

// PrintReceipt dispatches an ESC/POS receipt directly to the configured or auto-detected printer.
func (m *Manager) PrintReceipt(ctx context.Context, order domain.Order, cfg domain.Settings, kickDrawer bool) (int, error) {
	n, _, _, err := m.PrintReceiptDetailed(ctx, order, cfg, 0, kickDrawer)
	return n, err
}

// PrintReceiptWithWidth dispatches an ESC/POS receipt with an optional column width override.
func (m *Manager) PrintReceiptWithWidth(ctx context.Context, order domain.Order, cfg domain.Settings, widthOverride int, kickDrawer bool) (int, error) {
	n, _, _, err := m.PrintReceiptDetailed(ctx, order, cfg, widthOverride, kickDrawer)
	return n, err
}

// PrintReceiptDetailed dispatches an ESC/POS receipt and reports the resolved target printer.
func (m *Manager) PrintReceiptDetailed(ctx context.Context, order domain.Order, cfg domain.Settings, widthOverride int, kickDrawer bool) (int, string, bool, error) {
	return m.PrintReceiptDetailedWithMeta(ctx, order, cfg, widthOverride, kickDrawer, interop.ReceiptMeta{})
}

// PrintReceiptDetailedWithMeta dispatches an ESC/POS receipt with Cashier/Bagger shift metadata and 1D barcode.
func (m *Manager) PrintReceiptDetailedWithMeta(ctx context.Context, order domain.Order, cfg domain.Settings, widthOverride int, kickDrawer bool, meta interop.ReceiptMeta) (int, string, bool, error) {
	return m.PrintReceiptCopyDetailedWithMeta(ctx, order, cfg, widthOverride, kickDrawer, "cashier", meta)
}

// PrintReceiptCopyDetailedWithMeta dispatches Cashier ("cashier"), Packing Section Watermark
// ("packing"), or Synced Cashier + Packing ("both") ESC/POS receipts in one thermal job.
func (m *Manager) PrintReceiptCopyDetailedWithMeta(ctx context.Context, order domain.Order, cfg domain.Settings, widthOverride int, kickDrawer bool, copyMode string, meta interop.ReceiptMeta) (int, string, bool, error) {
	resolved, autoDetected, err := resolveDirectPrinter(m.GetConfig())
	if err != nil {
		return 0, "", false, err
	}
	width := widthOverride
	if width <= 0 {
		if cfg.ReceiptTemplate != nil && cfg.ReceiptTemplate.PaperWidth > 0 {
			width = cfg.ReceiptTemplate.Normalize().PaperWidth
		} else {
			width = resolved.PrinterWidth
		}
	}
	raw := EncodeSyncedReceiptsESCPOSWithMeta(order, cfg, width, kickDrawer && resolved.DrawerEnabled, copyMode, meta)
	n, err := m.writeRawPrinter(ctx, resolved, "Agri Drive Thru "+order.QueueNumber, raw)
	m.mu.Lock()
	if err != nil {
		m.printerLastError = err.Error()
	} else {
		m.printerLastError = ""
		m.lastPrintAt = m.nowFn().Format(time.RFC3339)
		if kickDrawer && resolved.DrawerEnabled {
			m.lastDrawerKickAt = m.lastPrintAt
		}
	}
	m.mu.Unlock()
	return n, resolved.PrinterTarget, autoDetected, err
}

// PrintCustomText dispatches an operator-edited receipt copy directly to the thermal printer.
func (m *Manager) PrintCustomText(ctx context.Context, queueNumber, text string, width int, kickDrawer bool, feedLines int) (int, error) {
	n, _, _, err := m.PrintCustomTextDetailed(ctx, queueNumber, text, width, kickDrawer, feedLines)
	return n, err
}

// PrintCustomTextDetailed dispatches an edited receipt copy and reports the resolved target printer.
func (m *Manager) PrintCustomTextDetailed(ctx context.Context, queueNumber, text string, width int, kickDrawer bool, feedLines int) (int, string, bool, error) {
	resolved, autoDetected, err := resolveDirectPrinter(m.GetConfig())
	if err != nil {
		return 0, "", false, err
	}
	if width <= 0 {
		width = resolved.PrinterWidth
	}
	raw := EncodeCustomTextESCPOS(queueNumber, text, width, kickDrawer && resolved.DrawerEnabled, feedLines)
	docTitle := "Agri Drive Thru Custom"
	if strings.TrimSpace(queueNumber) != "" {
		docTitle = "Agri Drive Thru " + strings.TrimSpace(queueNumber)
	}
	n, err := m.writeRawPrinter(ctx, resolved, docTitle, raw)
	m.mu.Lock()
	if err != nil {
		m.printerLastError = err.Error()
	} else {
		m.printerLastError = ""
		m.lastPrintAt = m.nowFn().Format(time.RFC3339)
		if kickDrawer && resolved.DrawerEnabled {
			m.lastDrawerKickAt = m.lastPrintAt
		}
	}
	m.mu.Unlock()
	return n, resolved.PrinterTarget, autoDetected, err
}

// PrintTestTicket prints an ESC/POS alignment/cutter test page.
func (m *Manager) PrintTestTicket(ctx context.Context, cfg domain.Settings, kickDrawer bool) (int, error) {
	resolved, _, err := resolveDirectPrinter(m.GetConfig())
	if err != nil {
		return 0, err
	}
	width := resolved.PrinterWidth
	if width <= 0 && cfg.ReceiptTemplate != nil {
		width = cfg.ReceiptTemplate.Normalize().PaperWidth
	}
	raw := EncodeTestTicketESCPOS(cfg, width, kickDrawer && resolved.DrawerEnabled)
	n, err := m.writeRawPrinter(ctx, resolved, "Agri Drive Thru Test", raw)
	m.mu.Lock()
	if err != nil {
		m.printerLastError = err.Error()
	} else {
		m.printerLastError = ""
		m.lastPrintAt = m.nowFn().Format(time.RFC3339)
	}
	m.mu.Unlock()
	return n, err
}

// KickDrawer fires an RJ11 cash drawer open pulse via the configured ESC/POS printer.
func (m *Manager) KickDrawer(ctx context.Context) error {
	hwCfg := m.GetConfig()
	if !hwCfg.DrawerEnabled {
		return errors.New("cash drawer kick is disabled in hardware settings (enable drawer_enabled first)")
	}
	resolved, _, err := resolveDirectPrinter(hwCfg)
	if err != nil {
		return err
	}
	_, err = m.writeRawPrinter(ctx, resolved, "Agri Drive Thru Drawer", EncodeDrawerKickESCPOS())
	m.mu.Lock()
	if err != nil {
		m.printerLastError = err.Error()
	} else {
		m.printerLastError = ""
		m.lastDrawerKickAt = m.nowFn().Format(time.RFC3339)
	}
	m.mu.Unlock()
	return err
}

func (m *Manager) writeRawPrinter(ctx context.Context, hwCfg Config, docName string, data []byte) (int, error) {
	switch hwCfg.PrinterMode {
	case PrinterModeTCP:
		addr := strings.TrimPrefix(hwCfg.PrinterTarget, "tcp://")
		if !strings.Contains(addr, ":") {
			addr += ":9100"
		}
		d := net.Dialer{Timeout: 4 * time.Second}
		conn, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return 0, fmt.Errorf("connect thermal printer %s: %w", addr, err)
		}
		defer conn.Close()
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		n, err := conn.Write(data)
		if err != nil {
			return n, fmt.Errorf("write thermal printer %s: %w", addr, err)
		}
		return n, nil

	case PrinterModeFile:
		path := strings.TrimPrefix(hwCfg.PrinterTarget, "file://")
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return 0, fmt.Errorf("open printer spool file %q: %w", path, err)
		}
		defer f.Close()
		n, err := f.Write(data)
		if err != nil {
			return n, fmt.Errorf("write printer spool file %q: %w", path, err)
		}
		return n, f.Sync()

	case PrinterModeSerial:
		return writeSerialRawPrinter(hwCfg.PrinterTarget, data)

	case PrinterModeWinSpool:
		return writeWindowsRawPrinter(hwCfg.PrinterTarget, docName, data)

	default:
		return 0, ErrBrowserPrintMode
	}
}

func paperLabel(width int) string {
	if width <= 34 {
		return "58mm"
	}
	return "80mm"
}

func sanitizeESCPOSWidth(s string, width int) string {
	pesoASCII := "PHP "
	if width <= 34 {
		pesoASCII = "P"
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteRune(r)
		case r >= 32 && r <= 126:
			b.WriteRune(r)
		case r == '₱':
			b.WriteString(pesoASCII)
		default:
			b.WriteByte('?')
		}
	}
	return b.String()
}

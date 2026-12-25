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
	escInit         = []byte{0x1B, 0x40}                   // ESC @ — Initialize printer
	escAlignLeft    = []byte{0x1B, 0x61, 0x00}             // ESC a 0 — Left align
	escAlignCenter  = []byte{0x1B, 0x61, 0x01}             // ESC a 1 — Center align
	escBoldOn       = []byte{0x1B, 0x45, 0x01}             // ESC E 1 — Bold on
	escBoldOff      = []byte{0x1B, 0x45, 0x00}             // ESC E 0 — Bold off
	escDoubleSizeOn = []byte{0x1D, 0x21, 0x11}             // GS ! 0x11 — Double width + height
	escNormalSize   = []byte{0x1D, 0x21, 0x00}             // GS ! 0x00 — Normal font size
	escPartialCut   = []byte{0x1D, 0x56, 0x42, 0x00}       // GS V 66 0 — Feed & partial cut
	escDrawerKick   = []byte{0x1B, 0x70, 0x00, 0x19, 0xFA} // ESC p 0 25 250 — RJ11 drawer pin 2 pulse
)

// ErrBrowserPrintMode signals the API caller that printer_mode is set to browser printing.
var ErrBrowserPrintMode = errors.New("printer_mode is browser; use browser Print dialog or configure winspool/tcp/file")

// EncodeOrderESCPOS encodes a drive-thru order receipt as raw ESC/POS bytes.
func EncodeOrderESCPOS(order domain.Order, cfg domain.Settings, width int, kickDrawer bool) []byte {
	if width < 28 || width > 64 {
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
	body := interop.FormatReceiptText(order, asciiCfg, width)

	var buf bytes.Buffer
	buf.Write(escInit)
	buf.Write(escAlignCenter)
	buf.Write(escBoldOn)
	buf.Write(escDoubleSizeOn)
	buf.WriteString(sanitizeESCPOS(order.QueueNumber) + "\n")
	buf.Write(escNormalSize)
	buf.Write(escBoldOff)
	buf.Write(escAlignLeft)
	buf.WriteString(sanitizeESCPOS(body))
	// 4 trailing line feeds clear manual tear bars cleanly on 58mm printers (RP21 / POS-58).
	buf.WriteString("\n\n\n\n")
	buf.Write(escPartialCut)
	if kickDrawer {
		buf.Write(escDrawerKick)
	}
	return buf.Bytes()
}

// EncodeTestTicketESCPOS generates a deterministic printer alignment & tear/cutter test ticket.
func EncodeTestTicketESCPOS(cfg domain.Settings, width int, kickDrawer bool) []byte {
	if width < 28 || width > 64 {
		width = DefaultPrinterWidthCols
	}
	sep := strings.Repeat("=", width)
	ruler := strings.Repeat("1234567890", (width/10)+1)[:width]

	var buf bytes.Buffer
	buf.Write(escInit)
	buf.Write(escAlignCenter)
	buf.Write(escBoldOn)
	buf.Write(escDoubleSizeOn)
	buf.WriteString("AGRI DRIVE THRU\n")
	buf.Write(escNormalSize)
	buf.Write(escBoldOff)
	buf.WriteString("PRINTER TEST\n")
	buf.WriteString(sanitizeESCPOS(cfg.StoreName) + "\n")
	buf.Write(escAlignLeft)
	buf.WriteString(sep + "\n")
	buf.WriteString(fmt.Sprintf("Paper: %s (%d cols)\n", paperLabel(width), width))
	buf.WriteString(fmt.Sprintf("Time:  %s\n", time.Now().UTC().Format("2006-01-02 15:04Z")))
	buf.WriteString("Ruler:\n")
	buf.WriteString(ruler + "\n")
	buf.WriteString(sep + "\n")
	buf.WriteString("ESC/POS Alignment OK\n\n\n\n")
	buf.Write(escPartialCut)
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

// PrintReceipt dispatches an ESC/POS receipt directly to the configured printer.
func (m *Manager) PrintReceipt(ctx context.Context, order domain.Order, cfg domain.Settings, kickDrawer bool) (int, error) {
	hwCfg := m.GetConfig()
	if hwCfg.PrinterMode == PrinterModeBrowser {
		return 0, ErrBrowserPrintMode
	}
	raw := EncodeOrderESCPOS(order, cfg, hwCfg.PrinterWidth, kickDrawer && hwCfg.DrawerEnabled)
	n, err := m.writeRawPrinter(ctx, hwCfg, "Agri Drive Thru "+order.QueueNumber, raw)
	m.mu.Lock()
	if err != nil {
		m.printerLastError = err.Error()
	} else {
		m.printerLastError = ""
		m.lastPrintAt = m.nowFn().Format(time.RFC3339)
		if kickDrawer && hwCfg.DrawerEnabled {
			m.lastDrawerKickAt = m.lastPrintAt
		}
	}
	m.mu.Unlock()
	return n, err
}

// PrintTestTicket prints an ESC/POS alignment/cutter test page.
func (m *Manager) PrintTestTicket(ctx context.Context, cfg domain.Settings, kickDrawer bool) (int, error) {
	hwCfg := m.GetConfig()
	if hwCfg.PrinterMode == PrinterModeBrowser {
		return 0, ErrBrowserPrintMode
	}
	raw := EncodeTestTicketESCPOS(cfg, hwCfg.PrinterWidth, kickDrawer && hwCfg.DrawerEnabled)
	n, err := m.writeRawPrinter(ctx, hwCfg, "Agri Drive Thru Test", raw)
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
	if hwCfg.PrinterMode == PrinterModeBrowser {
		return ErrBrowserPrintMode
	}
	_, err := m.writeRawPrinter(ctx, hwCfg, "Agri Drive Thru Drawer", EncodeDrawerKickESCPOS())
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

func sanitizeESCPOS(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteRune(r)
		case r >= 32 && r <= 126:
			b.WriteRune(r)
		case r == '₱':
			b.WriteString("PHP ")
		default:
			b.WriteByte('?')
		}
	}
	return b.String()
}

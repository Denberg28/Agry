package hardware

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
)

func TestConfigValidation(t *testing.T) {
	def := DefaultConfig()
	v, err := def.Validate()
	if err != nil {
		t.Fatalf("default config should validate: %v", err)
	}
	if v.PrinterMode != PrinterModeBrowser || v.ScaleMode != ScaleModeWedge || v.ScaleMaxAgeMs != 5000 {
		t.Fatalf("unexpected defaults: %+v", v)
	}

	if _, err := (Config{PrinterMode: PrinterModeTCP}).Validate(); err == nil {
		t.Fatalf("expected error when tcp printer_target is empty")
	}
	if _, err := (Config{PrinterMode: PrinterModeSerial}).Validate(); err == nil {
		t.Fatalf("expected error when serial printer_target is empty")
	}
	if vSer, err := (Config{PrinterMode: PrinterModeSerial, PrinterTarget: "COM5", PrinterWidth: 32}).Validate(); err != nil || vSer.PrinterMode != PrinterModeSerial || vSer.PrinterWidth != 32 {
		t.Fatalf("expected valid 58mm serial printer config, got %+v err=%v", vSer, err)
	}
	if _, err := (Config{ScaleMode: ScaleModeSerial}).Validate(); err == nil {
		t.Fatalf("expected error when serial scale_target is empty")
	}
	if _, err := (Config{PrinterMode: "bogus"}).Validate(); err == nil {
		t.Fatalf("expected error on unsupported printer_mode")
	}
	if _, err := (Config{ScaleMode: "bogus"}).Validate(); err == nil {
		t.Fatalf("expected error on unsupported scale_mode")
	}
}

func TestESCPOSReceiptAndTestTicketEncoding(t *testing.T) {
	cfg := domain.DefaultSettings()
	ord := domain.Order{
		ID:            12,
		QueueNumber:   "Q-012",
		Lane:          "Lane 1",
		VehicleTag:    "Blue Van",
		Status:        domain.StatusCompleted,
		PaymentStatus: domain.PaymentPaid,
		PaymentMethod: "CASH",
		SubtotalCents: 23500,
		TotalCents:    23500,
		CreatedAt:     "2026-12-22T06:00:00Z",
		Items: []domain.OrderItem{
			{
				SKU:            "TOM-KG",
				ProductName:    "Fresh Tomatoes",
				Unit:           "kg",
				QtyMilli:       2350,
				UnitPriceCents: 10000,
				LineTotalCents: 23500,
			},
		},
	}

	rawNoKick := EncodeOrderESCPOS(ord, cfg, 42, false)
	if !bytes.HasPrefix(rawNoKick, escInit) {
		t.Fatalf("expected ESC @ init prefix")
	}
	if !bytes.Contains(rawNoKick, []byte("Q-012")) {
		t.Fatalf("expected queue number in ESC/POS payload")
	}
	if bytes.Contains(rawNoKick, []byte("₱")) {
		t.Fatalf("raw UTF-8 peso glyph must be sanitized to ASCII for thermal firmware safety")
	}
	if !bytes.Contains(rawNoKick, []byte("PHP ")) {
		t.Fatalf("expected ASCII PHP currency in 80mm ESC/POS payload")
	}
	if !bytes.Contains(rawNoKick, escPartialCut) {
		t.Fatalf("expected partial cut sequence")
	}
	if bytes.Contains(rawNoKick, escDrawerKick) {
		t.Fatalf("did not expect drawer kick when kickDrawer=false")
	}

	raw58 := EncodeOrderESCPOS(ord, cfg, 32, true)
	if !bytes.Contains(raw58, escLeftMarginZero) || !bytes.Contains(raw58, escPrintWidth58mm) || !bytes.Contains(raw58, escLineSpaceCompact) || !bytes.Contains(raw58, escFeed1cm) {
		t.Fatalf("expected RP21 58mm zero-margin, 384-dot print width, compact line spacing, and 1cm ESC J 80 feed commands")
	}
	if !bytes.Contains(raw58, []byte("P235.00")) {
		t.Fatalf("expected compact P currency for 58mm thermal rolls (RP21)")
	}
	if bytes.Contains(raw58, escPartialCut) {
		t.Fatalf("did not expect 80mm partial-cut feed sequence on 58mm manual tear-bar rolls")
	}
	if !bytes.Contains(raw58, escDrawerKick) {
		t.Fatalf("expected RJ11 drawer kick sequence when kickDrawer=true")
	}

	testTicket := EncodeTestTicketESCPOS(cfg, 32, false)
	if !bytes.Contains(testTicket, []byte("AGRI DRIVE THRU")) || !bytes.Contains(testTicket, []byte("58mm")) {
		t.Fatalf("unexpected 58mm test ticket content")
	}
}

func TestSelectAutoThermalPrinter(t *testing.T) {
	// Only virtual Windows printers -> must return empty string (never spool ESC/POS to PDF/XPS)
	if got := SelectAutoThermalPrinter([]string{"Fax", "Microsoft Print to PDF", "Microsoft XPS Document Writer", "OneNote (Desktop)"}, "Microsoft Print to PDF"); got != "" {
		t.Fatalf("expected empty auto printer when only virtual printers exist, got %q", got)
	}
	// Xprinter XP-80 (used by RP21 on Windows) must be selected over virtual/office printers
	printers := []string{"Fax", "HP LaserJet Pro", "Microsoft Print to PDF", "Xprinter XP-80"}
	if got := SelectAutoThermalPrinter(printers, "Microsoft Print to PDF"); got != "Xprinter XP-80" {
		t.Fatalf("expected Xprinter XP-80, got %q", got)
	}
	// Explicit RP21 default printer wins immediately
	if got := SelectAutoThermalPrinter(printers, "RP21 58mm"); got != "RP21 58mm" {
		t.Fatalf("expected RP21 58mm, got %q", got)
	}
	// Fallback to non-virtual default printer when no thermal keyword matches
	if got := SelectAutoThermalPrinter([]string{"Microsoft Print to PDF", "Generic / Text Only"}, "Generic / Text Only"); got != "Generic / Text Only" {
		t.Fatalf("expected Generic / Text Only fallback, got %q", got)
	}
}

func TestTCPAndFileThermalPrintingAndDrawerKick(t *testing.T) {
	// 1. Live localhost TCP mock thermal printer (:9100 simulation)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock printer: %v", err)
	}
	defer ln.Close()

	received := make(chan []byte, 4)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			b, _ := io.ReadAll(conn)
			_ = conn.Close()
			received <- b
		}
	}()

	mgr := NewManager(Config{
		PrinterMode:   PrinterModeTCP,
		PrinterTarget: ln.Addr().String(),
		PrinterWidth:  42,
		DrawerEnabled: false,
		ScaleMode:     ScaleModeWedge,
	})

	// Drawer kick must fail when DrawerEnabled=false
	if err := mgr.KickDrawer(context.Background()); err == nil {
		t.Fatalf("expected error kicking drawer while disabled")
	}

	// Enable drawer and send test ticket + drawer kick over TCP
	if _, err := mgr.SetConfig(Config{
		PrinterMode:   PrinterModeTCP,
		PrinterTarget: ln.Addr().String(),
		PrinterWidth:  42,
		DrawerEnabled: true,
		ScaleMode:     ScaleModeWedge,
	}); err != nil {
		t.Fatalf("set tcp config: %v", err)
	}

	n, err := mgr.PrintTestTicket(context.Background(), domain.DefaultSettings(), false)
	if err != nil || n == 0 {
		t.Fatalf("PrintTestTicket tcp failed: n=%d err=%v", n, err)
	}
	gotTicket := <-received
	if !bytes.Contains(gotTicket, []byte("AGRI DRIVE THRU")) {
		t.Fatalf("mock TCP printer missing test ticket bytes")
	}

	if err := mgr.KickDrawer(context.Background()); err != nil {
		t.Fatalf("KickDrawer tcp failed: %v", err)
	}
	gotKick := <-received
	if !bytes.Equal(gotKick, escDrawerKick) {
		t.Fatalf("mock TCP printer drawer kick mismatch: got %x want %x", gotKick, escDrawerKick)
	}

	// 2. File spooler mode
	spoolPath := filepath.Join(t.TempDir(), "receipt.bin")
	if _, err := mgr.SetConfig(Config{
		PrinterMode:   PrinterModeFile,
		PrinterTarget: spoolPath,
		PrinterWidth:  32,
		DrawerEnabled: true,
		ScaleMode:     ScaleModeWedge,
	}); err != nil {
		t.Fatalf("set file config: %v", err)
	}
	ord := domain.Order{QueueNumber: "Q-099", TotalCents: 15000, CreatedAt: "2026-12-22T06:00:00Z"}
	if _, err := mgr.PrintReceipt(context.Background(), ord, domain.DefaultSettings(), true); err != nil {
		t.Fatalf("PrintReceipt file failed: %v", err)
	}
	rawFile, err := os.ReadFile(spoolPath)
	if err != nil {
		t.Fatalf("read spool file: %v", err)
	}
	if !bytes.Contains(rawFile, []byte("Q-099")) || !bytes.Contains(rawFile, escDrawerKick) {
		t.Fatalf("spool file missing order or drawer pulse")
	}
}

func TestScaleFrameParsingUnitsAndSafety(t *testing.T) {
	now := time.Date(2026, 12, 22, 6, 0, 0, 0, time.UTC)

	cases := []struct {
		name      string
		frame     string
		wantMilli int64
		wantStab  bool
		wantErr   bool
	}{
		{"stable kg", "ST,GS,+  2.350kg", 2350, true, false},
		{"unstable kg", "US,NT,+  1.200kg", 1200, false, false},
		{"grams to kg", "WT: 1250 g", 1250, true, false},
		{"pounds to kg", "ST,GS,   5.000 lb", 2268, true, false},
		{"overload error", "OL,GS,+ 99.999kg", 0, false, true},
		{"negative weight", "ST,GS,-  0.500kg", 0, false, true},
		{"zero weight", "ST,GS,+  0.000kg", 0, false, true},
		{"empty frame", "   ", 0, false, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, err := ParseScaleFrame(tc.frame, ScaleModeSerial, now, 5000)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for frame %q, got %+v", tc.frame, r)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tc.frame, err)
			}
			if r.WeightMilli != tc.wantMilli || r.Stable != tc.wantStab || r.Unit != "kg" || !r.Fresh {
				t.Fatalf("got %+v, want milli=%d stable=%v", r, tc.wantMilli, tc.wantStab)
			}
		})
	}
}

func TestScaleFreshnessWatchdogAndTCPFileReaders(t *testing.T) {
	base := time.Date(2026, 12, 22, 6, 0, 0, 0, time.UTC)
	cur := base

	mgr := NewManager(Config{
		PrinterMode:   PrinterModeBrowser,
		ScaleMode:     ScaleModeSimulator,
		ScaleMaxAgeMs: 5000,
	})
	mgr.SetClock(func() time.Time { return cur })

	if _, err := mgr.SimulateScaleFrame("ST,GS,+  3.125kg"); err != nil {
		t.Fatalf("simulate frame: %v", err)
	}

	// At t+4s -> still fresh
	cur = base.Add(4 * time.Second)
	r1, err := mgr.ReadScale(context.Background())
	if err != nil {
		t.Fatalf("read scale t+4s: %v", err)
	}
	if !r1.Fresh || r1.WeightMilli != 3125 || r1.AgeMs != 4000 {
		t.Fatalf("expected fresh 4000ms reading, got %+v", r1)
	}

	// At t+6s -> watchdog marks reading STALE
	cur = base.Add(6 * time.Second)
	r2, err := mgr.ReadScale(context.Background())
	if err != nil {
		t.Fatalf("read scale t+6s: %v", err)
	}
	if r2.Fresh || !strings.Contains(r2.StaleWarning, "stale") || r2.AgeMs != 6000 {
		t.Fatalf("expected stale reading at 6000ms, got %+v", r2)
	}

	// Mock TCP scale server
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock scale: %v", err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_, _ = conn.Write([]byte("ST,GS,+  4.250kg\r\n"))
		_ = conn.Close()
	}()

	if _, err := mgr.SetConfig(Config{
		PrinterMode:   PrinterModeBrowser,
		ScaleMode:     ScaleModeTCP,
		ScaleTarget:   ln.Addr().String(),
		ScaleMaxAgeMs: 5000,
	}); err != nil {
		t.Fatalf("set tcp scale: %v", err)
	}
	tcpRead, err := mgr.ReadScale(context.Background())
	if err != nil || tcpRead.WeightMilli != 4250 || !tcpRead.Stable || !tcpRead.Fresh {
		t.Fatalf("unexpected TCP scale read: %+v err=%v", tcpRead, err)
	}

	// File scale reader takes freshest (last non-empty) frame
	scaleFile := filepath.Join(t.TempDir(), "scale.txt")
	if err := os.WriteFile(scaleFile, []byte("ST,GS,+  1.000kg\nST,GS,+  2.750kg\n"), 0o600); err != nil {
		t.Fatalf("write scale file: %v", err)
	}
	if _, err := mgr.SetConfig(Config{
		PrinterMode:   PrinterModeBrowser,
		ScaleMode:     ScaleModeFile,
		ScaleTarget:   scaleFile,
		ScaleMaxAgeMs: 5000,
	}); err != nil {
		t.Fatalf("set file scale: %v", err)
	}
	fileRead, err := mgr.ReadScale(context.Background())
	if err != nil || fileRead.WeightMilli != 2750 {
		t.Fatalf("unexpected file scale read: %+v err=%v", fileRead, err)
	}
}

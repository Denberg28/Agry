package interop

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Denberg28/Agry/internal/domain"
)

func TestCatalogCSVRoundTripAndReceiptWidths(t *testing.T) {
	in := []domain.Product{
		{
			SKU:           "VEG-TOM",
			Name:          "Fresh Roma, Heirloom Tomatoes",
			Category:      "Vegetables",
			Unit:          "kg",
			PriceCents:    12550,
			Weighted:      true,
			StockMilli:    42750,
			LowStockMilli: 5000,
			Active:        true,
		},
	}

	var buf bytes.Buffer
	if err := WriteCatalogCSV(&buf, in); err != nil {
		t.Fatalf("write csv: %v", err)
	}
	parsed, err := ParseCatalogCSV(strings.NewReader(buf.String()))
	if err != nil {
		t.Fatalf("parse csv: %v", err)
	}
	if len(parsed) != 1 || parsed[0].PriceCents != 12550 || parsed[0].StockMilli != 42750 || parsed[0].Name != in[0].Name {
		t.Fatalf("round-trip mismatch: %+v", parsed)
	}

	ord := domain.Order{
		ID:                  7,
		QueueNumber:         "A-007",
		Lane:                "Lane 1",
		VehicleTag:          "Green Truck",
		Status:              domain.StatusCompleted,
		PaymentStatus:       domain.PaymentPaid,
		PaymentMethod:       domain.MethodCash,
		SubtotalCents:       25100,
		TotalCents:          25100,
		AmountTenderedCents: 30000,
		ChangeCents:         4900,
		CreatedAt:           "2026-12-14T06:00:00Z",
		Items: []domain.OrderItem{
			{
				ProductName:    "Fresh Roma Tomatoes",
				Unit:           "kg",
				UnitPriceCents: 12550,
				QtyMilli:       2000,
				LineTotalCents: 25100,
			},
		},
	}

	r58 := FormatReceiptText(ord, domain.DefaultSettings(), 32)
	if !strings.Contains(r58, "A-007") || !strings.Contains(r58, "49.00") {
		t.Fatalf("58mm receipt missing key fields:\n%s", r58)
	}
}

func TestOrdersCSVFormulaInjectionGuard(t *testing.T) {
	var buf bytes.Buffer
	err := WriteOrdersCSV(&buf, []domain.Order{
		{
			ID:           1,
			QueueNumber:  "A-001",
			BusinessDate: "2026-12-14",
			Lane:         "Lane 1",
			VehicleTag:   "=CMD|' /C calc'!A0",
			VoidReason:   "@SUM(1+1)",
			Status:       domain.StatusVoided,
		},
	})
	if err != nil {
		t.Fatalf("write orders csv: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "'=CMD") || !strings.Contains(out, "'@SUM") {
		t.Fatalf("expected neutralized formula prefixes in CSV:\n%s", out)
	}
}

func TestReceiptTemplateAnd58mmBounds(t *testing.T) {
	tpl := domain.ReceiptTemplate{
		HeaderTitle:   "Agri Drive Thru Batangas",
		HeaderSub:     "National Highway Booth 1",
		HeaderExtra:   "Tel: 0917-555-0199\nTIN: 000-123-456-000",
		PaperWidth:    32,
		FontSizePt:    8,
		FeedLines:     1,
		ShowQueueLane: true,
		ShowOrderID:   false,
		ShowVehicle:   false,
		ShowCustomer:  false,
		ShowStatus:    false,
		ShowTime:      true,
		ShowUnitPrice: false, // Single-line compact paper-saving mode
		ShowPayment:   true,
		FooterText:    "Salamat sa pagtangkilik!",
		FooterExtra:   "Not an Official Receipt",
	}
	cfg := domain.DefaultSettings()
	cfg.ReceiptTemplate = &tpl

	ord := domain.Order{
		ID:                  42,
		QueueNumber:         "A-042",
		Lane:                "Lane 1",
		CustomerName:        "Juan Dela Cruz",
		VehicleTag:          "White Pick-up Truck",
		Status:              domain.StatusCompleted,
		PaymentStatus:       domain.PaymentPaid,
		PaymentMethod:       domain.MethodCash,
		SubtotalCents:       57500,
		TotalCents:          57500,
		AmountTenderedCents: 60000,
		ChangeCents:         2500,
		CreatedAt:           "2026-12-25T04:21:00Z",
		Items: []domain.OrderItem{
			{
				ProductName:    "Carabao Mangoes Extra Sweet Export Quality",
				Unit:           "kg",
				UnitPriceCents: 16500,
				QtyMilli:       2000,
				LineTotalCents: 33000,
			},
			{
				ProductName:    "Farm Fresh Eggs (30s Tray)",
				Unit:           "tray",
				UnitPriceCents: 24500,
				QtyMilli:       1000,
				LineTotalCents: 24500,
			},
		},
	}

	txt := FormatReceiptText(ord, cfg, 0)
	for _, want := range []string{
		"Agri Drive Thru Batangas",
		"Tel: 0917-555-0199",
		"TIN: 000-123-456-000",
		"12/25/26 12:21PM",
		"Salamat sa pagtangkilik!",
		"Not an Official Receipt",
	} {
		if !strings.Contains(txt, want) {
			t.Fatalf("expected %q in 58mm customized receipt:\n%s", want, txt)
		}
	}
	for _, forbid := range []string{"Order #:", "Vehicle:", "Customer:", "Status:"} {
		if strings.Contains(txt, forbid) {
			t.Fatalf("did not expect toggled-off %q in receipt:\n%s", forbid, txt)
		}
	}
	for i, line := range strings.Split(strings.TrimRight(txt, "\n"), "\n") {
		if n := len([]rune(line)); n > 32 {
			t.Fatalf("line %d exceeds 32 cols (%d runes) for RP21 58mm: %q", i+1, n, line)
		}
	}
}

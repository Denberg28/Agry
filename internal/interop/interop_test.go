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

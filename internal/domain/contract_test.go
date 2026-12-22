package domain_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Denberg28/Agry/internal/config"
	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/interop"
)

type contractVectors struct {
	ContractVersion string `json:"contract_version"`
	SchemaVersion   int    `json:"schema_version"`
	LineTotals      []struct {
		Label          string `json:"label"`
		UnitPriceCents int64  `json:"unit_price_cents"`
		QtyMilli       int64  `json:"qty_milli"`
		ExpectedCents  int64  `json:"expected_cents"`
	} `json:"line_totals"`
	OrderTotals []struct {
		Label           string  `json:"label"`
		LineTotalsCents []int64 `json:"line_totals_cents"`
		DiscountType    string  `json:"discount_type"`
		DiscountValue   int64   `json:"discount_value"`
		TaxRateBps      int64   `json:"tax_rate_bps"`
		Expected        struct {
			SubtotalCents int64 `json:"subtotal_cents"`
			DiscountCents int64 `json:"discount_cents"`
			TaxCents      int64 `json:"tax_cents"`
			TotalCents    int64 `json:"total_cents"`
		} `json:"expected"`
	} `json:"order_totals"`
	StateTransitions []struct {
		From    string `json:"from"`
		To      string `json:"to"`
		Allowed bool   `json:"allowed"`
	} `json:"state_transitions"`
	PasswordPolicy []struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Valid    bool   `json:"valid"`
	} `json:"password_policy"`
	CSVFormulaNeutralization []struct {
		Input          string `json:"input"`
		ExpectedPrefix string `json:"expected_prefix"`
	} `json:"csv_formula_neutralization"`
}

func TestSharedContractParityVectors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "tests", "contract", "vectors.json"))
	if err != nil {
		t.Fatalf("read shared contract vectors: %v", err)
	}
	var v contractVectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("parse shared contract vectors: %v", err)
	}

	if v.ContractVersion != config.APIContractVersion {
		t.Fatalf("contract version mismatch: vectors=%s go=%s", v.ContractVersion, config.APIContractVersion)
	}

	for _, tc := range v.LineTotals {
		got, err := domain.ComputeLineTotalCents(tc.UnitPriceCents, tc.QtyMilli)
		if err != nil {
			t.Fatalf("line total %q returned error: %v", tc.Label, err)
		}
		if got != tc.ExpectedCents {
			t.Fatalf("line total %q: got=%d want=%d", tc.Label, got, tc.ExpectedCents)
		}
	}

	for _, tc := range v.OrderTotals {
		items := make([]domain.OrderItem, len(tc.LineTotalsCents))
		for i, c := range tc.LineTotalsCents {
			items[i] = domain.OrderItem{LineTotalCents: c}
		}
		got, err := domain.ComputeOrderTotals(items, tc.DiscountType, tc.DiscountValue, tc.TaxRateBps)
		if err != nil {
			t.Fatalf("order totals %q returned error: %v", tc.Label, err)
		}
		if got.SubtotalCents != tc.Expected.SubtotalCents ||
			got.DiscountCents != tc.Expected.DiscountCents ||
			got.TaxCents != tc.Expected.TaxCents ||
			got.TotalCents != tc.Expected.TotalCents {
			t.Fatalf("order totals %q mismatch: got=%+v want=%+v", tc.Label, got, tc.Expected)
		}
	}

	for _, tc := range v.StateTransitions {
		got := domain.CanTransition(domain.OrderStatus(tc.From), domain.OrderStatus(tc.To))
		if got != tc.Allowed {
			t.Fatalf("transition %s -> %s: got=%v want=%v", tc.From, tc.To, got, tc.Allowed)
		}
	}

	for _, tc := range v.PasswordPolicy {
		err := domain.ValidateStrongPassword(tc.Username, tc.Password)
		if (err == nil) != tc.Valid {
			t.Fatalf("password policy (%q, %q): got valid=%v (err=%v) want=%v", tc.Username, tc.Password, err == nil, err, tc.Valid)
		}
	}

	for _, tc := range v.CSVFormulaNeutralization {
		var buf bytes.Buffer
		err := interop.WriteCatalogCSV(&buf, []domain.Product{{
			SKU:        "TEST-1",
			Name:       tc.Input,
			Category:   "Produce",
			Unit:       "kg",
			PriceCents: 1000,
			Active:     true,
		}})
		if err != nil {
			t.Fatalf("WriteCatalogCSV(%q): %v", tc.Input, err)
		}
		if !strings.Contains(buf.String(), tc.ExpectedPrefix) {
			t.Fatalf("CSV formula neutralization for %q: expected %q in %q", tc.Input, tc.ExpectedPrefix, buf.String())
		}
	}
}

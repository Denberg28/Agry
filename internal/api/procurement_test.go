package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
)

func TestPhase4AgriculturalInventoryAndBusinessReporting(t *testing.T) {
	ts, _ := newTestAPIServer(t, "")
	adminToken := loginAndRotateAdminForTest(t, ts.URL, "", "P4Admin2026!")

	authedReq := func(method, path, token string, body any) *http.Response {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("marshal body: %v", err)
			}
			rdr = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, ts.URL+path, rdr)
		if err != nil {
			t.Fatalf("new req: %v", err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("X-Agry-Auth-Token", token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
		return resp
	}

	// Create a CASHIER user to verify RBAC blocks mutations on suppliers/POs/wastage/stocktake.
	cResp := authedReq(http.MethodPost, "/api/v1/users", adminToken, map[string]any{
		"username":     "cashier_p4",
		"display_name": "Cashier P4",
		"role":         "CASHIER",
		"password":     "CashierP4Pass1",
	})
	if cResp.StatusCode != http.StatusCreated {
		t.Fatalf("create cashier failed: %d", cResp.StatusCode)
	}
	cResp.Body.Close()

	// Sign in cashier & rotate password (newly created users have must_change_password=true).
	cLogin := authedReq(http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"username": "cashier_p4",
		"password": "CashierP4Pass1",
	})
	var cLoginRes struct {
		Token string `json:"token"`
	}
	_ = json.NewDecoder(cLogin.Body).Decode(&cLoginRes)
	cLogin.Body.Close()
	cRot := authedReq(http.MethodPost, "/api/v1/auth/password", cLoginRes.Token, map[string]string{
		"current_password": "CashierP4Pass1",
		"new_password":     "CashierP4Strong2",
	})
	if cRot.StatusCode != http.StatusOK {
		t.Fatalf("rotate cashier password failed: %d", cRot.StatusCode)
	}
	cRot.Body.Close()

	cLogin2 := authedReq(http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"username": "cashier_p4",
		"password": "CashierP4Strong2",
	})
	var cLogin2Res struct {
		Token string `json:"token"`
	}
	_ = json.NewDecoder(cLogin2.Body).Decode(&cLogin2Res)
	cLogin2.Body.Close()
	cashierToken := cLogin2Res.Token

	// 1. Update Settings with custom branch_code.
	setResp := authedReq(http.MethodPut, "/api/v1/settings", adminToken, domain.Settings{
		BranchCode:       "LAGUNA-01",
		StoreName:        "Agry Laguna Hub",
		StoreAddress:     "Calamba Agri Highway",
		CurrencyCode:     "PHP",
		CurrencySymbol:   "₱",
		TaxRateBps:       0,
		SLAWarnSec:       180,
		SLACritSec:       360,
		Lanes:            []string{"Lane 1", "Lane 2"},
		PreordersEnabled: true,
		PickupSlots:      []string{"ASAP"},
	})
	if setResp.StatusCode != http.StatusOK {
		t.Fatalf("update settings failed: %d", setResp.StatusCode)
	}
	setResp.Body.Close()

	// 2. Supplier CRUD + RBAC check (cashier blocked with 403).
	forbResp := authedReq(http.MethodPost, "/api/v1/suppliers", cashierToken, map[string]any{
		"code": "SUP-DENY",
		"name": "Blocked Supplier",
	})
	if forbResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cashier creating supplier, got %d", forbResp.StatusCode)
	}
	forbResp.Body.Close()

	supResp := authedReq(http.MethodPost, "/api/v1/suppliers", adminToken, map[string]any{
		"code":         "SUP-BENGUET",
		"name":         "=Benguet Highland Coop", // formula-like prefix to verify CSV neutralization
		"contact_name": "Mang Pedro",
		"phone":        "0917-555-0100",
	})
	if supResp.StatusCode != http.StatusCreated {
		t.Fatalf("create supplier failed: %d", supResp.StatusCode)
	}
	var sup domain.Supplier
	_ = json.NewDecoder(supResp.Body).Decode(&sup)
	supResp.Body.Close()
	if sup.ID <= 0 || sup.Code != "SUP-BENGUET" {
		t.Fatalf("unexpected supplier: %+v", sup)
	}

	// Duplicate supplier code -> 409 Conflict.
	dupSup := authedReq(http.MethodPost, "/api/v1/suppliers", adminToken, map[string]any{
		"code": "SUP-BENGUET",
		"name": "Duplicate Coop",
	})
	if dupSup.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 for duplicate supplier code, got %d", dupSup.StatusCode)
	}
	dupSup.Body.Close()

	// 3. Create product with initial cost, reorder threshold, and bulk pack conversion (1 sack = 25 kg).
	pResp := authedReq(http.MethodPost, "/api/v1/products", adminToken, domain.Product{
		SKU:             "GRN-RICE25",
		Name:            "Sinandomeng Rice",
		Category:        "Grains",
		Unit:            "kg",
		PriceCents:      6000, // ₱60.00/kg
		CostCents:       4000, // ₱40.00/kg initial cost
		Weighted:        true,
		StockMilli:      25000, // 25 kg on hand
		LowStockMilli:   30000, // low stock threshold 30 kg -> currently low!
		ReorderQtyMilli: 50000, // suggest 50 kg reorder
		PackUnit:        "sack",
		PackSizeMilli:   25000, // 1 sack = 25.000 kg
		Active:          true,
	})
	if pResp.StatusCode != http.StatusCreated {
		t.Fatalf("create rice product failed: %d", pResp.StatusCode)
	}
	var rice domain.Product
	_ = json.NewDecoder(pResp.Body).Decode(&rice)
	pResp.Body.Close()

	// 4. Create Purchase Order using pack_count=2 (2 sacks * 25 kg = 50 kg) @ ₱46.00/kg.
	expSoon := time.Now().UTC().AddDate(0, 0, 3).Format("2006-01-02")
	poResp := authedReq(http.MethodPost, "/api/v1/purchase-orders", adminToken, domain.CreatePOInput{
		SupplierID:   sup.ID,
		PONumber:     "PO-2026-001",
		ExpectedDate: expSoon,
		Notes:        "Fresh harvest delivery",
		Items: []domain.CreatePOItemInput{
			{
				ProductID:     rice.ID,
				PackCount:     2,    // converts via PackSizeMilli -> 50000 milli (50 kg)
				UnitCostCents: 4600, // ₱46.00/kg
				LotCode:       "LOT-RICE-A1",
				ExpiryDate:    expSoon,
			},
		},
	})
	if poResp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(poResp.Body)
		t.Fatalf("create PO failed (%d): %s", poResp.StatusCode, string(b))
	}
	var po domain.PurchaseOrder
	_ = json.NewDecoder(poResp.Body).Decode(&po)
	poResp.Body.Close()
	if po.Status != domain.POStatusOrdered || len(po.Items) != 1 || po.Items[0].OrderedQtyMilli != 50000 {
		t.Fatalf("unexpected PO pack conversion: %+v", po)
	}
	if po.TotalCostCents != 230000 { // 50 kg * ₱46.00 = ₱2,300.00 = 230000 cents
		t.Fatalf("expected PO total 230000 cents, got %d", po.TotalCostCents)
	}

	// 5. Partial receive (25 kg @ ₱46.00) -> status PARTIAL, stock 25->50 kg, moving avg cost = (25*4000 + 25*4600)/50 = 4300 cents.
	rcv1 := authedReq(http.MethodPost, fmt.Sprintf("/api/v1/purchase-orders/%d/receive", po.ID), adminToken, domain.ReceivePOInput{
		Notes: "Truck 1 of 2",
		Items: []domain.ReceivePOItemInput{
			{
				POItemID:         po.Items[0].ID,
				ReceivedQtyMilli: 25000,
				UnitCostCents:    4600,
				LotCode:          "LOT-RICE-A1",
				ExpiryDate:       expSoon,
			},
		},
	})
	if rcv1.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(rcv1.Body)
		t.Fatalf("partial receive PO failed (%d): %s", rcv1.StatusCode, string(b))
	}
	var poPartial domain.PurchaseOrder
	_ = json.NewDecoder(rcv1.Body).Decode(&poPartial)
	rcv1.Body.Close()
	if poPartial.Status != domain.POStatusPartial {
		t.Fatalf("expected PARTIAL PO status, got %s", poPartial.Status)
	}

	// Complete remaining 25 kg @ ₱46.00 -> status RECEIVED, stock 50->75 kg, moving avg cost = (50*4300 + 25*4600)/75 = 4400 cents.
	rcv2 := authedReq(http.MethodPost, fmt.Sprintf("/api/v1/purchase-orders/%d/receive", po.ID), adminToken, domain.ReceivePOInput{
		Notes: "Truck 2 of 2",
		Items: []domain.ReceivePOItemInput{
			{
				POItemID:         po.Items[0].ID,
				ReceivedQtyMilli: 25000,
				UnitCostCents:    4600,
				LotCode:          "LOT-RICE-A2",
				ExpiryDate:       expSoon,
			},
		},
	})
	if rcv2.StatusCode != http.StatusOK {
		t.Fatalf("final receive PO failed: %d", rcv2.StatusCode)
	}
	var poDone domain.PurchaseOrder
	_ = json.NewDecoder(rcv2.Body).Decode(&poDone)
	rcv2.Body.Close()
	if poDone.Status != domain.POStatusReceived || poDone.ReceivedCostCents != 230000 {
		t.Fatalf("expected RECEIVED PO with 230000 cents, got %+v", poDone)
	}

	// Verify moving-average cost == 4400 cents and stock == 75000 milli.
	listP := authedReq(http.MethodGet, "/api/v1/products?include_inactive=1", adminToken, nil)
	var pListRes struct {
		Products []domain.Product `json:"products"`
	}
	_ = json.NewDecoder(listP.Body).Decode(&pListRes)
	listP.Body.Close()
	var updatedRice domain.Product
	for _, p := range pListRes.Products {
		if p.ID == rice.ID {
			updatedRice = p
			break
		}
	}
	if updatedRice.StockMilli != 75000 || updatedRice.CostCents != 4400 {
		t.Fatalf("expected rice stock=75000 cost=4400, got stock=%d cost=%d", updatedRice.StockMilli, updatedRice.CostCents)
	}

	// 6. Sell 10 kg of Rice at ₱60/kg (completed immediately) -> captures immutable unit_cost_cents = 4400.
	ordResp := authedReq(http.MethodPost, "/api/v1/orders", cashierToken, domain.CreateOrderInput{
		ClientRequestID:     "p4-order-rice-1",
		Lane:                "Lane 1",
		VehicleTag:          "Silver SUV",
		PayNow:              true,
		PaymentMethod:       domain.MethodCash,
		AmountTenderedCents: 60000,
		CompleteImmediately: true,
		Items:               []domain.CreateOrderItemSpec{{ProductID: rice.ID, QtyMilli: 10000}},
	})
	if ordResp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(ordResp.Body)
		t.Fatalf("create rice order failed (%d): %s", ordResp.StatusCode, string(b))
	}
	var ord domain.Order
	_ = json.NewDecoder(ordResp.Body).Decode(&ord)
	ordResp.Body.Close()
	if len(ord.Items) != 1 || ord.Items[0].UnitCostCents != 4400 {
		t.Fatalf("expected immutable unit_cost_cents=4400 on order item, got %+v", ord.Items)
	}

	// Mutate product cost afterwards to ₱55/kg and confirm historical order COGS stays ₱440 (44000 cents).
	updatedRice.CostCents = 5500
	updatedRice.StockMilli = 65000 // current stock after selling 10 kg
	updP := authedReq(http.MethodPut, fmt.Sprintf("/api/v1/products/%d", rice.ID), adminToken, updatedRice)
	if updP.StatusCode != http.StatusOK {
		t.Fatalf("update product cost failed: %d", updP.StatusCode)
	}
	updP.Body.Close()

	// 7. Lots list + Spoilage adjustment (mandatory reason check + lot disposal).
	lotsResp := authedReq(http.MethodGet, fmt.Sprintf("/api/v1/inventory/lots?product_id=%d&expiring_days=7", rice.ID), adminToken, nil)
	var lotsData struct {
		Lots []domain.InventoryLot `json:"lots"`
	}
	_ = json.NewDecoder(lotsResp.Body).Decode(&lotsData)
	lotsResp.Body.Close()
	if len(lotsData.Lots) != 2 {
		t.Fatalf("expected 2 active expiring lots, got %d", len(lotsData.Lots))
	}

	// Empty reason must fail with 400.
	badAdj := authedReq(http.MethodPost, "/api/v1/inventory/adjustments", adminToken, domain.InventoryAdjustmentInput{
		ProductID:      rice.ID,
		AdjustmentType: domain.AdjSpoilage,
		DeltaMilli:     2000,
		Reason:         "   ",
	})
	if badAdj.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty adjustment reason, got %d", badAdj.StatusCode)
	}
	badAdj.Body.Close()

	// Valid spoilage against first lot (5 kg spoiled -> cost impact = -5 * 4600 = -23000 cents using lot unit_cost_cents).
	goodAdj := authedReq(http.MethodPost, "/api/v1/inventory/adjustments", adminToken, domain.InventoryAdjustmentInput{
		ProductID:      rice.ID,
		LotID:          lotsData.Lots[0].ID,
		AdjustmentType: domain.AdjSpoilage,
		DeltaMilli:     5000, // auto-negated to -5000 for SPOILAGE
		Reason:         "=Water damage during rainstorm",
	})
	if goodAdj.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(goodAdj.Body)
		t.Fatalf("record spoilage failed (%d): %s", goodAdj.StatusCode, string(b))
	}
	var adj domain.InventoryAdjustment
	_ = json.NewDecoder(goodAdj.Body).Decode(&adj)
	goodAdj.Body.Close()
	if adj.DeltaMilli != -5000 || adj.CostImpactCents != -23000 || adj.AfterMilli != 60000 {
		t.Fatalf("unexpected spoilage adjustment: %+v", adj)
	}

	// 8. Physical Stocktake: count 58 kg (variance -2 kg from 60 kg -> stock 58 kg).
	stkResp := authedReq(http.MethodPost, "/api/v1/inventory/stocktake", adminToken, domain.StocktakeInput{
		Reason: "End-of-day physical audit",
		Items:  []domain.StocktakeLineInput{{ProductID: rice.ID, CountedMilli: 58000}},
	})
	if stkResp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(stkResp.Body)
		t.Fatalf("commit stocktake failed (%d): %s", stkResp.StatusCode, string(b))
	}
	var stkOut struct {
		Adjustments []domain.InventoryAdjustment `json:"adjustments"`
	}
	_ = json.NewDecoder(stkResp.Body).Decode(&stkOut)
	stkResp.Body.Close()
	if len(stkOut.Adjustments) != 1 || stkOut.Adjustments[0].DeltaMilli != -2000 || stkOut.Adjustments[0].AfterMilli != 58000 {
		t.Fatalf("unexpected stocktake result: %+v", stkOut.Adjustments)
	}

	// 9. Inventory Valuation report.
	valResp := authedReq(http.MethodGet, "/api/v1/inventory/valuation?expiring_days=7", adminToken, nil)
	if valResp.StatusCode != http.StatusOK {
		t.Fatalf("valuation failed: %d", valResp.StatusCode)
	}
	var valRep domain.InventoryValuationReport
	_ = json.NewDecoder(valResp.Body).Decode(&valRep)
	valResp.Body.Close()
	if valRep.BranchCode != "LAGUNA-01" || valRep.ExpiringSoonCount < 2 {
		t.Fatalf("unexpected valuation report: branch=%s expiring=%d", valRep.BranchCode, valRep.ExpiringSoonCount)
	}
	var riceVal domain.ProductValuationRow
	for _, r := range valRep.Products {
		if r.SKU == "GRN-RICE25" {
			riceVal = r
			break
		}
	}
	if riceVal.StockMilli != 58000 || riceVal.CostValueCents != 319000 || riceVal.RetailValueCents != 348000 {
		t.Fatalf("unexpected rice valuation row: %+v", riceVal)
	}

	// 10. Philippine-time Business Report: verify revenue=60000, COGS=44000 (immutable snapshot, NOT 55000), profit=16000, wastage=23000, supplier POs=230000.
	bizResp := authedReq(http.MethodGet, fmt.Sprintf("/api/v1/reports/business?from=%s&to=%s", ord.BusinessDate, ord.BusinessDate), adminToken, nil)
	if bizResp.StatusCode != http.StatusOK {
		t.Fatalf("business report failed: %d", bizResp.StatusCode)
	}
	var biz domain.BusinessReport
	_ = json.NewDecoder(bizResp.Body).Decode(&biz)
	bizResp.Body.Close()
	if biz.BranchCode != "LAGUNA-01" || biz.NetSalesCents != 60000 || biz.COGSCents != 44000 || biz.GrossProfitCents != 16000 {
		t.Fatalf("unexpected business report financials: net=%d cogs=%d profit=%d branch=%s", biz.NetSalesCents, biz.COGSCents, biz.GrossProfitCents, biz.BranchCode)
	}
	if biz.WastageCount != 1 || biz.WastageCostCents != 23000 {
		t.Fatalf("unexpected business report wastage: count=%d cost=%d", biz.WastageCount, biz.WastageCostCents)
	}
	if len(biz.SupplierPurchases) != 1 || biz.SupplierPurchases[0].ReceivedCostCents != 230000 {
		t.Fatalf("unexpected business report supplier purchases: %+v", biz.SupplierPurchases)
	}

	// 11. Verify all 4 Excel-safe CSV exports & formula-injection neutralization + cashier 403.
	csvChecks := []struct {
		path     string
		contains string
	}{
		{"/api/v1/interop/inventory-valuation.csv", "GRN-RICE25"},
		{"/api/v1/interop/wastage.csv", "'=Water damage during rainstorm"},
		{fmt.Sprintf("/api/v1/interop/profitability.csv?from=%s&to=%s", ord.BusinessDate, ord.BusinessDate), "GRN-RICE25"},
		{"/api/v1/interop/purchases.csv", "'=Benguet Highland Coop"},
	}
	for _, tc := range csvChecks {
		// Cashier blocked on management CSV exports
		cCSV := authedReq(http.MethodGet, tc.path, cashierToken, nil)
		if cCSV.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for cashier on %s, got %d", tc.path, cCSV.StatusCode)
		}
		cCSV.Body.Close()

		aCSV := authedReq(http.MethodGet, tc.path, adminToken, nil)
		if aCSV.StatusCode != http.StatusOK {
			t.Fatalf("admin export %s failed: %d", tc.path, aCSV.StatusCode)
		}
		raw, _ := io.ReadAll(aCSV.Body)
		aCSV.Body.Close()
		if !strings.Contains(string(raw), tc.contains) {
			t.Fatalf("export %s missing expected %q; body=%s", tc.path, tc.contains, string(raw))
		}
	}
}

package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Denberg28/Agry/internal/domain"
)

func TestPhase3DriveThruOperationsAndCashierShifts(t *testing.T) {
	ts, _ := newTestAPIServer(t, "")
	adminToken := loginAndRotateAdminForTest(t, ts.URL, "", "OpsAdmin2026!")

	reqJSON := func(method, path, token string, body any) (*http.Response, []byte) {
		t.Helper()
		var reader io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("marshal body: %v", err)
			}
			reader = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, ts.URL+path, reader)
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
			t.Fatalf("do %s %s: %v", method, path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, raw
	}

	// 1. Configure 3 lanes in settings.
	cfgResp, cfgRaw := reqJSON(http.MethodPut, "/api/v1/settings", adminToken, domain.Settings{
		StoreName:        "Agry Farm Drive-Thru",
		StoreAddress:     "Bulacan Hub",
		CurrencyCode:     "PHP",
		CurrencySymbol:   "₱",
		Lanes:            []string{"Lane 1", "Lane 2", "Express Pickup"},
		PreordersEnabled: true,
		PickupSlots:      []string{"ASAP", "In 15 mins"},
	})
	if cfgResp.StatusCode != http.StatusOK {
		t.Fatalf("update settings failed (%d): %s", cfgResp.StatusCode, string(cfgRaw))
	}

	// 2. Open Cashier Shift with ₱2,000.00 opening float; verify duplicate open returns 409.
	shResp, shRaw := reqJSON(http.MethodPost, "/api/v1/shifts/open", adminToken, map[string]any{
		"station_name":        "Window 1",
		"lane":                "Lane 1",
		"opening_float_cents": 200000,
		"opening_notes":       "Morning change fund",
	})
	if shResp.StatusCode != http.StatusCreated {
		t.Fatalf("open shift failed (%d): %s", shResp.StatusCode, string(shRaw))
	}
	var shift domain.CashierShift
	_ = json.Unmarshal(shRaw, &shift)
	if shift.Status != "OPEN" || shift.ExpectedCashCents != 200000 {
		t.Fatalf("unexpected opened shift: %+v", shift)
	}

	dupResp, _ := reqJSON(http.MethodPost, "/api/v1/shifts/open", adminToken, map[string]any{
		"opening_float_cents": 100000,
	})
	if dupResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 on duplicate open shift, got %d", dupResp.StatusCode)
	}

	// 3. Create two orders across Lane 1 and Express Pickup; verify weighted item starts unverified.
	p1Resp, p1Raw := reqJSON(http.MethodGet, "/api/v1/products", adminToken, nil)
	if p1Resp.StatusCode != http.StatusOK {
		t.Fatalf("list products failed: %s", string(p1Raw))
	}
	var prodList struct {
		Products []domain.Product `json:"products"`
	}
	_ = json.Unmarshal(p1Raw, &prodList)
	var tomProd domain.Product
	for _, p := range prodList.Products {
		if p.SKU == "VEG-TOM" {
			tomProd = p
			break
		}
	}
	if tomProd.ID == 0 || !tomProd.Weighted {
		t.Fatalf("expected weighted starter product VEG-TOM, got %+v", tomProd)
	}

	o1Resp, o1Raw := reqJSON(http.MethodPost, "/api/v1/orders", adminToken, domain.CreateOrderInput{
		ClientRequestID: "phase3-ord-1",
		Lane:            "Lane 1",
		VehicleTag:      "White Pickup ABC-123",
		Items:           []domain.CreateOrderItemSpec{{ProductID: tomProd.ID, QtyMilli: 2000}},
	})
	if o1Resp.StatusCode != http.StatusCreated {
		t.Fatalf("create order 1 failed (%d): %s", o1Resp.StatusCode, string(o1Raw))
	}
	var ord1 domain.Order
	_ = json.Unmarshal(o1Raw, &ord1)
	if ord1.Items[0].WeightVerified {
		t.Fatalf("weighted item should start unverified before scale confirmation")
	}
	if ord1.Items[0].OrderedQtyMilli != 2000 {
		t.Fatalf("expected ordered_qty_milli=2000, got %d", ord1.Items[0].OrderedQtyMilli)
	}

	o2Resp, o2Raw := reqJSON(http.MethodPost, "/api/v1/orders", adminToken, domain.CreateOrderInput{
		ClientRequestID: "phase3-ord-2",
		Lane:            "Express Pickup",
		VehicleTag:      "Red Van XYZ-999",
		Items:           []domain.CreateOrderItemSpec{{ProductID: tomProd.ID, QtyMilli: 1000}},
	})
	if o2Resp.StatusCode != http.StatusCreated {
		t.Fatalf("create order 2 failed (%d): %s", o2Resp.StatusCode, string(o2Raw))
	}
	var ord2 domain.Order
	_ = json.Unmarshal(o2Raw, &ord2)

	// 4. Verify lane filtering, vehicle matcher, and public zero-PII display queue with lane summary.
	filtResp, filtRaw := reqJSON(http.MethodGet, "/api/v1/orders?active=1&lane=Express+Pickup&q=XYZ-999", adminToken, nil)
	if filtResp.StatusCode != http.StatusOK {
		t.Fatalf("filter orders failed: %s", string(filtRaw))
	}
	var filtData struct {
		Orders []domain.Order `json:"orders"`
	}
	_ = json.Unmarshal(filtRaw, &filtData)
	if len(filtData.Orders) != 1 || filtData.Orders[0].ID != ord2.ID {
		t.Fatalf("expected 1 filtered Express Pickup order, got %+v", filtData.Orders)
	}

	dispResp, dispRaw := reqJSON(http.MethodGet, "/api/v1/display/queue?lane=Lane+1", "", nil)
	if dispResp.StatusCode != http.StatusOK {
		t.Fatalf("display queue failed: %s", string(dispRaw))
	}
	var disp struct {
		Orders      []map[string]any          `json:"orders"`
		Preparing   []map[string]any          `json:"preparing"`
		LaneSummary []domain.LaneQueueSummary `json:"lane_summary"`
	}
	_ = json.Unmarshal(dispRaw, &disp)
	if len(disp.Orders) != 1 || len(disp.Preparing) != 1 || len(disp.LaneSummary) < 3 {
		t.Fatalf("unexpected display queue payload: %s", string(dispRaw))
	}

	// 5. Assign packer + lane, guard stale version with 409, verify actual weight recalculation.
	assignResp, assignRaw := reqJSON(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/assign", ord1.ID), adminToken, map[string]any{
		"expected_version": ord1.Version,
		"assigned_packer":  "packer-maria",
		"lane":             "Lane 2",
	})
	if assignResp.StatusCode != http.StatusOK {
		t.Fatalf("assign failed (%d): %s", assignResp.StatusCode, string(assignRaw))
	}
	_ = json.Unmarshal(assignRaw, &ord1)
	if ord1.AssignedPacker != "packer-maria" || ord1.Lane != "Lane 2" {
		t.Fatalf("unexpected assigned order: %+v", ord1)
	}
	staleResp, _ := reqJSON(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/assign", ord1.ID), adminToken, map[string]any{
		"expected_version": 1,
		"assigned_packer":  "someone-else",
	})
	if staleResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 on stale assign version, got %d", staleResp.StatusCode)
	}

	// Move to PACKING, weigh tomatoes from 2.00 -> 2.50 kg, mark READY.
	_, rawPack := reqJSON(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/status", ord1.ID), adminToken, map[string]any{
		"status":           "PACKING",
		"expected_version": ord1.Version,
	})
	_ = json.Unmarshal(rawPack, &ord1)

	wResp, wRaw := reqJSON(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/items/%d/weight", ord1.ID, ord1.Items[0].ID), adminToken, map[string]any{
		"qty_milli":        2500,
		"expected_version": ord1.Version,
	})
	if wResp.StatusCode != http.StatusOK {
		t.Fatalf("weight update failed (%d): %s", wResp.StatusCode, string(wRaw))
	}
	_ = json.Unmarshal(wRaw, &ord1)
	if !ord1.Items[0].WeightVerified || ord1.Items[0].OrderedQtyMilli != 2000 || ord1.Items[0].QtyMilli != 2500 || ord1.TotalCents != 23750 {
		t.Fatalf("unexpected weighed order: item=%+v total=%d", ord1.Items[0], ord1.TotalCents)
	}

	_, rawReady := reqJSON(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/status", ord1.ID), adminToken, map[string]any{
		"status":           "READY",
		"expected_version": ord1.Version,
	})
	_ = json.Unmarshal(rawReady, &ord1)

	// 6. Mandatory-reason Recall READY -> PACKING, then back to READY.
	badRecall, _ := reqJSON(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/recall", ord1.ID), adminToken, map[string]any{
		"expected_version": ord1.Version,
		"target_status":    "PACKING",
		"reason":           "",
	})
	if badRecall.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when recall reason missing, got %d", badRecall.StatusCode)
	}
	recResp, recRaw := reqJSON(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/recall", ord1.ID), adminToken, map[string]any{
		"expected_version": ord1.Version,
		"target_status":    "PACKING",
		"lane":             "Lane 1",
		"reason":           "Replace bruised tomatoes",
	})
	if recResp.StatusCode != http.StatusOK {
		t.Fatalf("recall failed (%d): %s", recResp.StatusCode, string(recRaw))
	}
	_ = json.Unmarshal(recRaw, &ord1)
	if ord1.Status != domain.StatusPacking || ord1.Lane != "Lane 1" {
		t.Fatalf("unexpected recalled order: %+v", ord1)
	}
	_, rawReady2 := reqJSON(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/status", ord1.ID), adminToken, map[string]any{
		"status":           "READY",
		"expected_version": ord1.Version,
	})
	_ = json.Unmarshal(rawReady2, &ord1)

	// 7. Settle ord1 via Cash (₱237.50) and verify customer pickup via Vehicle Tag.
	payResp, payRaw := reqJSON(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/pay", ord1.ID), adminToken, map[string]any{
		"expected_version":      ord1.Version,
		"payment_method":        "CASH",
		"amount_tendered_cents": 30000,
		"complete_after_pay":    false,
	})
	if payResp.StatusCode != http.StatusOK {
		t.Fatalf("pay order failed (%d): %s", payResp.StatusCode, string(payRaw))
	}
	_ = json.Unmarshal(payRaw, &ord1)

	badVerify, _ := reqJSON(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/verify-pickup", ord1.ID), adminToken, map[string]any{
		"expected_version": ord1.Version,
		"method":           "VEHICLE_TAG",
		"code":             "WRONG-999",
		"complete_order":   true,
	})
	if badVerify.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on mismatched vehicle verification, got %d", badVerify.StatusCode)
	}

	okVerify, okVerifyRaw := reqJSON(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/verify-pickup", ord1.ID), adminToken, map[string]any{
		"expected_version": ord1.Version,
		"method":           "VEHICLE_TAG",
		"code":             "ABC-123",
		"complete_order":   true,
	})
	if okVerify.StatusCode != http.StatusOK {
		t.Fatalf("verify pickup failed (%d): %s", okVerify.StatusCode, string(okVerifyRaw))
	}
	_ = json.Unmarshal(okVerifyRaw, &ord1)
	if ord1.Status != domain.StatusCompleted || ord1.PickupVerificationMethod != domain.VerifyMethodVehicleTag || ord1.PickupVerifiedAt == "" {
		t.Fatalf("unexpected verified completed order: %+v", ord1)
	}

	// 8. Abandon ord2 with restore_stock=true and verify stock restored + DailyReport AbandonedOrders==1.
	stockBefore := int64(0)
	_, pBeforeRaw := reqJSON(http.MethodGet, "/api/v1/products", adminToken, nil)
	_ = json.Unmarshal(pBeforeRaw, &prodList)
	for _, p := range prodList.Products {
		if p.ID == tomProd.ID {
			stockBefore = p.StockMilli
		}
	}

	restoreTrue := true
	abResp, abRaw := reqJSON(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/abandon", ord2.ID), adminToken, map[string]any{
		"expected_version": ord2.Version,
		"exception_type":   "NO_SHOW",
		"reason":           "Driver left queue during rush",
		"restore_stock":    restoreTrue,
	})
	if abResp.StatusCode != http.StatusOK {
		t.Fatalf("abandon order failed (%d): %s", abResp.StatusCode, string(abRaw))
	}
	var abOrd domain.Order
	_ = json.Unmarshal(abRaw, &abOrd)
	if abOrd.Status != domain.StatusAbandoned || abOrd.ExceptionType != domain.ExceptionNoShow {
		t.Fatalf("unexpected abandoned order: %+v", abOrd)
	}

	stockAfter := int64(0)
	_, pAfterRaw := reqJSON(http.MethodGet, "/api/v1/products", adminToken, nil)
	_ = json.Unmarshal(pAfterRaw, &prodList)
	for _, p := range prodList.Products {
		if p.ID == tomProd.ID {
			stockAfter = p.StockMilli
		}
	}
	if stockAfter != stockBefore+1000 {
		t.Fatalf("expected stock restored by +1000 milli: before=%d after=%d", stockBefore, stockAfter)
	}

	repResp, repRaw := reqJSON(http.MethodGet, "/api/v1/reports/daily", adminToken, nil)
	if repResp.StatusCode != http.StatusOK {
		t.Fatalf("daily report failed: %s", string(repRaw))
	}
	var daily domain.DailyReport
	_ = json.Unmarshal(repRaw, &daily)
	if daily.AbandonedOrders != 1 || daily.CompletedOrders != 1 {
		t.Fatalf("expected abandoned=1 completed=1, got %+v", daily)
	}

	// 9. Cash drawer movements (PAID_IN +₱500, CASH_DROP -₱1,000) & Close Shift reconciliation.
	// Expected Cash = 200000 (float) + 23750 (cash sales) + 50000 (paid in) - 100000 (drop) = 173750 cents.
	mov1Resp, mov1Raw := reqJSON(http.MethodPost, fmt.Sprintf("/api/v1/shifts/%d/movements", shift.ID), adminToken, map[string]any{
		"movement_type": "PAID_IN",
		"amount_cents":  50000,
		"reason":        "Extra coins from office",
	})
	if mov1Resp.StatusCode != http.StatusOK {
		t.Fatalf("paid_in failed (%d): %s", mov1Resp.StatusCode, string(mov1Raw))
	}
	mov2Resp, mov2Raw := reqJSON(http.MethodPost, fmt.Sprintf("/api/v1/shifts/%d/movements", shift.ID), adminToken, map[string]any{
		"movement_type": "CASH_DROP",
		"amount_cents":  100000,
		"reason":        "Midday safe drop",
	})
	if mov2Resp.StatusCode != http.StatusOK {
		t.Fatalf("cash_drop failed (%d): %s", mov2Resp.StatusCode, string(mov2Raw))
	}
	_ = json.Unmarshal(mov2Raw, &shift)
	if shift.ExpectedCashCents != 173750 {
		t.Fatalf("expected live cash drawer 173750 cents, got %d (sales=%d in=%d drop=%d)",
			shift.ExpectedCashCents, shift.CashSalesCents, shift.PaidInCents, shift.CashDropCents)
	}

	// Close shift with physical count ₱1,732.50 -> variance -₱5.00 (-500 cents).
	closeResp, closeRaw := reqJSON(http.MethodPost, fmt.Sprintf("/api/v1/shifts/%d/close", shift.ID), adminToken, map[string]any{
		"counted_cash_cents": 173250,
		"closing_notes":      "=FORMULA_TEST short 5 pesos",
	})
	if closeResp.StatusCode != http.StatusOK {
		t.Fatalf("close shift failed (%d): %s", closeResp.StatusCode, string(closeRaw))
	}
	_ = json.Unmarshal(closeRaw, &shift)
	if shift.Status != "CLOSED" || shift.ExpectedCashCents != 173750 || shift.CountedCashCents != 173250 || shift.VarianceCents != -500 {
		t.Fatalf("unexpected closed shift: %+v", shift)
	}

	// Further movement on closed shift must fail 409.
	closedMovResp, _ := reqJSON(http.MethodPost, fmt.Sprintf("/api/v1/shifts/%d/movements", shift.ID), adminToken, map[string]any{
		"movement_type": "PAID_OUT",
		"amount_cents":  1000,
		"reason":        "Late payout",
	})
	if closedMovResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 on movement against closed shift, got %d", closedMovResp.StatusCode)
	}

	// Shifts CSV export must neutralize leading '=' formula injection.
	csvResp, csvRaw := reqJSON(http.MethodGet, "/api/v1/interop/shifts.csv", adminToken, nil)
	if csvResp.StatusCode != http.StatusOK {
		t.Fatalf("shifts csv failed (%d): %s", csvResp.StatusCode, string(csvRaw))
	}
	csvText := string(csvRaw)
	if !strings.Contains(csvText, "1737.50,1732.50,-5.00") || !strings.Contains(csvText, "'=FORMULA_TEST") {
		t.Fatalf("unexpected shifts CSV output:\n%s", csvText)
	}
}

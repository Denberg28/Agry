package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Denberg28/Agry/internal/config"
	"github.com/Denberg28/Agry/internal/events"
	"github.com/Denberg28/Agry/internal/hardware"
)

func TestPhase6HardwarePeripheralsAPIAndPersistence(t *testing.T) {
	ts, st := newTestAPIServer(t, "")
	adminToken := loginAndRotateAdminForTest(t, ts.URL, "", "P6Admin2026!")

	authedReq := func(method, path, token string, body any) *http.Response {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("marshal: %v", err)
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

	// 1. Health announces hardware_mode=local-direct; default hardware status is browser + wedge
	hResp := authedReq(http.MethodGet, "/api/v1/health", "", nil)
	var health map[string]any
	_ = json.NewDecoder(hResp.Body).Decode(&health)
	hResp.Body.Close()
	if health["hardware_mode"] != "local-direct" {
		t.Fatalf("expected hardware_mode=local-direct, got %v", health["hardware_mode"])
	}

	stResp := authedReq(http.MethodGet, "/api/v1/hardware/status", adminToken, nil)
	if stResp.StatusCode != http.StatusOK {
		t.Fatalf("hardware status failed: %d", stResp.StatusCode)
	}
	var hwSt hardware.Status
	_ = json.NewDecoder(stResp.Body).Decode(&hwSt)
	stResp.Body.Close()
	if hwSt.HardwareMode != "local-direct" || hwSt.Config.PrinterMode != hardware.PrinterModeBrowser {
		t.Fatalf("unexpected default hardware status: %+v", hwSt)
	}

	// 2. Create CASHIER user and verify RBAC blocks PUT /api/v1/hardware/config
	cResp := authedReq(http.MethodPost, "/api/v1/users", adminToken, map[string]any{
		"username":     "cashier_p6",
		"display_name": "Cashier P6",
		"role":         "CASHIER",
		"password":     "CashierP6Pass1",
	})
	if cResp.StatusCode != http.StatusCreated {
		t.Fatalf("create cashier failed: %d", cResp.StatusCode)
	}
	cResp.Body.Close()

	cLog := authedReq(http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"username": "cashier_p6",
		"password": "CashierP6Pass1",
	})
	var cLoginData struct {
		Token string `json:"token"`
	}
	_ = json.NewDecoder(cLog.Body).Decode(&cLoginData)
	cLog.Body.Close()
	cRot := authedReq(http.MethodPost, "/api/v1/auth/password", cLoginData.Token, map[string]string{
		"current_password": "CashierP6Pass1",
		"new_password":     "CashierP6Strong2",
	})
	cRot.Body.Close()
	cLog2 := authedReq(http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"username": "cashier_p6",
		"password": "CashierP6Strong2",
	})
	_ = json.NewDecoder(cLog2.Body).Decode(&cLoginData)
	cLog2.Body.Close()
	cashierToken := cLoginData.Token

	spoolPath := filepath.Join(t.TempDir(), "escpos-test.bin")
	cfgPayload := hardware.Config{
		PrinterMode:   hardware.PrinterModeFile,
		PrinterTarget: spoolPath,
		PrinterWidth:  42,
		DrawerEnabled: true,
		ScaleMode:     hardware.ScaleModeSimulator,
		ScaleMaxAgeMs: 5000,
	}

	forbResp := authedReq(http.MethodPut, "/api/v1/hardware/config", cashierToken, cfgPayload)
	if forbResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cashier updating hardware config, got %d", forbResp.StatusCode)
	}
	forbResp.Body.Close()

	// 3. Admin saves hardware config -> persists in SQLite across server restart
	updResp := authedReq(http.MethodPut, "/api/v1/hardware/config", adminToken, cfgPayload)
	if updResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(updResp.Body)
		t.Fatalf("admin update hardware config failed (%d): %s", updResp.StatusCode, string(b))
	}
	updResp.Body.Close()

	restarted := NewServer(config.Config{ListenAddr: "127.0.0.1:0"}, st, events.NewBroker(), nil)
	if got := restarted.HardwareManager().GetConfig(); got.PrinterTarget != spoolPath || got.ScaleMode != hardware.ScaleModeSimulator || !got.DrawerEnabled {
		t.Fatalf("persisted hardware config did not reload across server restart: %+v", got)
	}

	// 4. Test ESC/POS printer + RJ11 drawer kick
	ptResp := authedReq(http.MethodPost, "/api/v1/hardware/printer/test", cashierToken, map[string]bool{"kick_drawer": false})
	if ptResp.StatusCode != http.StatusOK {
		t.Fatalf("printer test failed: %d", ptResp.StatusCode)
	}
	ptResp.Body.Close()

	kdResp := authedReq(http.MethodPost, "/api/v1/hardware/drawer/kick", cashierToken, map[string]string{"reason": "Change float check"})
	if kdResp.StatusCode != http.StatusOK {
		t.Fatalf("drawer kick failed: %d", kdResp.StatusCode)
	}
	kdResp.Body.Close()

	// 5. Simulate unstable then stable scale frames, read live, and verify order item weight
	usResp := authedReq(http.MethodPost, "/api/v1/hardware/scale/simulate", adminToken, map[string]string{"frame": "US,NT,+  1.150kg"})
	if usResp.StatusCode != http.StatusOK {
		t.Fatalf("simulate unstable failed: %d", usResp.StatusCode)
	}
	var usReading hardware.ScaleReading
	_ = json.NewDecoder(usResp.Body).Decode(&usReading)
	usResp.Body.Close()
	if usReading.Stable {
		t.Fatalf("expected unstable reading for US frame")
	}

	stSim := authedReq(http.MethodPost, "/api/v1/hardware/scale/simulate", adminToken, map[string]string{"frame": "ST,GS,+  2.650kg"})
	if stSim.StatusCode != http.StatusOK {
		t.Fatalf("simulate stable failed: %d", stSim.StatusCode)
	}
	stSim.Body.Close()

	readResp := authedReq(http.MethodGet, "/api/v1/hardware/scale/read", cashierToken, nil)
	if readResp.StatusCode != http.StatusOK {
		t.Fatalf("scale read failed: %d", readResp.StatusCode)
	}
	var liveReading hardware.ScaleReading
	_ = json.NewDecoder(readResp.Body).Decode(&liveReading)
	readResp.Body.Close()
	if !liveReading.Stable || !liveReading.Fresh || liveReading.WeightMilli != 2650 {
		t.Fatalf("unexpected live scale reading: %+v", liveReading)
	}

	// 6. Create weighted order, apply live scale reading, print directly + download ?format=escpos
	prodsResp := authedReq(http.MethodGet, "/api/v1/products", adminToken, nil)
	var prodList struct {
		Products []struct {
			ID       int64 `json:"id"`
			Weighted bool  `json:"weighted"`
		} `json:"products"`
	}
	_ = json.NewDecoder(prodsResp.Body).Decode(&prodList)
	prodsResp.Body.Close()

	var weightedID int64
	for _, p := range prodList.Products {
		if p.Weighted {
			weightedID = p.ID
			break
		}
	}
	if weightedID == 0 {
		t.Fatalf("expected at least one seeded weighted produce item")
	}

	ordResp := authedReq(http.MethodPost, "/api/v1/orders", cashierToken, map[string]any{
		"client_request_id": "p6-hw-order-1",
		"lane":              "Lane 1",
		"vehicle_tag":       "HIL-TRUCK",
		"items":             []map[string]any{{"product_id": weightedID, "qty_milli": 2000}},
	})
	if ordResp.StatusCode != http.StatusCreated {
		t.Fatalf("create order failed: %d", ordResp.StatusCode)
	}
	var ord struct {
		ID          int64  `json:"id"`
		QueueNumber string `json:"queue_number"`
		Version     int64  `json:"version"`
		Items       []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	_ = json.NewDecoder(ordResp.Body).Decode(&ord)
	ordResp.Body.Close()

	wResp := authedReq(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/items/%d/weight", ord.ID, ord.Items[0].ID), adminToken, map[string]any{
		"qty_milli":        liveReading.WeightMilli,
		"expected_version": ord.Version,
	})
	if wResp.StatusCode != http.StatusOK {
		t.Fatalf("apply scale weight failed: %d", wResp.StatusCode)
	}
	wResp.Body.Close()

	prResp := authedReq(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/print", ord.ID), cashierToken, map[string]bool{"kick_drawer": true})
	if prResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(prResp.Body)
		t.Fatalf("direct order print failed (%d): %s", prResp.StatusCode, string(b))
	}
	prResp.Body.Close()

	rawEscResp := authedReq(http.MethodGet, fmt.Sprintf("/api/v1/orders/%d/receipt?format=escpos", ord.ID), cashierToken, nil)
	if rawEscResp.StatusCode != http.StatusOK {
		t.Fatalf("receipt ?format=escpos failed: %d", rawEscResp.StatusCode)
	}
	rawEscBytes, _ := io.ReadAll(rawEscResp.Body)
	rawEscResp.Body.Close()
	if !bytes.Contains(rawEscBytes, []byte(ord.QueueNumber)) {
		t.Fatalf("raw escpos receipt missing queue number %s", ord.QueueNumber)
	}

	spoolBytes, err := os.ReadFile(spoolPath)
	if err != nil {
		t.Fatalf("read spool file: %v", err)
	}
	if !bytes.Contains(spoolBytes, []byte("AGRI DRIVE THRU")) || !bytes.Contains(spoolBytes, []byte(ord.QueueNumber)) {
		t.Fatalf("spool file missing expected test ticket and order receipt bytes")
	}

	// 6b. Verify ReceiptTemplate persistence, preservation on omitted update, and custom_text thermal printing
	tplResp := authedReq(http.MethodPut, "/api/v1/settings", adminToken, map[string]any{
		"store_name":      "Agri Drive Thru",
		"branch_code":     "MAIN",
		"store_address":   "Drive-Thru Hub",
		"currency_code":   "PHP",
		"currency_symbol": "₱",
		"receipt_footer":  "Thank you!",
		"lanes":           []string{"Lane 1", "Lane 2"},
		"receipt_template": map[string]any{
			"header_title":    "Agri Hub RP21",
			"header_extra":    "Hotline: 0917-000-1111",
			"paper_width":     32,
			"font_size_pt":    8,
			"feed_lines":      1,
			"show_queue_lane": true,
			"show_order_id":   false,
			"show_vehicle":    true,
			"show_customer":   true,
			"show_status":     false,
			"show_time":       true,
			"show_unit_price": false,
			"show_payment":    true,
			"footer_extra":    "Keep this stub",
		},
	})
	if tplResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(tplResp.Body)
		t.Fatalf("save receipt_template failed (%d): %s", tplResp.StatusCode, string(b))
	}
	tplResp.Body.Close()

	// Updating settings without receipt_template must preserve the saved template
	presResp := authedReq(http.MethodPut, "/api/v1/settings", adminToken, map[string]any{
		"store_name":      "Agri Drive Thru",
		"branch_code":     "MAIN",
		"store_address":   "Drive-Thru Hub",
		"currency_code":   "PHP",
		"currency_symbol": "₱",
		"receipt_footer":  "Thank you!",
		"lanes":           []string{"Lane 1", "Lane 2"},
	})
	if presResp.StatusCode != http.StatusOK {
		t.Fatalf("preserve settings update failed: %d", presResp.StatusCode)
	}
	presResp.Body.Close()

	rcpResp := authedReq(http.MethodGet, fmt.Sprintf("/api/v1/orders/%d/receipt", ord.ID), cashierToken, nil)
	if rcpResp.StatusCode != http.StatusOK {
		t.Fatalf("get receipt with saved template failed: %d", rcpResp.StatusCode)
	}
	var rcpJSON struct {
		Width int    `json:"width"`
		Text  string `json:"text"`
	}
	_ = json.NewDecoder(rcpResp.Body).Decode(&rcpJSON)
	rcpResp.Body.Close()
	if rcpJSON.Width != 32 || !strings.Contains(rcpJSON.Text, "Agri Hub RP21") || !strings.Contains(rcpJSON.Text, "Keep this stub") {
		t.Fatalf("expected saved 32-col template in receipt, got width=%d text=\n%s", rcpJSON.Width, rcpJSON.Text)
	}

	customPrintResp := authedReq(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/print", ord.ID), cashierToken, map[string]any{
		"kick_drawer": false,
		"width":       32,
		"custom_text": "CUSTOM RECEIPT COPY\nVIP PICKUP NOTE\n",
	})
	if customPrintResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(customPrintResp.Body)
		t.Fatalf("custom_text print failed (%d): %s", customPrintResp.StatusCode, string(b))
	}
	customPrintResp.Body.Close()
	spoolBytesAfter, _ := os.ReadFile(spoolPath)
	if !bytes.Contains(spoolBytesAfter, []byte("CUSTOM RECEIPT COPY")) {
		t.Fatalf("expected custom_text bytes in thermal spool file")
	}

	// 7. Verify hardware config, drawer kick, and print actions recorded in system audit
	audResp := authedReq(http.MethodGet, "/api/v1/audit/system?limit=30", adminToken, nil)
	rawAud, _ := io.ReadAll(audResp.Body)
	audResp.Body.Close()
	audStr := string(rawAud)
	for _, want := range []string{"HARDWARE_CONFIG_UPDATED", "CASH_DRAWER_KICKED", "ORDER_RECEIPT_PRINTED"} {
		if !strings.Contains(audStr, want) {
			t.Fatalf("expected audit action %s in system audit log", want)
		}
	}
}

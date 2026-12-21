package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Denberg28/Agry/internal/domain"
)

func TestRBACRolesPasswordPolicyAuditAndGuards(t *testing.T) {
	ts, _ := newTestAPIServer(t, "")

	// 1. Weak passwords must be rejected during initial rotation.
	initTok, mustChange := loginUserForTest(t, ts.URL, "", "admin", "admin")
	if !mustChange {
		t.Fatalf("expected must_change_password=true for seeded admin")
	}
	for _, weak := range []string{"1234", "admin", "password", "onlyletters", "12345678", "admin123"} {
		pwBody, _ := json.Marshal(map[string]string{
			"current_password": "admin",
			"new_password":     weak,
		})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/password", bytes.NewReader(pwBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Agry-Auth-Token", initTok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("weak password %q request failed: %v", weak, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for weak password %q, got %d", weak, resp.StatusCode)
		}
	}

	// Rotate to a compliant strong password.
	adminTok := loginAndRotateAdminForTest(t, ts.URL, "", "AgryAdmin2026!")

	doReq := func(method, path, token string, body any) *http.Response {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rdr)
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

	// 2. ADMIN creates MANAGER, CASHIER, and PACKING individual staff accounts.
	createStaff := func(username, displayName string, role domain.UserRole, pass string) domain.User {
		t.Helper()
		resp := doReq(http.MethodPost, "/api/v1/users", adminTok, domain.CreateUserInput{
			Username:    username,
			DisplayName: displayName,
			Role:        role,
			Password:    pass,
		})
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create user %s expected 201, got %d", username, resp.StatusCode)
		}
		var u domain.User
		_ = json.NewDecoder(resp.Body).Decode(&u)
		return u
	}

	mgrUser := createStaff("mgr_ana", "Ana Manager", domain.RoleManager, "TempMgr2026!")
	cashUser := createStaff("cash_ben", "Ben Cashier", domain.RoleCashier, "TempCash2026!")
	packUser := createStaff("pack_leo", "Leo Packer", domain.RolePacking, "TempPack2026!")

	loginStaffAndRotate := func(username, tempPass, personalPass string) string {
		t.Helper()
		tok, mustCh := loginUserForTest(t, ts.URL, "", username, tempPass)
		if !mustCh {
			t.Fatalf("expected new staff %s to have must_change_password=true", username)
		}
		rotResp := doReq(http.MethodPost, "/api/v1/auth/password", tok, map[string]string{
			"current_password": tempPass,
			"new_password":     personalPass,
		})
		rotResp.Body.Close()
		if rotResp.StatusCode != http.StatusOK {
			t.Fatalf("first-login password rotation for %s expected 200, got %d", username, rotResp.StatusCode)
		}
		return tok
	}

	mgrTok := loginStaffAndRotate(mgrUser.Username, "TempMgr2026!", "ManagerOwn2026!")
	cashTok := loginStaffAndRotate(cashUser.Username, "TempCash2026!", "CashierOwn2026!")
	packTok := loginStaffAndRotate(packUser.Username, "TempPack2026!", "PackerOwn2026!")

	// 3. Verify strict RBAC separation across sensitive endpoints.
	// MANAGER can edit settings, receive stock, and view system audit, but CANNOT manage users or download backup.db.
	resp := doReq(http.MethodGet, "/api/v1/users", mgrTok, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("MANAGER GET /api/v1/users expected 403, got %d", resp.StatusCode)
	}
	resp = doReq(http.MethodGet, "/api/v1/interop/backup.db", mgrTok, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("MANAGER GET /api/v1/interop/backup.db expected 403, got %d", resp.StatusCode)
	}
	resp = doReq(http.MethodGet, "/api/v1/audit/system", mgrTok, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("MANAGER GET /api/v1/audit/system expected 200, got %d", resp.StatusCode)
	}

	// CASHIER can create an order, but CANNOT edit products, receive stock, void, or view system audit.
	resp = doReq(http.MethodPost, "/api/v1/orders", cashTok, domain.CreateOrderInput{
		ClientRequestID: "rbac-cashier-ord-1",
		Lane:            "Lane 1",
		VehicleTag:      "Red Pickup",
		Items:           []domain.CreateOrderItemSpec{{ProductID: 1, QtyMilli: 1000}},
	})
	var ord domain.Order
	_ = json.NewDecoder(resp.Body).Decode(&ord)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("CASHIER create order expected 201, got %d", resp.StatusCode)
	}

	resp = doReq(http.MethodPost, "/api/v1/products", cashTok, map[string]any{
		"sku": "NO-1", "name": "Blocked", "category": "Produce", "unit": "kg", "price_cents": 1000, "active": true,
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("CASHIER POST /api/v1/products expected 403, got %d", resp.StatusCode)
	}
	resp = doReq(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/void", ord.ID), cashTok, map[string]any{
		"expected_version": ord.Version, "reason": "Cashier cannot void",
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("CASHIER void order expected 403, got %d", resp.StatusCode)
	}

	// PACKING can move QUEUED -> PACKING, adjust actual weight, and mark READY, but CANNOT create orders, take payment, or mark COMPLETED.
	resp = doReq(http.MethodPost, "/api/v1/orders", packTok, domain.CreateOrderInput{
		ClientRequestID: "rbac-pack-blocked",
		Lane:            "Lane 1",
		Items:           []domain.CreateOrderItemSpec{{ProductID: 1, QtyMilli: 1000}},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("PACKING create order expected 403, got %d", resp.StatusCode)
	}

	resp = doReq(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/status", ord.ID), packTok, map[string]any{
		"status": "PACKING", "expected_version": ord.Version,
	})
	_ = json.NewDecoder(resp.Body).Decode(&ord)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PACKING transition to PACKING expected 200, got %d", resp.StatusCode)
	}

	resp = doReq(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/items/%d/weight", ord.ID, ord.Items[0].ID), packTok, map[string]any{
		"qty_milli": 1250, "expected_version": ord.Version,
	})
	_ = json.NewDecoder(resp.Body).Decode(&ord)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PACKING weight adjustment expected 200, got %d", resp.StatusCode)
	}

	resp = doReq(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/status", ord.ID), packTok, map[string]any{
		"status": "READY", "expected_version": ord.Version,
	})
	_ = json.NewDecoder(resp.Body).Decode(&ord)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PACKING transition to READY expected 200, got %d", resp.StatusCode)
	}

	resp = doReq(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/pay", ord.ID), packTok, map[string]any{
		"expected_version": ord.Version, "payment_method": "CASH", "amount_tendered_cents": ord.TotalCents,
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("PACKING pay expected 403, got %d", resp.StatusCode)
	}

	resp = doReq(http.MethodPost, fmt.Sprintf("/api/v1/orders/%d/status", ord.ID), packTok, map[string]any{
		"status": "COMPLETED", "expected_version": ord.Version,
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("PACKING mark COMPLETED expected 403, got %d", resp.StatusCode)
	}

	// Zero-PII customer display queue exposes queue_no/status/lane without customer_name, phone, or totals.
	dispResp, err := http.Get(ts.URL + "/api/v1/display/queue")
	if err != nil || dispResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/display/queue failed: %v", err)
	}
	var dispBuf bytes.Buffer
	_, _ = dispBuf.ReadFrom(dispResp.Body)
	dispResp.Body.Close()
	dispJSON := dispBuf.String()
	if !strings.Contains(dispJSON, ord.QueueNumber) || strings.Contains(dispJSON, "total_cents") || strings.Contains(dispJSON, "customer_phone") {
		t.Fatalf("display queue payload invalid or leaking sensitive fields: %s", dispJSON)
	}

	// 4. ADMIN deactivating a user immediately revokes their live session.
	resp = doReq(http.MethodPut, fmt.Sprintf("/api/v1/users/%d", cashUser.ID), adminTok, domain.UpdateUserInput{
		DisplayName: cashUser.DisplayName,
		Role:        cashUser.Role,
		Active:      false,
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("deactivate cashier expected 200, got %d", resp.StatusCode)
	}
	resp = doReq(http.MethodPost, "/api/v1/orders", cashTok, domain.CreateOrderInput{
		ClientRequestID: "rbac-revoked-cashier",
		Lane:            "Lane 1",
		Items:           []domain.CreateOrderItemSpec{{ProductID: 1, QtyMilli: 1000}},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked cashier token expected 401, got %d", resp.StatusCode)
	}

	// 5. ADMIN cannot deactivate or demote the last active ADMIN account.
	resp = doReq(http.MethodPut, "/api/v1/users/1", adminTok, domain.UpdateUserInput{
		DisplayName: "Administrator",
		Role:        domain.RoleAdmin,
		Active:      false,
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("deactivating last active ADMIN expected 400, got %d", resp.StatusCode)
	}

	// 6. Preorder oversell protection returns 409 Conflict instead of negative stock.
	overResp := doReq(http.MethodPost, "/api/v1/preorder/orders", "", map[string]any{
		"client_request_id": "oversell-check-1",
		"customer_name":     "Juan",
		"pickup_slot":       "ASAP",
		"items":             []map[string]any{{"product_id": 1, "qty_milli": 90000}},
	})
	overResp.Body.Close()
	if overResp.StatusCode != http.StatusConflict {
		t.Fatalf("preorder oversell expected 409, got %d", overResp.StatusCode)
	}

	// 7. Remote cleartext HTTP guard rejects X-Forwarded-Proto: http on public host with 426, sets HSTS on https.
	httpReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/health", nil)
	httpReq.Host = "pos.agryfarm.example"
	httpReq.Header.Set("X-Forwarded-Proto", "http")
	httpResp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatalf("cleartext remote guard request failed: %v", err)
	}
	httpResp.Body.Close()
	if httpResp.StatusCode != http.StatusUpgradeRequired {
		t.Fatalf("expected 426 Upgrade Required for remote cleartext HTTP, got %d", httpResp.StatusCode)
	}

	httpsReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/health", nil)
	httpsReq.Host = "pos.agryfarm.example"
	httpsReq.Header.Set("X-Forwarded-Proto", "https")
	httpsResp, err := http.DefaultClient.Do(httpsReq)
	if err != nil {
		t.Fatalf("https header request failed: %v", err)
	}
	httpsResp.Body.Close()
	if httpsResp.StatusCode != http.StatusOK || !strings.Contains(httpsResp.Header.Get("Strict-Transport-Security"), "max-age=") {
		t.Fatalf("expected 200 + HSTS header on HTTPS request, got status=%d hsts=%q", httpsResp.StatusCode, httpsResp.Header.Get("Strict-Transport-Security"))
	}

	// 8. System audit trail recorded user creation, password change, and ACCESS_DENIED events.
	audResp := doReq(http.MethodGet, "/api/v1/audit/system?limit=50", adminTok, nil)
	defer audResp.Body.Close()
	if audResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/audit/system expected 200, got %d", audResp.StatusCode)
	}
	var audOut struct {
		Events []domain.SystemAuditEvent `json:"events"`
	}
	_ = json.NewDecoder(audResp.Body).Decode(&audOut)
	seen := map[string]bool{}
	for _, ev := range audOut.Events {
		seen[ev.Action] = true
	}
	for _, want := range []string{"PASSWORD_CHANGED", "USER_CREATED", "USER_UPDATED", "ACCESS_DENIED"} {
		if !seen[want] {
			t.Fatalf("expected system audit event %s, saw %v", want, seen)
		}
	}
}

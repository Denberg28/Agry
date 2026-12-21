package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/store"
)

func loginAdminForTest(t *testing.T, baseURL, lanPin, username, password string) string {
	t.Helper()
	tok, _ := loginUserForTest(t, baseURL, lanPin, username, password)
	return tok
}

func loginUserForTest(t *testing.T, baseURL, lanPin, username, password string) (string, bool) {
	t.Helper()
	payload, _ := json.Marshal(map[string]string{
		"username": username,
		"password": password,
	})
	req, _ := http.NewRequest(http.MethodPost, baseURL+"/api/v1/admin/login", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	if lanPin != "" {
		req.Header.Set("X-Agry-Pin", lanPin)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("login request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on login for %q, got %d", username, resp.StatusCode)
	}
	var out struct {
		Authenticated      bool   `json:"authenticated"`
		Token              string `json:"token"`
		MustChangePassword bool   `json:"must_change_password"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode login response: %v", err)
	}
	if !out.Authenticated || out.Token == "" {
		t.Fatalf("expected authenticated token, got %+v", out)
	}
	return out.Token, out.MustChangePassword
}

func loginAndRotateAdminForTest(t *testing.T, baseURL, lanPin, newPassword string) string {
	t.Helper()
	tok, mustChange := loginUserForTest(t, baseURL, lanPin, "admin", "admin")
	if !mustChange {
		return tok
	}
	pwBody, _ := json.Marshal(map[string]string{
		"current_password": "admin",
		"new_password":     newPassword,
	})
	req, _ := http.NewRequest(http.MethodPost, baseURL+"/api/v1/auth/password", bytes.NewReader(pwBody))
	req.Header.Set("Content-Type", "application/json")
	if lanPin != "" {
		req.Header.Set("X-Agry-Pin", lanPin)
	}
	req.Header.Set("X-Agry-Admin-Token", tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("rotate default admin password failed: status=%v err=%v", resp, err)
	}
	resp.Body.Close()
	return tok
}

func TestAdminProductManagementLifecycle(t *testing.T) {
	ts, _ := newTestAPIServer(t, "")

	// 1. Initial admin status is unauthenticated with default password indicator.
	resp, err := http.Get(ts.URL + "/api/v1/admin/status")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("admin status failed: %v", err)
	}
	var status struct {
		Authenticated        bool   `json:"authenticated"`
		Username             string `json:"username"`
		UsingDefaultPassword bool   `json:"using_default_password"`
		MustChangePassword   bool   `json:"must_change_password"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&status)
	resp.Body.Close()
	if status.Authenticated || status.Username != "admin" || !status.UsingDefaultPassword || !status.MustChangePassword {
		t.Fatalf("unexpected initial admin status: %+v", status)
	}

	// 2. Unauthenticated add, edit, and delete are rejected with 401.
	addBody := `{"sku":"ADM-NEW","name":"Organic Pechay","category":"Vegetables","unit":"bundle","price_cents":5500,"weighted":false,"stock_milli":40000,"low_stock_milli":5000,"active":true}`
	resp, err = http.Post(ts.URL+"/api/v1/products", "application/json", strings.NewReader(addBody))
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated POST product, got %v err=%v", resp, err)
	}
	resp.Body.Close()

	putReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/products/1", strings.NewReader(addBody))
	putReq.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(putReq)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated PUT product, got %v err=%v", resp, err)
	}
	resp.Body.Close()

	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/products/1", nil)
	resp, err = http.DefaultClient.Do(delReq)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated DELETE product, got %v err=%v", resp, err)
	}
	resp.Body.Close()

	// 3. Wrong password is rejected with 401.
	badLogin, _ := http.Post(ts.URL+"/api/v1/admin/login", "application/json", strings.NewReader(`{"username":"admin","password":"wrong"}`))
	if badLogin.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong password, got %d", badLogin.StatusCode)
	}
	badLogin.Body.Close()

	// 4. Sign in with default admin/admin: privileged write is blocked with 403 until password is rotated.
	token, mustChange := loginUserForTest(t, ts.URL, "", "admin", "admin")
	if !mustChange {
		t.Fatalf("expected initial admin login to require password change")
	}
	blockedAdd, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/products", strings.NewReader(addBody))
	blockedAdd.Header.Set("Content-Type", "application/json")
	blockedAdd.Header.Set("X-Agry-Admin-Token", token)
	resp, err = http.DefaultClient.Do(blockedAdd)
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 password_change_required before rotation, got %v err=%v", resp, err)
	}
	var blockErr map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&blockErr)
	resp.Body.Close()
	if blockErr["code"] != "password_change_required" {
		t.Fatalf("expected code=password_change_required, got %+v", blockErr)
	}

	// Rotate initial password to a strong password and add a new product.
	rotReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/admin/password", strings.NewReader(`{"current_password":"admin","new_password":"Start2026!"}`))
	rotReq.Header.Set("Content-Type", "application/json")
	rotReq.Header.Set("X-Agry-Admin-Token", token)
	resp, err = http.DefaultClient.Do(rotReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("initial password rotation failed: status=%v err=%v", resp, err)
	}
	resp.Body.Close()

	reqAdd, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/products", strings.NewReader(addBody))
	reqAdd.Header.Set("Content-Type", "application/json")
	reqAdd.Header.Set("X-Agry-Admin-Token", token)
	resp, err = http.DefaultClient.Do(reqAdd)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 on admin POST product, got %d err=%v", resp.StatusCode, err)
	}
	var created domain.Product
	_ = json.NewDecoder(resp.Body).Decode(&created)
	resp.Body.Close()
	if created.ID <= 0 || created.SKU != "ADM-NEW" || created.PriceCents != 5500 {
		t.Fatalf("unexpected created product: %+v", created)
	}

	// 5. Edit product text (name/category/unit) and price.
	created.Name = "Organic Baguio Pechay"
	created.PriceCents = 6850
	editPayload, _ := json.Marshal(created)
	reqEdit, _ := http.NewRequest(http.MethodPut, fmt.Sprintf("%s/api/v1/products/%d", ts.URL, created.ID), bytes.NewReader(editPayload))
	reqEdit.Header.Set("Content-Type", "application/json")
	reqEdit.Header.Set("X-Agry-Admin-Token", token)
	resp, err = http.DefaultClient.Do(reqEdit)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on admin PUT product, got %d err=%v", resp.StatusCode, err)
	}
	var edited domain.Product
	_ = json.NewDecoder(resp.Body).Decode(&edited)
	resp.Body.Close()
	if edited.Name != "Organic Baguio Pechay" || edited.PriceCents != 6850 {
		t.Fatalf("unexpected edited product: %+v", edited)
	}

	// 6. Delete an unused product -> hard-deleted permanently.
	reqDelUnused, _ := http.NewRequest(http.MethodDelete, fmt.Sprintf("%s/api/v1/products/%d", ts.URL, created.ID), nil)
	reqDelUnused.Header.Set("X-Agry-Admin-Token", token)
	resp, err = http.DefaultClient.Do(reqDelUnused)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on deleting unused product, got %d err=%v", resp.StatusCode, err)
	}
	var delRes store.DeleteProductResult
	_ = json.NewDecoder(resp.Body).Decode(&delRes)
	resp.Body.Close()
	if !delRes.Deleted || delRes.Archived {
		t.Fatalf("expected hard delete for unused product, got %+v", delRes)
	}

	// 7. Create an order referencing product #1, then remove product #1 -> safely archived, order intact.
	ordPayload, _ := json.Marshal(domain.CreateOrderInput{
		ClientRequestID: "admin-fk-check-1",
		Lane:            "Lane 1",
		Items:           []domain.CreateOrderItemSpec{{ProductID: 1, QtyMilli: 1000}},
	})
	ordResp, err := http.Post(ts.URL+"/api/v1/orders", "application/json", bytes.NewReader(ordPayload))
	if err != nil || ordResp.StatusCode != http.StatusCreated {
		t.Fatalf("create order failed: status=%v err=%v", ordResp, err)
	}
	var ord domain.Order
	_ = json.NewDecoder(ordResp.Body).Decode(&ord)
	ordResp.Body.Close()

	reqDelUsed, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/products/1", nil)
	reqDelUsed.Header.Set("X-Agry-Admin-Token", token)
	resp, err = http.DefaultClient.Do(reqDelUsed)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on archiving referenced product, got %d err=%v", resp.StatusCode, err)
	}
	var archRes store.DeleteProductResult
	_ = json.NewDecoder(resp.Body).Decode(&archRes)
	resp.Body.Close()
	if archRes.Deleted || !archRes.Archived {
		t.Fatalf("expected safe archive for order-referenced product, got %+v", archRes)
	}

	// Order receipt and details must remain intact after product removal.
	getOrd, err := http.Get(fmt.Sprintf("%s/api/v1/orders/%d", ts.URL, ord.ID))
	if err != nil || getOrd.StatusCode != http.StatusOK {
		t.Fatalf("order lookup after product archive failed: %v", err)
	}
	getOrd.Body.Close()

	// Active product list must no longer include archived product #1.
	listResp, _ := http.Get(ts.URL + "/api/v1/products")
	var listData struct {
		Products []domain.Product `json:"products"`
	}
	_ = json.NewDecoder(listResp.Body).Decode(&listData)
	listResp.Body.Close()
	for _, p := range listData.Products {
		if p.ID == 1 {
			t.Fatalf("archived product #1 should not appear in active POS catalog")
		}
	}

	// 8. Change admin password and verify old password fails while new password works.
	otherToken := loginAdminForTest(t, ts.URL, "", "admin", "Start2026!")
	pwReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/admin/password", strings.NewReader(`{"current_password":"Start2026!","new_password":"harvest2026"}`))
	pwReq.Header.Set("Content-Type", "application/json")
	pwReq.Header.Set("X-Agry-Admin-Token", token)
	resp, err = http.DefaultClient.Do(pwReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("password change failed: status=%d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()

	// Other session must have been revoked on password change.
	checkOther, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/products", strings.NewReader(addBody))
	checkOther.Header.Set("Content-Type", "application/json")
	checkOther.Header.Set("X-Agry-Admin-Token", otherToken)
	resp, _ = http.DefaultClient.Do(checkOther)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected revoked other session to return 401, got %d", resp.StatusCode)
	}
	resp.Body.Close()

	oldLogin, _ := http.Post(ts.URL+"/api/v1/admin/login", "application/json", strings.NewReader(`{"username":"admin","password":"Start2026!"}`))
	if oldLogin.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected old password to fail with 401, got %d", oldLogin.StatusCode)
	}
	oldLogin.Body.Close()

	newToken := loginAdminForTest(t, ts.URL, "", "admin", "harvest2026")

	// 9. Logout revokes session token cleanly.
	logoutReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/admin/logout", nil)
	logoutReq.Header.Set("X-Agry-Admin-Token", newToken)
	resp, _ = http.DefaultClient.Do(logoutReq)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("logout failed: %d", resp.StatusCode)
	}
	resp.Body.Close()

	postLogout, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/products", strings.NewReader(addBody))
	postLogout.Header.Set("Content-Type", "application/json")
	postLogout.Header.Set("X-Agry-Admin-Token", newToken)
	resp, _ = http.DefaultClient.Do(postLogout)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected logged-out token to return 401, got %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestAdminLoginRateLimit(t *testing.T) {
	// 1. Account-level DB lockout triggers on the 5th failed login attempt.
	ts, _ := newTestAPIServer(t, "")
	for i := 0; i < 4; i++ {
		resp, err := http.Post(ts.URL+"/api/v1/admin/login", "application/json", strings.NewReader(`{"username":"admin","password":"wrong"}`))
		if err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("attempt %d expected 401, got %d", i, resp.StatusCode)
		}
	}
	lockResp, err := http.Post(ts.URL+"/api/v1/admin/login", "application/json", strings.NewReader(`{"username":"admin","password":"wrong"}`))
	if err != nil {
		t.Fatalf("5th attempt failed: %v", err)
	}
	lockResp.Body.Close()
	if lockResp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 account lockout on 5th failed login, got %d", lockResp.StatusCode)
	}
	// Even the valid password is rejected while the account lockout window is active.
	validDuringLock, err := http.Post(ts.URL+"/api/v1/admin/login", "application/json", strings.NewReader(`{"username":"admin","password":"admin"}`))
	if err != nil {
		t.Fatalf("valid attempt during lockout failed: %v", err)
	}
	validDuringLock.Body.Close()
	if validDuringLock.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 during active account lockout, got %d", validDuringLock.StatusCode)
	}

	// 2. Per-IP burst rate limit triggers after 10 login attempts across non-existent usernames.
	ts2, _ := newTestAPIServer(t, "")
	for i := 0; i < 10; i++ {
		body := fmt.Sprintf(`{"username":"ghost%d","password":"wrong"}`, i)
		resp, err := http.Post(ts2.URL+"/api/v1/admin/login", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatalf("ip attempt %d: %v", i, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("ip attempt %d expected 401, got %d", i, resp.StatusCode)
		}
	}
	resp, err := http.Post(ts2.URL+"/api/v1/admin/login", "application/json", strings.NewReader(`{"username":"ghost11","password":"wrong"}`))
	if err != nil {
		t.Fatalf("burst attempt failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after 10 IP login attempts in a minute, got %d", resp.StatusCode)
	}
}

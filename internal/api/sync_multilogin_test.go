package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
)

func TestMultipleAdminLoginsAndSessionIsolation(t *testing.T) {
	ts, _ := newTestAPIServer(t, "")
	// Rotate initial default admin password once before opening multi-station sessions.
	_ = loginAndRotateAdminForTest(t, ts.URL, "", "InitStrong2026")

	// 1. Concurrent admin logins from 3 separate stations succeed without race conditions.
	const stations = 3
	tokens := make([]string, stations)
	var wg sync.WaitGroup
	errs := make(chan error, stations)

	for i := 0; i < stations; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/admin/login", strings.NewReader(`{"username":"admin","password":"InitStrong2026"}`))
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				errs <- err
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				errs <- fmt.Errorf("station %d login status %d", idx, resp.StatusCode)
				return
			}
			var out struct {
				Token string `json:"token"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Token == "" {
				errs <- fmt.Errorf("station %d bad token", idx)
				return
			}
			tokens[idx] = out.Token
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent login failed: %v", err)
	}
	if tokens[0] == tokens[1] || tokens[1] == tokens[2] || tokens[0] == tokens[2] {
		t.Fatalf("expected distinct session tokens per station login")
	}

	// 2. Concurrent batch stock receiving from Station 0 and Station 1 both succeed cleanly.
	var stockWG sync.WaitGroup
	stockErrs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		stockWG.Add(1)
		go func(idx int) {
			defer stockWG.Done()
			payload, _ := json.Marshal(domain.StockReceiveInput{
				ClientRequestID: fmt.Sprintf("multi-station-rcv-%d", idx),
				Supplier:        fmt.Sprintf("Station %d Dock", idx+1),
				Items: []domain.StockReceiveItem{
					{ProductID: int64(idx + 1), Mode: "ADD", QtyMilli: 5000},
				},
			})
			req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/inventory/receive", bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Agry-Admin-Token", tokens[idx])
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				stockErrs <- err
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusCreated {
				stockErrs <- fmt.Errorf("station %d stock receive status %d", idx, resp.StatusCode)
			}
		}(i)
	}
	stockWG.Wait()
	close(stockErrs)
	for err := range stockErrs {
		t.Fatalf("concurrent stock receive failed: %v", err)
	}

	// 3. Logging out Station 1 does NOT log out Station 0 or Station 2.
	loReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/admin/logout", nil)
	loReq.Header.Set("X-Agry-Admin-Token", tokens[1])
	loResp, _ := http.DefaultClient.Do(loReq)
	loResp.Body.Close()

	checkAuth := func(tok string) int {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/admin/verify-db", nil)
		req.Header.Set("X-Agry-Admin-Token", tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("verify-db request: %v", err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if code := checkAuth(tokens[1]); code != http.StatusUnauthorized {
		t.Fatalf("logged-out station 1 expected 401, got %d", code)
	}
	if code := checkAuth(tokens[0]); code != http.StatusOK {
		t.Fatalf("station 0 should remain active after station 1 logout, got %d", code)
	}
	if code := checkAuth(tokens[2]); code != http.StatusOK {
		t.Fatalf("station 2 should remain active after station 1 logout, got %d", code)
	}

	// 4. Changing password on Station 0 immediately revokes Station 2 while keeping Station 0 active.
	pwReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/admin/password", strings.NewReader(`{"current_password":"InitStrong2026","new_password":"farmsecure99"}`))
	pwReq.Header.Set("Content-Type", "application/json")
	pwReq.Header.Set("X-Agry-Admin-Token", tokens[0])
	pwResp, err := http.DefaultClient.Do(pwReq)
	if err != nil || pwResp.StatusCode != http.StatusOK {
		t.Fatalf("password change failed: status=%v err=%v", pwResp, err)
	}
	pwResp.Body.Close()

	if code := checkAuth(tokens[0]); code != http.StatusOK {
		t.Fatalf("station 0 should stay logged in after changing password, got %d", code)
	}
	if code := checkAuth(tokens[2]); code != http.StatusUnauthorized {
		t.Fatalf("station 2 should be revoked after password change, got %d", code)
	}
}

func TestMultiStationLiveSSESyncAndVerifyDB(t *testing.T) {
	ts, _ := newTestAPIServer(t, "")
	adminToken := loginAndRotateAdminForTest(t, ts.URL, "", "Harvest2026!")

	// Open 2 concurrent SSE station listeners.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	type sseSub struct {
		events chan string
		ready  chan struct{}
	}
	subscribe := func() sseSub {
		sub := sseSub{
			events: make(chan string, 16),
			ready:  make(chan struct{}),
		}
		go func() {
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/events", nil)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			sc := bufio.NewScanner(resp.Body)
			signaled := false
			for sc.Scan() {
				line := sc.Text()
				if strings.HasPrefix(line, "event: ") {
					evName := strings.TrimPrefix(line, "event: ")
					if evName == "connected" && !signaled {
						signaled = true
						close(sub.ready)
						continue
					}
					select {
					case sub.events <- evName:
					default:
					}
				}
			}
		}()
		return sub
	}

	stationA := subscribe()
	stationB := subscribe()

	select {
	case <-stationA.ready:
	case <-ctx.Done():
		t.Fatalf("station A SSE did not connect in time")
	}
	select {
	case <-stationB.ready:
	case <-ctx.Done():
		t.Fatalf("station B SSE did not connect in time")
	}

	// Trigger a batch stock receive -> both stations must receive "product.updated".
	batchBody, _ := json.Marshal(domain.StockReceiveInput{
		ClientRequestID: "sse-sync-batch-1",
		Supplier:        "Laguna Growers",
		Items:           []domain.StockReceiveItem{{ProductID: 1, Mode: "ADD", QtyMilli: 12000}},
	})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/inventory/receive", bytes.NewReader(batchBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Agry-Admin-Token", adminToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("receive batch failed: status=%v err=%v", resp, err)
	}
	resp.Body.Close()

	// Trigger a drive-thru order -> both stations must receive "order.created".
	ordBody, _ := json.Marshal(domain.CreateOrderInput{
		ClientRequestID: "sse-sync-ord-1",
		Lane:            "Lane 1",
		Items:           []domain.CreateOrderItemSpec{{ProductID: 1, QtyMilli: 1000}},
	})
	ordResp, err := http.Post(ts.URL+"/api/v1/orders", "application/json", bytes.NewReader(ordBody))
	if err != nil || ordResp.StatusCode != http.StatusCreated {
		t.Fatalf("create order failed: status=%v err=%v", ordResp, err)
	}
	ordResp.Body.Close()

	expectEvents := func(name string, sub sseSub) {
		t.Helper()
		seen := map[string]bool{}
		deadline := time.After(2 * time.Second)
		for !(seen["product.updated"] && seen["order.created"]) {
			select {
			case ev := <-sub.events:
				seen[ev] = true
			case <-deadline:
				t.Fatalf("%s missed SSE events; saw=%v", name, seen)
			}
		}
	}
	expectEvents("Station A", stationA)
	expectEvents("Station B", stationB)

	// Verify DB integrity endpoint returns full healthy schema v5 + auto-backup report.
	vReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/admin/verify-db", nil)
	vReq.Header.Set("X-Agry-Admin-Token", adminToken)
	vResp, err := http.DefaultClient.Do(vReq)
	if err != nil || vResp.StatusCode != http.StatusOK {
		t.Fatalf("verify-db failed: status=%v err=%v", vResp, err)
	}
	var dbRep domain.DBIntegrityReport
	_ = json.NewDecoder(vResp.Body).Decode(&dbRep)
	vResp.Body.Close()
	if !dbRep.OK || dbRep.IntegrityCheck != "ok" || dbRep.ForeignKeyIssues != 0 || dbRep.SchemaVersion != 8 {
		t.Fatalf("unexpected verify-db report: %+v", dbRep)
	}
}

package syncbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/events"
	"github.com/Denberg28/Agry/internal/store"
)

// StatusSnapshot describes the live health of the optional Cloud Pre-Order Sync Bridge.
// Never exposes the raw CloudPIN secret.
type StatusSnapshot struct {
	Enabled        bool   `json:"enabled"`
	CloudURL       string `json:"cloud_url"`
	PinSet         bool   `json:"pin_set"`
	IntervalSec    int    `json:"interval_sec"`
	State          string `json:"state"` // disabled | online | offline_retrying | auth_error
	LastSyncAt     string `json:"last_sync_at,omitempty"`
	LastError      string `json:"last_error,omitempty"`
	PulledCount    int64  `json:"pulled_count"`
	PushedCount    int64  `json:"pushed_count"`
	ConsecutiveErr int    `json:"consecutive_errors"`
}

// Bridge — Background Cloud Pre-Order Pull & Status Push Service
// Pulls remote 4G/5G customer preorders from Cloudflare Workers/D1 into the local Windows
// SQLite database (idempotently via client_request_id) and pushes local booth transitions
// (QUEUED -> PACKING -> READY -> COMPLETED / CANCELLED) back so customer phone trackers update live.
// When the booth's internet drops, it backs off quietly while local LAN POS keeps running 100% offline.
type Bridge struct {
	store  *store.Store
	broker *events.Broker
	logger *slog.Logger
	client *http.Client

	mu       sync.RWMutex
	status   StatusSnapshot
	pushed   map[int64]domain.OrderStatus // remoteID -> last status confirmed pushed to Cloudflare
	wakeCh   chan struct{}
	runMu    sync.Mutex
	stopOnce sync.Once
	stopCh   chan struct{}
}

// New creates a Cloud Pre-Order Sync Bridge backed by the local SQLite store and SSE broker.
func New(st *store.Store, broker *events.Broker, logger *slog.Logger) *Bridge {
	if logger == nil {
		logger = slog.Default()
	}
	return &Bridge{
		store:  st,
		broker: broker,
		logger: logger,
		client: &http.Client{Timeout: 6 * time.Second},
		status: StatusSnapshot{State: "disabled", IntervalSec: 10},
		pushed: make(map[int64]domain.OrderStatus),
		wakeCh: make(chan struct{}, 1),
		stopCh: make(chan struct{}),
	}
}

// Start runs the periodic sync loop in the background until ctx is cancelled or Stop is called.
func (b *Bridge) Start(ctx context.Context) {
	go func() {
		// Initial short delay so HTTP listener binds cleanly before first outbound poll.
		select {
		case <-time.After(1500 * time.Millisecond):
		case <-ctx.Done():
			return
		case <-b.stopCh:
			return
		}

		for {
			b.RunOnce(ctx)

			waitSec := b.nextWaitSeconds()
			timer := time.NewTimer(time.Duration(waitSec) * time.Second)
			select {
			case <-timer.C:
			case <-b.wakeCh:
				timer.Stop()
			case <-ctx.Done():
				timer.Stop()
				return
			case <-b.stopCh:
				timer.Stop()
				return
			}
		}
	}()
}

// Stop signals the background loop to exit cleanly.
func (b *Bridge) Stop() {
	b.stopOnce.Do(func() {
		close(b.stopCh)
	})
}

// Wake interrupts the sleep timer so a configuration change or manual trigger runs immediately.
func (b *Bridge) Wake() {
	select {
	case b.wakeCh <- struct{}{}:
	default:
	}
}

// Status returns a thread-safe snapshot of the bridge state.
func (b *Bridge) Status(ctx context.Context) StatusSnapshot {
	cfg, _ := b.store.GetCloudBridgeConfig(ctx)
	b.mu.RLock()
	st := b.status
	b.mu.RUnlock()

	st.Enabled = cfg.Enabled
	st.CloudURL = cfg.CloudURL
	st.PinSet = strings.TrimSpace(cfg.CloudPIN) != ""
	st.IntervalSec = cfg.IntervalSec
	if !cfg.Enabled || cfg.CloudURL == "" {
		st.State = "disabled"
		st.LastError = ""
	}
	return st
}

func (b *Bridge) nextWaitSeconds() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	base := b.status.IntervalSec
	if base < 5 {
		base = 10
	}
	if b.status.State == "disabled" {
		return 15
	}
	if b.status.ConsecutiveErr > 0 {
		backoff := base * (1 << min(b.status.ConsecutiveErr, 2))
		if backoff > 30 {
			backoff = 30
		}
		return backoff
	}
	return base
}

// RunOnce executes one deterministic pull + status-push cycle. Safe to call concurrently.
func (b *Bridge) RunOnce(ctx context.Context) StatusSnapshot {
	b.runMu.Lock()
	defer b.runMu.Unlock()

	cfg, err := b.store.GetCloudBridgeConfig(ctx)
	if err != nil {
		b.recordError(cfg, "offline_retrying", err.Error())
		return b.Status(ctx)
	}
	if !cfg.Enabled || cfg.CloudURL == "" {
		b.mu.Lock()
		b.status.Enabled = false
		b.status.CloudURL = cfg.CloudURL
		b.status.PinSet = cfg.CloudPIN != ""
		b.status.IntervalSec = cfg.IntervalSec
		b.status.State = "disabled"
		b.status.LastError = ""
		b.status.ConsecutiveErr = 0
		b.mu.Unlock()
		return b.Status(ctx)
	}

	// 1. Pull pending PREORDER tickets from Cloudflare Workers / D1
	remotePreorders, statusCode, err := b.fetchRemotePreorders(ctx, cfg)
	if err != nil {
		state := "offline_retrying"
		if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
			state = "auth_error"
		}
		b.recordError(cfg, state, err.Error())
		return b.Status(ctx)
	}

	var pulledNow int64
	for _, ro := range remotePreorders {
		localOrd, created, paymentSynced, impErr := b.store.ImportCloudPreorder(ctx, ro)
		if impErr != nil {
			b.logger.Warn("cloud preorder import skipped", "remote_id", ro.ID, "err", impErr)
			continue
		}
		if created {
			pulledNow++
			if b.broker != nil {
				b.broker.Publish("order.created", localOrd.ID)
			}
			b.logger.Info("imported remote 4G preorder into local POS",
				"remote_id", ro.ID, "local_id", localOrd.ID, "queue", localOrd.QueueNumber, "claim", localOrd.ClaimCode)
		} else if paymentSynced {
			if b.broker != nil {
				b.broker.Publish("order.updated", localOrd.ID)
			}
		}
	}

	// 2. Push local booth status & payment transitions back to Cloudflare so customer trackers update live
	var pushedNow int64
	localCloudOrders, err := b.store.ListCloudImportedOrders(ctx, 50)
	if err == nil {
		activeRemoteIDs := make(map[int64]struct{}, len(localCloudOrders))
		for _, lo := range localCloudOrders {
			if lo.Status == domain.StatusPreorder && lo.PaymentStatus != domain.PaymentPaid {
				continue
			}
			remoteID, ok := store.ParseCloudPreorderKey(lo.ClientRequestID)
			if !ok {
				continue
			}
			activeRemoteIDs[remoteID] = struct{}{}
			pushKey := fmt.Sprintf("%s:%s", lo.Status, lo.PaymentStatus)
			b.mu.RLock()
			already := b.pushed[remoteID] == domain.OrderStatus(pushKey)
			b.mu.RUnlock()
			if already {
				continue
			}
			pushed, pushErr := b.syncRemoteStatus(ctx, cfg, remoteID, lo)
			if pushErr != nil {
				b.logger.Warn("cloud preorder status push deferred", "remote_id", remoteID, "status", lo.Status, "err", pushErr)
				continue
			}
			b.mu.Lock()
			if len(b.pushed) > 512 {
				for id := range b.pushed {
					if _, keep := activeRemoteIDs[id]; !keep {
						delete(b.pushed, id)
					}
				}
			}
			b.pushed[remoteID] = domain.OrderStatus(pushKey)
			b.mu.Unlock()
			if pushed {
				pushedNow++
			}
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	b.mu.Lock()
	b.status.Enabled = true
	b.status.CloudURL = cfg.CloudURL
	b.status.PinSet = cfg.CloudPIN != ""
	b.status.IntervalSec = cfg.IntervalSec
	b.status.State = "online"
	b.status.LastSyncAt = now
	b.status.LastError = ""
	b.status.ConsecutiveErr = 0
	b.status.PulledCount += pulledNow
	b.status.PushedCount += pushedNow
	b.mu.Unlock()

	return b.Status(ctx)
}

// PushCatalogAndQR pushes the local Windows POS catalog (prices, stock, active flags)
// and GCash QR configuration up to the Cloudflare Worker D1 store so both stay synchronized.
func (b *Bridge) PushCatalogAndQR(ctx context.Context) (map[string]any, error) {
	cfg, err := b.store.GetCloudBridgeConfig(ctx)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.CloudURL) == "" {
		return nil, fmt.Errorf("%w: cloud URL is not configured", domain.ErrInvalidInput)
	}
	prods, err := b.store.ListProducts(ctx, true)
	if err != nil {
		return nil, err
	}
	qrCfg, err := b.store.GetPaymentQRConfig(ctx)
	if err != nil {
		return nil, err
	}
	splashCfg, err := b.store.GetSplashConfig(ctx)
	if err != nil {
		return nil, err
	}
	payload := map[string]any{
		"products":   prods,
		"payment_qr": qrCfg,
		"splash":     splashCfg,
	}
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.CloudURL+"/api/v1/sync/cloud-push", bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.CloudPIN != "" {
		req.Header.Set("X-Agry-Pin", cfg.CloudPIN)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cloud catalog/QR push returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out, nil
}

func (b *Bridge) recordError(cfg store.CloudBridgeConfig, state, msg string) {
	b.mu.Lock()
	b.status.Enabled = cfg.Enabled
	b.status.CloudURL = cfg.CloudURL
	b.status.PinSet = cfg.CloudPIN != ""
	b.status.IntervalSec = cfg.IntervalSec
	b.status.State = state
	b.status.LastError = msg
	b.status.ConsecutiveErr++
	b.mu.Unlock()
}

func (b *Bridge) fetchRemotePreorders(ctx context.Context, cfg store.CloudBridgeConfig) ([]domain.Order, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.CloudURL+"/api/v1/orders?status=PREORDER&limit=50", nil)
	if err != nil {
		return nil, 0, err
	}
	if cfg.CloudPIN != "" {
		req.Header.Set("X-Agry-Pin", cfg.CloudPIN)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("cloud returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var payload struct {
		Orders []domain.Order `json:"orders"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("decode remote preorders: %w", err)
	}
	return payload.Orders, resp.StatusCode, nil
}

func (b *Bridge) fetchRemoteOrder(ctx context.Context, cfg store.CloudBridgeConfig, remoteID int64) (domain.Order, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/api/v1/orders/%d", cfg.CloudURL, remoteID), nil)
	if err != nil {
		return domain.Order{}, err
	}
	if cfg.CloudPIN != "" {
		req.Header.Set("X-Agry-Pin", cfg.CloudPIN)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return domain.Order{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if resp.StatusCode != http.StatusOK {
		return domain.Order{}, fmt.Errorf("GET remote order %d: HTTP %d", remoteID, resp.StatusCode)
	}
	var ord domain.Order
	if err := json.Unmarshal(raw, &ord); err != nil {
		return domain.Order{}, err
	}
	return ord, nil
}

// syncRemoteStatus steps a remote Cloudflare preorder along valid order state edges until it matches
// localOrd.Status, and also pushes local booth payment confirmation so customer trackers show Paid.
func (b *Bridge) syncRemoteStatus(ctx context.Context, cfg store.CloudBridgeConfig, remoteID int64, localOrd domain.Order) (bool, error) {
	remoteOrd, err := b.fetchRemoteOrder(ctx, cfg, remoteID)
	if err != nil {
		return false, err
	}
	curVersion := remoteOrd.Version
	changed := false

	// 1. Push payment confirmation if paid locally at Cashier window and still unpaid on Cloudflare.
	if localOrd.PaymentStatus == domain.PaymentPaid && remoteOrd.PaymentStatus != domain.PaymentPaid &&
		remoteOrd.Status != domain.StatusCancelled && remoteOrd.Status != domain.StatusVoided {
		payMethod := strings.ToUpper(strings.TrimSpace(localOrd.PaymentMethod))
		if payMethod == "" {
			payMethod = domain.MethodCash
		}
		tendered := localOrd.AmountTenderedCents
		if tendered < remoteOrd.TotalCents {
			tendered = remoteOrd.TotalCents
		}
		payBody, _ := json.Marshal(struct {
			Method              string `json:"method"`
			AmountTenderedCents int64  `json:"amount_tendered_cents"`
			PaymentRef          string `json:"payment_ref,omitempty"`
			ExpectedVersion     int64  `json:"expected_version"`
			Actor               string `json:"actor"`
		}{
			Method:              payMethod,
			AmountTenderedCents: tendered,
			PaymentRef:          localOrd.PaymentRef,
			ExpectedVersion:     curVersion,
			Actor:               "booth-sync",
		})
		payReq, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/api/v1/orders/%d/pay", cfg.CloudURL, remoteID), bytes.NewReader(payBody))
		if err == nil {
			payReq.Header.Set("Content-Type", "application/json")
			if cfg.CloudPIN != "" {
				payReq.Header.Set("X-Agry-Pin", cfg.CloudPIN)
			}
			if payResp, perr := b.client.Do(payReq); perr == nil {
				raw, _ := io.ReadAll(io.LimitReader(payResp.Body, 256<<10))
				payResp.Body.Close()
				if payResp.StatusCode == http.StatusOK {
					changed = true
					var updated domain.Order
					if json.Unmarshal(raw, &updated) == nil && updated.Version > 0 {
						curVersion = updated.Version
					} else {
						curVersion++
					}
				}
			}
		}
	}

	if remoteOrd.Status == localOrd.Status {
		return changed, nil
	}

	steps := transitionPath(remoteOrd.Status, localOrd.Status)
	if len(steps) == 0 {
		return changed, nil
	}
	for _, nextStatus := range steps {
		reason := localOrd.VoidReason
		if (nextStatus == domain.StatusCancelled || nextStatus == domain.StatusVoided) && strings.TrimSpace(reason) == "" {
			reason = "Updated from booth POS"
		}
		body, _ := json.Marshal(struct {
			Status          domain.OrderStatus `json:"status"`
			ExpectedVersion int64              `json:"expected_version"`
			Actor           string             `json:"actor"`
			Reason          string             `json:"reason,omitempty"`
		}{
			Status:          nextStatus,
			ExpectedVersion: curVersion,
			Actor:           "booth-sync",
			Reason:          reason,
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/api/v1/orders/%d/status", cfg.CloudURL, remoteID), bytes.NewReader(body))
		if err != nil {
			return changed, err
		}
		req.Header.Set("Content-Type", "application/json")
		if cfg.CloudPIN != "" {
			req.Header.Set("X-Agry-Pin", cfg.CloudPIN)
		}
		resp, err := b.client.Do(req)
		if err != nil {
			return changed, err
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return changed, fmt.Errorf("remote status %d->%s failed HTTP %d: %s", remoteID, nextStatus, resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		changed = true
		var updated domain.Order
		if err := json.Unmarshal(raw, &updated); err == nil && updated.Version > 0 {
			curVersion = updated.Version
		} else {
			curVersion++
		}
	}
	return changed, nil
}

func transitionPath(from, to domain.OrderStatus) []domain.OrderStatus {
	if from == to {
		return nil
	}
	if to == domain.StatusCancelled || to == domain.StatusVoided {
		if domain.CanTransition(from, to) {
			return []domain.OrderStatus{to}
		}
		return nil
	}
	chain := []domain.OrderStatus{
		domain.StatusPreorder,
		domain.StatusQueued,
		domain.StatusPacking,
		domain.StatusReady,
		domain.StatusCompleted,
	}
	startIdx, endIdx := -1, -1
	for i, s := range chain {
		if s == from {
			startIdx = i
		}
		if s == to {
			endIdx = i
		}
	}
	if startIdx < 0 || endIdx <= startIdx {
		return nil
	}
	return chain[startIdx+1 : endIdx+1]
}

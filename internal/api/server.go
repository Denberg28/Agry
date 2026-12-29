package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Denberg28/Agry/internal/config"
	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/events"
	"github.com/Denberg28/Agry/internal/hardware"
	"github.com/Denberg28/Agry/internal/network"
	"github.com/Denberg28/Agry/internal/payments"
	"github.com/Denberg28/Agry/internal/store"
	"github.com/Denberg28/Agry/internal/syncbridge"
)

// Server wires HTTP routes, security headers, SSE streaming, payment gateways, hardware peripherals, and embedded UI assets.
type Server struct {
	cfg               config.Config
	store             *store.Store
	broker            *events.Broker
	payments          *payments.Registry
	hw                *hardware.Manager
	stations          *network.StationRegistry
	cloudBridge       *syncbridge.Bridge
	uiFS              fs.FS
	mux               *http.ServeMux
	preorderLimiter   *ipRateLimiter
	adminLoginLimiter *ipRateLimiter
	adminSessions     *adminSessionManager
}

// NewServer builds the complete HTTP handler for local and optional LAN POS stations.
func NewServer(cfg config.Config, st *store.Store, broker *events.Broker, uiFS fs.FS) *Server {
	hwCfg := hardware.DefaultConfig()
	if st != nil {
		if persisted, err := st.GetHardwareConfig(context.Background()); err == nil {
			hwCfg = persisted
		}
	}
	s := &Server{
		cfg:               cfg,
		store:             st,
		broker:            broker,
		payments:          payments.NewRegistry(payments.ConfigFromEnv()),
		hw:                hardware.NewManager(hwCfg),
		stations:          network.NewStationRegistry(),
		uiFS:              uiFS,
		mux:               http.NewServeMux(),
		preorderLimiter:   newIPRateLimiter(10, time.Minute),
		adminLoginLimiter: newIPRateLimiter(10, time.Minute),
		adminSessions:     newAdminSessionManager(adminSessionTTL),
	}
	s.registerRoutes()
	return s
}

// HardwareManager exposes the peripheral manager for runtime diagnostics and tests.
func (s *Server) HardwareManager() *hardware.Manager {
	return s.hw
}

// SetCloudBridge attaches the background Cloud Pre-Order Sync Bridge to the API server.
func (s *Server) SetCloudBridge(bridge *syncbridge.Bridge) {
	s.cloudBridge = bridge
}

// SetPaymentRegistry replaces the payment provider registry (used for custom config or tests).
func (s *Server) SetPaymentRegistry(reg *payments.Registry) {
	if reg != nil {
		s.payments = reg
	}
}

// ServeHTTP applies offline-safe security headers, cross-origin CSRF protection,
// and optional LAN PIN enforcement on staff mutations and raw database backups.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// API — Security headers & HTTPS/HSTS remote guard
	// Strict offline Content-Security-Policy guarantees no accidental external scripts/fonts.
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self'; img-src 'self' data:; connect-src 'self'")

	isHTTPS := r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
	if isHTTPS {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
	} else if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "http") &&
		strings.HasPrefix(r.URL.Path, "/api/") && !isLocalOrPrivateHost(r.Host) {
		writeError(w, http.StatusUpgradeRequired, "HTTPS required for remote POS API access")
		return
	}

	// API — Cross-origin CSRF guard
	// Blocks drive-by browser requests from external websites targeting localhost/LAN POS.
	// Server-to-server signed payment webhooks authenticate cryptographically instead.
	if strings.HasPrefix(r.URL.Path, "/api/") && isMutatingMethod(r.Method) && !strings.HasPrefix(r.URL.Path, "/api/v1/webhooks/") {
		if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
			writeError(w, http.StatusForbidden, "cross-site API mutation blocked")
			return
		}
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			parsed, err := url.Parse(origin)
			if err != nil || !strings.EqualFold(parsed.Host, r.Host) {
				writeError(w, http.StatusForbidden, "cross-origin API mutation blocked")
				return
			}
		}
	}

	// API — Optional LAN PIN protection
	// Protects sensitive staff reads (orders/reports/exports), all staff mutations,
	// and raw SQLite backups when AGRY_LAN_PIN is set. Public Android preorders,
	// least-privilege customer display queue, and cryptographically signed payment
	// webhooks remain accessible without staff PIN.
	if s.cfg.LANPin != "" && requiresLANPin(r) {
		pin := strings.TrimSpace(r.Header.Get("X-Agry-Pin"))
		if subtle.ConstantTimeCompare([]byte(pin), []byte(s.cfg.LANPin)) != 1 {
			writeError(w, http.StatusUnauthorized, "LAN PIN required (X-Agry-Pin)")
			return
		}
	}

	s.mux.ServeHTTP(w, r)
}

func isLocalOrPrivateHost(hostport string) bool {
	host := strings.TrimSpace(hostport)
	if idx := strings.LastIndex(host, ":"); idx > 0 && !strings.Contains(host[idx:], "]") {
		host = host[:idx]
	}
	host = strings.Trim(strings.ToLower(host), "[]")
	if host == "" || host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return true
	}
	if strings.HasPrefix(host, "10.") || strings.HasPrefix(host, "192.168.") || strings.HasSuffix(host, ".local") {
		return true
	}
	if strings.HasPrefix(host, "172.") {
		parts := strings.Split(host, ".")
		if len(parts) == 4 {
			if n, err := strconv.Atoi(parts[1]); err == nil && n >= 16 && n <= 31 {
				return true
			}
		}
	}
	return false
}

func requiresLANPin(r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		return false
	}
	if r.URL.Path == "/api/v1/preorder/orders" && r.Method == http.MethodPost {
		return false
	}
	if strings.HasPrefix(r.URL.Path, "/api/v1/preorder/orders/") &&
		(strings.HasSuffix(r.URL.Path, "/test-pay") || strings.HasSuffix(r.URL.Path, "/checkout-session")) &&
		r.Method == http.MethodPost {
		return false
	}
	if strings.HasPrefix(r.URL.Path, "/api/v1/webhooks/") && r.Method == http.MethodPost {
		return false
	}
	if r.Method == http.MethodGet {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v1/orders"),
			strings.HasPrefix(r.URL.Path, "/api/v1/reports/"),
			strings.HasPrefix(r.URL.Path, "/api/v1/audit/"),
			strings.HasPrefix(r.URL.Path, "/api/v1/users"),
			strings.HasPrefix(r.URL.Path, "/api/v1/shifts"),
			strings.HasPrefix(r.URL.Path, "/api/v1/suppliers"),
			strings.HasPrefix(r.URL.Path, "/api/v1/purchase-orders"),
			strings.HasPrefix(r.URL.Path, "/api/v1/inventory/"),
			strings.HasPrefix(r.URL.Path, "/api/v1/hardware/"),
			strings.HasPrefix(r.URL.Path, "/api/v1/cloud-sync/"),
			strings.HasPrefix(r.URL.Path, "/api/v1/network/"),
			strings.HasPrefix(r.URL.Path, "/api/v1/payments/"),
			r.URL.Path == "/api/v1/admin/backups",
			r.URL.Path == "/api/v1/interop/orders.csv",
			r.URL.Path == "/api/v1/interop/payments.csv",
			r.URL.Path == "/api/v1/interop/shifts.csv",
			r.URL.Path == "/api/v1/interop/inventory-valuation.csv",
			r.URL.Path == "/api/v1/interop/wastage.csv",
			r.URL.Path == "/api/v1/interop/profitability.csv",
			r.URL.Path == "/api/v1/interop/purchases.csv",
			r.URL.Path == "/api/v1/interop/backup.db":
			return true
		default:
			return false
		}
	}
	return isMutatingMethod(r.Method)
}

func (s *Server) registerRoutes() {
	// API — Versioned /api/v1 staff & display endpoints
	s.mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/v1/events", s.handleSSE)
	s.mux.HandleFunc("GET /api/v1/display/queue", s.handleDisplayQueue)

	s.mux.HandleFunc("GET /api/v1/settings", s.handleGetSettings)
	s.mux.HandleFunc("PUT /api/v1/settings", s.handleUpdateSettings)

	// API — Local Hardware Peripherals: ESC/POS printer, RJ11 drawer, weighing scale (Phase 6)
	s.mux.HandleFunc("GET /api/v1/hardware/status", s.handleHardwareStatus)
	s.mux.HandleFunc("PUT /api/v1/hardware/config", s.handleUpdateHardwareConfig)
	s.mux.HandleFunc("POST /api/v1/hardware/printer/test", s.handleTestPrinter)
	s.mux.HandleFunc("POST /api/v1/hardware/drawer/kick", s.handleKickDrawer)
	s.mux.HandleFunc("GET /api/v1/hardware/scale/read", s.handleReadScale)
	s.mux.HandleFunc("POST /api/v1/hardware/scale/simulate", s.handleSimulateScale)

	// Auth & RBAC endpoints (both /api/v1/auth/* and backward-compatible /api/v1/admin/* aliases)
	s.mux.HandleFunc("GET /api/v1/auth/status", s.handleAdminStatus)
	s.mux.HandleFunc("POST /api/v1/auth/login", s.handleAdminLogin)
	s.mux.HandleFunc("POST /api/v1/auth/logout", s.handleAdminLogout)
	s.mux.HandleFunc("POST /api/v1/auth/password", s.handleAdminChangePassword)

	s.mux.HandleFunc("GET /api/v1/admin/status", s.handleAdminStatus)
	s.mux.HandleFunc("POST /api/v1/admin/login", s.handleAdminLogin)
	s.mux.HandleFunc("POST /api/v1/admin/logout", s.handleAdminLogout)
	s.mux.HandleFunc("POST /api/v1/admin/password", s.handleAdminChangePassword)
	s.mux.HandleFunc("POST /api/v1/admin/verify-db", s.handleVerifyDB)
	s.mux.HandleFunc("GET /api/v1/admin/backups", s.handleListBackups)
	s.mux.HandleFunc("POST /api/v1/admin/backups", s.handleCreateBackup)

	s.mux.HandleFunc("GET /api/v1/users", s.handleListUsers)
	s.mux.HandleFunc("POST /api/v1/users", s.handleCreateUser)
	s.mux.HandleFunc("PUT /api/v1/users/{id}", s.handleUpdateUser)
	s.mux.HandleFunc("POST /api/v1/users/{id}/reset-password", s.handleResetUserPassword)
	s.mux.HandleFunc("GET /api/v1/audit/system", s.handleListSystemAudit)

	s.mux.HandleFunc("GET /api/v1/products", s.handleListProducts)
	s.mux.HandleFunc("POST /api/v1/products", s.handleCreateProduct)
	s.mux.HandleFunc("PUT /api/v1/products/{id}", s.handleUpdateProduct)
	s.mux.HandleFunc("POST /api/v1/products/{id}/hold", s.handleSetProductHold)
	s.mux.HandleFunc("DELETE /api/v1/products/{id}", s.handleDeleteProduct)

	s.mux.HandleFunc("POST /api/v1/inventory/receive", s.handleReceiveStockBatch)
	s.mux.HandleFunc("GET /api/v1/inventory/movements", s.handleListStockMovements)

	// API — Agricultural Procurement, Lots, Wastage, Stocktake & Valuation (Phase 4)
	s.mux.HandleFunc("GET /api/v1/suppliers", s.handleListSuppliers)
	s.mux.HandleFunc("POST /api/v1/suppliers", s.handleCreateSupplier)
	s.mux.HandleFunc("PUT /api/v1/suppliers/{id}", s.handleUpdateSupplier)
	s.mux.HandleFunc("GET /api/v1/purchase-orders", s.handleListPurchaseOrders)
	s.mux.HandleFunc("POST /api/v1/purchase-orders", s.handleCreatePurchaseOrder)
	s.mux.HandleFunc("GET /api/v1/purchase-orders/{id}", s.handleGetPurchaseOrder)
	s.mux.HandleFunc("POST /api/v1/purchase-orders/{id}/receive", s.handleReceivePurchaseOrder)
	s.mux.HandleFunc("POST /api/v1/purchase-orders/{id}/cancel", s.handleCancelPurchaseOrder)
	s.mux.HandleFunc("GET /api/v1/inventory/lots", s.handleListInventoryLots)
	s.mux.HandleFunc("GET /api/v1/inventory/adjustments", s.handleListInventoryAdjustments)
	s.mux.HandleFunc("POST /api/v1/inventory/adjustments", s.handleRecordInventoryAdjustment)
	s.mux.HandleFunc("POST /api/v1/inventory/stocktake", s.handleCommitStocktake)
	s.mux.HandleFunc("GET /api/v1/inventory/valuation", s.handleInventoryValuation)

	s.mux.HandleFunc("GET /api/v1/orders", s.handleListOrders)
	s.mux.HandleFunc("GET /api/v1/orders/lookup", s.handleLookupOrderByControlCode)
	s.mux.HandleFunc("POST /api/v1/orders", s.handleCreateOrder)
	s.mux.HandleFunc("GET /api/v1/orders/{id}", s.handleGetOrder)
	s.mux.HandleFunc("POST /api/v1/orders/{id}/status", s.handleTransitionStatus)
	s.mux.HandleFunc("POST /api/v1/orders/{id}/assign", s.handleAssignOrder)
	s.mux.HandleFunc("POST /api/v1/orders/{id}/recall", s.handleRecallOrder)
	s.mux.HandleFunc("POST /api/v1/orders/{id}/verify-pickup", s.handleVerifyPickup)
	s.mux.HandleFunc("POST /api/v1/orders/{id}/abandon", s.handleAbandonOrder)
	s.mux.HandleFunc("POST /api/v1/orders/{id}/items/{itemId}/weight", s.handleUpdateItemWeight)
	s.mux.HandleFunc("POST /api/v1/orders/{id}/pay", s.handlePayOrder)
	s.mux.HandleFunc("POST /api/v1/orders/{id}/void", s.handleVoidOrder)
	s.mux.HandleFunc("GET /api/v1/orders/{id}/receipt", s.handleGetReceipt)
	s.mux.HandleFunc("POST /api/v1/orders/{id}/print", s.handlePrintOrder)
	s.mux.HandleFunc("GET /api/v1/orders/{id}/audit", s.handleListAudit)
	s.mux.HandleFunc("GET /api/v1/orders/{id}/payments", s.handleListOrderPayments)
	s.mux.HandleFunc("POST /api/v1/orders/{id}/payments/session", s.handleCreatePaymentSession)

	// API — Cashier Shift & Cash Drawer Reconciliation (Phase 3)
	s.mux.HandleFunc("GET /api/v1/shifts", s.handleListShifts)
	s.mux.HandleFunc("GET /api/v1/shifts/current", s.handleCurrentShift)
	s.mux.HandleFunc("POST /api/v1/shifts/open", s.handleOpenShift)
	s.mux.HandleFunc("POST /api/v1/shifts/{id}/movements", s.handleShiftMovement)
	s.mux.HandleFunc("POST /api/v1/shifts/{id}/close", s.handleCloseShift)

	// API — Provider-independent Payment Gateway, Dynamic QR, Webhooks, Refunds & Reconciliation
	s.mux.HandleFunc("GET /api/v1/payments/providers", s.handleListPaymentProviders)
	s.mux.HandleFunc("POST /api/v1/payments/offline-mode", s.handleSetPaymentOfflineMode)
	s.mux.HandleFunc("GET /api/v1/payments/reconciliation", s.handlePaymentReconciliation)
	s.mux.HandleFunc("GET /api/v1/payments/webhooks", s.handleListWebhookEvents)
	s.mux.HandleFunc("POST /api/v1/payments/sandbox/simulate", s.handleSandboxSimulate)
	s.mux.HandleFunc("GET /api/v1/payments/{id}", s.handleGetPayment)
	s.mux.HandleFunc("GET /api/v1/payments/{id}/qr.svg", s.handlePaymentQRSVG)
	s.mux.HandleFunc("POST /api/v1/payments/{id}/verify", s.handleVerifyPayment)
	s.mux.HandleFunc("POST /api/v1/payments/{id}/cancel", s.handleCancelPayment)
	s.mux.HandleFunc("POST /api/v1/payments/{id}/refund", s.handleRefundPayment)
	s.mux.HandleFunc("POST /api/v1/webhooks/payments/{provider}", s.handlePaymentWebhook)

	s.mux.HandleFunc("GET /api/v1/reports/daily", s.handleDailyReport)
	s.mux.HandleFunc("GET /api/v1/reports/business", s.handleBusinessReport)

	// API — Public Android Customer Preorder & Online Ordering endpoints (least-privilege)
	s.mux.HandleFunc("GET /api/v1/preorder/catalog", s.handlePreorderCatalog)
	s.mux.HandleFunc("POST /api/v1/preorder/orders", s.handleCreatePreorder)
	s.mux.HandleFunc("GET /api/v1/preorder/orders/{id}", s.handleTrackPreorder)
	s.mux.HandleFunc("POST /api/v1/preorder/orders/{id}/test-pay", s.handlePreorderTestPay)
	s.mux.HandleFunc("POST /api/v1/preorder/orders/{id}/checkout-session", s.handlePreorderCheckoutSession)

	// API — Editable Merchant GCash / QR Ph Payment QR (synced to Online Ordering APK & Cashier POS)
	s.mux.HandleFunc("GET /api/v1/payment-qr", s.handleGetPaymentQR)
	s.mux.HandleFunc("PUT /api/v1/payment-qr", s.handleUpdatePaymentQR)
	s.mux.HandleFunc("POST /api/v1/payment-qr/reset", s.handleResetPaymentQR)

	// API — Customizable Launch Splash Screen (Ads, Notifications & Reminders)
	s.mux.HandleFunc("GET /api/v1/splash", s.handleGetSplash)
	s.mux.HandleFunc("PUT /api/v1/splash", s.handleUpdateSplash)
	s.mux.HandleFunc("POST /api/v1/splash/reset", s.handleResetSplash)

	// API — Optional Cloud Pre-Order Sync Bridge (Option 1 Router: Local LAN + Online 4G Preorders)
	s.mux.HandleFunc("GET /api/v1/cloud-sync/status", s.handleGetCloudSyncStatus)
	s.mux.HandleFunc("PUT /api/v1/cloud-sync/config", s.handleUpdateCloudSyncConfig)
	s.mux.HandleFunc("POST /api/v1/cloud-sync/trigger", s.handleTriggerCloudSync)
	s.mux.HandleFunc("POST /api/v1/cloud-sync/push-catalog", s.handlePushCloudCatalogAndQR)

	// API — Booth Wi-Fi Modem LAN & Multi-Tablet Station Setup
	s.mux.HandleFunc("GET /api/v1/network/status", s.handleGetNetworkStatus)
	s.mux.HandleFunc("PUT /api/v1/network/config", s.handleUpdateNetworkConfig)
	s.mux.HandleFunc("POST /api/v1/network/firewall", s.handleApplyNetworkFirewall)
	s.mux.HandleFunc("POST /api/v1/network/heartbeat", s.handleStationHeartbeat)
	s.mux.HandleFunc("GET /api/v1/network/wifi-qr.svg", s.handleWiFiJoinQR)
	s.mux.HandleFunc("GET /api/v1/network/station-qr.svg", s.handleStationPairQR)

	// API — Inter-system CSV/backup/QR endpoints
	s.mux.HandleFunc("GET /api/v1/interop/catalog.csv", s.handleExportCatalogCSV)
	s.mux.HandleFunc("POST /api/v1/interop/catalog.csv", s.handleImportCatalogCSV)
	s.mux.HandleFunc("GET /api/v1/interop/orders.csv", s.handleExportOrdersCSV)
	s.mux.HandleFunc("GET /api/v1/interop/payments.csv", s.handleExportPaymentsCSV)
	s.mux.HandleFunc("GET /api/v1/interop/shifts.csv", s.handleExportShiftsCSV)
	s.mux.HandleFunc("GET /api/v1/interop/inventory-valuation.csv", s.handleExportInventoryValuationCSV)
	s.mux.HandleFunc("GET /api/v1/interop/wastage.csv", s.handleExportWastageCSV)
	s.mux.HandleFunc("GET /api/v1/interop/profitability.csv", s.handleExportProfitabilityCSV)
	s.mux.HandleFunc("GET /api/v1/interop/purchases.csv", s.handleExportPurchasesCSV)
	s.mux.HandleFunc("GET /api/v1/interop/backup.db", s.handleDownloadBackup)
	s.mux.HandleFunc("GET /api/v1/interop/preorder-qr.svg", s.handlePreorderQR)

	// Static offline Web UI & Android PWA routes
	s.mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect width="32" height="32" rx="7" fill="#264638"/><rect x="3" y="3" width="26" height="26" rx="5" fill="#4a8b6e"/><text x="16" y="21" font-family="Segoe UI,sans-serif" font-size="13" font-weight="800" text-anchor="middle" fill="#ffffff">AD</text></svg>`))
	})
	if s.uiFS != nil {
		fileServer := http.FileServer(http.FS(s.uiFS))
		s.mux.HandleFunc("GET /customer", func(w http.ResponseWriter, r *http.Request) {
			s.serveStaticFile(w, r, "customer.html", "text/html; charset=utf-8")
		})
		s.mux.HandleFunc("GET /preorder", func(w http.ResponseWriter, r *http.Request) {
			s.serveStaticFile(w, r, "preorder.html", "text/html; charset=utf-8")
		})
		s.mux.HandleFunc("GET /packing", func(w http.ResponseWriter, r *http.Request) {
			s.serveStaticFile(w, r, "packing.html", "text/html; charset=utf-8")
		})
		s.mux.HandleFunc("GET /pickup", func(w http.ResponseWriter, r *http.Request) {
			s.serveStaticFile(w, r, "pickup.html", "text/html; charset=utf-8")
		})
		s.mux.HandleFunc("GET /kiosk", func(w http.ResponseWriter, r *http.Request) {
			s.serveStaticFile(w, r, "kiosk.html", "text/html; charset=utf-8")
		})
		s.mux.HandleFunc("GET /manifest.webmanifest", func(w http.ResponseWriter, r *http.Request) {
			s.serveStaticFile(w, r, "manifest.webmanifest", "application/manifest+json; charset=utf-8")
		})
		s.mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/" || r.URL.Path == "/index.html" {
				s.serveStaticFile(w, r, "index.html", "text/html; charset=utf-8")
				return
			}
			fileServer.ServeHTTP(w, r)
		})
	}
}

func (s *Server) serveStaticFile(w http.ResponseWriter, r *http.Request, name, contentType string) {
	raw, err := fs.ReadFile(s.uiFS, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, config.MaxRequestBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("unexpected trailing JSON content")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{
		"error": msg,
	})
}

func writeDomainError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrAccountLocked):
		writeError(w, http.StatusTooManyRequests, err.Error())
	case errors.Is(err, domain.ErrPasswordChangeRequired):
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": err.Error(),
			"code":  "password_change_required",
		})
	case errors.Is(err, domain.ErrForbidden),
		errors.Is(err, domain.ErrForbiddenToken):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, domain.ErrUnauthorized),
		errors.Is(err, domain.ErrInvalidSignature):
		writeError(w, http.StatusUnauthorized, err.Error())
	case errors.Is(err, domain.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, domain.ErrPreordersDisabled),
		errors.Is(err, domain.ErrPaymentUnavailable):
		writeError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, domain.ErrConflict),
		errors.Is(err, domain.ErrDuplicateSKU),
		errors.Is(err, domain.ErrDuplicateUsername),
		errors.Is(err, domain.ErrOutOfStock),
		errors.Is(err, domain.ErrPaymentAlreadyPaid),
		errors.Is(err, domain.ErrShiftAlreadyOpen),
		errors.Is(err, domain.ErrShiftClosed):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, domain.ErrInvalidInput),
		errors.Is(err, domain.ErrInvalidTransition),
		errors.Is(err, domain.ErrUnpaidOrder),
		errors.Is(err, domain.ErrInsufficientPay),
		errors.Is(err, domain.ErrRefundExceedsPaid),
		errors.Is(err, domain.ErrPickupVerifyFailed):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

func parsePathID(r *http.Request, key string) (int64, error) {
	raw := r.PathValue(key)
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, domain.ErrInvalidInput
	}
	return id, nil
}

func isMutatingMethod(m string) bool {
	return m == http.MethodPost || m == http.MethodPut || m == http.MethodPatch || m == http.MethodDelete
}

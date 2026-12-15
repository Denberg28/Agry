package api

import (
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
	"github.com/Denberg28/Agry/internal/store"
)

// Server wires HTTP routes, security headers, SSE streaming, and embedded UI assets.
type Server struct {
	cfg               config.Config
	store             *store.Store
	broker            *events.Broker
	uiFS              fs.FS
	mux               *http.ServeMux
	preorderLimiter   *ipRateLimiter
	adminLoginLimiter *ipRateLimiter
	adminSessions     *adminSessionManager
}

// NewServer builds the complete HTTP handler for local and optional LAN POS stations.
func NewServer(cfg config.Config, st *store.Store, broker *events.Broker, uiFS fs.FS) *Server {
	s := &Server{
		cfg:               cfg,
		store:             st,
		broker:            broker,
		uiFS:              uiFS,
		mux:               http.NewServeMux(),
		preorderLimiter:   newIPRateLimiter(10, time.Minute),
		adminLoginLimiter: newIPRateLimiter(10, time.Minute),
		adminSessions:     newAdminSessionManager(adminSessionTTL),
	}
	s.registerRoutes()
	return s
}

// ServeHTTP applies offline-safe security headers, cross-origin CSRF protection,
// and optional LAN PIN enforcement on staff mutations and raw database backups.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// API — Security headers
	// Strict offline Content-Security-Policy guarantees no accidental external scripts/fonts.
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self'; img-src 'self' data:; connect-src 'self'")

	// API — Cross-origin CSRF guard
	// Blocks drive-by browser requests from external websites targeting localhost/LAN POS.
	if strings.HasPrefix(r.URL.Path, "/api/") && isMutatingMethod(r.Method) {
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
	// Protects all staff API mutations and raw SQLite backup downloads when AGRY_LAN_PIN is set.
	// Public Android customer preorder submission is separately rate-limited and toggleable.
	if s.cfg.LANPin != "" && requiresLANPin(r) {
		pin := strings.TrimSpace(r.Header.Get("X-Agry-Pin"))
		if subtle.ConstantTimeCompare([]byte(pin), []byte(s.cfg.LANPin)) != 1 {
			writeError(w, http.StatusUnauthorized, "LAN PIN required (X-Agry-Pin)")
			return
		}
	}

	s.mux.ServeHTTP(w, r)
}

func requiresLANPin(r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		return false
	}
	if r.URL.Path == "/api/v1/preorder/orders" && r.Method == http.MethodPost {
		return false
	}
	return isMutatingMethod(r.Method) || r.URL.Path == "/api/v1/interop/backup.db"
}

func (s *Server) registerRoutes() {
	// API — Versioned /api/v1 staff & display endpoints
	s.mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/v1/events", s.handleSSE)

	s.mux.HandleFunc("GET /api/v1/settings", s.handleGetSettings)
	s.mux.HandleFunc("PUT /api/v1/settings", s.handleUpdateSettings)

	s.mux.HandleFunc("GET /api/v1/admin/status", s.handleAdminStatus)
	s.mux.HandleFunc("POST /api/v1/admin/login", s.handleAdminLogin)
	s.mux.HandleFunc("POST /api/v1/admin/logout", s.handleAdminLogout)
	s.mux.HandleFunc("POST /api/v1/admin/password", s.handleAdminChangePassword)
	s.mux.HandleFunc("POST /api/v1/admin/verify-db", s.handleVerifyDB)

	s.mux.HandleFunc("GET /api/v1/products", s.handleListProducts)
	s.mux.HandleFunc("POST /api/v1/products", s.handleCreateProduct)
	s.mux.HandleFunc("PUT /api/v1/products/{id}", s.handleUpdateProduct)
	s.mux.HandleFunc("DELETE /api/v1/products/{id}", s.handleDeleteProduct)

	s.mux.HandleFunc("POST /api/v1/inventory/receive", s.handleReceiveStockBatch)
	s.mux.HandleFunc("GET /api/v1/inventory/movements", s.handleListStockMovements)

	s.mux.HandleFunc("GET /api/v1/orders", s.handleListOrders)
	s.mux.HandleFunc("POST /api/v1/orders", s.handleCreateOrder)
	s.mux.HandleFunc("GET /api/v1/orders/{id}", s.handleGetOrder)
	s.mux.HandleFunc("POST /api/v1/orders/{id}/status", s.handleTransitionStatus)
	s.mux.HandleFunc("POST /api/v1/orders/{id}/items/{itemId}/weight", s.handleUpdateItemWeight)
	s.mux.HandleFunc("POST /api/v1/orders/{id}/pay", s.handlePayOrder)
	s.mux.HandleFunc("POST /api/v1/orders/{id}/void", s.handleVoidOrder)
	s.mux.HandleFunc("GET /api/v1/orders/{id}/receipt", s.handleGetReceipt)
	s.mux.HandleFunc("GET /api/v1/orders/{id}/audit", s.handleListAudit)

	s.mux.HandleFunc("GET /api/v1/reports/daily", s.handleDailyReport)

	// API — Public Android Customer Preorder endpoints (least-privilege)
	s.mux.HandleFunc("GET /api/v1/preorder/catalog", s.handlePreorderCatalog)
	s.mux.HandleFunc("POST /api/v1/preorder/orders", s.handleCreatePreorder)
	s.mux.HandleFunc("GET /api/v1/preorder/orders/{id}", s.handleTrackPreorder)

	// API — Inter-system CSV/backup/QR endpoints
	s.mux.HandleFunc("GET /api/v1/interop/catalog.csv", s.handleExportCatalogCSV)
	s.mux.HandleFunc("POST /api/v1/interop/catalog.csv", s.handleImportCatalogCSV)
	s.mux.HandleFunc("GET /api/v1/interop/orders.csv", s.handleExportOrdersCSV)
	s.mux.HandleFunc("GET /api/v1/interop/backup.db", s.handleDownloadBackup)
	s.mux.HandleFunc("GET /api/v1/interop/preorder-qr.svg", s.handlePreorderQR)

	// Static offline Web UI & Android PWA routes
	s.mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect width="32" height="32" rx="6" fill="#0b3321"/><text x="16" y="22" font-family="Segoe UI,sans-serif" font-size="18" font-weight="700" text-anchor="middle" fill="#86d4ac">A</text></svg>`))
	})
	if s.uiFS != nil {
		fileServer := http.FileServer(http.FS(s.uiFS))
		s.mux.HandleFunc("GET /customer", func(w http.ResponseWriter, r *http.Request) {
			s.serveStaticFile(w, r, "customer.html", "text/html; charset=utf-8")
		})
		s.mux.HandleFunc("GET /preorder", func(w http.ResponseWriter, r *http.Request) {
			s.serveStaticFile(w, r, "preorder.html", "text/html; charset=utf-8")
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
	case errors.Is(err, domain.ErrUnauthorized):
		writeError(w, http.StatusUnauthorized, err.Error())
	case errors.Is(err, domain.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, domain.ErrForbiddenToken):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, domain.ErrPreordersDisabled):
		writeError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, domain.ErrConflict),
		errors.Is(err, domain.ErrDuplicateSKU),
		errors.Is(err, domain.ErrOutOfStock):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, domain.ErrInvalidInput),
		errors.Is(err, domain.ErrInvalidTransition),
		errors.Is(err, domain.ErrUnpaidOrder),
		errors.Is(err, domain.ErrInsufficientPay):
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

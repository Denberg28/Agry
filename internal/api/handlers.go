package api

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Denberg28/Agry/internal/config"
	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/interop"
	"github.com/Denberg28/Agry/internal/store"
)

// API — Health and live station SSE feed
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	info, err := s.store.Health(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "database health check failed: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "ok",
		"app":              config.AppName,
		"version":          config.AppVersion,
		"listen_addr":      s.cfg.ListenAddr,
		"lan_exposed":      s.cfg.IsLANExposed(),
		"lan_pin_required": s.cfg.LANPin != "",
		"lan_ips":          detectLANIPv4(),
		"preorder_url":     s.defaultPreorderURL(r),
		"sse_clients":      s.broker.ClientCount(),
		"db":               info,
		"server_time_utc":  time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	ch, unsub := s.broker.Subscribe()
	defer unsub()

	_, _ = fmt.Fprintf(w, "event: connected\ndata: {\"status\":\"ready\"}\n\n")
	flusher.Flush()

	heartbeat := time.NewTicker(20 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			_, _ = fmt.Fprintf(w, ": heartbeat\n\n")
			flusher.Flush()
		case ev, ok := <-ch:
			if !ok {
				return
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, ev.EncodeJSON())
			flusher.Flush()
		}
	}
}

// API — Store settings
func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.store.GetSettings(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var in domain.Settings
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid settings JSON: "+err.Error())
		return
	}
	updated, err := s.store.UpdateSettings(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.broker.Publish("settings.updated", 0)
	writeJSON(w, http.StatusOK, updated)
}

// API — Product catalog handlers
func (s *Server) handleListProducts(w http.ResponseWriter, r *http.Request) {
	includeInactive := r.URL.Query().Get("include_inactive") == "1" || r.URL.Query().Get("include_inactive") == "true"
	products, err := s.store.ListProducts(r.Context(), includeInactive)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"products": products})
}

func (s *Server) handleCreateProduct(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var in domain.Product
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid product JSON: "+err.Error())
		return
	}
	created, err := s.store.CreateProduct(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.broker.Publish("product.updated", created.ID)
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleUpdateProduct(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var in domain.Product
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid product JSON: "+err.Error())
		return
	}
	in.ID = id
	updated, err := s.store.UpdateProduct(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.broker.Publish("product.updated", updated.ID)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteProduct(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	res, err := s.store.DeleteProduct(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.broker.Publish("product.updated", id)
	writeJSON(w, http.StatusOK, res)
}

// API — Drive-thru order lifecycle handlers
func (s *Server) handleListOrders(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, http.StatusBadRequest, "malformed query string")
		return
	}
	bizDate, err := parseOptionalDate(q.Get("date"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	filter := store.OrderFilter{
		BusinessDate: bizDate,
		ActiveOnly:   q.Get("active") == "1" || q.Get("active") == "true",
		Status:       domain.OrderStatus(strings.ToUpper(strings.TrimSpace(q.Get("status")))),
	}
	if rawLimit := q.Get("limit"); rawLimit != "" {
		if n, err := strconv.Atoi(rawLimit); err == nil {
			filter.Limit = n
		}
	}
	orders, err := s.store.ListOrders(r.Context(), filter)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"orders": orders})
}

func (s *Server) handleCreateOrder(w http.ResponseWriter, r *http.Request) {
	var in domain.CreateOrderInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid order JSON: "+err.Error())
		return
	}
	order, created, err := s.store.CreateOrder(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if created {
		s.broker.Publish("order.created", order.ID)
		writeJSON(w, http.StatusCreated, order)
		return
	}
	writeJSON(w, http.StatusOK, order)
}

func (s *Server) handleGetOrder(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	order, err := s.store.GetOrder(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, order)
}

func (s *Server) handleTransitionStatus(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var body struct {
		Status          string `json:"status"`
		ExpectedVersion int64  `json:"expected_version"`
		Actor           string `json:"actor"`
		Reason          string `json:"reason"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid status JSON: "+err.Error())
		return
	}
	target := domain.OrderStatus(strings.ToUpper(strings.TrimSpace(body.Status)))
	updated, err := s.store.TransitionOrderStatus(r.Context(), id, target, body.ExpectedVersion, body.Actor, body.Reason)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.broker.Publish("order.updated", updated.ID)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleUpdateItemWeight(w http.ResponseWriter, r *http.Request) {
	orderID, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	itemID, err := parsePathID(r, "itemId")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var body struct {
		QtyMilli        int64  `json:"qty_milli"`
		ExpectedVersion int64  `json:"expected_version"`
		Actor           string `json:"actor"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid weight JSON: "+err.Error())
		return
	}
	updated, err := s.store.UpdateOrderItemWeight(r.Context(), orderID, itemID, body.QtyMilli, body.ExpectedVersion, body.Actor)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.broker.Publish("order.updated", updated.ID)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handlePayOrder(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var in domain.PayOrderInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid payment JSON: "+err.Error())
		return
	}
	updated, err := s.store.PayOrder(r.Context(), id, in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.broker.Publish("order.updated", updated.ID)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleVoidOrder(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var body struct {
		ExpectedVersion int64  `json:"expected_version"`
		Reason          string `json:"reason"`
		Actor           string `json:"actor"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid void JSON: "+err.Error())
		return
	}
	updated, err := s.store.VoidOrder(r.Context(), id, body.ExpectedVersion, body.Reason, body.Actor)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.broker.Publish("order.updated", updated.ID)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleGetReceipt(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	ord, err := s.store.GetOrder(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	cfg, err := s.store.GetSettings(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	width := 42
	if rawW := r.URL.Query().Get("width"); rawW != "" {
		if parsed, err := strconv.Atoi(rawW); err == nil {
			width = parsed
		}
	}
	text := interop.FormatReceiptText(ord, cfg, width)
	if strings.EqualFold(r.URL.Query().Get("format"), "text") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=\"receipt-%s.txt\"", ord.QueueNumber))
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, text)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"order":    ord,
		"settings": cfg,
		"text":     text,
	})
}

func (s *Server) handleListAudit(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	evts, err := s.store.ListAuditEvents(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": evts})
}

func (s *Server) handleDailyReport(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, http.StatusBadRequest, "malformed query string")
		return
	}
	date, err := parseOptionalDate(q.Get("date"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	rep, err := s.store.DailyReport(r.Context(), date)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// API — Inter-system CSV & SQLite snapshot handlers
func (s *Server) handleExportCatalogCSV(w http.ResponseWriter, r *http.Request) {
	products, err := s.store.ListProducts(r.Context(), true)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=\"agry-catalog.csv\"")
	w.WriteHeader(http.StatusOK)
	_ = interop.WriteCatalogCSV(w, products)
}

func (s *Server) handleImportCatalogCSV(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, config.MaxRequestBodyBytes)
	products, err := interop.ParseCatalogCSV(r.Body)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	count, err := s.store.UpsertProductsBulk(r.Context(), products)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.broker.Publish("product.updated", 0)
	writeJSON(w, http.StatusOK, map[string]any{"imported": count})
}

func (s *Server) handleExportOrdersCSV(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, http.StatusBadRequest, "malformed query string")
		return
	}
	date, err := parseOptionalDate(q.Get("date"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	orders, err := s.store.ListOrders(r.Context(), store.OrderFilter{
		BusinessDate: date,
		Limit:        500,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	name := "agry-orders.csv"
	if date != "" {
		name = fmt.Sprintf("agry-orders-%s.csv", date)
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	w.WriteHeader(http.StatusOK)
	_ = interop.WriteOrdersCSV(w, orders)
}

func parseOptionalDate(raw string) (string, error) {
	d := strings.TrimSpace(raw)
	if d == "" {
		return "", nil
	}
	if len(d) != 10 {
		return "", fmt.Errorf("%w: date must use YYYY-MM-DD format", domain.ErrInvalidInput)
	}
	if _, err := time.Parse("2006-01-02", d); err != nil {
		return "", fmt.Errorf("%w: date must use YYYY-MM-DD format", domain.ErrInvalidInput)
	}
	return d, nil
}

func (s *Server) handleDownloadBackup(w http.ResponseWriter, r *http.Request) {
	tmpDir, err := os.MkdirTemp("", "agry-backup-*")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create temp backup dir: "+err.Error())
		return
	}
	defer os.RemoveAll(tmpDir)

	snapPath := filepath.Join(tmpDir, "agry-backup.db")
	if err := s.store.BackupTo(r.Context(), snapPath); err != nil {
		writeError(w, http.StatusInternalServerError, "backup failed: "+err.Error())
		return
	}
	f, err := os.Open(snapPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "open backup snapshot: "+err.Error())
		return
	}
	defer f.Close()

	stamp := time.Now().Format("20060102-150405")
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"agry-backup-%s.db\"", stamp))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}

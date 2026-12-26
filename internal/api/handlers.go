package api

import (
	"context"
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
	"github.com/Denberg28/Agry/internal/hardware"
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
		"contract_version": config.APIContractVersion,
		"deployment_mode":  "local-windows",
		"hardware_mode":    "local-direct",
		"sync_mode":        "sse",
		"sync_ownership":   "local-sqlite-primary",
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

// API — Least-privilege public Customer Display Queue (zero PII / financials)
func (s *Server) handleDisplayQueue(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.store.GetSettings(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	laneFilter := strings.TrimSpace(r.URL.Query().Get("lane"))
	orders, err := s.store.ListOrders(r.Context(), store.OrderFilter{ActiveOnly: true, Limit: 100})
	if err != nil {
		writeDomainError(w, err)
		return
	}

	type displayItem struct {
		QueueNumber string `json:"queue_number"`
		Lane        string `json:"lane"`
		VehicleTag  string `json:"vehicle_tag,omitempty"`
		Status      string `json:"status"`
	}

	laneMap := make(map[string]*domain.LaneQueueSummary, len(cfg.Lanes))
	laneOrder := make([]string, 0, len(cfg.Lanes)+2)
	for _, l := range cfg.Lanes {
		laneMap[l] = &domain.LaneQueueSummary{Lane: l}
		laneOrder = append(laneOrder, l)
	}

	allEntries := make([]displayItem, 0, len(orders))
	preparing := make([]displayItem, 0, len(orders))
	ready := make([]displayItem, 0, len(orders))

	for _, o := range orders {
		sum, exists := laneMap[o.Lane]
		if !exists {
			sum = &domain.LaneQueueSummary{Lane: o.Lane}
			laneMap[o.Lane] = sum
			laneOrder = append(laneOrder, o.Lane)
		}
		sum.Total++
		switch o.Status {
		case domain.StatusQueued:
			sum.Queued++
		case domain.StatusPacking:
			sum.Packing++
		case domain.StatusReady:
			sum.Ready++
		}

		if laneFilter != "" && !strings.EqualFold(o.Lane, laneFilter) {
			continue
		}
		entry := displayItem{
			QueueNumber: o.QueueNumber,
			Lane:        o.Lane,
			VehicleTag:  o.VehicleTag,
			Status:      string(o.Status),
		}
		allEntries = append(allEntries, entry)
		if o.Status == domain.StatusReady {
			ready = append(ready, entry)
		} else {
			preparing = append(preparing, entry)
		}
	}

	laneSummary := make([]domain.LaneQueueSummary, 0, len(laneOrder))
	for _, l := range laneOrder {
		laneSummary = append(laneSummary, *laneMap[l])
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"store_name":    cfg.StoreName,
		"store_address": cfg.StoreAddress,
		"lanes":         cfg.Lanes,
		"lane_filter":   laneFilter,
		"lane_summary":  laneSummary,
		"orders":        allEntries,
		"preparing":     preparing,
		"ready":         ready,
	})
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
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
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
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "SETTINGS_UPDATED",
		TargetType:    "settings",
		Detail:        fmt.Sprintf("store=%s tax_bps=%d preorders=%v", updated.StoreName, updated.TaxRateBps, updated.PreordersEnabled),
		IPAddr:        clientIP(r),
	})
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
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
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
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "PRODUCT_CREATED",
		TargetType:    "product",
		TargetID:      fmt.Sprintf("%d", created.ID),
		Detail:        fmt.Sprintf("sku=%s name=%s price_cents=%d", created.SKU, created.Name, created.PriceCents),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("product.updated", created.ID)
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleUpdateProduct(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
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
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "PRODUCT_UPDATED",
		TargetType:    "product",
		TargetID:      fmt.Sprintf("%d", updated.ID),
		Detail:        fmt.Sprintf("sku=%s name=%s price_cents=%d active=%v", updated.SKU, updated.Name, updated.PriceCents, updated.Active),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("product.updated", updated.ID)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleSetProductHold(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var body struct {
		HoldMilli int64  `json:"hold_milli"`
		Reason    string `json:"reason"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid stock hold JSON: "+err.Error())
		return
	}
	updated, err := s.store.SetProductStockHold(r.Context(), id, body.HoldMilli, body.Reason, actor.Username)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "PRODUCT_STOCK_HOLD_UPDATED",
		TargetType:    "product",
		TargetID:      fmt.Sprintf("%d", updated.ID),
		Detail:        fmt.Sprintf("sku=%s hold_milli=%d stock_milli=%d reason=%s", updated.SKU, updated.HoldMilli, updated.StockMilli, body.Reason),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("product.updated", updated.ID)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteProduct(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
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
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "PRODUCT_REMOVED",
		TargetType:    "product",
		TargetID:      fmt.Sprintf("%d", id),
		Detail:        res.Message,
		IPAddr:        clientIP(r),
	})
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
		Lane:         strings.TrimSpace(q.Get("lane")),
		Query:        strings.TrimSpace(q.Get("q")),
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
	actor, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier)
	if !ok {
		return
	}
	var in domain.CreateOrderInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid order JSON: "+err.Error())
		return
	}
	if actor.ID > 0 {
		in.Actor = actor.Username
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
	actor, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier, domain.RolePacking)
	if !ok {
		return
	}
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
	if actor.ID > 0 && actor.Role == domain.RolePacking && target == domain.StatusCompleted {
		writeError(w, http.StatusForbidden, "packing staff cannot complete pickup handoff; Cashier or Manager required")
		return
	}
	actorName := body.Actor
	if actor.ID > 0 {
		actorName = actor.Username
	}
	updated, err := s.store.TransitionOrderStatus(r.Context(), id, target, body.ExpectedVersion, actorName, body.Reason)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.broker.Publish("order.updated", updated.ID)
	if s.cloudBridge != nil && strings.HasPrefix(updated.ClientRequestID, "cloud-preorder:") {
		s.cloudBridge.Wake()
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleUpdateItemWeight(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RolePacking)
	if !ok {
		return
	}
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
	actorName := body.Actor
	if actor.ID > 0 {
		actorName = actor.Username
	}
	updated, err := s.store.UpdateOrderItemWeight(r.Context(), orderID, itemID, body.QtyMilli, body.ExpectedVersion, actorName)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.broker.Publish("order.updated", updated.ID)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handlePayOrder(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier)
	if !ok {
		return
	}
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
	if actor.ID > 0 {
		in.Actor = actor.Username
	}
	updated, err := s.store.PayOrder(r.Context(), id, in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.broker.Publish("order.updated", updated.ID)
	if s.cloudBridge != nil && strings.HasPrefix(updated.ClientRequestID, "cloud-preorder:") {
		s.cloudBridge.Wake()
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleVoidOrder(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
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
	updated, err := s.store.VoidOrder(r.Context(), id, body.ExpectedVersion, body.Reason, actor.Username)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "ORDER_VOIDED",
		TargetType:    "order",
		TargetID:      fmt.Sprintf("%d", updated.ID),
		Detail:        fmt.Sprintf("queue=%s total_cents=%d reason=%s", updated.QueueNumber, updated.TotalCents, updated.VoidReason),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("order.updated", updated.ID)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) resolveReceiptMeta(ctx context.Context, ord domain.Order) interop.ReceiptMeta {
	meta := interop.ReceiptMeta{
		BaggerName: strings.TrimSpace(ord.AssignedPacker),
	}
	if sh, err := s.store.GetOpenShiftForCashier(ctx, ""); err == nil && sh != nil {
		if strings.TrimSpace(sh.CashierUsername) != "" {
			meta.CashierName = strings.TrimSpace(sh.CashierUsername)
		}
		if meta.BaggerName == "" {
			if bagger := interop.ExtractBaggerFromShiftNotes(sh.OpeningNotes); bagger != "" {
				meta.BaggerName = bagger
			}
		}
	}
	if meta.CashierName == "" {
		if events, err := s.store.ListAuditEvents(ctx, ord.ID); err == nil {
			for i := len(events) - 1; i >= 0; i-- {
				a := strings.TrimSpace(events[i].Actor)
				if a != "" && a != "android-customer" && a != "cloud-bridge" {
					meta.CashierName = a
					break
				}
			}
		}
	}
	return meta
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
	tpl := domain.DefaultReceiptTemplate()
	if cfg.ReceiptTemplate != nil {
		tpl = cfg.ReceiptTemplate.Normalize()
	}
	width := tpl.PaperWidth
	if width <= 0 {
		width = s.hw.GetConfig().PrinterWidth
	}
	if width <= 0 {
		width = 32
	}
	if rawW := r.URL.Query().Get("width"); rawW != "" {
		if parsed, err := strconv.Atoi(rawW); err == nil {
			width = parsed
		}
	}
	meta := s.resolveReceiptMeta(r.Context(), ord)
	copyMode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("copy")))
	if copyMode != "packing" && copyMode != "both" {
		copyMode = "cashier"
	}
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "escpos" {
		raw := hardware.EncodeSyncedReceiptsESCPOSWithMeta(ord, cfg, width, false, copyMode, meta)
		suffix := ""
		if copyMode != "cashier" {
			suffix = "-" + copyMode
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"receipt-%s%s.escpos\"", ord.QueueNumber, suffix))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
		return
	}
	cashierText := interop.FormatReceiptTextWithMeta(ord, cfg, width, meta)
	packingText := interop.FormatPackingSlipTextWithMeta(ord, cfg, width, meta)
	text := cashierText
	if copyMode == "packing" {
		text = packingText
	} else if copyMode == "both" {
		text = cashierText + "\n" + packingText
	}
	if format == "text" {
		suffix := ""
		if copyMode != "cashier" {
			suffix = "-" + copyMode
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=\"receipt-%s%s.txt\"", ord.QueueNumber, suffix))
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, text)
		return
	}
	siNumber := domain.FormatSINumber(ord.ID, tpl)
	controlCode := domain.ComputeOrderControlCode(ord, tpl)
	writeJSON(w, http.StatusOK, map[string]any{
		"order":        ord,
		"settings":     cfg,
		"width":        width,
		"copy":         copyMode,
		"text":         text,
		"packing_text": packingText,
		"si_number":    siNumber,
		"control_code": controlCode,
		"cashier_name": meta.CashierName,
		"bagger_name":  meta.BaggerName,
		"show_barcode": tpl.ShowBarcode,
	})
}

// handleLookupOrderByControlCode verifies a scanned 1D receipt barcode, SI #, Queue #, or Claim Code
// as a physical release control check at Pickup Window or Cashier.
func (s *Server) handleLookupOrderByControlCode(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier, domain.RolePacking); !ok {
		return
	}
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		writeError(w, http.StatusBadRequest, "query parameter 'code' is required")
		return
	}
	cfg, err := s.store.GetSettings(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	tpl := domain.DefaultReceiptTemplate()
	if cfg.ReceiptTemplate != nil {
		tpl = cfg.ReceiptTemplate.Normalize()
	}
	ord, matchedBy, tamperOK, err := s.store.FindOrderByControlCode(r.Context(), code, tpl)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	meta := s.resolveReceiptMeta(r.Context(), ord)
	siNumber := domain.FormatSINumber(ord.ID, tpl)
	controlCode := domain.ComputeOrderControlCode(ord, tpl)

	verdict := "OK_TO_RELEASE"
	msg := "Receipt verified & PAID — OK to release items."
	switch {
	case !tamperOK:
		verdict = "CHECKSUM_MISMATCH"
		msg = "WARNING: Barcode checksum mismatch! Verify items & total manually before releasing."
	case ord.Status == domain.StatusVoided || ord.Status == domain.StatusCancelled || ord.Status == domain.StatusAbandoned:
		verdict = "VOIDED_OR_CANCELLED"
		msg = fmt.Sprintf("DO NOT RELEASE: Order is %s.", ord.Status)
	case ord.Status == domain.StatusCompleted:
		verdict = "ALREADY_COMPLETED"
		msg = "DUPLICATE RECEIPT WARNING: Order was already released/completed!"
	case ord.PaymentStatus != domain.PaymentPaid:
		verdict = "UNPAID"
		msg = fmt.Sprintf("UNPAID ORDER (%s): Collect payment before releasing.", ord.PaymentStatus)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"found":           true,
		"matched_by":      matchedBy,
		"tamper_ok":       tamperOK,
		"release_verdict": verdict,
		"verdict_message": msg,
		"si_number":       siNumber,
		"control_code":    controlCode,
		"cashier_name":    meta.CashierName,
		"bagger_name":     meta.BaggerName,
		"order":           ord,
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
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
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
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "CATALOG_CSV_IMPORTED",
		TargetType:    "catalog",
		Detail:        fmt.Sprintf("upserted %d products", count),
		IPAddr:        clientIP(r),
	})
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
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin)
	if !ok {
		return
	}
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

	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "BACKUP_DOWNLOADED",
		TargetType:    "database",
		Detail:        "hot VACUUM INTO snapshot exported",
		IPAddr:        clientIP(r),
	})

	stamp := time.Now().Format("20060102-150405")
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"agry-backup-%s.db\"", stamp))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}

func (s *Server) handleListBackups(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireRoles(w, r, domain.RoleAdmin); !ok {
		return
	}
	backups, err := s.store.ListLocalBackups(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sync_ownership": "local-sqlite-primary",
		"backup_dir":     s.store.BackupDir(),
		"restore_hint":   "Stop agry.exe, then run: agry.exe --restore <backup-file.db> --db <agry.db>",
		"backups":        backups,
	})
}

func (s *Server) handleCreateBackup(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin)
	if !ok {
		return
	}
	entry, err := s.store.CreateManualBackup(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "BACKUP_CREATED",
		TargetType:    "database",
		TargetID:      entry.Name,
		Detail:        fmt.Sprintf("size=%d sha256=%s", entry.SizeBytes, entry.SHA256),
		IPAddr:        clientIP(r),
	})
	writeJSON(w, http.StatusCreated, entry)
}

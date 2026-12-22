package api

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/interop"
)

// API — Phase 4 Agricultural Inventory Management & Business Reporting Handlers
// Mutations (suppliers, purchase orders, receiving, wastage, stocktake) require
// ADMIN or MANAGER sessions; read-only reports/valuation/exports honor staff RBAC.

func (s *Server) handleListSuppliers(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier, domain.RolePacking); !ok {
		return
	}
	includeInactive := r.URL.Query().Get("include_inactive") == "1" || r.URL.Query().Get("include_inactive") == "true"
	suppliers, err := s.store.ListSuppliers(r.Context(), includeInactive)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"suppliers": suppliers})
}

func (s *Server) handleCreateSupplier(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	var in domain.Supplier
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid supplier JSON: "+err.Error())
		return
	}
	created, err := s.store.CreateSupplier(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "SUPPLIER_CREATED",
		TargetType:    "supplier",
		TargetID:      fmt.Sprintf("%d", created.ID),
		Detail:        fmt.Sprintf("code=%s name=%s", created.Code, created.Name),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("inventory.updated", created.ID)
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleUpdateSupplier(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var in domain.Supplier
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid supplier JSON: "+err.Error())
		return
	}
	in.ID = id
	updated, err := s.store.UpdateSupplier(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "SUPPLIER_UPDATED",
		TargetType:    "supplier",
		TargetID:      fmt.Sprintf("%d", updated.ID),
		Detail:        fmt.Sprintf("code=%s name=%s active=%v", updated.Code, updated.Name, updated.Active),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("inventory.updated", updated.ID)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleListPurchaseOrders(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier, domain.RolePacking); !ok {
		return
	}
	q := r.URL.Query()
	var supplierID int64
	if raw := strings.TrimSpace(q.Get("supplier_id")); raw != "" {
		supplierID, _ = strconv.ParseInt(raw, 10, 64)
	}
	limit := 50
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	pos, err := s.store.ListPurchaseOrders(r.Context(), q.Get("status"), supplierID, limit)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"purchase_orders": pos})
}

func (s *Server) handleGetPurchaseOrder(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier, domain.RolePacking); !ok {
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	po, err := s.store.GetPurchaseOrder(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, po)
}

func (s *Server) handleCreatePurchaseOrder(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	var in domain.CreatePOInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid purchase order JSON: "+err.Error())
		return
	}
	in.CreatedBy = actor.Username
	created, err := s.store.CreatePurchaseOrder(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "PO_CREATED",
		TargetType:    "purchase_order",
		TargetID:      fmt.Sprintf("%d", created.ID),
		Detail:        fmt.Sprintf("po=%s supplier=%s items=%d total_cost_cents=%d", created.PONumber, created.SupplierName, len(created.Items), created.TotalCostCents),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("inventory.updated", created.ID)
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleReceivePurchaseOrder(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var in domain.ReceivePOInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid PO receive JSON: "+err.Error())
		return
	}
	in.Actor = actor.Username
	updated, err := s.store.ReceivePurchaseOrder(r.Context(), id, in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "PO_RECEIVED",
		TargetType:    "purchase_order",
		TargetID:      fmt.Sprintf("%d", updated.ID),
		Detail:        fmt.Sprintf("po=%s status=%s received_cost_cents=%d", updated.PONumber, updated.Status, updated.ReceivedCostCents),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("product.updated", updated.ID)
	s.broker.Publish("inventory.updated", updated.ID)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleCancelPurchaseOrder(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	updated, err := s.store.CancelPurchaseOrder(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "PO_CANCELLED",
		TargetType:    "purchase_order",
		TargetID:      fmt.Sprintf("%d", updated.ID),
		Detail:        fmt.Sprintf("po=%s", updated.PONumber),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("inventory.updated", updated.ID)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleListInventoryLots(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier, domain.RolePacking); !ok {
		return
	}
	q := r.URL.Query()
	var productID int64
	if raw := strings.TrimSpace(q.Get("product_id")); raw != "" {
		productID, _ = strconv.ParseInt(raw, 10, 64)
	}
	expiringDays := 0
	if raw := strings.TrimSpace(q.Get("expiring_days")); raw != "" {
		expiringDays, _ = strconv.Atoi(raw)
	}
	lots, err := s.store.ListInventoryLots(r.Context(), productID, q.Get("status"), expiringDays)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lots": lots})
}

func (s *Server) handleListInventoryAdjustments(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier); !ok {
		return
	}
	q := r.URL.Query()
	limit := 100
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	rows, err := s.store.ListInventoryAdjustments(r.Context(), q.Get("from"), q.Get("to"), q.Get("type"), limit)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"adjustments": rows})
}

func (s *Server) handleRecordInventoryAdjustment(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	var in domain.InventoryAdjustmentInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid inventory adjustment JSON: "+err.Error())
		return
	}
	in.Actor = actor.Username
	created, err := s.store.RecordInventoryAdjustment(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "INVENTORY_ADJUSTED",
		TargetType:    "product",
		TargetID:      fmt.Sprintf("%d", created.ProductID),
		Detail:        fmt.Sprintf("type=%s sku=%s delta_milli=%d cost_impact_cents=%d reason=%s", created.AdjustmentType, created.SKU, created.DeltaMilli, created.CostImpactCents, created.Reason),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("product.updated", created.ProductID)
	s.broker.Publish("inventory.updated", created.ID)
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleCommitStocktake(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	var in domain.StocktakeInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid stocktake JSON: "+err.Error())
		return
	}
	in.Actor = actor.Username
	adjustments, err := s.store.CommitStocktake(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "STOCKTAKE_COMMITTED",
		TargetType:    "inventory",
		Detail:        fmt.Sprintf("items=%d reason=%s", len(adjustments), in.Reason),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("product.updated", 0)
	s.broker.Publish("inventory.updated", 0)
	writeJSON(w, http.StatusCreated, map[string]any{"adjustments": adjustments})
}

func (s *Server) handleInventoryValuation(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier); !ok {
		return
	}
	expDays := 7
	if raw := strings.TrimSpace(r.URL.Query().Get("expiring_days")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			expDays = n
		}
	}
	rep, err := s.store.InventoryValuationReport(r.Context(), expDays)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleBusinessReport(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier); !ok {
		return
	}
	q := r.URL.Query()
	rep, err := s.store.BusinessReport(r.Context(), q.Get("from"), q.Get("to"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleExportInventoryValuationCSV(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager); !ok {
		return
	}
	rep, err := s.store.InventoryValuationReport(r.Context(), 7)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="agry-inventory-valuation-%s.csv"`, url.PathEscape(rep.AsOfDate)))
	w.WriteHeader(http.StatusOK)
	_ = interop.WriteInventoryValuationCSV(w, rep)
}

func (s *Server) handleExportWastageCSV(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager); !ok {
		return
	}
	q := r.URL.Query()
	rows, err := s.store.ListInventoryAdjustments(r.Context(), q.Get("from"), q.Get("to"), q.Get("type"), 250)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	label := nonEmptyStr(q.Get("from"), "all")
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="agry-wastage-adjustments-%s.csv"`, url.PathEscape(label)))
	w.WriteHeader(http.StatusOK)
	_ = interop.WriteWastageCSV(w, rows)
}

func (s *Server) handleExportProfitabilityCSV(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager); !ok {
		return
	}
	q := r.URL.Query()
	rep, err := s.store.BusinessReport(r.Context(), q.Get("from"), q.Get("to"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="agry-profitability-%s-to-%s.csv"`, url.PathEscape(rep.FromDate), url.PathEscape(rep.ToDate)))
	w.WriteHeader(http.StatusOK)
	_ = interop.WriteProfitabilityCSV(w, rep)
}

func (s *Server) handleExportPurchasesCSV(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager); !ok {
		return
	}
	q := r.URL.Query()
	var supplierID int64
	if raw := strings.TrimSpace(q.Get("supplier_id")); raw != "" {
		supplierID, _ = strconv.ParseInt(raw, 10, 64)
	}
	pos, err := s.store.ListPurchaseOrders(r.Context(), q.Get("status"), supplierID, 200)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="agry-supplier-purchases.csv"`)
	w.WriteHeader(http.StatusOK)
	_ = interop.WritePurchasesCSV(w, pos)
}

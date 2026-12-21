package api

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/Denberg28/Agry/internal/domain"
)

// API — Role-Protected Batch Stock Acceptance & Database Integrity Verification
func (s *Server) handleReceiveStockBatch(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	var in domain.StockReceiveInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid stock batch JSON: "+err.Error())
		return
	}
	in.Actor = actor.Username
	res, created, err := s.store.ReceiveStockBatch(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if created {
		_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
			ActorUserID:   actor.ID,
			ActorUsername: actor.Username,
			ActorRole:     string(actor.Role),
			Action:        "STOCK_BATCH_RECEIVED",
			TargetType:    "stock_batch",
			TargetID:      fmt.Sprintf("%d", res.BatchID),
			Detail:        fmt.Sprintf("ref=%s supplier=%s items=%d", res.BatchRef, res.Supplier, res.ItemCount),
			IPAddr:        clientIP(r),
		})
		s.broker.Publish("product.updated", res.BatchID)
		writeJSON(w, http.StatusCreated, res)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListStockMovements(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	moves, err := s.store.ListStockMovements(r.Context(), limit)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"movements": moves})
}

func (s *Server) handleVerifyDB(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin)
	if !ok {
		return
	}
	rep, err := s.store.VerifyIntegrity(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "database integrity check failed: "+err.Error())
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "DB_INTEGRITY_VERIFIED",
		TargetType:    "database",
		Detail:        fmt.Sprintf("ok=%v fk_issues=%d schema=v%d", rep.OK, rep.ForeignKeyIssues, rep.SchemaVersion),
		IPAddr:        clientIP(r),
	})
	writeJSON(w, http.StatusOK, rep)
}

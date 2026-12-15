package api

import (
	"net/http"
	"strconv"

	"github.com/Denberg28/Agry/internal/domain"
)

// API — Admin Batch Stock Acceptance & Database Integrity Verification
func (s *Server) handleReceiveStockBatch(w http.ResponseWriter, r *http.Request) {
	adminUser, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var in domain.StockReceiveInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid stock batch JSON: "+err.Error())
		return
	}
	if in.Actor == "" {
		in.Actor = adminUser
	}
	res, created, err := s.store.ReceiveStockBatch(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if created {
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
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	rep, err := s.store.VerifyIntegrity(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "database integrity check failed: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

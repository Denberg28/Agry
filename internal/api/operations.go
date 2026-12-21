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

// API — Phase 3 Drive-Through Operations & Cashier Shift Handlers

func (s *Server) handleAssignOrder(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier, domain.RolePacking)
	if !ok {
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var in domain.AssignOrderInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid assign JSON: "+err.Error())
		return
	}
	if actor.ID > 0 {
		in.Actor = actor.Username
	}
	updated, err := s.store.AssignOrder(r.Context(), id, in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.broker.Publish("order.updated", updated.ID)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleRecallOrder(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier, domain.RolePacking)
	if !ok {
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var in domain.RecallOrderInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid recall JSON: "+err.Error())
		return
	}
	if actor.ID > 0 {
		in.Actor = actor.Username
	}
	updated, err := s.store.RecallOrder(r.Context(), id, in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: nonEmptyStr(actor.Username, in.Actor, "station"),
		ActorRole:     string(actor.Role),
		Action:        "ORDER_RECALLED",
		TargetType:    "order",
		TargetID:      fmt.Sprintf("%d", updated.ID),
		Detail:        fmt.Sprintf("queue=%s status=%s lane=%s reason=%s", updated.QueueNumber, updated.Status, updated.Lane, in.Reason),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("order.updated", updated.ID)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleVerifyPickup(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier)
	if !ok {
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var in domain.VerifyPickupInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid pickup verification JSON: "+err.Error())
		return
	}
	if actor.ID > 0 {
		in.Actor = actor.Username
	}
	updated, err := s.store.VerifyOrderPickup(r.Context(), id, in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.broker.Publish("order.updated", updated.ID)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleAbandonOrder(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier)
	if !ok {
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var in domain.AbandonOrderInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid abandon JSON: "+err.Error())
		return
	}
	if actor.ID > 0 {
		in.Actor = actor.Username
	}
	updated, err := s.store.AbandonOrder(r.Context(), id, in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	restoreStock := true
	if in.RestoreStock != nil {
		restoreStock = *in.RestoreStock
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: nonEmptyStr(actor.Username, in.Actor, "station"),
		ActorRole:     string(actor.Role),
		Action:        "ORDER_ABANDONED",
		TargetType:    "order",
		TargetID:      fmt.Sprintf("%d", updated.ID),
		Detail:        fmt.Sprintf("queue=%s type=%s restore_stock=%v reason=%s", updated.QueueNumber, updated.ExceptionType, restoreStock, updated.VoidReason),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("order.updated", updated.ID)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleListShifts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier); !ok {
		return
	}
	if strings.Contains(r.URL.RawQuery, ";") {
		writeError(w, http.StatusBadRequest, "malformed query string")
		return
	}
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
	status := strings.ToUpper(strings.TrimSpace(q.Get("status")))
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			limit = n
		}
	}
	shifts, err := s.store.ListCashierShifts(r.Context(), date, status, limit)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"shifts": shifts})
}

func (s *Server) handleCurrentShift(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier, domain.RolePacking)
	if !ok {
		return
	}
	username := strings.TrimSpace(r.URL.Query().Get("cashier"))
	if username == "" && actor.ID > 0 {
		username = actor.Username
	}
	sh, err := s.store.GetOpenShiftForCashier(r.Context(), username)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	// If signed-in manager/cashier has no personal open shift, check any active open shift for visibility.
	if sh == nil && username != "" {
		sh, err = s.store.GetOpenShiftForCashier(r.Context(), "")
		if err != nil {
			writeDomainError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"shift": sh})
}

func (s *Server) handleOpenShift(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier)
	if !ok {
		return
	}
	var in domain.OpenShiftInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid shift open JSON: "+err.Error())
		return
	}
	if actor.ID > 0 {
		in.CashierUserID = actor.ID
		if in.CashierUsername == "" || (actor.Role == domain.RoleCashier) {
			in.CashierUsername = actor.Username
		}
	} else if in.CashierUsername == "" {
		in.CashierUsername = "cashier"
	}
	sh, err := s.store.OpenCashierShift(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: nonEmptyStr(actor.Username, sh.CashierUsername, "cashier"),
		ActorRole:     string(actor.Role),
		Action:        "SHIFT_OPENED",
		TargetType:    "shift",
		TargetID:      fmt.Sprintf("%d", sh.ID),
		Detail:        fmt.Sprintf("cashier=%s station=%s lane=%s float_cents=%d", sh.CashierUsername, sh.StationName, sh.Lane, sh.OpeningFloatCents),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("settings.updated", 0)
	writeJSON(w, http.StatusCreated, sh)
}

func (s *Server) handleShiftMovement(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier)
	if !ok {
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var in domain.CashDrawerMovementInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid drawer movement JSON: "+err.Error())
		return
	}
	if actor.ID > 0 {
		in.Actor = actor.Username
	}
	updated, err := s.store.RecordCashDrawerMovement(r.Context(), id, in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: nonEmptyStr(actor.Username, in.Actor, "cashier"),
		ActorRole:     string(actor.Role),
		Action:        "DRAWER_" + strings.ToUpper(strings.TrimSpace(in.MovementType)),
		TargetType:    "shift",
		TargetID:      fmt.Sprintf("%d", updated.ID),
		Detail:        fmt.Sprintf("amount_cents=%d reason=%s expected_cash_cents=%d", in.AmountCents, in.Reason, updated.ExpectedCashCents),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("settings.updated", 0)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleCloseShift(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier)
	if !ok {
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var in domain.CloseShiftInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid shift close JSON: "+err.Error())
		return
	}
	if actor.ID > 0 {
		in.ClosedBy = actor.Username
	}
	closed, err := s.store.CloseCashierShift(r.Context(), id, in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: nonEmptyStr(actor.Username, closed.ClosedBy, "cashier"),
		ActorRole:     string(actor.Role),
		Action:        "SHIFT_CLOSED",
		TargetType:    "shift",
		TargetID:      fmt.Sprintf("%d", closed.ID),
		Detail:        fmt.Sprintf("cashier=%s expected=%d counted=%d variance=%d", closed.CashierUsername, closed.ExpectedCashCents, closed.CountedCashCents, closed.VarianceCents),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("settings.updated", 0)
	writeJSON(w, http.StatusOK, closed)
}

func (s *Server) handleExportShiftsCSV(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier); !ok {
		return
	}
	if strings.Contains(r.URL.RawQuery, ";") {
		writeError(w, http.StatusBadRequest, "malformed query string")
		return
	}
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
	shifts, err := s.store.ListCashierShifts(r.Context(), date, "", 200)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	name := "agry-shifts.csv"
	if date != "" {
		name = fmt.Sprintf("agry-shifts-%s.csv", date)
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	w.WriteHeader(http.StatusOK)
	_ = interop.WriteShiftsCSV(w, shifts)
}

func nonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

package api

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"

	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/hardware"
)

// API — Local Hardware Peripheral Endpoints (Phase 6)
// Exposes pure-Go ESC/POS thermal printing, RJ11 cash drawer kick, and serial/TCP/simulator
// weighing scale reading with RBAC enforcement and system audit trails.

func (s *Server) handleHardwareStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier, domain.RolePacking); !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.hw.Status())
}

func (s *Server) handleUpdateHardwareConfig(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	var in hardware.Config
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid hardware config JSON: "+err.Error())
		return
	}
	saved, err := s.store.SaveHardwareConfig(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	applied, err := s.hw.SetConfig(saved)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "HARDWARE_CONFIG_UPDATED",
		TargetType:    "hardware",
		TargetID:      "local",
		Detail: fmt.Sprintf("printer=%s(%s,%dcols,drawer=%v) scale=%s(%s,baud=%d,max_age_ms=%d)",
			applied.PrinterMode, applied.PrinterTarget, applied.PrinterWidth, applied.DrawerEnabled,
			applied.ScaleMode, applied.ScaleTarget, applied.ScaleBaud, applied.ScaleMaxAgeMs),
		IPAddr: clientIP(r),
	})
	s.broker.Publish("hardware.updated", 0)
	writeJSON(w, http.StatusOK, s.hw.Status())
}

func (s *Server) handleTestPrinter(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier)
	if !ok {
		return
	}
	if !isCashierLocalLoopback(r) {
		writeError(w, http.StatusForbidden, "Direct printer test is restricted to the Cashier PC area only.")
		return
	}
	var body struct {
		KickDrawer bool `json:"kick_drawer"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSON(w, r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid printer test JSON: "+err.Error())
			return
		}
	}
	cfg, err := s.store.GetSettings(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	bytesSent, err := s.hw.PrintTestTicket(r.Context(), cfg, body.KickDrawer)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, hardware.ErrBrowserPrintMode) {
			status = http.StatusBadRequest
		}
		writeError(w, status, err.Error())
		return
	}
	if actor.ID > 0 {
		_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
			ActorUserID:   actor.ID,
			ActorUsername: actor.Username,
			ActorRole:     string(actor.Role),
			Action:        "PRINTER_TEST_PRINTED",
			TargetType:    "hardware",
			TargetID:      "printer",
			Detail:        fmt.Sprintf("bytes=%d kick_drawer=%v", bytesSent, body.KickDrawer),
			IPAddr:        clientIP(r),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"bytes_sent": bytesSent,
		"status":     s.hw.Status(),
	})
}

func (s *Server) handleKickDrawer(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier)
	if !ok {
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSON(w, r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid drawer kick JSON: "+err.Error())
			return
		}
	}
	reason := strings.TrimSpace(body.Reason)
	if reason == "" {
		reason = "manual cash drawer open"
	}
	if err := s.hw.KickDrawer(r.Context()); err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, hardware.ErrBrowserPrintMode) || strings.Contains(err.Error(), "disabled") {
			status = http.StatusBadRequest
		}
		writeError(w, status, err.Error())
		return
	}
	actorName := "cashier"
	actorRole := string(domain.RoleCashier)
	if actor.ID > 0 {
		actorName = actor.Username
		actorRole = string(actor.Role)
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actorName,
		ActorRole:     actorRole,
		Action:        "CASH_DRAWER_KICKED",
		TargetType:    "hardware",
		TargetID:      "drawer",
		Detail:        reason,
		IPAddr:        clientIP(r),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"reason": reason,
		"status": s.hw.Status(),
	})
}

func (s *Server) handleReadScale(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier, domain.RolePacking); !ok {
		return
	}
	reading, err := s.hw.ReadScale(r.Context())
	if err != nil {
		status := http.StatusBadGateway
		if strings.Contains(err.Error(), "keyboard-wedge") || strings.Contains(err.Error(), "overload") || strings.Contains(err.Error(), "negative") {
			status = http.StatusBadRequest
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, reading)
}

func (s *Server) handleSimulateScale(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager, domain.RolePacking); !ok {
		return
	}
	var body struct {
		Frame string `json:"frame"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid scale simulate JSON: "+err.Error())
		return
	}
	reading, err := s.hw.SimulateScaleFrame(body.Frame)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, reading)
}

func isCashierLocalLoopback(r *http.Request) bool {
	ip := net.ParseIP(strings.TrimSpace(clientIP(r)))
	return ip != nil && ip.IsLoopback()
}

func (s *Server) handlePrintOrder(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier)
	if !ok {
		return
	}
	// Printing is restricted exclusively to the Cashier PC area (local hub loopback)
	// so packing/pickup/kiosk LAN tablets cannot trigger remote thermal printer output.
	if !isCashierLocalLoopback(r) {
		_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
			ActorUserID:   actor.ID,
			ActorUsername: actor.Username,
			ActorRole:     string(actor.Role),
			Action:        "PRINT_BLOCKED_REMOTE_STATION",
			TargetType:    "hardware",
			TargetID:      "printer",
			Detail:        fmt.Sprintf("blocked remote print attempt from %s", clientIP(r)),
			IPAddr:        clientIP(r),
		})
		writeError(w, http.StatusForbidden, "Direct receipt printing is restricted to the Cashier PC area only.")
		return
	}
	id, err := parsePathID(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var body struct {
		KickDrawer bool   `json:"kick_drawer"`
		CustomText string `json:"custom_text"`
		Width      int    `json:"width"`
		FeedLines  *int   `json:"feed_lines"`
		Copy       string `json:"copy"` // "cashier" (default) | "packing" | "both"
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSON(w, r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid print request JSON: "+err.Error())
			return
		}
	}
	copyMode := strings.ToLower(strings.TrimSpace(body.Copy))
	if copyMode != "packing" && copyMode != "both" {
		copyMode = "cashier"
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
	var (
		bytesSent    int
		printerUsed  string
		autoDetected bool
	)
	edited := strings.TrimSpace(body.CustomText) != ""
	if edited {
		feedLines := 2
		if cfg.ReceiptTemplate != nil {
			feedLines = cfg.ReceiptTemplate.Normalize().FeedLines
		}
		if body.FeedLines != nil {
			feedLines = *body.FeedLines
		}
		bytesSent, printerUsed, autoDetected, err = s.hw.PrintCustomTextDetailed(r.Context(), ord.QueueNumber, body.CustomText, body.Width, body.KickDrawer, feedLines)
	} else {
		meta := s.resolveReceiptMeta(r.Context(), ord)
		bytesSent, printerUsed, autoDetected, err = s.hw.PrintReceiptCopyDetailedWithMeta(r.Context(), ord, cfg, body.Width, body.KickDrawer, copyMode, meta)
	}
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, hardware.ErrBrowserPrintMode) {
			status = http.StatusBadRequest
		}
		writeError(w, status, err.Error())
		return
	}
	if actor.ID > 0 {
		_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
			ActorUserID:   actor.ID,
			ActorUsername: actor.Username,
			ActorRole:     string(actor.Role),
			Action:        "ORDER_RECEIPT_PRINTED",
			TargetType:    "order",
			TargetID:      fmt.Sprintf("%d", ord.ID),
			Detail:        fmt.Sprintf("queue=%s copy=%s target=%s bytes=%d kick_drawer=%v edited=%v auto=%v", ord.QueueNumber, copyMode, printerUsed, bytesSent, body.KickDrawer, edited, autoDetected),
			IPAddr:        clientIP(r),
		})
	}
	mode := s.hw.GetConfig().PrinterMode
	if autoDetected {
		mode = hardware.PrinterModeWinSpool
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"order_id":       ord.ID,
		"queue_number":   ord.QueueNumber,
		"copy":           copyMode,
		"bytes_sent":     bytesSent,
		"printer_mode":   mode,
		"printer_target": printerUsed,
		"auto_detected":  autoDetected,
		"edited":         edited,
	})
}

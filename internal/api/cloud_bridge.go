package api

import (
	"fmt"
	"net/http"

	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/store"
)

// API — Optional Cloud Pre-Order Sync Bridge (Option 1 Router: Local LAN + Online 4G Preorders)
// Lets the local Windows Cashier PC pull remote 4G/5G customer preorders from Cloudflare D1
// while keeping all 5 booth tablets and thermal printing 100% offline-resilient over LAN.

func (s *Server) handleGetCloudSyncStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier, domain.RolePacking); !ok {
		return
	}
	if s.cloudBridge != nil {
		writeJSON(w, http.StatusOK, s.cloudBridge.Status(r.Context()))
		return
	}
	cfg, err := s.store.GetCloudBridgeConfig(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	state := "disabled"
	if cfg.Enabled && cfg.CloudURL != "" {
		state = "idle"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":      cfg.Enabled,
		"cloud_url":    cfg.CloudURL,
		"pin_set":      cfg.CloudPIN != "",
		"interval_sec": cfg.IntervalSec,
		"state":        state,
	})
}

func (s *Server) handleUpdateCloudSyncConfig(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	var in struct {
		Enabled     bool   `json:"enabled"`
		CloudURL    string `json:"cloud_url"`
		CloudPIN    string `json:"cloud_pin"`
		ClearPIN    bool   `json:"clear_pin"`
		IntervalSec int    `json:"interval_sec"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid cloud sync config JSON: "+err.Error())
		return
	}
	cfg, err := s.store.SaveCloudBridgeConfig(r.Context(), store.CloudBridgeConfig{
		Enabled:     in.Enabled,
		CloudURL:    in.CloudURL,
		CloudPIN:    in.CloudPIN,
		IntervalSec: in.IntervalSec,
	}, !in.ClearPIN)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "CLOUD_BRIDGE_CONFIGURED",
		TargetType:    "cloud_bridge",
		TargetID:      cfg.CloudURL,
		Detail:        fmt.Sprintf("enabled=%v interval=%ds pin_set=%v", cfg.Enabled, cfg.IntervalSec, cfg.CloudPIN != ""),
		IPAddr:        clientIP(r),
	})

	if s.cloudBridge != nil {
		snap := s.cloudBridge.RunOnce(r.Context())
		s.cloudBridge.Wake()
		writeJSON(w, http.StatusOK, snap)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":      cfg.Enabled,
		"cloud_url":    cfg.CloudURL,
		"pin_set":      cfg.CloudPIN != "",
		"interval_sec": cfg.IntervalSec,
		"state":        "idle",
	})
}

func (s *Server) handleTriggerCloudSync(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier); !ok {
		return
	}
	if s.cloudBridge == nil {
		writeError(w, http.StatusServiceUnavailable, "cloud preorder sync bridge is not initialized")
		return
	}
	snap := s.cloudBridge.RunOnce(r.Context())
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handlePushCloudCatalogAndQR(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	if s.cloudBridge == nil {
		writeError(w, http.StatusServiceUnavailable, "cloud preorder sync bridge is not initialized")
		return
	}
	res, err := s.cloudBridge.PushCatalogAndQR(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "CLOUD_CATALOG_QR_PUSHED",
		TargetType:    "cloud_bridge",
		TargetID:      "catalog_qr",
		Detail:        fmt.Sprintf("synced=%v", res["products_synced"]),
		IPAddr:        clientIP(r),
	})
	writeJSON(w, http.StatusOK, res)
}

package api

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Denberg28/Agry/internal/config"
	"github.com/Denberg28/Agry/internal/domain"
	"github.com/Denberg28/Agry/internal/interop"
	"github.com/Denberg28/Agry/internal/network"
	"github.com/Denberg28/Agry/internal/store"
)

// API — Booth Wi-Fi Modem LAN & Multi-Tablet Station Setup Endpoints
// Enables the Windows Cashier PC to stay online via Wi-Fi modem LAN while serving
// Packing 1/2 and Pickup Lane 1/2/Walkup tablets over the same local router.

func (s *Server) activeListenPort() int {
	_, p, err := net.SplitHostPort(s.cfg.ListenAddr)
	if err == nil {
		if n, convErr := strconv.Atoi(p); convErr == nil && n > 0 {
			return n
		}
	}
	return 8787
}

func (s *Server) resolveConfigFilePath() string {
	if strings.TrimSpace(s.cfg.ConfigFile) != "" {
		return s.cfg.ConfigFile
	}
	return config.DefaultConfigFile
}

func (s *Server) handleGetNetworkStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier, domain.RolePacking); !ok {
		return
	}
	netCfg, err := s.store.GetBoothNetworkConfig(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	adapters := network.InspectAdapters()
	hubIP := network.PrimaryHubIP(netCfg.PreferredHubIP, adapters)
	port := s.activeListenPort()
	hubBaseURL := fmt.Sprintf("http://%s:%d", hubIP, port)
	gateway := netCfg.ModemGatewayIP
	if gateway == "" {
		gateway = network.SuggestGatewayIP(hubIP)
	}

	stations := s.stations.Snapshot(netCfg.StationRoster, 45*time.Second)
	onlineCount := 0
	for _, st := range stations {
		if st.Online {
			onlineCount++
		}
	}

	var internet *network.InternetProbeResult
	if r.URL.Query().Get("probe") == "1" || strings.EqualFold(r.URL.Query().Get("probe"), "true") {
		cloudURL := ""
		if cb, cbErr := s.store.GetCloudBridgeConfig(r.Context()); cbErr == nil && cb.Enabled {
			cloudURL = cb.CloudURL
		}
		res := network.CheckInternet(r.Context(), cloudURL)
		internet = &res
	}

	// Never expose raw Wi-Fi password in JSON status responses; report wifi_password_set instead.
	safeCfg := map[string]any{
		"lan_enabled":       netCfg.LANEnabled,
		"wifi_ssid":         netCfg.WiFiSSID,
		"wifi_password_set": strings.TrimSpace(netCfg.WiFiPassword) != "",
		"wifi_security":     netCfg.WiFiSecurity,
		"modem_gateway_ip":  gateway,
		"preferred_hub_ip":  netCfg.PreferredHubIP,
		"lan_port":          netCfg.LANPort,
		"station_roster":    netCfg.StationRoster,
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"deployment_mode":  "local-windows",
		"listen_addr":      s.cfg.ListenAddr,
		"lan_exposed":      s.cfg.IsLANExposed(),
		"lan_pin_required": s.cfg.LANPin != "",
		"hub_ip":           hubIP,
		"hub_port":         port,
		"hub_url":          hubBaseURL,
		"kiosk_url":        hubBaseURL + "/kiosk",
		"packing_url":      hubBaseURL + "/packing",
		"pickup_url":       hubBaseURL + "/pickup",
		"customer_url":     hubBaseURL + "/customer",
		"preorder_url":     hubBaseURL + "/preorder",
		"modem_admin_url":  "http://" + gateway,
		"adapters":         adapters,
		"config":           safeCfg,
		"stations":         stations,
		"online_stations":  onlineCount,
		"total_stations":   len(stations),
		"internet":         internet,
		"checked_at_utc":   time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleUpdateNetworkConfig(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	var in struct {
		LANEnabled     bool                     `json:"lan_enabled"`
		WiFiSSID       string                   `json:"wifi_ssid"`
		WiFiPassword   string                   `json:"wifi_password"`
		ClearPassword  bool                     `json:"clear_password"`
		WiFiSecurity   string                   `json:"wifi_security"`
		ModemGatewayIP string                   `json:"modem_gateway_ip"`
		PreferredHubIP string                   `json:"preferred_hub_ip"`
		LANPort        int                      `json:"lan_port"`
		StationRoster  []store.BoothStationSpec `json:"station_roster"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid booth network config JSON: "+err.Error())
		return
	}
	saved, err := s.store.SaveBoothNetworkConfig(r.Context(), store.BoothNetworkConfig{
		LANEnabled:     in.LANEnabled,
		WiFiSSID:       in.WiFiSSID,
		WiFiPassword:   in.WiFiPassword,
		WiFiSecurity:   in.WiFiSecurity,
		ModemGatewayIP: in.ModemGatewayIP,
		PreferredHubIP: in.PreferredHubIP,
		LANPort:        in.LANPort,
		StationRoster:  in.StationRoster,
	}, !in.ClearPassword)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	// Persist startup listen_addr into agry.config.json so double-clicking agry.exe honors LAN mode.
	listenAddr := fmt.Sprintf("127.0.0.1:%d", saved.LANPort)
	if saved.LANEnabled {
		listenAddr = fmt.Sprintf("0.0.0.0:%d", saved.LANPort)
	}
	configSaved := network.PersistListenAddrConfig(s.resolveConfigFilePath(), listenAddr) == nil

	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "BOOTH_NETWORK_CONFIGURED",
		TargetType:    "network",
		TargetID:      listenAddr,
		Detail:        fmt.Sprintf("lan_enabled=%v ssid=%q gateway=%s preferred_ip=%s config_saved=%v", saved.LANEnabled, saved.WiFiSSID, saved.ModemGatewayIP, saved.PreferredHubIP, configSaved),
		IPAddr:        clientIP(r),
	})
	s.broker.Publish("settings.updated", 0)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"config_saved":      configSaved,
		"listen_addr":       listenAddr,
		"restart_required":  saved.LANEnabled != s.cfg.IsLANExposed(),
		"wifi_ssid":         saved.WiFiSSID,
		"wifi_password_set": strings.TrimSpace(saved.WiFiPassword) != "",
		"wifi_security":     saved.WiFiSecurity,
		"modem_gateway_ip":  saved.ModemGatewayIP,
		"preferred_hub_ip":  saved.PreferredHubIP,
		"lan_port":          saved.LANPort,
		"lan_enabled":       saved.LANEnabled,
		"station_roster":    saved.StationRoster,
	})
}

func (s *Server) handleApplyNetworkFirewall(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireRoles(w, r, domain.RoleAdmin, domain.RoleManager)
	if !ok {
		return
	}
	netCfg, _ := s.store.GetBoothNetworkConfig(r.Context())
	port := netCfg.LANPort
	if port < 1024 || port > 65535 {
		port = s.activeListenPort()
	}
	res := network.ApplyLANFirewallAndConfig(s.resolveConfigFilePath(), port)
	_ = s.store.LogSystemAudit(r.Context(), domain.SystemAuditEvent{
		ActorUserID:   actor.ID,
		ActorUsername: actor.Username,
		ActorRole:     string(actor.Role),
		Action:        "BOOTH_FIREWALL_APPLIED",
		TargetType:    "network",
		TargetID:      res.ListenAddr,
		Detail:        fmt.Sprintf("ok=%v needs_admin=%v msg=%s", res.OK, res.NeedsAdmin, res.Message),
		IPAddr:        clientIP(r),
	})
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleStationHeartbeat(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier, domain.RolePacking); !ok {
		return
	}
	var in struct {
		StationName string `json:"station_name"`
		Role        string `json:"role"`
		Lane        string `json:"lane"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid station heartbeat JSON: "+err.Error())
		return
	}
	if strings.TrimSpace(in.StationName) == "" {
		writeError(w, http.StatusBadRequest, "station_name is required")
		return
	}
	s.stations.RecordHeartbeat(in.StationName, in.Role, in.Lane, clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"station_name": strings.TrimSpace(in.StationName),
		"server_time":  time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleWiFiJoinQR(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier, domain.RolePacking); !ok {
		return
	}
	netCfg, err := s.store.GetBoothNetworkConfig(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	payload := network.FormatWiFiQRPayload(netCfg.WiFiSSID, netCfg.WiFiPassword, netCfg.WiFiSecurity)
	if payload == "" {
		writeError(w, http.StatusBadRequest, "configure Booth Wi-Fi SSID first to generate a Wi-Fi Join QR code")
		return
	}
	svg, err := interop.GenerateQRSVG(payload)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to generate Wi-Fi QR: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(svg))
}

func (s *Server) handleStationPairQR(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOperationalRole(w, r, domain.RoleAdmin, domain.RoleManager, domain.RoleCashier, domain.RolePacking); !ok {
		return
	}
	netCfg, err := s.store.GetBoothNetworkConfig(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	adapters := network.InspectAdapters()
	hubIP := network.PrimaryHubIP(netCfg.PreferredHubIP, adapters)
	port := s.activeListenPort()

	role := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("role")))
	if role != "pickup" && role != "kiosk" {
		role = "packing"
	}
	stationName := strings.TrimSpace(r.URL.Query().Get("station"))
	if stationName == "" {
		switch role {
		case "pickup":
			stationName = "Pickup Lane 1"
		case "kiosk":
			stationName = "Order Kiosk 1"
		default:
			stationName = "Packing 1"
		}
	}
	lane := strings.TrimSpace(r.URL.Query().Get("lane"))
	q := url.Values{}
	q.Set("station", stationName)
	if (role == "pickup" || role == "kiosk") && lane != "" {
		q.Set("lane", lane)
	}
	target := fmt.Sprintf("http://%s:%d/%s?%s", hubIP, port, role, q.Encode())

	svg, err := interop.GenerateQRSVG(target)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to generate station pair QR: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(svg))
}

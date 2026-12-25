package store

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/Denberg28/Agry/internal/domain"
)

// BoothStationSpec defines a configured tablet station in the drive-thru booth roster.
type BoothStationSpec struct {
	StationName string `json:"station_name"`
	Role        string `json:"role"` // "kiosk" | "packing" | "pickup"
	Lane        string `json:"lane"` // "All" | "Lane 1" | "Lane 2" | "Walk-up"
}

// BoothNetworkConfig stores the Cashier PC's Wi-Fi modem LAN settings, Wi-Fi Join QR credentials,
// and the expected multi-tablet booth roster inside the existing settings KV table.
type BoothNetworkConfig struct {
	LANEnabled     bool               `json:"lan_enabled"`
	WiFiSSID       string             `json:"wifi_ssid"`
	WiFiPassword   string             `json:"wifi_password,omitempty"`
	WiFiSecurity   string             `json:"wifi_security"` // "WPA" | "WEP" | "nopass"
	ModemGatewayIP string             `json:"modem_gateway_ip"`
	PreferredHubIP string             `json:"preferred_hub_ip"`
	LANPort        int                `json:"lan_port"`
	StationRoster  []BoothStationSpec `json:"station_roster"`
}

// DefaultBoothStationRoster returns the standard 6-tablet agricultural drive-thru station roster
// (1 Customer Self-Order Kiosk + 2 Packing Bay tablets + 3 Pickup Window tablets).
func DefaultBoothStationRoster() []BoothStationSpec {
	return []BoothStationSpec{
		{StationName: "Order Kiosk 1", Role: "kiosk", Lane: "Lane 1"},
		{StationName: "Packing 1", Role: "packing", Lane: "All"},
		{StationName: "Packing 2", Role: "packing", Lane: "All"},
		{StationName: "Pickup Lane 1", Role: "pickup", Lane: "Lane 1"},
		{StationName: "Pickup Lane 2", Role: "pickup", Lane: "Lane 2"},
		{StationName: "Pickup Walkup", Role: "pickup", Lane: "Walk-up"},
	}
}

// DefaultBoothNetworkConfig returns sensible defaults for Option 1 Wi-Fi Modem LAN setup.
func DefaultBoothNetworkConfig() BoothNetworkConfig {
	return BoothNetworkConfig{
		LANEnabled:     true,
		WiFiSSID:       "",
		WiFiPassword:   "",
		WiFiSecurity:   "WPA",
		ModemGatewayIP: "192.168.1.1",
		PreferredHubIP: "",
		LANPort:        8787,
		StationRoster:  DefaultBoothStationRoster(),
	}
}

// Normalize validates and sanitizes BoothNetworkConfig fields.
func (c BoothNetworkConfig) Normalize() (BoothNetworkConfig, error) {
	out := c
	out.WiFiSSID = trimMax(out.WiFiSSID, 64)
	out.WiFiPassword = trimMax(out.WiFiPassword, 128)
	sec := strings.ToUpper(strings.TrimSpace(out.WiFiSecurity))
	switch sec {
	case "", "WPA", "WPA2", "WPA3":
		out.WiFiSecurity = "WPA"
	case "WEP":
		out.WiFiSecurity = "WEP"
	case "NOPASS", "NONE", "OPEN":
		out.WiFiSecurity = "nopass"
	default:
		return out, fmt.Errorf("%w: wifi_security must be WPA, WEP, or nopass", domain.ErrInvalidInput)
	}

	out.ModemGatewayIP = strings.TrimSpace(out.ModemGatewayIP)
	if out.ModemGatewayIP != "" {
		if ip := net.ParseIP(out.ModemGatewayIP); ip == nil || ip.To4() == nil {
			return out, fmt.Errorf("%w: modem_gateway_ip must be a valid IPv4 address (e.g. 192.168.1.1)", domain.ErrInvalidInput)
		}
	}
	out.PreferredHubIP = strings.TrimSpace(out.PreferredHubIP)
	if out.PreferredHubIP != "" {
		if ip := net.ParseIP(out.PreferredHubIP); ip == nil || ip.To4() == nil {
			return out, fmt.Errorf("%w: preferred_hub_ip must be a valid IPv4 address (e.g. 192.168.1.10)", domain.ErrInvalidInput)
		}
	}
	if out.LANPort <= 0 {
		out.LANPort = 8787
	}
	if out.LANPort < 1024 || out.LANPort > 65535 {
		return out, fmt.Errorf("%w: lan_port must be between 1024 and 65535", domain.ErrInvalidInput)
	}
	if len(out.StationRoster) == 0 {
		out.StationRoster = DefaultBoothStationRoster()
	} else {
		cleanRoster := make([]BoothStationSpec, 0, len(out.StationRoster))
		for _, st := range out.StationRoster {
			name := trimMax(st.StationName, 48)
			if name == "" {
				continue
			}
			role := strings.ToLower(strings.TrimSpace(st.Role))
			if role != "pickup" && role != "kiosk" {
				role = "packing"
			}
			lane := trimMax(st.Lane, 48)
			if lane == "" {
				lane = "All"
			}
			cleanRoster = append(cleanRoster, BoothStationSpec{StationName: name, Role: role, Lane: lane})
		}
		if len(cleanRoster) == 0 {
			cleanRoster = DefaultBoothStationRoster()
		}
		out.StationRoster = cleanRoster
	}
	return out, nil
}

// Store — Persistent Booth Wi-Fi & Multi-Tablet LAN configuration (settings KV table)
func (s *Store) GetBoothNetworkConfig(ctx context.Context) (BoothNetworkConfig, error) {
	cfg := DefaultBoothNetworkConfig()
	if s == nil || s.db == nil {
		return cfg, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings WHERE key LIKE 'net_%';`)
	if err != nil {
		return cfg, err
	}
	defer rows.Close()

	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return cfg, err
		}
		v = strings.TrimSpace(v)
		switch k {
		case "net_lan_enabled":
			if b, err := strconv.ParseBool(v); err == nil {
				cfg.LANEnabled = b
			}
		case "net_wifi_ssid":
			cfg.WiFiSSID = v
		case "net_wifi_password":
			cfg.WiFiPassword = v
		case "net_wifi_security":
			if v != "" {
				cfg.WiFiSecurity = v
			}
		case "net_modem_gateway_ip":
			cfg.ModemGatewayIP = v
		case "net_preferred_hub_ip":
			cfg.PreferredHubIP = v
		case "net_lan_port":
			if n, err := strconv.Atoi(v); err == nil && n >= 1024 && n <= 65535 {
				cfg.LANPort = n
			}
		case "net_station_roster":
			if v != "" {
				var roster []BoothStationSpec
				if err := json.Unmarshal([]byte(v), &roster); err == nil && len(roster) > 0 {
					cfg.StationRoster = roster
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return cfg, err
	}
	if norm, err := cfg.Normalize(); err == nil {
		return norm, nil
	}
	return cfg, nil
}

// SaveBoothNetworkConfig persists Booth Wi-Fi Modem & LAN settings atomically.
func (s *Store) SaveBoothNetworkConfig(ctx context.Context, in BoothNetworkConfig, keepExistingPassword bool) (BoothNetworkConfig, error) {
	if keepExistingPassword && strings.TrimSpace(in.WiFiPassword) == "" {
		if prev, err := s.GetBoothNetworkConfig(ctx); err == nil {
			in.WiFiPassword = prev.WiFiPassword
		}
	}
	norm, err := in.Normalize()
	if err != nil {
		return BoothNetworkConfig{}, err
	}
	rosterJSON, err := json.Marshal(norm.StationRoster)
	if err != nil {
		return BoothNetworkConfig{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BoothNetworkConfig{}, err
	}
	defer func() { _ = tx.Rollback() }()

	pairs := map[string]string{
		"net_lan_enabled":      strconv.FormatBool(norm.LANEnabled),
		"net_wifi_ssid":        norm.WiFiSSID,
		"net_wifi_password":    norm.WiFiPassword,
		"net_wifi_security":    norm.WiFiSecurity,
		"net_modem_gateway_ip": norm.ModemGatewayIP,
		"net_preferred_hub_ip": norm.PreferredHubIP,
		"net_lan_port":         strconv.Itoa(norm.LANPort),
		"net_station_roster":   string(rosterJSON),
	}
	for k, v := range pairs {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO settings (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value;
		`, k, v); err != nil {
			return BoothNetworkConfig{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return BoothNetworkConfig{}, err
	}
	return norm, nil
}

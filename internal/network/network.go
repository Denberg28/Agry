package network

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Denberg28/Agry/internal/store"
)

// Network — Cashier PC Adapter Inspection, Internet Modem Probe, Wi-Fi QR & Live Tablet Registry
// Designed for Option 1 Booth Architecture: Windows Cashier PC connected via Ethernet/Wi-Fi
// to a dual-band Wi-Fi modem/router (WAN -> Internet, LAN/5GHz -> Packing & Pickup tablets).

// AdapterInfo describes a physical local network adapter suitable for booth LAN operation.
type AdapterInfo struct {
	Name    string `json:"name"`
	Type    string `json:"type"` // "ethernet" | "wifi" | "other"
	IPv4    string `json:"ipv4"`
	CIDR    string `json:"cidr"`
	MAC     string `json:"mac"`
	Primary bool   `json:"primary"`
}

// InternetProbeResult summarizes real-time internet reachability through the booth Wi-Fi modem.
type InternetProbeResult struct {
	Online    bool   `json:"online"`
	LatencyMs int64  `json:"latency_ms"`
	Target    string `json:"target"`
	CheckedAt string `json:"checked_at"`
	Error     string `json:"error,omitempty"`
}

// FirewallResult summarizes Windows Firewall + agry.config.json LAN persistence actions.
type FirewallResult struct {
	OK           bool   `json:"ok"`
	Applied      bool   `json:"applied"`
	NeedsAdmin   bool   `json:"needs_admin"`
	ConfigSaved  bool   `json:"config_saved"`
	ConfigPath   string `json:"config_path,omitempty"`
	ListenAddr   string `json:"listen_addr"`
	Message      string `json:"message"`
	HelperScript string `json:"helper_script,omitempty"`
}

// StationPresence tracks a live Packing or Pickup tablet connected to the Cashier Hub.
type StationPresence struct {
	StationName string `json:"station_name"`
	Role        string `json:"role"` // "packing" | "pickup"
	Lane        string `json:"lane"`
	IP          string `json:"ip,omitempty"`
	Online      bool   `json:"online"`
	LastSeenAt  string `json:"last_seen_at,omitempty"`
	SecondsAgo  int64  `json:"seconds_ago,omitempty"`
}

var virtualAdapterKeywords = []string{
	"vethernet",
	"hyper-v",
	"docker",
	"wsl",
	"vmware",
	"virtualbox",
	"vbox",
	"tailscale",
	"zerotier",
	"wireguard",
	"hamachi",
	"loopback",
	"npcap",
	"bluetooth",
	"teredo",
	"isatap",
	"tun",
	"tap",
	"br-",
	"cni",
	"flannel",
}

// InspectAdapters enumerates active non-loopback IPv4 adapters on the Cashier PC,
// prioritizing wired Ethernet LAN links to the Wi-Fi modem/router over Wi-Fi.
func InspectAdapters() []AdapterInfo {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []AdapterInfo
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if isVirtualAdapter(iface.Name) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok || ipNet.IP == nil {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() {
				continue
			}
			out = append(out, AdapterInfo{
				Name: iface.Name,
				Type: classifyAdapterType(iface.Name),
				IPv4: v4.String(),
				CIDR: ipNet.String(),
				MAC:  strings.ToUpper(iface.HardwareAddr.String()),
			})
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := adapterRank(out[i]), adapterRank(out[j])
		if ri != rj {
			return ri < rj
		}
		return out[i].IPv4 < out[j].IPv4
	})
	if len(out) > 0 {
		out[0].Primary = true
	}
	return out
}

// PrimaryHubIP selects the best local IPv4 address for Packing & Pickup tablets to connect to.
func PrimaryHubIP(preferred string, adapters []AdapterInfo) string {
	pref := strings.TrimSpace(preferred)
	if pref != "" {
		if ip := net.ParseIP(pref); ip != nil && ip.To4() != nil {
			return pref
		}
	}
	for _, a := range adapters {
		if a.Primary && a.IPv4 != "" {
			return a.IPv4
		}
	}
	if len(adapters) > 0 {
		return adapters[0].IPv4
	}
	return "127.0.0.1"
}

// SuggestGatewayIP derives the conventional modem/router gateway IP (<a.b.c>.1) for a LAN IPv4.
func SuggestGatewayIP(ipv4 string) string {
	ip := net.ParseIP(strings.TrimSpace(ipv4)).To4()
	if ip == nil || ip.IsLoopback() {
		return "192.168.1.1"
	}
	return fmt.Sprintf("%d.%d.%d.1", ip[0], ip[1], ip[2])
}

// CheckInternet verifies outbound internet reachability through the booth Wi-Fi modem/router.
func CheckInternet(ctx context.Context, cloudURL string) InternetProbeResult {
	targets := []string{}
	if u := strings.TrimSpace(cloudURL); u != "" {
		if parsed, err := url.Parse(u); err == nil && parsed.Host != "" {
			host := parsed.Host
			if !strings.Contains(host, ":") {
				if parsed.Scheme == "http" {
					host += ":80"
				} else {
					host += ":443"
				}
			}
			targets = append(targets, host)
		}
	}
	targets = append(targets, "1.1.1.1:443", "8.8.8.8:443")

	checkedAt := time.Now().UTC().Format(time.RFC3339)
	var lastErr string
	for _, target := range targets {
		start := time.Now()
		d := net.Dialer{Timeout: 2500 * time.Millisecond}
		conn, err := d.DialContext(ctx, "tcp", target)
		if err == nil {
			_ = conn.Close()
			return InternetProbeResult{
				Online:    true,
				LatencyMs: time.Since(start).Milliseconds(),
				Target:    target,
				CheckedAt: checkedAt,
			}
		}
		lastErr = err.Error()
	}
	return InternetProbeResult{
		Online:    false,
		Target:    targets[0],
		CheckedAt: checkedAt,
		Error:     lastErr,
	}
}

// FormatWiFiQRPayload generates a standard Android/iOS Wi-Fi network join QR payload
// ("WIFI:T:WPA;S:<ssid>;P:<password>;;") so tablets connect to the booth Wi-Fi modem in 1 scan.
func FormatWiFiQRPayload(ssid, password, security string) string {
	s := strings.TrimSpace(ssid)
	if s == "" {
		return ""
	}
	sec := strings.TrimSpace(security)
	switch strings.ToUpper(sec) {
	case "WEP":
		sec = "WEP"
	case "NOPASS", "NONE", "OPEN":
		sec = "nopass"
	default:
		sec = "WPA"
	}
	if sec == "nopass" || strings.TrimSpace(password) == "" {
		return fmt.Sprintf("WIFI:T:nopass;S:%s;;", escapeWiFiQRField(s))
	}
	return fmt.Sprintf("WIFI:T:%s;S:%s;P:%s;;", sec, escapeWiFiQRField(s), escapeWiFiQRField(password))
}

func escapeWiFiQRField(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		switch r {
		case '\\', ';', ',', ':', '"':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// PersistListenAddrConfig merges listen_addr (e.g. "0.0.0.0:8787") into agry.config.json
// without overwriting other user-configured keys.
func PersistListenAddrConfig(configPath, listenAddr string) error {
	if strings.TrimSpace(configPath) == "" {
		configPath = "agry.config.json"
	}
	obj := map[string]any{}
	if raw, err := os.ReadFile(configPath); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &obj)
	}
	obj["listen_addr"] = listenAddr
	encoded, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	return os.WriteFile(configPath, encoded, 0o600)
}

// StationRegistry tracks live heartbeats from Packing & Pickup Android tablets on the booth LAN.
type StationRegistry struct {
	mu       sync.RWMutex
	stations map[string]stationRecord
	nowFn    func() time.Time
}

type stationRecord struct {
	StationName string
	Role        string
	Lane        string
	IP          string
	LastSeen    time.Time
}

// NewStationRegistry creates a thread-safe live tablet presence tracker.
func NewStationRegistry() *StationRegistry {
	return &StationRegistry{
		stations: make(map[string]stationRecord),
		nowFn:    func() time.Time { return time.Now().UTC() },
	}
}

// RecordHeartbeat updates a tablet's live online timestamp and LAN IP.
func (r *StationRegistry) RecordHeartbeat(stationName, role, lane, ip string) {
	name := strings.TrimSpace(stationName)
	if name == "" {
		return
	}
	normRole := strings.ToLower(strings.TrimSpace(role))
	if normRole != "pickup" {
		normRole = "packing"
	}
	normLane := strings.TrimSpace(lane)
	if normLane == "" {
		normLane = "All"
	}
	key := strings.ToLower(name)
	r.mu.Lock()
	r.stations[key] = stationRecord{
		StationName: name,
		Role:        normRole,
		Lane:        normLane,
		IP:          strings.TrimSpace(ip),
		LastSeen:    r.nowFn(),
	}
	r.mu.Unlock()
}

// Snapshot merges the configured booth station roster with live tablet heartbeats.
func (r *StationRegistry) Snapshot(roster []store.BoothStationSpec, ttl time.Duration) []StationPresence {
	if ttl <= 0 {
		ttl = 45 * time.Second
	}
	now := r.nowFn()
	r.mu.RLock()
	seen := make(map[string]stationRecord, len(r.stations))
	for k, v := range r.stations {
		seen[k] = v
	}
	r.mu.RUnlock()

	used := make(map[string]bool, len(roster))
	out := make([]StationPresence, 0, len(roster)+len(seen))
	for _, spec := range roster {
		key := strings.ToLower(strings.TrimSpace(spec.StationName))
		used[key] = true
		p := StationPresence{
			StationName: spec.StationName,
			Role:        spec.Role,
			Lane:        spec.Lane,
			Online:      false,
		}
		if rec, ok := seen[key]; ok {
			age := now.Sub(rec.LastSeen)
			if age < 0 {
				age = 0
			}
			p.IP = rec.IP
			p.LastSeenAt = rec.LastSeen.Format(time.RFC3339)
			p.SecondsAgo = int64(age.Seconds())
			p.Online = age <= ttl
			if rec.Lane != "" {
				p.Lane = rec.Lane
			}
		}
		out = append(out, p)
	}

	// Append any extra ad-hoc connected tablets outside the default 5-station roster.
	var extraKeys []string
	for k := range seen {
		if !used[k] {
			extraKeys = append(extraKeys, k)
		}
	}
	sort.Strings(extraKeys)
	for _, k := range extraKeys {
		rec := seen[k]
		age := now.Sub(rec.LastSeen)
		if age < 0 {
			age = 0
		}
		if age > 10*time.Minute {
			continue
		}
		out = append(out, StationPresence{
			StationName: rec.StationName,
			Role:        rec.Role,
			Lane:        rec.Lane,
			IP:          rec.IP,
			Online:      age <= ttl,
			LastSeenAt:  rec.LastSeen.Format(time.RFC3339),
			SecondsAgo:  int64(age.Seconds()),
		})
	}
	return out
}

func isVirtualAdapter(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	for _, kw := range virtualAdapterKeywords {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func classifyAdapterType(name string) string {
	low := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.Contains(low, "wi-fi") || strings.Contains(low, "wifi") || strings.Contains(low, "wlan") || strings.Contains(low, "wireless") || strings.HasPrefix(low, "wl"):
		return "wifi"
	case strings.Contains(low, "ethernet") || strings.Contains(low, "local area") || strings.HasPrefix(low, "eth") || strings.HasPrefix(low, "en"):
		return "ethernet"
	default:
		return "other"
	}
}

func adapterRank(a AdapterInfo) int {
	// Prefer RFC1918 private LAN Ethernet first, then private Wi-Fi, then other adapters.
	ip := net.ParseIP(a.IPv4)
	isPrivate := ip != nil && ip.IsPrivate()
	switch {
	case isPrivate && a.Type == "ethernet":
		return 0
	case isPrivate && a.Type == "wifi":
		return 1
	case isPrivate:
		return 2
	case a.Type == "ethernet":
		return 3
	default:
		return 4
	}
}

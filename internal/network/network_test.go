package network

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Denberg28/Agry/internal/store"
)

func TestWiFiQRFormattingAndEscaping(t *testing.T) {
	got := FormatWiFiQRPayload("AGRI-BOOTH;5G", `pass:word\123`, "WPA")
	want := `WIFI:T:WPA;S:AGRI-BOOTH\;5G;P:pass\:word\\123;;`
	if got != want {
		t.Fatalf("expected %q, got %q", want, got)
	}
	open := FormatWiFiQRPayload("AGRI-GUEST", "", "nopass")
	if open != "WIFI:T:nopass;S:AGRI-GUEST;;" {
		t.Fatalf("unexpected open Wi-Fi QR payload: %q", open)
	}
}

func TestStationRegistryPresenceAndTTL(t *testing.T) {
	reg := NewStationRegistry()
	baseTime := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	curTime := baseTime
	reg.nowFn = func() time.Time { return curTime }

	reg.RecordHeartbeat("Packing 1", "packing", "All", "192.168.1.21")
	reg.RecordHeartbeat("Pickup Lane 2", "pickup", "Lane 2", "192.168.1.24")

	snap := reg.Snapshot(store.DefaultBoothStationRoster(), 45*time.Second)
	if len(snap) != 5 {
		t.Fatalf("expected 5 default roster stations, got %d", len(snap))
	}
	onlineCount := 0
	for _, s := range snap {
		if s.Online {
			onlineCount++
		}
	}
	if onlineCount != 2 {
		t.Fatalf("expected 2 online stations, got %d (%+v)", onlineCount, snap)
	}

	// Advance past TTL: tablets drop to offline cleanly without panicking.
	curTime = baseTime.Add(60 * time.Second)
	snap = reg.Snapshot(store.DefaultBoothStationRoster(), 45*time.Second)
	for _, s := range snap {
		if s.Online {
			t.Fatalf("expected all stations offline after 60s TTL, but %s stayed online", s.StationName)
		}
	}
}

func TestPrimaryHubIPAndConfigPersistence(t *testing.T) {
	adapters := []AdapterInfo{
		{Name: "Ethernet", Type: "ethernet", IPv4: "192.168.1.10", Primary: true},
		{Name: "Wi-Fi", Type: "wifi", IPv4: "192.168.1.15", Primary: false},
	}
	if got := PrimaryHubIP("", adapters); got != "192.168.1.10" {
		t.Fatalf("expected primary ethernet IP 192.168.1.10, got %q", got)
	}
	if got := PrimaryHubIP("192.168.1.15", adapters); got != "192.168.1.15" {
		t.Fatalf("expected preferred IP override 192.168.1.15, got %q", got)
	}
	if gw := SuggestGatewayIP("192.168.10.25"); gw != "192.168.10.1" {
		t.Fatalf("expected suggested gateway 192.168.10.1, got %q", gw)
	}

	cfgPath := filepath.Join(t.TempDir(), "agry.config.json")
	res := ApplyLANFirewallAndConfig(cfgPath, 8787)
	if !res.ConfigSaved || !strings.Contains(res.ListenAddr, "0.0.0.0:8787") {
		t.Fatalf("expected saved LAN config, got %+v", res)
	}
}

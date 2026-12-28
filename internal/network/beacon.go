package network

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
)

// Network — Zero-Config UDP LAN Discovery Beacon (Port 8788)
// Allows Kiosk, Packing, and Pickup Android APKs to discover the Windows Cashier PC's
// current IP address in < 200ms after any router or PC restart (DHCP IP changes).
const (
	DiscoveryUDPPort    = 8788
	DiscoveryProbeMagic = "AGRY_DISCOVER"
)

// DiscoveryReply is the JSON payload returned to Android APKs discovering the Cashier Hub.
type DiscoveryReply struct {
	App     string `json:"app"`
	Name    string `json:"name"`
	Hub     string `json:"hub"`
	Port    int    `json:"port"`
	Version string `json:"version"`
}

// DiscoveryBeacon listens for LAN UDP probes and responds with the active Cashier Hub URL.
type DiscoveryBeacon struct {
	conn net.PacketConn
	done chan struct{}
	once sync.Once
}

// StartDiscoveryBeacon starts the default UDP :8788 discovery responder for LAN mode.
func StartDiscoveryBeacon(ctx context.Context, httpPort int, version string, logger *slog.Logger) (*DiscoveryBeacon, error) {
	return StartDiscoveryBeaconOnAddr(ctx, fmt.Sprintf(":%d", DiscoveryUDPPort), httpPort, version, logger)
}

// StartDiscoveryBeaconOnAddr starts the UDP discovery responder on an explicit address (useful for tests).
func StartDiscoveryBeaconOnAddr(ctx context.Context, udpAddr string, httpPort int, version string, logger *slog.Logger) (*DiscoveryBeacon, error) {
	if httpPort < 1 || httpPort > 65535 {
		httpPort = 8787
	}
	conn, err := net.ListenPacket("udp4", udpAddr)
	if err != nil {
		return nil, err
	}
	b := &DiscoveryBeacon{
		conn: conn,
		done: make(chan struct{}),
	}

	go func() {
		<-ctx.Done()
		b.Stop()
	}()

	go func() {
		defer close(b.done)
		buf := make([]byte, 512)
		for {
			n, remoteAddr, err := conn.ReadFrom(buf)
			if err != nil {
				if errors.Is(err, net.ErrClosed) {
					return
				}
				continue
			}
			msg := strings.TrimSpace(string(buf[:n]))
			if !strings.HasPrefix(msg, DiscoveryProbeMagic) {
				continue
			}
			replyIP := pickReplyIPv4ForPeer(remoteAddr)
			if replyIP == "" {
				continue
			}
			payload, err := json.Marshal(DiscoveryReply{
				App:     "agry",
				Name:    "Agri Drive Thru",
				Hub:     fmt.Sprintf("http://%s:%d", replyIP, httpPort),
				Port:    httpPort,
				Version: version,
			})
			if err != nil {
				continue
			}
			_, _ = conn.WriteTo(payload, remoteAddr)
		}
	}()

	if logger != nil {
		logger.Info("LAN UDP discovery beacon active", "udp_addr", conn.LocalAddr().String(), "http_port", httpPort)
	}
	return b, nil
}

// LocalAddr returns the bound UDP address of the beacon.
func (b *DiscoveryBeacon) LocalAddr() net.Addr {
	if b == nil || b.conn == nil {
		return nil
	}
	return b.conn.LocalAddr()
}

// Stop shuts down the UDP listener cleanly and waits for the loop to exit.
func (b *DiscoveryBeacon) Stop() {
	if b == nil {
		return
	}
	b.once.Do(func() {
		if b.conn != nil {
			_ = b.conn.Close()
		}
	})
	<-b.done
}

// pickReplyIPv4ForPeer chooses the Cashier PC IPv4 on the same subnet as the requesting tablet,
// falling back to the primary physical LAN adapter (or 127.0.0.1 for loopback tests).
func pickReplyIPv4ForPeer(remoteAddr net.Addr) string {
	var peerIP net.IP
	if udpAddr, ok := remoteAddr.(*net.UDPAddr); ok && udpAddr != nil {
		peerIP = udpAddr.IP.To4()
	}

	adapters := InspectAdapters()
	if peerIP != nil && !peerIP.IsLoopback() {
		for _, a := range adapters {
			if a.CIDR != "" {
				if _, ipNet, err := net.ParseCIDR(a.CIDR); err == nil && ipNet.Contains(peerIP) {
					return a.IPv4
				}
			}
		}
	}
	if len(adapters) > 0 && adapters[0].IPv4 != "" {
		return adapters[0].IPv4
	}
	if peerIP != nil && peerIP.IsLoopback() {
		return "127.0.0.1"
	}
	return ""
}

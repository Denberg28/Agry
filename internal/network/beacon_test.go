package network

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"
)

func TestUDPBeaconDiscoveryRoundTrip(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	beacon, err := StartDiscoveryBeaconOnAddr(ctx, "127.0.0.1:0", 8787, "1.0.0-rc.18", nil)
	if err != nil {
		t.Fatalf("StartDiscoveryBeaconOnAddr: %v", err)
	}
	defer beacon.Stop()

	conn, err := net.DialTimeout("udp4", beacon.LocalAddr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial beacon: %v", err)
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write([]byte(DiscoveryProbeMagic)); err != nil {
		t.Fatalf("write probe: %v", err)
	}

	buf := make([]byte, 512)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("read beacon reply: %v", err)
	}
	var reply DiscoveryReply
	if err := json.Unmarshal(buf[:n], &reply); err != nil {
		t.Fatalf("unmarshal reply %q: %v", string(buf[:n]), err)
	}
	if reply.App != "agry" || reply.Port != 8787 || !strings.HasPrefix(reply.Hub, "http://") || !strings.HasSuffix(reply.Hub, ":8787") {
		t.Fatalf("unexpected discovery reply: %+v", reply)
	}
}

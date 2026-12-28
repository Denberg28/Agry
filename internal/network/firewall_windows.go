//go:build windows

package network

import (
	"fmt"
	"os/exec"
	"strings"
)

// ApplyLANFirewallAndConfig persists LAN listen_addr in agry.config.json and adds the Windows
// Defender Firewall inbound rule on Private networks so Packing & Pickup tablets can connect.
func ApplyLANFirewallAndConfig(configPath string, port int) FirewallResult {
	if port < 1024 || port > 65535 {
		port = 8787
	}
	listenAddr := fmt.Sprintf("0.0.0.0:%d", port)
	res := FirewallResult{
		ListenAddr:   listenAddr,
		ConfigPath:   configPath,
		HelperScript: "setup-booth-network.bat",
	}

	if err := PersistListenAddrConfig(configPath, listenAddr); err == nil {
		res.ConfigSaved = true
	}

	ruleName := fmt.Sprintf("Agri Drive Thru POS (LAN %d)", port)
	// Remove any older duplicate rule quietly, then add the Private-profile TCP allow rule.
	_ = exec.Command("netsh", "advfirewall", "firewall", "delete", "rule", "name="+ruleName).Run()
	cmd := exec.Command(
		"netsh", "advfirewall", "firewall", "add", "rule",
		"name="+ruleName,
		"dir=in",
		"action=allow",
		"protocol=TCP",
		fmt.Sprintf("localport=%d", port),
		"profile=private",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		outStr := strings.TrimSpace(string(out))
		low := strings.ToLower(outStr)
		if strings.Contains(low, "elevation") || strings.Contains(low, "administrator") || strings.Contains(low, "access is denied") {
			res.NeedsAdmin = true
			res.Message = fmt.Sprintf("Saved %s to %s. Run setup-booth-network.bat as Administrator once to allow Windows Firewall TCP port %d for your tablets.", listenAddr, configPath, port)
			return res
		}
		res.Message = fmt.Sprintf("Firewall rule command returned error (%s). Run setup-booth-network.bat as Administrator to allow port %d.", outStr, port)
		return res
	}

	// Also allow inbound UDP 8788 for instant booth APK auto-discovery after PC/router restarts.
	udpRuleName := fmt.Sprintf("Agri Drive Thru POS Discovery (UDP %d)", DiscoveryUDPPort)
	_ = exec.Command("netsh", "advfirewall", "firewall", "delete", "rule", "name="+udpRuleName).Run()
	_ = exec.Command(
		"netsh", "advfirewall", "firewall", "add", "rule",
		"name="+udpRuleName,
		"dir=in",
		"action=allow",
		"protocol=UDP",
		fmt.Sprintf("localport=%d", DiscoveryUDPPort),
		"profile=private",
	).Run()

	res.OK = true
	res.Applied = true
	res.Message = fmt.Sprintf("Windows Firewall TCP %d & UDP %d (Private LAN) allowed and %s saved. Restart agry.exe if it was launched in loopback mode.", port, DiscoveryUDPPort, listenAddr)
	return res
}

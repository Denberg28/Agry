//go:build !windows

package network

import "fmt"

// ApplyLANFirewallAndConfig persists LAN listen_addr in agry.config.json on non-Windows hosts.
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
	if err := PersistListenAddrConfig(configPath, listenAddr); err != nil {
		res.Message = fmt.Sprintf("Could not save %s: %v", configPath, err)
		return res
	}
	res.OK = true
	res.ConfigSaved = true
	res.Applied = true
	res.Message = fmt.Sprintf("Saved LAN bind %s to %s. Ensure TCP port %d is open on your host firewall for booth tablets.", listenAddr, configPath, port)
	return res
}

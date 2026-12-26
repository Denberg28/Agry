package config

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

// Config — Authoritative runtime defaults
// Edit these defaults to change out-of-the-box bind address, database filename,
// and server timeouts. Keep DefaultListenAddr loopback-only for offline safety.
const (
	AppName            = "Agri Drive Thru"
	AppVersion         = "1.0.0-rc.16"
	APIContractVersion = "1.0.0"
	DefaultListenAddr  = "127.0.0.1:8787"
	DefaultDBFileName  = "agry.db"
	DefaultConfigFile  = "agry.config.json"

	MaxRequestBodyBytes = 2 << 20 // 2 MiB upper bound for CSV/JSON uploads
)

// Config holds the resolved runtime configuration for an Agry POS process.
type Config struct {
	ListenAddr   string `json:"listen_addr"`
	DataDir      string `json:"data_dir"`
	DBPath       string `json:"db_path"`
	LANPin       string `json:"lan_pin,omitempty"`
	CloudURL     string `json:"cloud_url,omitempty"`
	CloudPIN     string `json:"cloud_pin,omitempty"`
	CloudSyncSec int    `json:"cloud_sync_sec,omitempty"`
	OpenBrowser  bool   `json:"open_browser"`
	DevUIDir     string `json:"dev_ui_dir,omitempty"`
	ConfigFile   string `json:"-"`
	ShowVersion  bool   `json:"-"`
	RestoreFrom  string `json:"-"`
}

// Config — Default data directory resolution
// Stores local offline SQLite data beside the executable or under LocalAppData
// when installed in a read-only Program Files location on Windows.
func DefaultDataDir() string {
	if envDir := strings.TrimSpace(os.Getenv("AGRY_DATA_DIR")); envDir != "" {
		return envDir
	}
	if appData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); appData != "" {
		return filepath.Join(appData, "Agry")
	}
	return "data"
}

// Load parses optional JSON config file, environment variables, and CLI flags.
// Precedence: CLI flags > environment variables > JSON config file > built-in defaults.
func Load(args []string) (Config, error) {
	cfg := Config{
		ListenAddr:  DefaultListenAddr,
		DataDir:     DefaultDataDir(),
		OpenBrowser: true,
	}

	// Pre-scan for -config so file values load beneath env/flag overrides.
	cfgPath := strings.TrimSpace(os.Getenv("AGRY_CONFIG"))
	for i := 0; i < len(args); i++ {
		if (args[i] == "-config" || args[i] == "--config") && i+1 < len(args) {
			cfgPath = args[i+1]
		} else if strings.HasPrefix(args[i], "-config=") {
			cfgPath = strings.TrimPrefix(args[i], "-config=")
		} else if strings.HasPrefix(args[i], "--config=") {
			cfgPath = strings.TrimPrefix(args[i], "--config=")
		}
	}

	if cfgPath != "" {
		if err := applyJSONFile(&cfg, cfgPath); err != nil {
			return cfg, err
		}
		cfg.ConfigFile = cfgPath
	} else if _, err := os.Stat(DefaultConfigFile); err == nil {
		if err := applyJSONFile(&cfg, DefaultConfigFile); err != nil {
			return cfg, err
		}
		cfg.ConfigFile = DefaultConfigFile
	}

	// Config — Environment variable overrides
	// Set AGRY_LISTEN=0.0.0.0:8787 and AGRY_LAN_PIN=1234 for multi-laptop LAN mode.
	if v := strings.TrimSpace(os.Getenv("AGRY_LISTEN")); v != "" {
		cfg.ListenAddr = v
	}
	if v := strings.TrimSpace(os.Getenv("AGRY_DB_PATH")); v != "" {
		cfg.DBPath = v
	}
	if v := strings.TrimSpace(os.Getenv("AGRY_LAN_PIN")); v != "" {
		cfg.LANPin = v
	}
	if v := strings.TrimSpace(os.Getenv("AGRY_CLOUD_URL")); v != "" {
		cfg.CloudURL = v
	}
	if v := strings.TrimSpace(os.Getenv("AGRY_CLOUD_PIN")); v != "" {
		cfg.CloudPIN = v
	}
	if v := strings.TrimSpace(os.Getenv("AGRY_NO_BROWSER")); v == "1" || strings.EqualFold(v, "true") {
		cfg.OpenBrowser = false
	}

	fs := flag.NewFlagSet("agry", flag.ContinueOnError)
	var noBrowser bool
	fs.StringVar(&cfg.ConfigFile, "config", cfg.ConfigFile, "Path to optional JSON configuration file")
	fs.StringVar(&cfg.ListenAddr, "listen", cfg.ListenAddr, "HTTP listen address (use 0.0.0.0:8787 for LAN multi-station)")
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "Directory for local offline database and backups")
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "Explicit SQLite database file path (overrides --data-dir)")
	fs.StringVar(&cfg.LANPin, "lan-pin", cfg.LANPin, "Optional shared PIN required on mutating requests (X-Agry-Pin)")
	fs.StringVar(&cfg.CloudURL, "cloud-url", cfg.CloudURL, "Optional Cloudflare Worker URL to pull online 4G customer preorders")
	fs.StringVar(&cfg.CloudPIN, "cloud-pin", cfg.CloudPIN, "Optional X-Agry-Pin for the Cloudflare Worker preorder bridge")
	fs.IntVar(&cfg.CloudSyncSec, "cloud-sync-sec", cfg.CloudSyncSec, "Cloud preorder poll interval in seconds (5..120)")
	fs.StringVar(&cfg.DevUIDir, "dev-ui", cfg.DevUIDir, "Serve web UI from local directory instead of embedded assets")
	fs.BoolVar(&noBrowser, "no-browser", !cfg.OpenBrowser, "Do not auto-open the Windows app window on startup")
	fs.BoolVar(&cfg.ShowVersion, "version", false, "Print version and exit")
	fs.StringVar(&cfg.RestoreFrom, "restore", "", "Verify and restore SQLite backup file into --db path, then exit")

	if err := fs.Parse(args); err != nil {
		return cfg, err
	}
	cfg.OpenBrowser = !noBrowser

	if cfg.DBPath == "" {
		cfg.DBPath = filepath.Join(cfg.DataDir, DefaultDBFileName)
	} else {
		cfg.DataDir = filepath.Dir(cfg.DBPath)
	}

	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func applyJSONFile(cfg *Config, path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read config %q: %w", path, err)
	}
	if err := json.Unmarshal(raw, cfg); err != nil {
		return fmt.Errorf("parse config %q: %w", path, err)
	}
	return nil
}

// Validate checks network bind format and required filesystem paths before startup.
func (c Config) Validate() error {
	if _, _, err := net.SplitHostPort(c.ListenAddr); err != nil {
		return fmt.Errorf("invalid listen address %q: %w", c.ListenAddr, err)
	}
	if strings.TrimSpace(c.DBPath) == "" {
		return errors.New("database path must not be empty")
	}
	return nil
}

// IsLANExposed reports whether the configured listen address accepts non-loopback LAN clients.
func (c Config) IsLANExposed() bool {
	host, _, err := net.SplitHostPort(c.ListenAddr)
	if err != nil {
		return false
	}
	h := strings.TrimSpace(strings.ToLower(host))
	if h == "127.0.0.1" || h == "localhost" || h == "::1" {
		return false
	}
	return true
}

// LocalURL returns the loopback browser URL pointing at the active port.
func (c Config) LocalURL(boundAddr string) string {
	_, port, err := net.SplitHostPort(boundAddr)
	if err != nil {
		_, port, _ = net.SplitHostPort(c.ListenAddr)
	}
	if port == "" {
		port = "8787"
	}
	return "http://127.0.0.1:" + port
}

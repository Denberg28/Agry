package hardware

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// Hardware — Authoritative POS peripheral configuration & live runtime manager
// Supports offline Windows drive-through peripherals with zero CGO or native drivers:
//   - Thermal Printer: browser (default), winspool (Windows RAW), tcp (LAN :9100), file (test/spool)
//   - Cash Drawer: RJ11 kick pulse via ESC/POS printer
//   - Weighing Scale: wedge (USB keyboard-wedge), serial (Windows COM / POSIX tty), tcp, file, simulator
const (
	PrinterModeBrowser  = "browser"
	PrinterModeWinSpool = "winspool"
	PrinterModeSerial   = "serial" // Bluetooth SPP / USB-COM virtual serial (e.g. RP21 on COM5)
	PrinterModeTCP      = "tcp"
	PrinterModeFile     = "file"

	ScaleModeWedge     = "wedge"
	ScaleModeSerial    = "serial"
	ScaleModeTCP       = "tcp"
	ScaleModeFile      = "file"
	ScaleModeSimulator = "simulator"

	DefaultPrinterWidthCols = 32   // 58mm RP21 / POS-58 default (use 42 for 80mm)
	DefaultScaleBaud        = 9600 // Standard RS-232 / USB-serial agri scale baud
	DefaultScaleMaxAgeMs    = 5000 // Freshness watchdog: readings older than 5s are stale
)

// Config holds persisted peripheral configuration for the local POS hub.
type Config struct {
	PrinterMode   string `json:"printer_mode"`     // browser, winspool, serial, tcp, file
	PrinterTarget string `json:"printer_target"`   // e.g. "POS-58", "COM5", "192.168.1.50:9100"
	PrinterWidth  int    `json:"printer_width"`    // 32 (58mm) or 42 (80mm)
	DrawerEnabled bool   `json:"drawer_enabled"`   // allow RJ11 ESC/POS drawer kick
	ScaleMode     string `json:"scale_mode"`       // wedge, serial, tcp, file, simulator
	ScaleTarget   string `json:"scale_target"`     // e.g. "COM3", "192.168.1.55:4001", "/dev/ttyUSB0"
	ScaleBaud     int    `json:"scale_baud"`       // 9600, 19200, 38400, 115200
	ScaleMaxAgeMs int    `json:"scale_max_age_ms"` // freshness watchdog window in ms
}

// DefaultConfig returns safe out-of-the-box browser + keyboard-wedge defaults.
func DefaultConfig() Config {
	return Config{
		PrinterMode:   PrinterModeBrowser,
		PrinterTarget: "",
		PrinterWidth:  DefaultPrinterWidthCols,
		DrawerEnabled: false,
		ScaleMode:     ScaleModeWedge,
		ScaleTarget:   "",
		ScaleBaud:     DefaultScaleBaud,
		ScaleMaxAgeMs: DefaultScaleMaxAgeMs,
	}
}

// Validate normalizes and bounds-checks peripheral configuration.
func (c Config) Validate() (Config, error) {
	c.PrinterMode = strings.ToLower(strings.TrimSpace(c.PrinterMode))
	if c.PrinterMode == "" {
		c.PrinterMode = PrinterModeBrowser
	}
	switch c.PrinterMode {
	case PrinterModeBrowser, PrinterModeWinSpool, PrinterModeSerial, PrinterModeTCP, PrinterModeFile:
	default:
		return c, fmt.Errorf("unsupported printer_mode %q (use browser, winspool, serial, tcp, or file)", c.PrinterMode)
	}
	c.PrinterTarget = strings.TrimSpace(c.PrinterTarget)
	if c.PrinterMode != PrinterModeBrowser && c.PrinterTarget == "" {
		return c, fmt.Errorf("printer_target is required when printer_mode is %q", c.PrinterMode)
	}
	if c.PrinterWidth < 24 || c.PrinterWidth > 64 {
		c.PrinterWidth = DefaultPrinterWidthCols
	}

	c.ScaleMode = strings.ToLower(strings.TrimSpace(c.ScaleMode))
	if c.ScaleMode == "" {
		c.ScaleMode = ScaleModeWedge
	}
	switch c.ScaleMode {
	case ScaleModeWedge, ScaleModeSerial, ScaleModeTCP, ScaleModeFile, ScaleModeSimulator:
	default:
		return c, fmt.Errorf("unsupported scale_mode %q (use wedge, serial, tcp, file, or simulator)", c.ScaleMode)
	}
	c.ScaleTarget = strings.TrimSpace(c.ScaleTarget)
	if (c.ScaleMode == ScaleModeSerial || c.ScaleMode == ScaleModeTCP || c.ScaleMode == ScaleModeFile) && c.ScaleTarget == "" {
		return c, fmt.Errorf("scale_target is required when scale_mode is %q", c.ScaleMode)
	}
	if c.ScaleBaud <= 0 {
		c.ScaleBaud = DefaultScaleBaud
	}
	if c.ScaleMaxAgeMs < 500 || c.ScaleMaxAgeMs > 60000 {
		c.ScaleMaxAgeMs = DefaultScaleMaxAgeMs
	}
	return c, nil
}

// Status reports live peripheral health, freshness watchdog state, and last diagnostics.
type Status struct {
	HardwareMode      string        `json:"hardware_mode"`
	Config            Config        `json:"config"`
	AvailablePrinters []string      `json:"available_printers,omitempty"`
	AutoPrinter       string        `json:"auto_printer,omitempty"`
	PrinterReady      bool          `json:"printer_ready"`
	PrinterLastError  string        `json:"printer_last_error,omitempty"`
	LastPrintAtUTC    string        `json:"last_print_at_utc,omitempty"`
	LastDrawerKickAt  string        `json:"last_drawer_kick_at_utc,omitempty"`
	ScaleReady        bool          `json:"scale_ready"`
	ScaleLastError    string        `json:"scale_last_error,omitempty"`
	LastScaleReading  *ScaleReading `json:"last_scale_reading,omitempty"`
	BarcodeMode       string        `json:"barcode_mode"`
	CheckedAtUTC      string        `json:"checked_at_utc"`
}

// Manager coordinates thread-safe access to printer, drawer, and scale peripherals.
type Manager struct {
	mu               sync.RWMutex
	cfg              Config
	printerLastError string
	lastPrintAt      string
	lastDrawerKickAt string
	scaleLastError   string
	simFrame         string
	simAt            time.Time
	lastReading      *ScaleReading
	nowFn            func() time.Time
}

// NewManager creates a hardware manager initialized with cfg.
func NewManager(cfg Config) *Manager {
	validated, err := cfg.Validate()
	if err != nil {
		validated = DefaultConfig()
	}
	return &Manager{
		cfg:   validated,
		nowFn: func() time.Time { return time.Now().UTC() },
	}
}

// SetClock overrides the wall clock for deterministic watchdog freshness tests.
func (m *Manager) SetClock(fn func() time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if fn != nil {
		m.nowFn = fn
	}
}

// GetConfig returns a copy of the active peripheral configuration.
func (m *Manager) GetConfig() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg
}

// SetConfig validates and applies new peripheral configuration live.
func (m *Manager) SetConfig(cfg Config) (Config, error) {
	v, err := cfg.Validate()
	if err != nil {
		return Config{}, err
	}
	m.mu.Lock()
	m.cfg = v
	m.printerLastError = ""
	m.scaleLastError = ""
	m.mu.Unlock()
	return v, nil
}

// Status returns a live diagnostic snapshot of configured booth peripherals.
func (m *Manager) Status() Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	now := m.nowFn()
	var lastCopy *ScaleReading
	if m.lastReading != nil {
		cp := *m.lastReading
		cp.RefreshFreshness(now, m.cfg.ScaleMaxAgeMs)
		lastCopy = &cp
	}
	printers := listSystemPrinters()
	autoPrinter := SelectAutoThermalPrinter(printers, getDefaultSystemPrinter())
	return Status{
		HardwareMode:      "local-direct",
		Config:            m.cfg,
		AvailablePrinters: printers,
		AutoPrinter:       autoPrinter,
		PrinterReady:      m.cfg.PrinterMode == PrinterModeBrowser || m.cfg.PrinterTarget != "" || autoPrinter != "",
		PrinterLastError:  m.printerLastError,
		LastPrintAtUTC:    m.lastPrintAt,
		LastDrawerKickAt:  m.lastDrawerKickAt,
		ScaleReady:        m.cfg.ScaleMode == ScaleModeWedge || m.cfg.ScaleMode == ScaleModeSimulator || m.cfg.ScaleTarget != "",
		ScaleLastError:    m.scaleLastError,
		LastScaleReading:  lastCopy,
		BarcodeMode:       "keyboard-wedge (SKU or SKU*WEIGHT + Enter)",
		CheckedAtUTC:      now.Format(time.RFC3339),
	}
}

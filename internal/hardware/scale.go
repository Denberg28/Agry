package hardware

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Hardware — Agricultural Weighing Scale Parser, Watchdog & Reader
// Parses standard RS-232 / USB-serial / Ethernet scale frames (CAS, Toledo, Ohaus, Jadever,
// generic POS scales) into exact integer milli-units (1000 = 1.000 kg) with explicit
// stability detection and freshness watchdog enforcement.

// ScaleReading represents one parsed, timestamped reading from a weighing scale.
type ScaleReading struct {
	WeightMilli  int64  `json:"weight_milli"` // exact milli-kilograms (1000 = 1.000 kg)
	Unit         string `json:"unit"`         // normalized to "kg"
	Stable       bool   `json:"stable"`       // false when scale reports US (unstable/motion) or OL (overload)
	RawFrame     string `json:"raw_frame"`    // trimmed ASCII frame for audit/troubleshooting
	Source       string `json:"source"`       // serial, tcp, file, simulator
	ReadAtUTC    string `json:"read_at_utc"`  // RFC3339 UTC timestamp
	AgeMs        int64  `json:"age_ms"`       // elapsed ms since capture
	MaxAgeMs     int    `json:"max_age_ms"`   // configured freshness watchdog threshold
	Fresh        bool   `json:"fresh"`        // true when AgeMs <= MaxAgeMs
	StaleWarning string `json:"stale_warning,omitempty"`
}

// RefreshFreshness recomputes AgeMs and Fresh against the current clock.
func (r *ScaleReading) RefreshFreshness(now time.Time, maxAgeMs int) {
	if maxAgeMs <= 0 {
		maxAgeMs = DefaultScaleMaxAgeMs
	}
	r.MaxAgeMs = maxAgeMs
	t, err := time.Parse(time.RFC3339Nano, r.ReadAtUTC)
	if err != nil {
		t, err = time.Parse(time.RFC3339, r.ReadAtUTC)
	}
	if err != nil {
		r.AgeMs = int64(maxAgeMs) + 1
		r.Fresh = false
		r.StaleWarning = "invalid reading timestamp"
		return
	}
	age := now.Sub(t).Milliseconds()
	if age < 0 {
		age = 0
	}
	r.AgeMs = age
	r.Fresh = age <= int64(maxAgeMs)
	if !r.Fresh {
		r.StaleWarning = fmt.Sprintf("scale reading is stale (%dms old > %dms watchdog); re-weigh before accepting", age, maxAgeMs)
	} else {
		r.StaleWarning = ""
	}
}

var scaleNumberRe = regexp.MustCompile(`([+-]?\s*\d+(?:\.\d+)?)\s*(kg|g|lb|lbs)?\b`)

// ParseScaleFrame parses standard POS agricultural scale ASCII frames into exact milli-kg.
// Supported examples:
//   - "ST,GS,+  2.350kg"   -> 2350 milli-kg, stable=true
//   - "US,NT,+  1.200kg"   -> 1200 milli-kg, stable=false
//   - "  2.450 kg"         -> 2450 milli-kg, stable=true
//   - "WT: 1250 g"         -> 1250 milli-kg, stable=true (grams -> kg)
//   - "ST,GS,   5.000 lb"  -> 2268 milli-kg, stable=true (lb -> kg exact round)
//   - "OL,GS,+ 99.999kg"   -> error (scale overload)
func ParseScaleFrame(frame, source string, now time.Time, maxAgeMs int) (ScaleReading, error) {
	raw := strings.TrimSpace(frame)
	if raw == "" {
		return ScaleReading{}, errors.New("empty scale frame")
	}
	upper := strings.ToUpper(raw)
	if strings.HasPrefix(upper, "OL") || strings.Contains(upper, "OVERLOAD") || strings.Contains(upper, "ERR") {
		return ScaleReading{}, fmt.Errorf("scale reported overload/error frame: %q", raw)
	}

	stable := true
	if strings.HasPrefix(upper, "US") || strings.Contains(upper, ",US,") || strings.Contains(upper, "UNSTABLE") {
		stable = false
	}

	m := scaleNumberRe.FindStringSubmatch(strings.ToLower(raw))
	if len(m) < 2 {
		return ScaleReading{}, fmt.Errorf("could not parse numeric weight from scale frame %q", raw)
	}
	numStr := strings.ReplaceAll(m[1], " ", "")
	val, err := strconv.ParseFloat(numStr, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
		return ScaleReading{}, fmt.Errorf("invalid weight number in scale frame %q", raw)
	}
	if val < 0 {
		return ScaleReading{}, fmt.Errorf("negative weight %.3f from scale (check tare/zero)", val)
	}

	unit := strings.TrimSpace(m[2])
	var milliKg int64
	switch unit {
	case "g":
		// 1 g = 1 milli-kg
		milliKg = int64(math.Round(val))
	case "lb", "lbs":
		// 1 lb = 0.45359237 kg = 453.59237 milli-kg
		milliKg = int64(math.Round(val * 453.59237))
	default:
		// Default unit is kg (1.000 kg = 1000 milli-kg)
		milliKg = int64(math.Round(val * 1000))
	}
	if milliKg <= 0 {
		return ScaleReading{}, errors.New("scale weight must be > 0.000 kg")
	}

	if maxAgeMs <= 0 {
		maxAgeMs = DefaultScaleMaxAgeMs
	}
	reading := ScaleReading{
		WeightMilli: milliKg,
		Unit:        "kg",
		Stable:      stable,
		RawFrame:    raw,
		Source:      source,
		ReadAtUTC:   now.UTC().Format(time.RFC3339Nano),
		AgeMs:       0,
		MaxAgeMs:    maxAgeMs,
		Fresh:       true,
	}
	return reading, nil
}

// SimulateScaleFrame injects a deterministic ASCII scale frame when scale_mode == "simulator".
func (m *Manager) SimulateScaleFrame(frame string) (ScaleReading, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cfg.ScaleMode != ScaleModeSimulator {
		return ScaleReading{}, fmt.Errorf("scale_mode is %q (switch to simulator to inject test frames)", m.cfg.ScaleMode)
	}
	now := m.nowFn()
	reading, err := ParseScaleFrame(frame, ScaleModeSimulator, now, m.cfg.ScaleMaxAgeMs)
	if err != nil {
		m.scaleLastError = err.Error()
		return ScaleReading{}, err
	}
	m.simFrame = strings.TrimSpace(frame)
	m.simAt = now
	m.lastReading = &reading
	m.scaleLastError = ""
	return reading, nil
}

// ReadScale captures a live weight reading and evaluates the stability & freshness watchdog.
func (m *Manager) ReadScale(ctx context.Context) (ScaleReading, error) {
	cfg := m.GetConfig()
	now := m.nowFn()

	var reading ScaleReading
	var err error

	switch cfg.ScaleMode {
	case ScaleModeWedge:
		return ScaleReading{}, errors.New("scale_mode is keyboard-wedge: scan SKU*WEIGHT or enter weight from USB wedge")

	case ScaleModeSimulator:
		m.mu.RLock()
		last := m.lastReading
		m.mu.RUnlock()
		if last == nil {
			// Provide a safe default simulated reading on first read if none injected yet.
			reading, err = ParseScaleFrame("ST,GS,+  1.500kg", ScaleModeSimulator, now, cfg.ScaleMaxAgeMs)
		} else {
			cp := *last
			cp.RefreshFreshness(now, cfg.ScaleMaxAgeMs)
			reading = cp
		}

	case ScaleModeTCP:
		var line string
		line, err = readLineTCP(ctx, cfg.ScaleTarget)
		if err == nil {
			reading, err = ParseScaleFrame(line, ScaleModeTCP, now, cfg.ScaleMaxAgeMs)
		}

	case ScaleModeFile:
		var line string
		line, err = readLineFile(cfg.ScaleTarget)
		if err == nil {
			reading, err = ParseScaleFrame(line, ScaleModeFile, now, cfg.ScaleMaxAgeMs)
		}

	case ScaleModeSerial:
		var line string
		line, err = readLineSerial(cfg.ScaleTarget, cfg.ScaleBaud)
		if err == nil {
			reading, err = ParseScaleFrame(line, ScaleModeSerial, now, cfg.ScaleMaxAgeMs)
		}

	default:
		err = fmt.Errorf("unsupported scale_mode %q", cfg.ScaleMode)
	}

	m.mu.Lock()
	if err != nil {
		m.scaleLastError = err.Error()
	} else {
		m.scaleLastError = ""
		cp := reading
		m.lastReading = &cp
	}
	m.mu.Unlock()
	return reading, err
}

func readLineTCP(ctx context.Context, target string) (string, error) {
	addr := strings.TrimPrefix(strings.TrimSpace(target), "tcp://")
	d := net.Dialer{Timeout: 3 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", fmt.Errorf("connect scale %s: %w", addr, err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	sc := bufio.NewScanner(conn)
	if sc.Scan() {
		return sc.Text(), nil
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("read scale %s: %w", addr, err)
	}
	return "", fmt.Errorf("scale %s closed without sending a weight frame", addr)
}

func readLineFile(target string) (string, error) {
	path := strings.TrimPrefix(strings.TrimSpace(target), "file://")
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read scale file %q: %w", path, err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) == 0 {
		return "", errors.New("scale file is empty")
	}
	// Take the freshest (last non-empty) frame in the file.
	for i := len(lines) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" {
			return t, nil
		}
	}
	return "", errors.New("scale file contains no frames")
}

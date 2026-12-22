//go:build !windows

package hardware

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

func readLineSerial(devicePath string, _ int) (string, error) {
	p := strings.TrimSpace(devicePath)
	if p == "" {
		return "", fmt.Errorf("serial device path is required (e.g. /dev/ttyUSB0)")
	}
	f, err := os.Open(p)
	if err != nil {
		return "", fmt.Errorf("open serial scale %s: %w", p, err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	if sc.Scan() {
		return sc.Text(), nil
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("read serial scale %s: %w", p, err)
	}
	return "", fmt.Errorf("serial scale %s returned no weight frame", p)
}

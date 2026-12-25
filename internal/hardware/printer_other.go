//go:build !windows

package hardware

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

func listSystemPrinters() []string {
	return nil
}

func getDefaultSystemPrinter() string {
	return ""
}

func writeWindowsRawPrinter(_, _ string, _ []byte) (int, error) {
	return 0, errors.New("winspool raw printing is only available on Windows (use serial, tcp, or file mode on Linux/macOS)")
}

func writeSerialRawPrinter(portName string, data []byte) (int, error) {
	path := strings.TrimSpace(portName)
	if path == "" {
		return 0, errors.New("serial printer device path is required (e.g. /dev/rfcomm0 or /dev/usb/lp0)")
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return 0, fmt.Errorf("open serial printer %q: %w", path, err)
	}
	defer f.Close()
	n, err := f.Write(data)
	if err != nil {
		return n, fmt.Errorf("write serial printer %q: %w", path, err)
	}
	return n, nil
}

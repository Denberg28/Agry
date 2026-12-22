//go:build !windows

package hardware

import "errors"

func writeWindowsRawPrinter(_, _ string, _ []byte) (int, error) {
	return 0, errors.New("winspool raw printing is only available on Windows (use tcp or file mode on Linux/macOS)")
}

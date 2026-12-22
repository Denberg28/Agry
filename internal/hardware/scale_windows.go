//go:build windows

package hardware

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

// Hardware — Pure-Go Windows COM Serial Weighing Scale Reader (kernel32.dll, CGO_ENABLED=0)
// Opens COM1..COM256 via \\.\COMx, configures 8N1 baud rate and read timeouts,
// and captures one ASCII weight frame cleanly without CGO.
var (
	kernel32DLL         = syscall.NewLazyDLL("kernel32.dll")
	procGetCommState    = kernel32DLL.NewProc("GetCommState")
	procSetCommState    = kernel32DLL.NewProc("SetCommState")
	procSetCommTimeouts = kernel32DLL.NewProc("SetCommTimeouts")
)

type winDCB struct {
	DCBlength  uint32
	BaudRate   uint32
	Flags      uint32
	wReserved  uint16
	XonLim     uint16
	XoffLim    uint16
	ByteSize   byte
	Parity     byte
	StopBits   byte
	XonChar    byte
	XoffChar   byte
	ErrorChar  byte
	EofChar    byte
	EvtChar    byte
	wReserved1 uint16
}

type winCommTimeouts struct {
	ReadIntervalTimeout         uint32
	ReadTotalTimeoutMultiplier  uint32
	ReadTotalTimeoutConstant    uint32
	WriteTotalTimeoutMultiplier uint32
	WriteTotalTimeoutConstant   uint32
}

func readLineSerial(portName string, baud int) (string, error) {
	p := strings.TrimSpace(portName)
	if p == "" {
		return "", fmt.Errorf("serial COM port is required (e.g. COM3)")
	}
	if !strings.HasPrefix(p, `\\.\`) {
		p = `\\.\` + p
	}
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		return "", fmt.Errorf("open serial scale %s: %w", portName, err)
	}
	defer f.Close()

	h := syscall.Handle(f.Fd())
	var dcb winDCB
	dcb.DCBlength = uint32(unsafe.Sizeof(dcb))
	if r1, _, callErr := procGetCommState.Call(uintptr(h), uintptr(unsafe.Pointer(&dcb))); r1 != 0 {
		dcb.BaudRate = uint32(baud)
		dcb.ByteSize = 8
		dcb.Parity = 0   // NOPARITY
		dcb.StopBits = 0 // ONESTOPBIT
		if r2, _, setErr := procSetCommState.Call(uintptr(h), uintptr(unsafe.Pointer(&dcb))); r2 == 0 {
			return "", fmt.Errorf("SetCommState(%s, %d): %v", portName, baud, setErr)
		}
	} else {
		_ = callErr
	}

	timeouts := winCommTimeouts{
		ReadIntervalTimeout:        200,
		ReadTotalTimeoutMultiplier: 50,
		ReadTotalTimeoutConstant:   2500,
	}
	_, _, _ = procSetCommTimeouts.Call(uintptr(h), uintptr(unsafe.Pointer(&timeouts)))

	sc := bufio.NewScanner(f)
	if sc.Scan() {
		return sc.Text(), nil
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("read serial scale %s: %w", portName, err)
	}
	return "", fmt.Errorf("serial scale %s timed out with no weight frame", portName)
}

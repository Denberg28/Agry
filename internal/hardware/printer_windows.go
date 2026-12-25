//go:build windows

package hardware

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"syscall"
	"unsafe"
)

// Hardware — Pure-Go Windows RAW Spooler, Printer Discovery & Bluetooth/COM Serial Printing
// Zero CGO: talks directly to winspool.drv (USB / installed Windows printers like RP21 / POS-58)
// and kernel32.dll (Bluetooth SPP / USB virtual COM ports like \\.\COM5).
var (
	winspoolDLL           = syscall.NewLazyDLL("winspool.drv")
	procOpenPrinter       = winspoolDLL.NewProc("OpenPrinterW")
	procStartDoc          = winspoolDLL.NewProc("StartDocPrinterW")
	procStartPage         = winspoolDLL.NewProc("StartPagePrinter")
	procWritePrinter      = winspoolDLL.NewProc("WritePrinter")
	procEndPage           = winspoolDLL.NewProc("EndPagePrinter")
	procEndDoc            = winspoolDLL.NewProc("EndDocPrinter")
	procClosePrinter      = winspoolDLL.NewProc("ClosePrinter")
	procEnumPrinters      = winspoolDLL.NewProc("EnumPrintersW")
	procGetDefaultPrinter = winspoolDLL.NewProc("GetDefaultPrinterW")
)

const (
	printerEnumLocal       = 0x00000002
	printerEnumConnections = 0x00000004
)

type docInfo1 struct {
	DocName    *uint16
	OutputFile *uint16
	Datatype   *uint16
}

type printerInfo4 struct {
	PrinterName *uint16
	ServerName  *uint16
	Attributes  uint32
}

// getDefaultSystemPrinter returns the current Windows default printer name via winspool.drv.
func getDefaultSystemPrinter() string {
	var needed uint32
	_, _, _ = procGetDefaultPrinter.Call(0, uintptr(unsafe.Pointer(&needed)))
	if needed == 0 || needed > 1024 {
		return ""
	}
	buf := make([]uint16, needed)
	r1, _, _ := procGetDefaultPrinter.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&needed)),
	)
	if r1 == 0 {
		return ""
	}
	return strings.TrimSpace(syscall.UTF16ToString(buf))
}

// listSystemPrinters enumerates installed local & shared Windows printers via winspool.drv.
func listSystemPrinters() []string {
	flags := uintptr(printerEnumLocal | printerEnumConnections)
	var needed, returned uint32
	_, _, _ = procEnumPrinters.Call(
		flags,
		0,
		4, // Level 4: PRINTER_INFO_4W (fast, no remote RPC hang)
		0,
		0,
		uintptr(unsafe.Pointer(&needed)),
		uintptr(unsafe.Pointer(&returned)),
	)
	if needed == 0 {
		return nil
	}
	buf := make([]byte, needed)
	r1, _, _ := procEnumPrinters.Call(
		flags,
		0,
		4,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(needed),
		uintptr(unsafe.Pointer(&needed)),
		uintptr(unsafe.Pointer(&returned)),
	)
	if r1 == 0 || returned == 0 {
		return nil
	}
	size := unsafe.Sizeof(printerInfo4{})
	names := make([]string, 0, returned)
	for i := uint32(0); i < returned; i++ {
		off := uintptr(i) * size
		if off+size > uintptr(len(buf)) {
			break
		}
		info := (*printerInfo4)(unsafe.Pointer(&buf[off]))
		if info.PrinterName != nil {
			if name := strings.TrimSpace(utf16PtrToString(info.PrinterName)); name != "" {
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)
	return names
}

func utf16PtrToString(p *uint16) string {
	if p == nil {
		return ""
	}
	var out []uint16
	for i := uintptr(0); i < 512; i++ {
		ch := *(*uint16)(unsafe.Pointer(uintptr(unsafe.Pointer(p)) + i*2))
		if ch == 0 {
			break
		}
		out = append(out, ch)
	}
	return syscall.UTF16ToString(out)
}

func writeWindowsRawPrinter(printerName, docName string, data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	pName, err := syscall.UTF16PtrFromString(printerName)
	if err != nil {
		return 0, fmt.Errorf("invalid printer name: %w", err)
	}
	var handle syscall.Handle
	r1, _, callErr := procOpenPrinter.Call(
		uintptr(unsafe.Pointer(pName)),
		uintptr(unsafe.Pointer(&handle)),
		0,
	)
	if r1 == 0 {
		return 0, fmt.Errorf("OpenPrinterW(%q) failed: %v", printerName, callErr)
	}
	defer procClosePrinter.Call(uintptr(handle))

	dName, _ := syscall.UTF16PtrFromString(docName)
	dType, _ := syscall.UTF16PtrFromString("RAW")
	info := docInfo1{
		DocName:  dName,
		Datatype: dType,
	}

	r1, _, callErr = procStartDoc.Call(
		uintptr(handle),
		1,
		uintptr(unsafe.Pointer(&info)),
	)
	if r1 == 0 {
		return 0, fmt.Errorf("StartDocPrinterW failed: %v", callErr)
	}
	defer procEndDoc.Call(uintptr(handle))

	r1, _, callErr = procStartPage.Call(uintptr(handle))
	if r1 == 0 {
		return 0, fmt.Errorf("StartPagePrinter failed: %v", callErr)
	}
	defer procEndPage.Call(uintptr(handle))

	var written uint32
	r1, _, callErr = procWritePrinter.Call(
		uintptr(handle),
		uintptr(unsafe.Pointer(&data[0])),
		uintptr(len(data)),
		uintptr(unsafe.Pointer(&written)),
	)
	if r1 == 0 {
		return int(written), fmt.Errorf("WritePrinter failed: %v", callErr)
	}
	return int(written), nil
}

// writeSerialRawPrinter writes raw ESC/POS bytes to a Bluetooth SPP or USB-COM port (e.g. COM5).
func writeSerialRawPrinter(portName string, data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	p := strings.TrimSpace(portName)
	if p == "" {
		return 0, fmt.Errorf("serial printer COM port is required (e.g. COM5)")
	}
	if !strings.HasPrefix(p, `\\.\`) {
		p = `\\.\` + p
	}
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		return 0, fmt.Errorf("open serial printer %s: %w", portName, err)
	}
	defer f.Close()

	h := syscall.Handle(f.Fd())
	var dcb winDCB
	dcb.DCBlength = uint32(unsafe.Sizeof(dcb))
	if r1, _, _ := procGetCommState.Call(uintptr(h), uintptr(unsafe.Pointer(&dcb))); r1 != 0 {
		dcb.BaudRate = 9600
		dcb.ByteSize = 8
		dcb.Parity = 0
		dcb.StopBits = 0
		_, _, _ = procSetCommState.Call(uintptr(h), uintptr(unsafe.Pointer(&dcb)))
	}
	timeouts := winCommTimeouts{
		WriteTotalTimeoutMultiplier: 50,
		WriteTotalTimeoutConstant:   4000,
	}
	_, _, _ = procSetCommTimeouts.Call(uintptr(h), uintptr(unsafe.Pointer(&timeouts)))

	n, err := f.Write(data)
	if err != nil {
		return n, fmt.Errorf("write serial printer %s: %w", portName, err)
	}
	return n, nil
}

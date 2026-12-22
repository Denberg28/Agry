//go:build windows

package hardware

import (
	"fmt"
	"syscall"
	"unsafe"
)

// Hardware — Pure-Go Windows RAW Spooler (winspool.drv, CGO_ENABLED=0)
// Sends raw ESC/POS bytes directly to any installed Windows thermal receipt printer
// by queue name (e.g. "POS-80", "EPSON TM-T82") without CGO or third-party drivers.
var (
	winspoolDLL      = syscall.NewLazyDLL("winspool.drv")
	procOpenPrinter  = winspoolDLL.NewProc("OpenPrinterW")
	procStartDoc     = winspoolDLL.NewProc("StartDocPrinterW")
	procStartPage    = winspoolDLL.NewProc("StartPagePrinter")
	procWritePrinter = winspoolDLL.NewProc("WritePrinter")
	procEndPage      = winspoolDLL.NewProc("EndPagePrinter")
	procEndDoc       = winspoolDLL.NewProc("EndDocPrinter")
	procClosePrinter = winspoolDLL.NewProc("ClosePrinter")
)

type docInfo1 struct {
	DocName    *uint16
	OutputFile *uint16
	Datatype   *uint16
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

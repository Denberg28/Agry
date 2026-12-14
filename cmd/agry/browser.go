package main

import (
	"os/exec"
	"runtime"
)

// Desktop — Native app-window launcher
// On Windows 10/11, prefers Microsoft Edge in dedicated --app window mode so Agry
// looks and behaves like a distraction-free POS window without browser tabs.
// Falls back cleanly to Chrome --app or the default OS browser.
func openPOSWindow(url string) error {
	switch runtime.GOOS {
	case "windows":
		if path, err := exec.LookPath("msedge"); err == nil {
			return exec.Command(path, "--app="+url, "--window-size=1366,820").Start()
		}
		if path, err := exec.LookPath("chrome"); err == nil {
			return exec.Command(path, "--app="+url, "--window-size=1366,820").Start()
		}
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		return exec.Command("open", url).Start()
	default:
		return exec.Command("xdg-open", url).Start()
	}
}

@echo off
REM Agry Drive-Thru POS — Multi-Station LAN Launcher (Windows)
REM Exposes Order POS / Packing Queue / Pickup Window / Customer Display on port 8787.
REM Optional: set AGRY_LAN_PIN=1234 before running to require a write PIN across stations.
setlocal
cd /d "%~dp0"
echo Starting Agry Drive-Thru POS in LAN Multi-Station Mode (0.0.0.0:8787)...
echo Secondary laptops can open: http://^<THIS-PC-IP^>:8787/
echo Customer screen can open:   http://^<THIS-PC-IP^>:8787/customer
agry.exe --listen 0.0.0.0:8787 %*
if errorlevel 1 (
    echo.
    echo Agry exited with an error. Press any key to close.
    pause >nul
)

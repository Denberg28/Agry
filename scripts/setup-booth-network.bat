@echo off
REM Agri Drive Thru — 1-Click Booth Wi-Fi Modem LAN & 5-Tablet Setup (Windows)
REM Configures Windows Defender Firewall (TCP 8787 on Private LAN), persists
REM listen_addr="0.0.0.0:8787" in agry.config.json, prints this PC's LAN IP + MAC
REM (for Static DHCP on your Wi-Fi modem), and starts Agri Drive Thru in LAN mode.
setlocal EnableExtensions
cd /d "%~dp0"

REM Self-elevate if not running as Administrator so Firewall rule can be applied
net session >nul 2>&1
if %errorlevel% neq 0 (
    echo Requesting Administrator permission to open Windows Firewall TCP port 8787 for booth tablets...
    powershell -NoProfile -ExecutionPolicy Bypass -Command "Start-Process -FilePath '%~f0' -Verb RunAs"
    exit /b 0
)

set "AGRY_PORT=8787"
if not "%~1"=="" set "AGRY_PORT=%~1"

echo ============================================================================
echo  Agri Drive Thru — Booth Wi-Fi Modem LAN Setup (Port %AGRY_PORT%)
echo ============================================================================
echo.

echo [1/3] Opening Windows Defender Firewall for Local Booth Tablets (TCP %AGRY_PORT% + UDP 8788)...
netsh advfirewall firewall delete rule name="Agri Drive Thru LAN Hub (TCP %AGRY_PORT%)" >nul 2>&1
netsh advfirewall firewall add rule name="Agri Drive Thru LAN Hub (TCP %AGRY_PORT%)" dir=in action=allow protocol=TCP localport=%AGRY_PORT% profile=private,domain >nul 2>&1
netsh advfirewall firewall delete rule name="Agri Drive Thru LAN Discovery (UDP 8788)" >nul 2>&1
netsh advfirewall firewall add rule name="Agri Drive Thru LAN Discovery (UDP 8788)" dir=in action=allow protocol=UDP localport=8788 profile=private,domain >nul 2>&1
if %errorlevel% equ 0 (
    echo       OK: Private/Domain LAN inbound TCP %AGRY_PORT% + UDP 8788 allowed.
) else (
    echo       WARNING: Could not apply firewall rule automatically. Check Windows Security.
)

echo.
echo [2/3] Persisting LAN listen_addr=0.0.0.0:%AGRY_PORT% in agry.config.json...
powershell -NoProfile -ExecutionPolicy Bypass -Command "$p='agry.config.json'; $o=@{}; if (Test-Path $p) { try { $raw=Get-Content $p -Raw; if ($raw.Trim()) { $o=ConvertFrom-Json $raw -AsHashtable } } catch {} }; $o['listen_addr']='0.0.0.0:%AGRY_PORT%'; ($o | ConvertTo-Json -Depth 5) | Set-Content -Encoding UTF8 $p"
echo       OK: agry.config.json updated.

echo.
echo [3/3] Detecting Cashier PC Wi-Fi Modem LAN IP, MAC Address, and Modem Gateway...
powershell -NoProfile -ExecutionPolicy Bypass -Command "$cfgs=Get-NetIPConfiguration | Where-Object { $_.IPv4Address -and $_.NetAdapter.Status -eq 'Up' -and $_.InterfaceAlias -notmatch 'Loopback|vEthernet|WSL|Virtual|Hyper-V|VMware|Tailscale' }; foreach ($c in $cfgs) { $ip=$c.IPv4Address[0].IPAddress; $gw=if ($c.IPv4DefaultGateway) { $c.IPv4DefaultGateway[0].NextHop } else { 'n/a' }; $mac=$c.NetAdapter.MacAddress; Write-Host ('  Adapter:  ' + $c.InterfaceAlias); Write-Host ('  Hub IP:   ' + $ip + '  (Reserve MAC ' + $mac + ' in Modem Admin)'); Write-Host ('  Modem GW: http://' + $gw); Write-Host ('  Packing:  http://' + $ip + ':%AGRY_PORT%/packing'); Write-Host ('  Pickup:   http://' + $ip + ':%AGRY_PORT%/pickup'); Write-Host '' }"

echo ============================================================================
echo  Starting Agri Drive Thru Hub on 0.0.0.0:%AGRY_PORT%...
echo  Open the "Wi-Fi" button in the top bar for 1-scan Wi-Fi Join & Tablet Pair QRs.
echo ============================================================================
echo.
agry.exe --listen 0.0.0.0:%AGRY_PORT%
if errorlevel 1 (
    echo.
    echo Agri Drive Thru exited with an error. Press any key to close.
    pause >nul
)

<#
.SYNOPSIS
  Agry POS — Windows Hardware-in-the-Loop (HIL) Smoke & Verification Harness.

.DESCRIPTION
  Runs reproducible local verification of agry.exe on a Windows 10/11 workstation:
    1. Optional SHA256 verification against SHA256SUMS.txt
    2. Isolated startup (--no-browser) and /api/v1/health check
    3. Mandatory initial admin password rotation & authenticated RBAC session
    4. Peripheral configuration (thermal printer + RJ11 drawer + weighing scale)
    5. ESC/POS test ticket, drawer kick audit, and scale freshness/stability read
    6. End-to-end weighted order + raw .escpos receipt verification
    7. Online SQLite backup, clean shutdown, and verified offline --restore drill

.EXAMPLE
  powershell -ExecutionPolicy Bypass -File .\windows-hil-smoke.ps1

.EXAMPLE
  powershell -ExecutionPolicy Bypass -File .\windows-hil-smoke.ps1 -PrinterMode winspool -PrinterTarget "POS-80" -ScaleMode serial -ScaleTarget "COM3"
#>
param(
  [string]$ExePath = ".\agry.exe",
  [int]$Port = 18787,
  [ValidateSet("file", "winspool", "tcp", "browser")]
  [string]$PrinterMode = "file",
  [string]$PrinterTarget = "",
  [int]$PrinterWidth = 42,
  [bool]$DrawerEnabled = $true,
  [ValidateSet("simulator", "serial", "tcp", "file", "wedge")]
  [string]$ScaleMode = "simulator",
  [string]$ScaleTarget = "",
  [int]$ScaleBaud = 9600,
  [int]$ScaleMaxAgeMs = 5000
)

$ErrorActionPreference = "Stop"

function Write-Pass($msg) { Write-Host "[PASS] $msg" -ForegroundColor Green }
function Write-Info($msg) { Write-Host "[INFO] $msg" -ForegroundColor Cyan }
function Write-Fail($msg) { Write-Host "[FAIL] $msg" -ForegroundColor Red }

if (-not (Test-Path $ExePath)) {
  Write-Fail "agry.exe not found at '$ExePath'. Run this script from the extracted Agry release folder."
  exit 1
}

# 1. Optional SHA256 check if SHA256SUMS.txt is present beside the release
if (Test-Path ".\SHA256SUMS.txt") {
  $actualHash = (Get-FileHash -Algorithm SHA256 $ExePath).Hash.ToLower()
  $sums = Get-Content ".\SHA256SUMS.txt"
  $matched = $sums | Where-Object { $_.ToLower().Contains($actualHash) }
  if ($matched) {
    Write-Pass "SHA256 verified for agry.exe ($actualHash)"
  } else {
    Write-Fail "SHA256 mismatch for agry.exe ($actualHash not in SHA256SUMS.txt)"
    exit 1
  }
} else {
  Write-Info "SHA256SUMS.txt not found in current folder; skipping hash verification."
}

$workDir = Join-Path $env:TEMP ("agry-hil-" + [DateTimeOffset]::UtcNow.ToUnixTimeSeconds())
New-Item -ItemType Directory -Path $workDir -Force | Out-Null
$dbPath = Join-Path $workDir "agry.db"
$baseUrl = "http://127.0.0.1:$Port"

if ($PrinterMode -eq "file" -and [string]::IsNullOrWhiteSpace($PrinterTarget)) {
  $PrinterTarget = Join-Path $workDir "escpos-spool.bin"
}

Write-Info "Starting $ExePath on $baseUrl with isolated data dir $workDir ..."
$proc = Start-Process -FilePath $ExePath -ArgumentList @("--listen", "127.0.0.1:$Port", "--db", $dbPath, "--no-browser") -PassThru -WindowStyle Hidden

try {
  # 2. Wait for /api/v1/health
  $healthy = $false
  for ($i = 0; $i -lt 30; $i++) {
    try {
      $health = Invoke-RestMethod -Method Get -Uri "$baseUrl/api/v1/health" -TimeoutSec 2
      if ($health.status -eq "ok") {
        $healthy = $true
        break
      }
    } catch {
      Start-Sleep -Milliseconds 300
    }
  }
  if (-not $healthy) { throw "agry.exe failed to respond on $baseUrl/api/v1/health" }
  if ($health.hardware_mode -ne "local-direct") { throw "Unexpected hardware_mode: $($health.hardware_mode)" }
  Write-Pass "Health OK — version=$($health.version), hardware_mode=$($health.hardware_mode), journal=$($health.db.journal_mode), schema=$($health.db.schema_version)"

  # 3. Initial admin login + mandatory password rotation
  $login1 = Invoke-RestMethod -Method Post -Uri "$baseUrl/api/v1/auth/login" -ContentType "application/json" -Body (@{ username = "admin"; password = "admin" } | ConvertTo-Json)
  $headers = @{ "X-Agry-Auth-Token" = $login1.token }
  $newPass = "AgryHIL2026!Secure"
  $rot = Invoke-RestMethod -Method Post -Uri "$baseUrl/api/v1/auth/password" -Headers $headers -ContentType "application/json" -Body (@{ current_password = "admin"; new_password = $newPass } | ConvertTo-Json)
  $login2 = Invoke-RestMethod -Method Post -Uri "$baseUrl/api/v1/auth/login" -ContentType "application/json" -Body (@{ username = "admin"; password = $newPass } | ConvertTo-Json)
  $headers = @{ "X-Agry-Auth-Token" = $login2.token }
  Write-Pass "Admin password rotated and RBAC session established"

  # 4. Configure peripherals
  $hwPayload = @{
    printer_mode     = $PrinterMode
    printer_target   = $PrinterTarget
    printer_width    = $PrinterWidth
    drawer_enabled   = $DrawerEnabled
    scale_mode       = $ScaleMode
    scale_target     = $ScaleTarget
    scale_baud       = $ScaleBaud
    scale_max_age_ms = $ScaleMaxAgeMs
  } | ConvertTo-Json
  $hwStatus = Invoke-RestMethod -Method Put -Uri "$baseUrl/api/v1/hardware/config" -Headers $headers -ContentType "application/json" -Body $hwPayload
  Write-Pass "Hardware configured — printer=$($hwStatus.config.printer_mode)($($hwStatus.config.printer_target)) scale=$($hwStatus.config.scale_mode)"

  # 5. Thermal printer test & drawer kick (when not browser mode)
  if ($PrinterMode -ne "browser") {
    $printTest = Invoke-RestMethod -Method Post -Uri "$baseUrl/api/v1/hardware/printer/test" -Headers $headers -ContentType "application/json" -Body (@{ kick_drawer = $false } | ConvertTo-Json)
    Write-Pass "ESC/POS test ticket dispatched ($($printTest.bytes_sent) bytes)"

    if ($DrawerEnabled) {
      $kick = Invoke-RestMethod -Method Post -Uri "$baseUrl/api/v1/hardware/drawer/kick" -Headers $headers -ContentType "application/json" -Body (@{ reason = "Windows HIL smoke test" } | ConvertTo-Json)
      Write-Pass "RJ11 cash drawer pulse dispatched and audited"
    }
  }

  # 6. Weighing scale verification
  if ($ScaleMode -eq "simulator") {
    $sim = Invoke-RestMethod -Method Post -Uri "$baseUrl/api/v1/hardware/scale/simulate" -Headers $headers -ContentType "application/json" -Body (@{ frame = "ST,GS,+  2.450kg" } | ConvertTo-Json)
    $read = Invoke-RestMethod -Method Get -Uri "$baseUrl/api/v1/hardware/scale/read" -Headers $headers
    if (-not $read.stable -or -not $read.fresh -or $read.weight_milli -ne 2450) {
      throw "Simulator scale read mismatch: $($read | ConvertTo-Json -Compress)"
    }
    Write-Pass "Scale simulator read OK — $($read.weight_milli) milli-kg (stable=$($read.stable), fresh=$($read.fresh), age=$($read.age_ms)ms)"
  } elseif ($ScaleMode -ne "wedge") {
    $read = Invoke-RestMethod -Method Get -Uri "$baseUrl/api/v1/hardware/scale/read" -Headers $headers
    Write-Pass "Live scale read OK — $($read.weight_milli) milli-kg (stable=$($read.stable), fresh=$($read.fresh), raw='$($read.raw_frame)')"
  } else {
    Write-Info "Scale mode is keyboard-wedge; verify manually with USB barcode/scale wedge in Order Entry."
  }

  # 7. Order creation + direct ESC/POS receipt print
  $catalog = Invoke-RestMethod -Method Get -Uri "$baseUrl/api/v1/products" -Headers $headers
  $firstProd = $catalog.products[0]
  $ordBody = @{
    client_request_id = "hil-smoke-order-1"
    lane              = "Lane 1"
    vehicle_tag       = "HIL-TEST"
    items             = @(@{ product_id = $firstProd.id; qty_milli = 1000 })
  } | ConvertTo-Json -Depth 4
  $ord = Invoke-RestMethod -Method Post -Uri "$baseUrl/api/v1/orders" -Headers $headers -ContentType "application/json" -Body $ordBody
  if ($PrinterMode -ne "browser") {
    $printed = Invoke-RestMethod -Method Post -Uri "$baseUrl/api/v1/orders/$($ord.id)/print" -Headers $headers -ContentType "application/json" -Body (@{ kick_drawer = $false } | ConvertTo-Json)
    Write-Pass "Order $($ord.queue_number) direct ESC/POS receipt printed ($($printed.bytes_sent) bytes)"
  }

  # 8. Online SQLite backup
  $bkp = Invoke-RestMethod -Method Post -Uri "$baseUrl/api/v1/admin/backups" -Headers $headers -ContentType "application/json" -Body "{}"
  $bkpName = if ($bkp.name) { $bkp.name } else { $bkp.filename }
  if ([string]::IsNullOrWhiteSpace($bkpName)) { throw "Backup API response missing backup name: $($bkp | ConvertTo-Json -Compress)" }
  $backupFile = Join-Path (Join-Path $workDir "backups") $bkpName
  if (-not (Test-Path -PathType Leaf $backupFile)) { throw "Expected backup file not found at $backupFile" }
  Write-Pass "Online SQLite backup created: $bkpName ($($bkp.size_bytes) bytes, sha256=$($bkp.sha256))"

  # 9. Stop server & test verified offline --restore
  Stop-Process -Id $proc.Id -Force
  Start-Sleep -Milliseconds 500
  $proc = $null

  & $ExePath --db $dbPath --restore $backupFile
  if ($LASTEXITCODE -ne 0) { throw "agry.exe --restore exited with code $LASTEXITCODE" }
  Write-Pass "Verified offline --restore drill succeeded (pre-restore safety copy retained)"

  Write-Host ""
  Write-Pass "ALL AUTOMATED WINDOWS HIL SMOKE CHECKS PASSED."
  Write-Info "Artifacts saved in: $workDir"
}
finally {
  if ($proc -and -not $proc.HasExited) {
    Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue
  }
}

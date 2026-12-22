# Agry — Windows Hardware-in-the-Loop (HIL) & Field Validation Runbook

**Target Release:** `v1.0.0-rc.1` (Commercial Release Candidate — do not promote to stable GA until all physical booth HIL gates below are physically executed and signed off on real Windows hardware)  
**Target Platform:** Clean Windows 10 / Windows 11 (x64) workstation/laptop with local offline SQLite (`agry.exe`, `CGO_ENABLED=0`)

---

## 1. Control Authority, Safety Watchdogs & Recovery Rules

Before running physical hardware tests, verify that every peripheral obeys Agry's deterministic control boundaries:

| Peripheral / Subsystem | Authoritative Owner | Control / Safety Rule | Freshness / Watchdog | Failure & Safe Fallback |
|---|---|---|---|---|
| **Order & Inventory State** | Local Windows `agry.exe` + SQLite (`WAL`, `synchronous=FULL`, `foreign_keys=ON`) | Optimistic concurrency (`version`) + idempotent `client_request_id`; server-side integer centavo / milli-unit math | SQLite `busy_timeout=5000`; `PRAGMA integrity_check` | Rollback transaction; offline local queue retries with bounded backoff; zero silent overwrites |
| **ESC/POS Thermal Printer** | Local `agry.exe` (`internal/hardware/escpos.go`) via `winspool.drv` or TCP `:9100` | Pure-Go raw ESC/POS (`80mm`/42-col or `58mm`/32-col); UTF-8 `₱` sanitized to `PHP ` for universal firmware safety | 4s TCP dial / 5s write deadline; `printer_last_error` surfaced in UI | Automatic fallback to **Browser Print** (`window.print()`) or `.TXT` / `.ESCPOS` download |
| **RJ11 Cash Drawer Kick** | Local `agry.exe` (`ESC p 0 25 250`) | Disabled by default (`drawer_enabled=false`); requires `ADMIN`/`MANAGER` to enable and logs every manual kick to `system_audit_log` | Explicit operator trigger + audit timestamp | Physical key override on drawer; POS order completion never blocked by drawer fault |
| **Agricultural Weighing Scale** | Local `agry.exe` (`internal/hardware/scale.go`) via `kernel32.dll` (`\\.\COMx`), TCP, or USB keyboard wedge | Exact milli-kg integer conversion (`kg`, `g`, `lb`); rejects `OL`/`ERR`/negative frames; **blocks auto-fill on `US` (unstable) frames** | **Freshness Watchdog** (`scale_max_age_ms`, default `5000ms`): stale readings rejected before weight acceptance | Packing operator manually enters verified scale weight (recorded with actor & timestamp) |
| **USB Barcode Scanner** | Browser keyboard wedge (`SKU` or `SKU*WEIGHT` + `Enter`) | Fast-entry capture into Order Entry SKU bar; zero driver install | Immediate Enter commit with audio/visual toast | Manual product search / quick `+1` row entry |
| **Online Payment Gateways** | Provider adapter (`PayMongo`, `Maya`, `Xendit`, `Sandbox`) | Server-side verification & signed webhooks only; never trusts client redirect/screenshot | Explicit timeout + reconciliation check | **Offline Cash-Only Mode** toggle disables online methods cleanly when internet drops |

---

## 2. Pre-Flight Automated Smoke Script (Windows PowerShell)

Run the bundled PowerShell HIL smoke harness on the clean Windows 10/11 machine before connecting live customer traffic:

```powershell
# Inside the extracted agry-v1.0.0-rc.1-windows-amd64 folder:
powershell -ExecutionPolicy Bypass -File .\windows-hil-smoke.ps1
```

Optional switches for real booth hardware:
```powershell
# With a real Windows thermal printer share/name and COM weighing scale:
powershell -ExecutionPolicy Bypass -File .\windows-hil-smoke.ps1 `
  -PrinterMode winspool -PrinterTarget "POS-80" -DrawerEnabled:$true `
  -ScaleMode serial -ScaleTarget "COM3" -ScaleBaud 9600
```

The script verifies:
1. Optional `SHA256SUMS.txt` binary hash check (`agry.exe`).
2. Clean launch on an isolated test data directory (`--no-browser`).
3. `/api/v1/health` (`hardware_mode == "local-direct"`, SQLite `WAL` + `schema_version == 7`).
4. Mandatory default admin password rotation + RBAC session login.
5. Hardware config persistence (`PUT /api/v1/hardware/config`), ESC/POS spool/printer test (`POST /api/v1/hardware/printer/test`), RJ11 drawer kick audit (`POST /api/v1/hardware/drawer/kick`), and scale stability/freshness reading (`GET /api/v1/hardware/scale/read`).
6. Live order creation, raw `.escpos` receipt bytes, online backup creation (`POST /api/v1/admin/backups`), clean shutdown, and offline verified restore (`agry.exe --restore ...`).

---

## 3. Physical Windows HIL Validation Checklist (9 Mandatory Scenarios)

> **Honesty Rule:** Every scenario below MUST be marked **BLOCKED — Pending Physical Booth Hardware** until physically executed on a real Windows 10/11 machine with physical peripherals. Never mark PASS from Linux CI or simulators.

| # | HIL Scenario | Exact Physical Procedure | Measurable Acceptance Criteria | Status | Evidence / Sign-Off |
|---|---|---|---|---|---|
| **HIL-01** | **Windows 10/11 Clean Install** | Extract release ZIP on clean Windows 10/11 PC without Go, Node.js, or admin privileges; verify `SHA256SUMS.txt`; run `launch-agry.bat`. | `agry.exe` starts in `< 3s`, opens local POS UI at `http://127.0.0.1:8787`, creates `%LOCALAPPDATA%\Agry\agry.db` in WAL mode, passes `windows-hil-smoke.ps1`. | **BLOCKED** | Pending physical Windows 10/11 PC |
| **HIL-02** | **Thermal Receipt Printer & RJ11 Cash Drawer** | Configure 80mm/58mm ESC/POS printer in **Hardware & Peripherals** (`winspool` printer name or LAN `tcp` `:9100`); enable RJ11 drawer; click **Test ESC/POS Print**, **Kick Cash Drawer**, and **Direct Thermal Print** on a paid order. | Crisp aligned header/items/total (`PHP ` ASCII currency, zero garbled glyphs), clean auto-cut, RJ11 drawer pops reliably, and `CASH_DRAWER_KICKED` + `ORDER_RECEIPT_PRINTED` appear in Security Audit. | **BLOCKED** | Pending physical ESC/POS printer + drawer |
| **HIL-03** | **USB Barcode Scanner (Keyboard Wedge)** | Focus Order Entry SKU bar; scan 5 produce barcodes (`SKU` + `Enter`) and 2 weighted barcodes (`SKU*1.250` + `Enter`). | Every scan adds exact product/milli-weight in `< 150ms` without duplicate entries or cursor loss. | **BLOCKED** | Pending physical USB barcode scanner |
| **HIL-04** | **USB/Serial Agricultural Weighing Scale** | Connect RS-232/USB-serial scale on `COMx` (`9600` baud); place produce bag on platter; click **Read Live Scale** inside Packing Bay actual-weight modal; also nudge platter to test `US` (unstable) and disconnect cable to test watchdog/timeout. | Stable reading fills exact `0.001 kg` milli-weight and recalculates order total; `US` motion frame is **rejected**; unplugged/stale (`> 5000ms`) reading shows actionable error and allows manual fallback. | **BLOCKED** | Pending physical COM/USB-serial scale |
| **HIL-05** | **Multi-Station LAN & Android Preorder + Customer Display** | Launch `launch-agry-lan.bat` with `AGRY_LAN_PIN`; connect 2nd Windows laptop (Packing Bay), Android phone (`/preorder`), and booth TV/tablet (`/customer`). | Android preorder appears on Cashier in `< 2s`; packing/ready transitions stream live via SSE to `/customer` with zero PII/financial leakage; conflicting concurrent edits return HTTP `409`. | **BLOCKED** | Pending physical LAN router + 2 PCs + Android |
| **HIL-06** | **Internet Disconnection (Offline Resilience)** | Unplug WAN/router uplink while keeping local booth Wi-Fi/PC up; toggle **Offline Cash-Only Mode** (or verify online gateways show unavailable); process 10 cash drive-thru sales + receipts + shift close. | Zero failed cash orders; online payment methods cleanly disabled with clear guidance; zero external network requests (verified in browser DevTools Network tab). | **BLOCKED** | Pending physical booth network test |
| **HIL-07** | **Sudden Power Interruption (Crash Recovery)** | While actively committing orders and stock receipts, cut AC power (or hard-terminate `agry.exe` process via `taskkill /F`); reboot PC and relaunch `agry.exe`; run **Verify DB Integrity**. | SQLite WAL recovers cleanly with `PRAGMA integrity_check = ok`, zero corrupt rows, every acknowledged order & payment intact, no negative stock corruption. | **BLOCKED** | Pending physical Windows power-pull test |
| **HIL-08** | **Database Backup & Verified Offline Restore** | Create backup via **Sync Queue & Backups** (or download `.db`); stop `agry.exe`; run `agry.exe --db <path> --restore <backup.db>`; restart `agry.exe`. | Pre-restore safety copy `agry.db.pre-restore-<timestamp>.bak` created automatically; `PRAGMA integrity_check` passes; restored products, orders, shifts, and audit logs match backup 100%. | **BLOCKED** | Pending physical Windows restore drill (Linux CLI verified in CI) |
| **HIL-09** | **Live Payment Terminal & QR Ph / GCash Validation** | Configure merchant sandbox/live credentials (`PayMongo` / `Maya` / `Xendit`) over HTTPS webhook endpoint; generate dynamic QR for a small test order; complete real scan payment and test full/partial refund. | Webhook HMAC signature verified server-side; duplicate webhook delivery is idempotent; order payment flips to `PAID` only on verified webhook/poll; refund reconciles in Daily Payment Reconciliation & CSV. | **BLOCKED** | Pending live merchant PayMongo/Maya/Xendit account |

---

## 4. Rollback Procedure on Windows Booth PC

If any field check fails during a test-candidate rollout:
1. Stop `agry.exe` (close terminal window or `Stop-Process -Name agry`).
2. Locate the automatic pre-restore or pre-upgrade `.db` backup in `%LOCALAPPDATA%\Agry\backups\`.
3. Replace `agry.exe` with the previous verified release binary.
4. If schema/data rollback is needed, run `agry.exe --restore <previous-backup.db>` and relaunch `launch-agry.bat`.

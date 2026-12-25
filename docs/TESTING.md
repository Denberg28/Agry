# Agry QA Gates, Testing & Windows HIL Procedure

## 1. Authoritative Verification Commands

```bash
# Static formatting & vet
test -z "$(gofmt -l .)"
go vet ./...

# Full unit, persistence, concurrency, API, and interop tests with race detector
go test -race -count=1 ./...

# Deterministic Windows x64 cross-compile + ZIP + SHA256SUMS
./scripts/build-windows.sh
```

## 2. QA Gates (Aligned with AGENTS.md)

| Gate | Scope | Required Checks | Status (v0.1.0-rc.1) | Evidence Level |
| --- | --- | --- | --- | --- |
| **A — Source / Build** | Formatting, `go vet`, Linux build, Windows x64 `CGO_ENABLED=0` build, native `windows-latest` CI build | `gofmt`, `go vet`, `build-windows.sh`, GH Actions `verify-windows` | **PASS** | Build verified |
| **B — Behavior** | Exact integer math, order state machine, weight adjustment, payment/change, void/stock restore, idempotency | `TestExactPricingAndOrderLifecycle`, live compiled-binary E2E | **PASS** | Automated + live binary tested |
| **C — Regression** | Restart recovery (SQLite WAL replay + queue counter continuity), stale-version `409 Conflict`, LAN PIN enforcement | `TestRestartPersistenceAndHotBackup`, `TestLANPinProtection` | **PASS** | Automated |
| **D — Integration** | `/api/v1/*` REST, SSE live sync, CSV catalog round-trip, Orders CSV, receipt text, `VACUUM INTO` hot backup, Browser UI rendering | `TestEndToEndDriveThruAPIAndInterop`, live binary HTTP/SSE E2E, Chromium UI verification | **PASS** (note: browser sandbox proxy blocked interactive `POST` in remote browser; verified end-to-end against live binary + Go API suite) | Simulator / browser tested |
| **E — Hardware / Field (HIL)** | Physical Windows 10/11 workstation, 80mm thermal receipt printer, USB keyboard-wedge barcode scanner/scale, multi-laptop Wi-Fi LAN soak | See Section 3 executable procedure below | **BLOCKED** (physical Windows booth hardware unavailable in CI/VM) | Not hardware tested |
| **F — Delivery** | Versioned Windows ZIP artifact, `SHA256SUMS.txt`, README install/upgrade/rollback, CHANGELOG, CI artifact upload | `scripts/build-windows.sh` + GH Actions `verify-windows` | **PASS** (Test Candidate tier) | Test candidate packaged |

## 3. Executable Windows / Hardware-in-the-Loop (HIL) Validation Procedure

Execute these steps on a real Windows 10/11 PC/laptop before promoting a Test Candidate (`0.1.0-rc.x`) to a Stable Release (`0.1.0`):

1. **Clean Launch & Offline Isolation**:
   - Disconnect Wi-Fi/Ethernet. Extract `agry-v0.1.0-windows-amd64.zip` to `C:\Agry\`.
   - Double-click `launch-agry.bat`.
   - *Expected*: Microsoft Edge opens in `--app` window mode at `http://127.0.0.1:8787` with 18 starter agri products, `Live Sync` green badge, and zero console/network errors.
2. **USB Keyboard-Wedge Barcode / Scale Test**:
   - Press `F2`, scan a barcode or type `VEG-TOM*2.25` + `Enter`.
   - *Expected*: `2.25 kg Fresh Roma Tomatoes` is added at exact `₱213.75` (`95.00 × 2.25`).
3. **End-to-End Drive-Thru + 80mm Thermal Print**:
   - Tag vehicle (`Lane 1`, `White Pickup ABC-123`) -> press `F9` (`Send to Packing`).
   - Switch to **Packing Queue** -> `Start Packing` -> click `Weigh` -> enter `2.40` -> verify recalculated total (`₱228.00`) -> `Mark Ready`.
   - Switch to **Pickup Window** -> `Collect & Complete` -> Cash tendered `₱300.00` -> verify `₱72.00` change -> click **Print 80mm Receipt** to physical thermal printer.
   - *Expected*: Receipt prints cleanly without clipped columns or POS UI chrome.
4. **Power-Loss / Abrupt Termination Recovery**:
   - Create an active order `A-002`, then force-terminate `agry.exe` from Task Manager (`End task`).
   - Relaunch `launch-agry.bat`.
   - *Expected*: Both `A-001` (completed) and `A-002` (active) appear intact; next created order receives `A-003`.
5. **Multi-Laptop LAN Sync & Conflict Guard**:
   - Launch `launch-agry-lan.bat` on PC 1 (with `set AGRY_LAN_PIN=1234`).
   - Open `http://<PC1-IP>:8787/` on Laptop 2 (Packing Queue) and `http://<PC1-IP>:8787/customer` on Monitor/Laptop 3.
   - Verify Order created on PC 1 appears on Laptop 2 and Customer Display within `< 1s`, and unauthorized writes without PIN return `401`.
6. **Hot Backup Verification**:
   - Under **Catalog & Tools**, click **Download SQLite Backup (.db)** while active orders are open; verify downloaded `.db` opens cleanly in SQLite/Agry.

## 4. Verification Evidence Log

- **2026-12-14 — Linux VM (`go1.26.0`, `CGO_ENABLED=0` build + `-race` tests)**:
  - `gofmt -l .`: empty (PASS)
  - `go vet ./...`: exit 0 (PASS)
  - `go test -race -count=1 ./...`: `internal/api`, `internal/events`, `internal/interop`, `internal/store` all PASS
  - `./scripts/build-windows.sh`: produced `agry.exe` (11 MB) and `agry-v0.1.0-windows-amd64.zip` (4.6 MB) with `SHA256SUMS.txt` (PASS)
  - Live compiled binary E2E (`./dist/agry --no-browser --listen 127.0.0.1:18787`): verified `/`, `/favicon.ico`, `/customer`, `/api/v1/events` SSE (`connected`, `order.created`, `order.updated`), order creation (`A-001`), packing transition, weight recalculation (`2.50 -> 2.75 kg`, `₱496.25`), cash payment (`₱600.00` -> `₱103.75` change), 42-col receipt, and Daily Z-Report (PASS)
  - Headless Chromium UI check (`http://localhost:18787` & `/customer`): verified 0 console errors on load, single-line 58px topbar in Daylight & Night themes, barcode/scale `VEG-TOM*2.5` cart math (`₱472.50`), Z-Report clean rendering, and Customer Queue Display (PASS for UI/GET; interactive browser `POST` blocked `403` by remote browser sandbox proxy, separately verified against the live server above)
- **2026-12-14 — GitHub Actions CI (`ubuntu-latest` + `windows-latest`)**:
  - Verified native Windows `agry.exe` build, `go test`, live Windows `/api/v1/health` smoke test, and ZIP artifact upload (`#49234123431`, `#49294854100`).
- **2026-12-14 — `v0.1.0-rc.2` Final Feature & Security Hardening**:
  - `TestSecurityGuards` (cross-origin `Origin` 403, `Sec-Fetch-Site: cross-site` 403, malformed `date` 400), `TestLANPinProtection` (including `backup.db` 401/200), and `TestOrdersCSVFormulaInjectionGuard` (Excel formula prefix neutralization) — all PASS under `-race`.
  - Simplified Dark Green / Light Green AE-Reviewer-inspired UI visually verified across all 4 tabs, Night mode, and `/customer`.
  - Tag-triggered `publish-release` workflow configured to attach verified `windows-latest` ZIP + `SHA256SUMS.txt` directly to GitHub Releases.
- **2026-12-15 — `v0.2.0-rc.1` Onsite Windows Hub + Android Customer Preorder PWA**:
  - `go vet ./...` & `go test -race -count=1 ./...` — all 10 tests PASS (including `TestAndroidPreorderFlowSecurityAndQR`: LAN PIN isolation, tracker token 403/200, offline SVG QR, per-IP `429` burst rate limiting; and `TestPreorderDeclineRestoresStockAndKillSwitch`: stock restore on decline & `preorders_enabled` kill switch).
  - Browser visual & functional check (`http://localhost:18789` `#tab-preorders` & `/preorder`): zero console errors, verified offline QR rendering, incoming `AG-2856` Android preorder card, mobile produce cards, sticky bottom basket bar (`₱330.00`), and checkout sheet.
  - Physical Windows + physical Android phone Wi-Fi HIL test remains **BLOCKED** pending on-site execution (Test Candidate tier).
- **2026-12-15 — `v0.2.0-rc.2` Compact Row-Based Order POS Layout**:
  - `gofmt`, `go vet ./...`, and `go test -race -count=1 ./...` — all 10 tests PASS.
  - Visual browser check (`http://localhost:18790`, `1280×712`): zero console errors; verified single-row category strip, sticky ledger headers, ~14 compact product rows above the fold, inline `Lane` / `Vehicle` / `Note` rows, and single-line cart rows (`₱557.00`).
- **2026-12-15 (`v0.2.0-rc.3`, Admin Product Management):**
  - `gofmt`, `go vet ./...`, `go test -race -count=1 ./...` — PASS (including `TestAdminProductManagementLifecycle` and `TestAdminLoginRateLimit`).
  - Live compiled binary HTTP E2E (`http://127.0.0.1:18791`): PASS (`locked -> 401 on POST /api/v1/products -> login(admin/admin) -> add -> edit text/price -> hard delete -> logout`).
  - Browser visual check (`http://localhost:18791`, `1280×720`): PASS for titlebar `Admin` button, Catalog `Read-Only` admin bar, hidden `+ Add Product` when locked, `Unlock` row controls, and `Admin Sign-In — Product Management` modal (zero JS exceptions; remote browser sandbox proxy blocked loopback POST with 403 as noted in prior sandbox runs, backend verified directly via Go `-race` tests and live binary HTTP E2E).
  - Windows cross-compile `VERSION=0.2.0-rc.3 ./scripts/build-windows.sh` — PASS (`dist/agry-v0.2.0-rc.3-windows-amd64.zip`). Physical Windows PC, thermal printer, and Android LAN device HIL checks remain **BLOCKED** pending field hardware (Test Candidate status retained).
- **2026-12-15 (`v0.2.0-rc.4`, Left-Aligned POS Entry, Batch Stock Acceptance & Power-Loss Fail-Safes):**
  - `gofmt`, `go vet ./...`, `go test -race -count=1 ./...` — PASS across all packages, including `TestBatchStockReceiveAtomicityAndIdempotency`, `TestPowerLossRecoveryAutoBackupAndIntegrity`, `TestMultipleAdminLoginsAndSessionIsolation`, and `TestMultiStationLiveSSESyncAndVerifyDB`.
  - Live compiled binary HTTP E2E (`http://127.0.0.1:18792`): PASS (automatic daily SQLite backup on startup, concurrent multi-station admin login isolation, atomic multi-item batch stock acceptance + idempotent replay, stock movement log, and `POST /api/v1/admin/verify-db` `integrity_check=ok`, `foreign_key_issues=0`, `schema_version=3`).
  - Browser visual & reload recovery check (`http://localhost:18792`, `1280×720`): zero console errors; verified left-aligned central ledger columns (with sticky header scrollbar-gutter alignment fixed), `+1` + inline numeric `Qty` input + `Add` row controls, `localStorage` draft-ticket recovery after full page reload (`2 items`, `₱1,095.00`), and `Stock Acceptance & Adjustment Log` modal.
  - Windows cross-compile `VERSION=0.2.0-rc.4 ./scripts/build-windows.sh` — PASS (`dist/agry-v0.2.0-rc.4-windows-amd64.zip`). Physical Windows PC / printer / Android LAN HIL checks remain **BLOCKED** pending field hardware (Test Candidate status retained).
- **2026-12-21 (`v0.3.0-rc.1`, Cloudflare Workers + D1 & PWA/Offline Cloud Readiness):**
  - `npm run typecheck` (`tsc --noEmit`) & `npm test` (`vitest run`, 6/6 tests) — PASS.
  - `npm run db:migrate:local` (`0001_init.sql`, 21 SQL commands) & `npm run build` (`wrangler deploy --dry-run`, `147.03 KiB` / `31.79 KiB` gzipped, 18 static assets) — PASS.
  - Live `wrangler dev --local` + local D1 E2E (`127.0.0.1:18793`): PASS across all 9 stages (static & PWA routes + `_headers` security headers, `sync_mode: "poll"`, Staff PIN gating `401`, public Android preorder + `tracker_token` + offline SVG QR, Admin CRUD + FK-safe delete, atomic idempotent batch stock receive, onsite order + pay + receipt `text` + Z-report + `verify-db`, and stateless password-version revocation).
  - Go regression suite (`go vet ./...`, `go test -race -count=1 ./...`) — PASS across all Go packages (zero regression to offline Windows `agry.exe`).
  - Remote Cloudflare account D1 deploy & physical Windows/Android/printer HIL checks remain **NOT TESTED / BLOCKED** pending real `database_id` and field hardware (Test Candidate status retained).
- **2026-12-21 (`v0.4.0-rc.1`, Phase 1: RBAC Staff Accounts, Security Hardening & Go/Worker Parity):**
  - `gofmt -l .` (clean), `go vet ./...`, `go test -race -count=1 ./...` — PASS across all packages (`internal/api`, `internal/events`, `internal/interop`, `internal/store`), including new `TestRBACRolesPasswordPolicyAuditAndGuards` (mandatory initial password rotation `403 password_change_required`, strong password rejection, `ADMIN`/`MANAGER`/`CASHIER`/`PACKING` endpoint RBAC, session revocation on deactivate, last-`ADMIN` protection, 5-attempt DB lockout `429`, preorder oversell `409`, zero-PII `/api/v1/display/queue`, remote cleartext HTTP `426` & HTTPS HSTS, and `system_audit_events`).
  - `VERSION=0.4.0-rc.1 ./scripts/build-windows.sh` — PASS (`dist/agry-v0.4.0-rc.1-windows-amd64.zip`, `CGO_ENABLED=0`).
  - `node --check web/static/js/{app,api,customer}.js` — PASS.
  - `npm run typecheck`, `npm test` (7/7 Vitest tests PASS including Go/Worker RBAC & strong-password parity), `npm run db:migrate:local` (`0001_init.sql` + `0002_rbac_security.sql` ✅), and `npm run build` (`170.34 KiB` / `36.54 KiB` gzipped) — PASS.
  - Live `wrangler dev --local` + local D1 E2E (`127.0.0.1:18794`) — PASS (`schema_version=4`, public zero-PII `/api/v1/display/queue`, `403 password_change_required` before rotation, `CASHIER` account creation/rotation/`403` on `/api/v1/users`/`201` on `/api/v1/orders`, `system_audit_events`, and `verify-db`).
  - Physical Windows 10/11 workstation, thermal printer, USB barcode/scale, and remote Cloudflare account D1 checks remain **BLOCKED / NOT TESTED** pending physical equipment and Cloudflare `database_id` (Test Candidate tier retained).
- **2026-12-21 (`v0.5.0-rc.1`, Phase 2: Provider-Independent Payment Gateway Architecture & Sandbox Integration):**
  - `gofmt -l .` (clean), `go vet ./...`, `go test -race -count=1 ./...` — PASS across all 5 packages (`internal/api`, `internal/events`, `internal/interop`, `internal/payments`, `internal/store`), including `internal/payments/payments_test.go` (Sandbox/PayMongo/Maya/Xendit HMAC signature verification, replay rejection, offline mode guard) and `internal/api/payments_test.go` (idempotent session creation, dynamic SVG QR, forged webhook `401` + `WEBHOOK_SIGNATURE_INVALID` audit, signed webhook settlement + idempotent duplicate replay, server-side verify, timeout/cancel + offline Cash fallback, RBAC-gated partial/full refunds + overpayment guard, PHT reconciliation + `UnmatchedOrders == 0`, formula-safe Payments CSV, and offline-mode disabling of online methods while keeping Cash functional).
  - `VERSION=0.5.0-rc.1 ./scripts/build-windows.sh` — PASS (`dist/agry-v0.5.0-rc.1-windows-amd64.zip`, `CGO_ENABLED=0`, SHA256 `0fbafdaf6379d0b4ab060b271110d68a8b9d7f1fbaa0d41a658c875710496214`).
  - `node --check web/static/js/{app,api,customer}.js` — PASS.
  - `npm run typecheck`, `npm test` (7/7 Vitest tests PASS), `npm run db:migrate:local` (`0001_init.sql`, `0002_rbac_security.sql`, `0003_payments.sql` ✅), and `npm run build` (`204.91 KiB` / `43.66 KiB` gzipped) — PASS.
  - Live `wrangler dev --local` + local D1 Phase 2 E2E (`127.0.0.1:18795`) — PASS (session creation `AWAITING_PAYMENT`, dynamic QR SVG, forged webhook `401`, simulated signed webhook `PAID`, partial refund `PARTIALLY_REFUNDED` `4000` centavos, daily reconciliation `gross=19000, refunded=4000, net=15000`).
  - Physical Windows 10/11 HIL, thermal printer, USB barcode/scale, and live merchant gateway credentials (PayMongo/Maya/Xendit sandbox/production keys) remain **BLOCKED / NOT TESTED** pending merchant account credentials and physical hardware (Test Candidate tier retained).
- **2026-12-21 (`v0.6.0-rc.1`, Phase 3: Drive-Through Operational Improvements & Cashier Shifts):**
  - `gofmt -l .` (clean), `go vet ./...`, `go test -race -count=1 ./...` — PASS across all 5 packages (`internal/api`, `internal/events`, `internal/interop`, `internal/payments`, `internal/store`), including `TestPhase3DriveThruOperationsAndCashierShifts` (multi-lane settings, lane/vehicle order filtering, zero-PII `/api/v1/display/queue?lane=...` lane summaries, packer assignment + stale-version `409`, weighted item scale verification `weight_verified=true` + exact total recalculation, mandatory-reason recall, pickup verification via `VEHICLE_TAG` + mismatch `400`, `ABANDONED`/`NO_SHOW` stock restoration + `DailyReport.AbandonedOrders`, cashier shift open/duplicate `409`/drawer `PAID_IN` & `CASH_DROP`/exact centavo cash reconciliation & variance/closed immutability `409`, and formula-safe `/api/v1/interop/shifts.csv`).
  - `VERSION=0.6.0-rc.1 ./scripts/build-windows.sh` — PASS (`dist/agry-v0.6.0-rc.1-windows-amd64.zip`, `CGO_ENABLED=0`, SHA256 `0106dd2b173ae5254ac1b0a7ab6ba0572dd72da6294083a88ae60e71395a6c50`).
  - `node --check web/static/js/{app,api,customer}.js` — PASS.
  - `npm run typecheck`, `npm test` (7/7 Vitest tests PASS including `ABANDONED` transition and `exportShiftsCSV` formula-injection safety), `npm run db:migrate:local` (`0004_operations.sql` 17 SQL commands ✅), and `npm run build` (`237.51 KiB` / `49.41 KiB` gzipped) — PASS.
  - Live isolated `wrangler dev --local` + local D1 Phase 3 E2E (`127.0.0.1:18797`) — PASS (`Shift opened expected=200000`, `Assigned packer=packer-jo lane=Lane 2`, `Weighed verified=true total=23750`, `Display queue Lane 2 ready=1`, `Verified pickup COMPLETED (VEHICLE_TAG)`, `Abandoned order 2 NO_SHOW`, `Shift closed expected=173750 variance=0`, and `/api/v1/interop/shifts.csv` verified).
  - Physical Windows 10/11 booth HIL, thermal printer, USB barcode/scale, and live merchant gateway credentials remain **BLOCKED / NOT TESTED** pending physical equipment and merchant credentials (Test Candidate tier retained).
- **2026-12-22 (`v0.7.0-rc.1`, Phase 4: Agricultural Inventory Management & Philippine-Time Business Reporting):**
  - `gofmt -l .` (clean), `go vet ./...`, `go test -race -count=1 ./...` — PASS across all 5 packages (`internal/api`, `internal/events`, `internal/interop`, `internal/payments`, `internal/store`), including `TestPhase4AgriculturalInventoryAndBusinessReporting` (supplier CRUD + duplicate `409`, product bulk pack conversion `2 sacks * 25 kg = 50 kg`, partial & full PO receiving with exact integer weighted moving-average `cost_cents` `4000 -> 4300 -> 4400`, FEFO lot creation & expiry filtering, immutable `order_items.unit_cost_cents` COGS snapshot preserved after subsequent product cost edits, mandatory-reason spoilage adjustment & lot deduction, atomic physical stocktake, inventory valuation, Philippine-time `UTC+8` business report with `branch_code`, cashier RBAC `403`, and formula-injection-safe CSVs).
  - `VERSION=0.7.0-rc.1 ./scripts/build-windows.sh` — PASS (`dist/agry-v0.7.0-rc.1-windows-amd64.zip`, `CGO_ENABLED=0`, SHA256 `914b93b7bc4f2a638a692290229187a7325f4af9d7896f323e2b60294c0b7c7e`).
  - `node --check web/static/js/{app,api,customer}.js` — PASS.
  - `npm run typecheck`, `npm test` (8/8 Vitest tests PASS including Phase 4 valuation, wastage, profitability, and purchases formula-safe CSV exports), `npm run db:migrate:local` (`0005_inventory_reporting.sql` 19 SQL commands ✅), and `npm run build` (`288.46 KiB` / `58.78 KiB` gzipped) — PASS.
  - Live isolated `wrangler dev --local` + local D1 Phase 4 E2E (`127.0.0.1:18798`) — PASS (`schema_version=7`, `branch_code=LAGUNA-01`, supplier + pack-converted PO + receive moving-avg cost `4400` + immutable order COGS `44000` / profit `16000` after cost change + lot spoilage `-23000` + stocktake `-2000` + valuation + PHT business report + all 4 formula-safe CSV exports).
  - Physical Windows 10/11 booth HIL, thermal printer, USB barcode/scale, and live merchant gateway credentials remain **BLOCKED / NOT TESTED** pending physical equipment and merchant credentials (Test Candidate tier retained).
- **2026-12-22 (`v0.8.0-rc.1`, Phase 5: Cloud/SQLite Parity, Sync Hardening & Verified Backup/Restore):**
  - `gofmt -l .` (clean), `go vet ./...`, `go test -race -count=1 ./...` — PASS across all 6 tested Go packages (`internal/api`, `internal/domain`, `internal/events`, `internal/interop`, `internal/payments`, `internal/store`), including `TestSharedContractParityVectors` (`tests/contract/vectors.json`) and `TestVerifiedBackupAndRestoreProcedure` (manual `VACUUM INTO` snapshot + SHA256, backup listing, corrupt-file rejection leaving live DB intact, pre-restore `.bak` creation, atomic restore, and `VerifyIntegrity` pass).
  - `node --check web/static/js/{app,api,customer}.js scripts/contract-parity.mjs`, `npm run typecheck`, `npm test` (14/14 Vitest tests PASS including `worker/test/contract.test.ts`), `npm run db:migrate:local`, and `npm run build` (`288.94 KiB` / `58.96 KiB` gzipped) — PASS.
  - Live Dual-Runtime Cross-Contract Parity Suite (`npm run test:contract` -> `scripts/contract-parity.mjs`): **PASS** — live Go/SQLite (`local-sqlite-primary`, `127.0.0.1:18801`) and live Cloudflare Worker/D1 (`cloudflare-d1-standalone`, `127.0.0.1:18802`) produced byte-for-byte identical outputs (`subtotal=12683`, `discount=1268`, `tax=1370`, `total=12785`, `unit_cost=6400`, `change=7215`, `wastage=-9600`, `cogs=8544`, `gross_profit=4241`, `margin_bps=3317`), identical `client_request_id` idempotent replay (`201` -> `200`), identical stale-version `409 Conflict`, zero-PII `/api/v1/display/queue`, and `/api/v1/admin/backups` contract parity.
  - Compiled binary offline CLI restore smoke test (`agry --restore <auto-backup.db> --db <live.db>`): **PASS** (verified `sha256`, `schema v7`, created `.pre-restore-*.bak` safety copy).
  - `VERSION=0.8.0-rc.1 ./scripts/build-windows.sh` — PASS (`dist/agry-v0.8.0-rc.1-windows-amd64.zip`, `CGO_ENABLED=0`, SHA256 `71ae6b576b77aa2f689ea2535e8de75e245a65b80f30fe07295315b1a1319a1c`).
  - Physical Windows 10/11 booth HIL, thermal printer, USB barcode/scale, and live merchant gateway credentials remain **BLOCKED / NOT TESTED** pending physical equipment and merchant credentials (Test Candidate tier retained).
- **2026-12-22 (`v0.9.0-rc.1`, Phase 6: Hardware Integration & Field Validation Kit):**
  - `gofmt -l .` (clean), `go vet ./...`, `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go vet ./...` (validating `printer_windows.go` `winspool.drv` & `scale_windows.go` `kernel32.dll`), and `go test -race -count=1 ./...` — PASS across all 7 tested Go packages (`internal/api`, `internal/domain`, `internal/events`, `internal/hardware`, `internal/interop`, `internal/payments`, `internal/store`), including `internal/hardware/hardware_test.go` (ESC/POS byte sequences, live TCP `:9100` mock printer, file spooler, RJ11 drawer gating, `kg`/`g`/`lb`/`US`/`OL` parsing, deterministic clock freshness watchdog expiry) and `TestPhase6HardwarePeripheralsAPIAndPersistence` (RBAC `403`/`200`, SQLite persistence across server restart, scale simulator → order weight verification, direct ESC/POS print, `?format=escpos`, and `system_audit_events`).
  - `node --check web/static/js/{app,api,customer}.js scripts/contract-parity.mjs`, `npm run typecheck`, `npm test` (14/14 Vitest tests PASS), `npm run db:migrate:local`, and `npm run build` (`290.58 KiB` / `59.38 KiB` gzipped, 19 static assets) — PASS.
  - Live Dual-Runtime Contract Parity Suite (`npm run test:contract` with ephemeral loopback ports & process-group teardown): **PASS** (byte-for-byte financial/operational parity plus `/api/v1/hardware/status` `local-direct` vs `browser-only` verification).
  - `VERSION=0.9.0-rc.1 ./scripts/build-windows.sh` — PASS (`dist/agry-v0.9.0-rc.1-windows-amd64.zip`, `CGO_ENABLED=0`, bundling `windows-hil-smoke.ps1` & `WINDOWS_HIL_RUNBOOK.md`, ZIP SHA256 `b88454a7bc12eac683c76a8f8e43602620899b7ac154ed54df1614f643ec7f41`, `agry.exe` SHA256 `babca9dd37d6c9424382044fa9e6c394f4cc589398de45e39927e88739f03b28`).
  - **`v0.9.0-rc.2` GitHub Actions 5-Job CI (`#50994807188`, `181d720`)**: **PASS** across all 5 jobs — including native `windows-latest` executing `windows-hil-smoke.ps1` end-to-end (`Health OK`, admin password rotation, hardware config, ESC/POS test ticket, RJ11 drawer kick audit, simulator scale read, order ESC/POS print, online SQLite backup, and verified offline `agry.exe --restore`), and publishing `v0.9.0-rc.2`.
- **2026-12-22 (`v1.0.0-rc.1`, Phase 7: Production Release Preparation & Commercial RC):**
  - `gofmt -l .` (clean), `go vet ./...`, `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go vet ./...`, and `go test -race -count=1 ./...` — **PASS** across all 7 tested Go packages (`internal/api`, `internal/domain`, `internal/events`, `internal/hardware`, `internal/interop`, `internal/payments`, `internal/store`), including new `TestLegacyV1ToV7UpgradeAndRollbackCompatibility` (authentic `v0.1.0` schema v1 DB → v7 upgrade, automatic `.pre-v1-to-v7.bak`, zero historical data loss, v7 hardware/shift ops, `VerifyIntegrity`, and verified offline `RestoreFromBackup` rollback).
  - `node --check web/static/js/{app,api,customer}.js scripts/contract-parity.mjs`, `npm run typecheck`, `npm test` (14/14 Vitest tests PASS), `npm run db:migrate:local`, and `npm run build` (`290.58 KiB` / `59.37 KiB` gzipped, 19 static assets) — **PASS**.
  - Live Dual-Runtime Contract Parity Suite (`npm run test:contract`): **PASS** (byte-for-byte Go/SQLite ↔ Cloudflare Worker/D1 parity).
  - `VERSION=1.0.0-rc.1 ./scripts/build-windows.sh` — **PASS** (`dist/agry-v1.0.0-rc.1-windows-amd64.zip`, `CGO_ENABLED=0`, bundling `agry.exe`, launchers, `windows-hil-smoke.ps1`, `WINDOWS_HIL_RUNBOOK.md`, `RELEASE_READINESS.md`, `README.md`, `CHANGELOG.md`, `LICENSE`; ZIP SHA256 `1e29beea66a27286db23f192e9a5c7b3fd04171dee703ef877b8ed2bf360732d`, `agry.exe` SHA256 `c165344ab5d9342cc6f0475d104f0afbbd0e28a97e3048079bd831bea856bcba`).
  - **`v1.0.0-rc.1` (`#51063774113`) & `v1.0.0-rc.2` (`#51185346529`) GitHub Actions 5-Job CI**: **PASS** across all 5 jobs including native `windows-latest` `windows-hil-smoke.ps1` + `--restore` and automated GitHub Release publication.
- **2026-12-25 (`v1.0.0-rc.3`, RP21 58mm USB+Bluetooth Optimization & Pastel Relaxing Green UI):**
  - `gofmt -l .` (clean), `go vet ./...`, `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go vet ./...` (verifying `EnumPrintersW` & `writeSerialRawPrinter` pure-Go Windows syscalls), and `go test -race -count=1 ./...` — **PASS** across all 7 tested Go packages (`internal/api`, `internal/domain`, `internal/events`, `internal/hardware`, `internal/interop`, `internal/payments`, `internal/store`), including 58mm `P` currency encoding, `serial` printer validation, and `AGRI DRIVE THRU` test ticket checks.
  - `node --check web/static/js/{app,api,customer,preorder}.js scripts/contract-parity.mjs`, `npm run typecheck`, `npm test` (14/14 PASS), `npm run db:migrate:local`, `npm run build` (`290.58 KiB` / `59.37 KiB` gzipped), and live dual-runtime `npm run test:contract` — **PASS**.
  - Live Browser Visual Verification (`1280×720` desktop + `390×844` mobile, Light & Night modes) on `/`, `/customer`, `/preorder` + local loopback `curl` verification of `/api/v1/hardware/status` and `/api/v1/reports/daily`: **PASS** (verified Pastel Relaxing Green palette, crisp `Drive-Thru Hub` subtitle, high-contrast count badges, single-line Pickup toolbar, and clean mobile preorder).
  - `VERSION=1.0.0-rc.3 ./scripts/build-windows.sh` — **PASS** (`dist/agry-v1.0.0-rc.3-windows-amd64.zip`, `CGO_ENABLED=0`, ZIP SHA256 `1fe76fa80338383afe8f729314fbb43cff3e5bea232d63b1d0ab4972d6e35cbd`, `agry.exe` SHA256 `16fc864d67f907eab037b517577280b6230c6ffcd31c25a6231dc3f2598d2bdd`).
  - Physical Windows 10/11 booth HIL with the arriving RP21 58mm thermal printer (`HIL-01`..`HIL-09` in `docs/WINDOWS_HIL_RUNBOOK.md`) — initial RP21 browser printout revealed ~12mm right-side clipping and ~15cm blank tail paper; fixed in `v1.0.0-rc.4`.
- **2026-12-25 (`v1.0.0-rc.4`, RP21 58mm Exact Width/Height Print Fix & Receipt Editor):**
  - `gofmt -l .` (clean), `go vet ./...`, `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go vet ./...`, and `go test -race -count=1 ./...` — **PASS** across all 7 tested Go packages (`internal/api`, `internal/domain`, `internal/events`, `internal/hardware`, `internal/interop`, `internal/payments`, `internal/store`), including `TestReceiptTemplateAnd58mmBounds` (asserting every line `<= 32` runes for RP21 58mm, compact PHT timestamp, single-line item mode, custom header/footer/extra, toggled-off entries omitted) and `TestPhase6HardwarePeripheralsAPIAndPersistence` (verifying `receipt_template` SQLite persistence, preservation when omitted, and `POST /api/v1/orders/{id}/print` with `custom_text`).
  - `node --check web/static/js/{app,api,customer,preorder}.js scripts/contract-parity.mjs`, `npm run typecheck`, `npm test` (14/14 Vitest PASS including 58mm RP21 `ReceiptTemplate` bounds), `npm run db:migrate:local`, `npm run build` (`297.45 KiB` / `61.00 KiB` gzipped, 19 static assets), and live dual-runtime `npm run test:contract` — **PASS**.
  - `VERSION=1.0.0-rc.4 ./scripts/build-windows.sh` — **PASS** (`dist/agry-v1.0.0-rc.4-windows-amd64.zip`, `CGO_ENABLED=0`, ZIP SHA256 `53cee1d899c07e2c040275127f1ee44e2bc3973e2fb4d1390a66b9208fc38da6`, `agry.exe` SHA256 `69b95d99c5e47106582568d0d80ecf2600528d0734fb33a1918e19524b5b8e44`).
  - User RP21 `v1.0.0-rc.4` test screenshots revealed Chromium/Edge ignoring `@page { size: 58mm auto }` height on `Xprinter XP-80` driver (leaving a 297mm blank tail) and **Thermal Print** returning `printer_mode is browser` before manual Hardware setup; both fixed in `v1.0.0-rc.5`.
- **2026-12-25 (`v1.0.0-rc.5`, Zero-Config Windows Thermal Print & Exact Numeric 58mm Browser Print Height/Width):**
  - `gofmt -l .` (clean), `go vet ./...`, `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go vet ./...` (validating `GetDefaultPrinterW` + `EnumPrintersW` pure-Go Windows syscalls), and `go test -race -count=1 ./...` — **PASS** across all 7 tested Go packages (`internal/api`, `internal/domain`, `internal/events`, `internal/hardware`, `internal/interop`, `internal/payments`, `internal/store`), including `TestSelectAutoThermalPrinter` (proving `Xprinter XP-80` / `RP21` selection while ignoring virtual PDF/XPS/Fax queues) and 58mm ESC/POS `GS L 0 0` / `GS W 384` / `ESC 3 26` / no-overfeed assertions.
  - `node --check web/static/js/{app,api,customer,preorder}.js scripts/contract-parity.mjs`, `npm run typecheck`, `npm test` (14/14 Vitest PASS), `npm run build` (`297.45 KiB` / `61.00 KiB` gzipped), and live dual-runtime `npm run test:contract` — **PASS**.
  - `VERSION=1.0.0-rc.5 ./scripts/build-windows.sh` — **PASS** (`dist/agry-v1.0.0-rc.5-windows-amd64.zip`, `CGO_ENABLED=0`, ZIP SHA256 `a270fc20e4b8ec91f6ca4dbff8d1eaeaba0861c06f8f38e53601cd41d25a3fc7`, `agry.exe` SHA256 `19a114ae5c887b0ba853babd49a7cfe02aa5501702851c10b45bed8d9df19d99`).
  - GitHub Actions 5-Job CI (`#51727002415`) — **PASS** across all 5 jobs including native `windows-latest` smoke test & release publication.
- **2026-12-25 (`v1.0.0-rc.6`, Booth Ergonomics, Meat Catalog, Stock Hold & 1cm Receipt Space):**
  - `gofmt -l .` (clean), `go vet ./...`, `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go vet ./...`, and `go test -race -count=1 ./...` — **PASS** across all 7 tested Go packages (`internal/api`, `internal/domain`, `internal/events`, `internal/hardware`, `internal/interop`, `internal/payments`, `internal/store`), including `TestStarterMeatProductsAndStockHoldQuarantine` (starter Meat cuts, holding mismatch stock, blocking sales into held qty, audit movement logging, hold release), `TestLegacyV1ToV7UpgradeAndRollbackCompatibility` (v1 → v8 migration + `.pre-v1-to-v8.bak` + verified rollback), and `escFeed1cm` (`ESC J 80`) assertions.
  - `node --check web/static/js/{app,api,customer,preorder}.js scripts/contract-parity.mjs`, `npm run typecheck`, `npm test` (14/14 Vitest PASS), `npm run db:migrate:local` (`0006_stock_hold_and_meat.sql` applied), `npm run build` (`301.10 KiB` / `61.67 KiB` gzipped), and live dual-runtime `npm run test:contract` (schema v8 parity) — **PASS**.
  - `VERSION=1.0.0-rc.6 ./scripts/build-windows.sh` — **PASS** (`dist/agry-v1.0.0-rc.6-windows-amd64.zip`, `CGO_ENABLED=0`, ZIP SHA256 `3df29751061c06460ba650f2d64a01441719b49746c93a40e9fd6d1f16da2e1f`, `agry.exe` SHA256 `3aebf382a533f4dbf0e16169524a4e49ef91ea85284849b32018d17de6805fb2`).
  - Physical Windows 10/11 booth HIL with RP21 58mm printer (`HIL-01`..`HIL-09`) remains **PENDING USER RE-TEST** (`-rc.6` prerelease tier retained until physical booth sign-off).
- **2026-12-25 (`v1.0.0-rc.8`, Synced Packing & Pickup Android Tablet APKs + Catalog Admin Button):**
  - `gofmt -l .` (clean), `go vet ./...`, `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go vet ./...`, and `go test -race -count=1 ./...` — **PASS** across all 7 tested Go packages (`internal/api`, `internal/domain`, `internal/events`, `internal/hardware`, `internal/interop`, `internal/payments`, `internal/store`), including `TestTabletStationRoutesServed` (verifying embedded `/packing`, `/pickup`, `/css/tablet.css`, `/js/tablet-station.js`).
  - `node --check web/static/js/{app,api,customer,preorder,tablet-station}.js scripts/contract-parity.mjs`, `npm run typecheck`, `npm test` (14/14 Vitest PASS), `npm run db:migrate:local`, `npm run build` (`301.10 KiB` / `61.67 KiB` gzipped, 23 static assets), and live dual-runtime `npm run test:contract` — **PASS**.
  - `VERSION=1.0.0-rc.8 ./scripts/build-windows.sh` — **PASS** (`dist/agry-v1.0.0-rc.8-windows-amd64.zip`, `CGO_ENABLED=0`, ZIP SHA256 `695d72e9616b4bfd157203c62e625eafa6d26b955a95d47e2c8f79f4714ea04c`, `agry.exe` SHA256 `5a28c282b88e83ed974353184de235d6bb46c31e12854e201b41a7cd6564a944`).
  - `VERSION=1.0.0-rc.8 ./scripts/build-android-apks.sh` — **PASS** (**build & signature verified** via `aapt2 dump badging` & `apksigner verify` for Android API 24–35; `agri-packing-tablet-v1.0.0-rc.8.apk` `com.agridrivethru.packing` & `agri-pickup-tablet-v1.0.0-rc.8.apk` `com.agridrivethru.pickup`).
  - Physical Android tablet Wi-Fi LAN sideload validation and physical Windows RP21 58mm booth HIL remain **PENDING FIELD VALIDATION** (`-rc.8` prerelease tier retained until physical tablet + RP21 sign-off).
- **2026-12-25 (`v1.0.0-rc.9`, Option 1 Booth Sync: 5-Tablet Claim/Lane Locks & Cloud 4G Pre-Order Sync Bridge):**
  - `gofmt -l .` (clean), `go vet ./...`, `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go vet ./...`, and `go test -race -count=1 ./...` — **PASS** across all 8 tested Go packages (`internal/api`, `internal/domain`, `internal/events`, `internal/hardware`, `internal/interop`, `internal/payments`, `internal/store`, `internal/syncbridge`), including `TestCloudPreorderBridgePullIdempotencyPushAndOfflineRecovery` (proving SKU-mapped 4G preorder pull, local stock reserve, SSE broadcast, idempotent retry, live status pushback `PREORDER -> QUEUED -> PACKING -> READY`, and `offline_retrying` backoff during ISP outage).
  - `node --check web/static/js/{app,api,customer,preorder,tablet-station}.js scripts/contract-parity.mjs`, `npm run typecheck`, `npm test` (14/14 Vitest PASS), `npm run db:migrate:local`, `npm run build` (`301.92 KiB` / `61.85 KiB` gzipped, 23 static assets), and live dual-runtime `npm run test:contract` — **PASS**.
  - `VERSION=1.0.0-rc.9 ./scripts/build-windows.sh` — **PASS** (`dist/agry-v1.0.0-rc.9-windows-amd64.zip`, `CGO_ENABLED=0`, ZIP SHA256 `b9310a0a68913382e19fc8992b1f83deb813711dc31385cebc0a59994e09faa5`, `agry.exe` SHA256 `5bb390af8846a6f01c23073901e4586fd68b28c8802a0ac1cb8137195c3cc337`).
  - `VERSION=1.0.0-rc.9 ./scripts/build-android-apks.sh` — **PASS** (**build & signature verified** via `apksigner verify` for `agri-packing-tablet-v1.0.0-rc.9.apk` & `agri-pickup-tablet-v1.0.0-rc.9.apk` with 5-tablet Station Role & Sticky Lane Lock presets).
  - Physical Option 1 booth router + 5 Android tablets + RP21 58mm HIL remain **PENDING FIELD VALIDATION** (`-rc.9` prerelease tier retained until physical booth sign-off).
- **2026-12-25 (`v1.0.0-rc.10`, Reference Retail Receipt Layout, Shift Cashier Details, SN/SI & 1D Control Barcode Verification):**
  - `gofmt -l .` (clean), `go vet ./...`, `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go vet ./...`, and `go test -race -count=1 ./...` — **PASS** across all 8 tested Go packages (`internal/api`, `internal/domain`, `internal/events`, `internal/hardware`, `internal/interop`, `internal/payments`, `internal/store`, `internal/syncbridge`), including `TestReferenceRetailReceiptFormatAndControlBarcode` (proving `Oprtd by`, `VAT REG TIN`, `SN:`, `MIN:`, `PTU #:`, `SI: 00-091955`, `Items Purchased`, `NAME/TIN/ADDRESS`, integer-centavo `VATABLE SALES`/`VAT AMOUNT`, `Cashier`/`Bagger/Checker`, `Trx:` + `25/12/2026, 04:05 PM`, `SALE` + `*X...*` control barcode, checksum round-trip, and strict `<= 32` rune width for RP21 58mm).
  - `node --check web/static/js/{app,api,customer,preorder,tablet-station}.js scripts/contract-parity.mjs`, `npm run typecheck`, `npm test` (14/14 Vitest PASS), `npm run db:migrate:local`, `npm run build` (`313.97 KiB` / `64.88 KiB` gzipped, 23 static assets), and live dual-runtime `npm run test:contract` — **PASS**.
  - `VERSION=1.0.0-rc.10 ./scripts/build-windows.sh` — **PASS** (`dist/agry-v1.0.0-rc.10-windows-amd64.zip`, `CGO_ENABLED=0`, ZIP SHA256 `ee85c5767fbdf241cdda44d58b3f1330857161e52cc66f5680e215d6d418f616`, `agry.exe` SHA256 `7067d0c67a415c38a725673ffbd823d7d8a2b1136c33558d6e58797579ab8fe1`).
  - `VERSION=1.0.0-rc.10 ./scripts/build-android-apks.sh` — **PASS** (**build & signature verified** via `apksigner verify` for `agri-packing-tablet-v1.0.0-rc.10.apk` & `agri-pickup-tablet-v1.0.0-rc.10.apk`).
  - Physical RP21 58mm Code128 barcode print scan, USB barcode scanner pickup control check, and Option 1 5-tablet booth HIL remain **PENDING FIELD VALIDATION** (`-rc.10` prerelease tier retained until physical booth sign-off).
- **2026-12-25 (`v1.0.0-rc.11`, Booth Wi-Fi Modem LAN & 5-Tablet Setup Mechanism + Tablet Sync Module Fix):**
  - `gofmt -l .` (clean), `go vet ./...`, `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go vet ./...`, and `go test -race -count=1 ./...` — **PASS** across all 9 tested Go packages (`internal/api`, `internal/domain`, `internal/events`, `internal/hardware`, `internal/interop`, `internal/network`, `internal/payments`, `internal/store`, `internal/syncbridge`), including `internal/network/network_test.go` (Wi-Fi QR escaping, adapter ranking, presence TTL, `agry.config.json` persistence) and `TestBoothNetworkStatusConfigHeartbeatAndQR` (status, admin-gated config save + password masking, live tablet heartbeat presence, and offline Wi-Fi/Station Pair SVG QR generation).
  - `node --check web/static/js/{app,api,customer,preorder,tablet-station}.js scripts/contract-parity.mjs`, `npm run typecheck`, `npm test` (14/14 Vitest PASS), `npm run db:migrate:local`, `npm run build` (`315.32 KiB` / `65.16 KiB` gzipped, 23 static assets), and live dual-runtime `npm run test:contract` — **PASS**.
  - `VERSION=1.0.0-rc.11 ./scripts/build-windows.sh` — **PASS** (`dist/agry-v1.0.0-rc.11-windows-amd64.zip` including `setup-booth-network.bat`, `CGO_ENABLED=0`, ZIP SHA256 `5e83da56feeca0d19a5f3cbc1db306832588b9bf90c7bdfee878587c4bc6b780`, `agry.exe` SHA256 `54600b312a8c420f092d026f39a20f0afee179bca1d6b1fb62cc2018340857d7`).
  - `VERSION=1.0.0-rc.11 ./scripts/build-android-apks.sh` — **PASS** (**build & signature verified** via `apksigner verify` for `agri-packing-tablet-v1.0.0-rc.11.apk` & `agri-pickup-tablet-v1.0.0-rc.11.apk`).
  - Physical Windows PC + Wi-Fi Modem LAN + 5 Android tablets + RP21 58mm HIL remain **PENDING FIELD VALIDATION** (`-rc.11` prerelease tier retained until physical booth sign-off).
- **2026-12-25 (`v1.0.0-rc.12`, Auto Cash Register Open, Receipt Popup & Close-to-Confirm Next Transaction):**
  - `gofmt -l .` (clean), `go vet ./...`, `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go vet ./...`, and `go test -race -count=1 ./...` — **PASS** across all 9 tested Go packages.
  - `node --check web/static/js/{app,api,customer,preorder,tablet-station}.js scripts/contract-parity.mjs`, `npm run typecheck`, `npm test` (14/14 Vitest PASS), `npm run db:migrate:local`, `npm run build` (`315.32 KiB` / `65.16 KiB` gzipped, 23 static assets), and live dual-runtime `npm run test:contract` — **PASS**.
  - `VERSION=1.0.0-rc.12 ./scripts/build-windows.sh` — **PASS** (`dist/agry-v1.0.0-rc.12-windows-amd64.zip`, `CGO_ENABLED=0`, ZIP SHA256 `0a8afda9d7f946e48d9a9b1aa7bffb9c39b0d52b2cfa260b3e2f382a80681f43`, `agry.exe` SHA256 `2172b25de44abc160d893f450d4844caee112ff7d9812955e1b88793530b4179`).
  - `VERSION=1.0.0-rc.12 ./scripts/build-android-apks.sh` — **PASS** (**build & signature verified** via `apksigner verify` for `agri-packing-tablet-v1.0.0-rc.12.apk` & `agri-pickup-tablet-v1.0.0-rc.12.apk`).
  - Physical Windows PC + RJ11 cash drawer kick + RP21 58mm print + 5-tablet booth HIL remain **PENDING FIELD VALIDATION** (`-rc.12` prerelease tier retained until physical booth sign-off).














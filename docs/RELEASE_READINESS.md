# Agri Drive Thru (`Agry`) — Commercial Release Readiness, Security & Compliance Package (`v1.0.0-rc.20`)

**Release Version:** `v1.0.0-rc.20` *(Commercial Release Candidate — Prerelease)*  
**Architecture Baseline:** Pure-Go Windows Executable (`agry.exe`, `CGO_ENABLED=0`, SQLite `WAL` + `synchronous=FULL`, embedded vanilla UI) + 4 Offline-Built Signed Android APKs (`Order`, `Kiosk`, `Packing`, `Pickup`) + Optional Cloudflare Workers & D1 Cloud Extension (`contract_version: "1.0.0"`, `schema_version: 8`)  
**Release Authority Rule:** Remains labeled **Test Candidate / Release Candidate (`-rc.x`)** until physical Windows 10/11 booth Hardware-in-the-Loop (HIL) gates (`HIL-01`..`HIL-09` in `docs/WINDOWS_HIL_RUNBOOK.md`) are physically executed and signed off on real booth hardware.

---

## 1. Security Assessment & Hardening Summary

Agry enforces defense-in-depth across local loopback, private booth LAN, and optional Cloudflare edge deployments:

| Control Area | Implementation | Authoritative Files | Verification |
|---|---|---|---|
| **No Default Production Credentials** | Seeded `admin` account has `must_change_password = 1`; all privileged mutations return `403 password_change_required` until rotated. | `internal/store/users.go`, `internal/api/admin.go`, `worker/src/auth.ts` | `TestRBACRolesPasswordPolicyAuditAndGuards`, `scripts/contract-parity.mjs`, `windows-hil-smoke.ps1` |
| **Strong Password Policy & Hashing** | `8..128` chars, `>= 1` letter + `>= 1` digit, common-password & username blocklist; PBKDF2-HMAC-SHA256 (`100,000` rounds Go / `60,000` rounds Edge, random salt, constant-time compare). | `internal/domain/state.go`, `worker/src/domain.ts`, `tests/contract/vectors.json` | Shared contract vectors (Go + Vitest) |
| **Brute-Force Lockout & Rate Limiting** | DB-backed account lockout (`5` failed logins → `5m` lockout → `429`) + per-IP rate limiting on `/api/v1/auth/login` and `/api/v1/preorder/orders`. | `internal/store/users.go`, `internal/api/server.go`, `worker/src/auth.ts` | `TestRBACRolesPasswordPolicyAuditAndGuards`, `TestAdminLoginRateLimit` |
| **Role-Based Access Control (RBAC)** | Individual accounts with `ADMIN`, `MANAGER`, `CASHIER`, `PACKING`. Live `active` and `password_version` checks revoke sessions immediately on deactivation or password reset. | `internal/api/admin.go`, `internal/api/server.go`, `worker/src/index.ts` | `TestRBACRolesPasswordPolicyAuditAndGuards`, `TestPhase4...`, `TestPhase6...` |
| **Station & Transport Protection** | Loopback-only default (`127.0.0.1:8787`); optional LAN PIN (`AGRY_LAN_PIN` / `X-Agry-Pin`) protects staff reads/mutations/backups/network/payments; remote non-private HTTP rejected (`426 Upgrade Required`); HSTS on HTTPS; strict offline CSP (`default-src 'self'`); CSRF `Origin`/`Sec-Fetch-Site` guard. | `internal/api/server.go`, `worker/src/index.ts`, `web/static/_headers` | `TestSecurityGuards`, `TestLANPinProtection`, `TestAuditHardeningLANPinGuards` |
| **Zero-PII Customer Display** | `GET /api/v1/display/queue` exposes only queue number, lane, status, and coarse timestamps — never customer names, phones, prices, or totals. | `internal/api/handlers.go`, `worker/src/index.ts` | `TestRBACRolesPasswordPolicyAuditAndGuards`, `scripts/contract-parity.mjs` |
| **Payment & PCI Posture** | Raw card numbers (PAN), CVVs, and PINs are never accepted, logged, or stored. Online payments settle strictly via server-side verification or cryptographically verified, idempotent webhooks (`PayMongo`, `Maya`, `Xendit`, `Sandbox` across both Go and Cloudflare Workers). | `internal/payments/*`, `internal/store/payments.go`, `worker/src/payments.ts` | `internal/payments/payments_test.go`, `internal/api/payments_test.go`, `worker/test/worker.test.ts` |
| **Immutable Audit & Export Safety** | Payments, refunds, voids, recalls, abandonments, inventory adjustments, hardware config, cash drawer kicks, staff CRUD, and backups log to `system_audit_events`. All CSV exports neutralize Excel/LibreOffice formula prefixes (`=`, `+`, `-`, `@`, `\t`, `\r`) and validate date filenames. | `internal/store/users.go`, `internal/interop/csv.go`, `worker/src/interop.ts` | `TestOrdersCSVFormulaInjectionGuard`, `TestSharedContractParityVectors` |

---

## 2. Payment Integration Specification

Agry decouples POS ordering from payment gateways via [`internal/payments/provider.go`](file:///home/antigravity/Denberg28/Agry/internal/payments/provider.go):

- **Order vs. Payment State Separation**:
  - Order lifecycle (`PREORDER` → `QUEUED` → `PACKING` → `READY` → `COMPLETED` | `CANCELLED` | `ABANDONED` | `VOIDED`) is independent from payment lifecycle (`PENDING` → `AWAITING_PAYMENT` → `PAID` | `FAILED` | `EXPIRED` | `CANCELLED` → `PARTIALLY_REFUNDED` | `REFUNDED`).
- **Supported Adapters & Environment Variables** *(secrets live strictly in env vars / Wrangler secrets, never in SQLite or UI)*:
  - **Offline Cash (`cash`)**: Always available; zero internet requirement.
  - **Local Sandbox (`sandbox`)**: Auto-enabled when no live keys are configured; supports Dynamic QR Ph, GCash, Card, signed webhook simulation (`AGRY_SANDBOX_WEBHOOK_SECRET`), failure/timeout drills, refunds, and daily reconciliation.
  - **PayMongo (`paymongo`)**: `AGRY_PAYMONGO_SECRET_KEY`, `AGRY_PAYMONGO_WEBHOOK_SECRET` (HMAC-SHA256 `Paymongo-Signature` verification in Go & Worker).
  - **Maya (`maya`)**: `AGRY_MAYA_PUBLIC_KEY`, `AGRY_MAYA_SECRET_KEY`, `AGRY_MAYA_WEBHOOK_SECRET` (HMAC-SHA256 `X-Maya-Signature` in Go & Worker).
  - **Xendit (`xendit`)**: `AGRY_XENDIT_SECRET_KEY`, `AGRY_XENDIT_CALLBACK_TOKEN` (constant-time `X-Callback-Token` in Go & Worker).
  - **Offline Cash-Only Kill Switch**: `AGRY_OFFLINE_MODE=true` or `POST /api/v1/payments/offline-mode` (`ADMIN`/`MANAGER`) cleanly disables online methods (`503`) during ISP outages while keeping offline Cash 100% functional.
- **Webhook & Settlement Guarantees**:
  - Every webhook delivery is verified cryptographically, persisted in `payment_webhook_events` keyed by `(provider, event_id)`, and applied transactionally — duplicate deliveries are safe no-ops.
  - Browser redirects or customer screenshots are **never** accepted as settlement proof.

---

## 3. Database Migration & Rollback Plan

### Authoritative Schema History
| Local SQLite Schema | Cloudflare D1 Migration | Scope Added | Backward-Safe Upgrade |
|---|---|---|---|
| `v1` | `0001_init.sql` | Products, daily counters, orders, order items, audit events, settings | Base schema |
| `v2` | `0001_init.sql` | Android preorder columns (`source`, `customer_name`, `customer_phone`, `pickup_slot`, `claim_code`, `tracker_token`) | Additive `ALTER TABLE` |
| `v3` | `0001_init.sql` | `stock_batches`, `stock_movements` | Additive tables |
| `v4` | `0002_rbac_security.sql` | `users` (RBAC, lockout, `password_version`), `system_audit_events` | Additive tables + seeded `admin` (`must_change_password=1`) |
| `v5` | `0003_payments.sql` | `payment_transactions`, `payment_refunds`, `payment_webhook_events` | Additive tables |
| `v6` | `0004_operations.sql` | Multi-lane / packer / pickup verification / abandonment columns, `cashier_shifts`, `cash_drawer_movements` | Additive columns + tables + `ordered_qty_milli` backfill |
| `v7` | `0005_inventory_reporting.sql` | `cost_cents`, `reorder_qty_milli`, `pack_unit`, `pack_size_milli`, `order_items.unit_cost_cents`, `suppliers`, `purchase_orders`, `purchase_order_items`, `inventory_lots`, `inventory_adjustments` | Additive columns + tables |
| `v8` | `0006_stock_hold_and_meat.sql` | `products.hold_milli` stock-hold quarantine + starter Meat catalog (`MT-PRK-BLY`, `MT-PRK-KAS`, `MT-PRK-LPO`, `MT-BEF-SHK`, `MT-BEF-GMD`); hardware/network/QR/splash keys stored in `settings` | Additive column + `INSERT OR IGNORE` seed |

### Upgrade & Verified Rollback Procedure
1. **Automatic Pre-Migration Safety Copy**: Whenever `agry.exe` opens a database with `existing < currentSchemaVersion`, it writes an atomic `VACUUM INTO` snapshot to `<dbPath>.pre-v<from>-to-v<to>.bak` **before** executing transactional DDL migrations (proven by `TestLegacyV1ToV7UpgradeAndRollbackCompatibility`).
2. **Rotating Daily & On-Demand Backups**: Startup writes `<db-dir>/backups/agry-auto-YYYY-MM-DD.db` (7-day retention); `ADMIN` can trigger on-demand snapshots via **Sync Queue & Backups → Create Snapshot Now** (`POST /api/v1/admin/backups`) or download `.db` (`GET /api/v1/interop/backup.db`).
3. **Verified Offline Restore / Rollback**:
   ```powershell
   # 1. Stop agry.exe
   # 2. Verify and restore target backup (validates quick_check, foreign keys, and schema version BEFORE touching live DB)
   .\agry.exe --db "C:\Agry\data\agry.db" --restore "C:\Agry\data\backups\agry-backup-20261222.db"
   # 3. Previous live DB is preserved automatically as agry.db.pre-restore-<timestamp>.bak
   # 4. If rolling back to an older binary version, replace agry.exe with the older binary and restore its matching .pre-vX-to-v7.bak
   ```

---

## 4. Philippine BIR POS Accreditation & Tax Compliance Review

> **IMPORTANT COMPLIANCE NOTICE:** **Agry (`v1.0.0-rc.20`) is NOT yet BIR-accredited and does NOT hold a Philippine Bureau of Internal Revenue (BIR) Permit to Use (PTU) or CAS/CRM accreditation.**

Before deploying Agry to issue official tax invoices / receipts in the Philippines, merchants and integrators must address the following statutory requirements (under **Ease of Paying Taxes Act — RA 11976**, **RR No. 7-2024**, **RR No. 11-2004**, and **RMO No. 24-2023**):

| Requirement | Current Agry Status | Action Required for Commercial Philippine Tax Compliance |
|---|---|---|
| **BIR Accreditation & PTU (Permit to Use)** | **NOT ACCREDITED** | Register software with BIR National/Regional Accreditation Board and obtain machine-specific PTU & MIN (Machine Identification Number) before issuing official Sales Invoices. |
| **Receipt Header & Mandatory Statutory Fields** | Operational receipt with customizable SN/MIN/PTU/SI/VAT layout (`ReceiptTemplate`) | Complete formal BIR accreditation, non-resettable sequential SI enforcement, and VAT-Exempt / Zero-Rated / VATable breakdown validation. |
| **Accumulated Grand Total & Z-Reading Counter** | Daily PHT Z-Report (`GET /api/v1/reports/daily`) + Business Report (`GET /api/v1/reports/business`) | Implement tamper-evident non-resettable Accumulated Grand Total (`AGT`), sequential Z-counter, eSales monthly summary format, and BIR Audit Log / Back-End Report format. |
| **Receipt Disclaimer** | Footer customizable in Store Settings | **Recommended interim pilot practice**: Set `Receipt Footer` to *"THIS DOCUMENT IS NOT VALID FOR CLAIM OF INPUT TAX — OPERATIONAL PICKUP SLIP"* and issue BIR-registered manual Sales Invoices (ATP booklets) alongside Agry until formal BIR accreditation is completed. |

---

## 5. Operator Windows Installation & First-Run Checklist

1. Download `agry-v1.0.0-rc.20-windows-amd64.zip`, required Android APKs, and `SHA256SUMS.txt` from the GitHub Release.
2. Verify archive integrity in PowerShell:
   ```powershell
   Get-FileHash .\agry-v1.0.0-rc.20-windows-amd64.zip -Algorithm SHA256
   ```
   Compare against `SHA256SUMS.txt` (or run `sha256sum -c SHA256SUMS.txt` on Linux/WSL/Git Bash).
3. Extract to `C:\Agry\` (no Go, Node.js, or administrator privileges required).
4. *(Recommended Pre-Flight)* Run the bundled smoke harness:
   ```powershell
   powershell -ExecutionPolicy Bypass -File .\windows-hil-smoke.ps1
   ```
5. Launch single-station offline POS via **`launch-agry.bat`** (or multi-station LAN via **`launch-agry-lan.bat`** with `set AGRY_LAN_PIN=<pin>`).
6. Sign in with `admin` / `admin` and immediately complete the mandatory strong password rotation, then create individual `MANAGER`, `CASHIER`, and `PACKING` staff accounts.
7. Configure **Store Settings** (`Branch Code`, lanes, pickup slots, tax rate, receipt disclaimer) and **Hardware & Peripherals** (thermal printer, RJ11 drawer, weighing scale).

---

## 6. Final Release Gate Scorecard (`v1.0.0-rc.1`)

| Gate | Scope | Status | Evidence Level |
|---|---|---|---|
| **Gate A — Source & Build** | `gofmt`, `go vet` (Linux + `GOOS=windows`), `tsc --noEmit`, `wrangler deploy --dry-run`, `CGO_ENABLED=0` Windows x64 ZIP + `SHA256SUMS.txt` | **PASS** | Build verified (Linux + native `windows-latest` CI) |
| **Gate B — Functional & Financial Correctness** | Exact integer centavo/milli-unit arithmetic, order lifecycle, RBAC, payments/webhooks/refunds, multi-lane ops & cashier shifts, procurement/FEFO/wastage/PHT reporting, pure-Go ESC/POS & scale parser/watchdog | **PASS** | Automated (`go test -race` 7 packages + Vitest 14/14 + `windows-hil-smoke.ps1` on `windows-latest`) |
| **Gate C — Regression, Upgrade & Recovery** | Legacy v1 → v7 migration + `.pre-v1-to-v7.bak`, restart persistence, optimistic concurrency `409`, idempotent `client_request_id`, offline `--restore` drill | **PASS** | Automated (`TestLegacyV1ToV7UpgradeAndRollbackCompatibility`, `TestVerifiedBackupAndRestoreProcedure`, Windows CI `--restore`) |
| **Gate D — Integration & Cloud Parity** | Live Go/SQLite ↔ Cloudflare Worker/D1 byte-for-byte contract parity (`npm run test:contract`), D1 migrations `0001`–`0005`, formula-safe CSV exports | **PASS** | Automated dual-runtime live servers |
| **Gate E — Physical Booth Windows HIL (`HIL-01`..`HIL-09`)** | Physical Windows 10/11 booth PC, physical 80mm/58mm thermal printer + RJ11 drawer, USB barcode scanner, physical COM/USB-serial scale, multi-PC + Android Wi-Fi soak, WAN unplug, physical AC power-pull, live PayMongo/Maya/Xendit settlement | **BLOCKED** | Not hardware tested — execute `docs/WINDOWS_HIL_RUNBOOK.md` on physical booth equipment before promoting to `v1.0.0` GA |
| **Gate F — Release Packaging & Continuity** | Versioned Windows ZIP + `SHA256SUMS.txt`, bundled `windows-hil-smoke.ps1` + `WINDOWS_HIL_RUNBOOK.md` + `RELEASE_READINESS.md` + `CHANGELOG.md`, GitHub Release prerelease publication | **PASS** | Published Release Candidate (`v1.0.0-rc.1`) |

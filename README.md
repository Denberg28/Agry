# Agry — Offline Drive-Thru Agricultural POS

**Agry** is a fast, lightweight, offline-first Windows drive-thru Point-of-Sale (POS) and ordering platform built for agricultural products (weighted fresh produce, rice/grain sacks, egg trays, poultry, and farm bundles).

Designed for budget Windows 10/11 PCs and laptops: **single standalone executable (`agry.exe`)**, zero internet required, zero external runtime installs, crash-safe local SQLite storage (WAL mode), and built-in multi-station LAN synchronization.

---

## Key Capabilities (MVP v0.1.0)

- **Fast-Food-Style Drive-Thru Flow**:
  - **Order POS (`/`)**: Category filters, keyboard-wedge barcode/scale scan (`VEG-TOM` or `VEG-TOM*2.5` + Enter), fractional kg/weight entry, lane & vehicle tagging, flat/% discounts, `Send to Packing (F9)` or `Pay & Send (F10)`.
  - **Packing & Weighing Bay Queue (KDS)**: Real-time `QUEUED -> PACKING -> READY` columns, live color-coded SLA timers, and **actual scale-weight adjustment** that recalculates exact integer totals and stock deltas automatically.
  - **Pickup & Cashier Window**: One-click payment collection with exact change calculation (Cash, E-Wallet, Card, Voucher), handoff completion, auditable void/cancel with automatic stock restoration, and 80mm/58mm receipt printing/download.
  - **Customer Queue Display (`/customer`)**: High-visibility "Now Preparing" / "Ready at Pickup Window" screen for a second monitor or spare laptop.
- **Reliability & Offline Data Integrity**:
  - Integer minor-unit currency (`cents`) and milli-unit weight (`1000 = 1.000 kg`) math—zero floating-point rounding drift.
  - SQLite `WAL` + `synchronous=FULL` + `foreign_keys=ON` + transactional `audit_events`.
  - Idempotent order creation (`client_request_id`) and optimistic concurrency (`version` -> `409 Conflict` on stale multi-station edits).
  - Hot online SQLite backup (`VACUUM INTO`) downloadable directly from **Catalog & Tools**.
- **Inter-System Operation**:
  - Versioned `/api/v1/*` JSON REST API + live Server-Sent Events (`/api/v1/events`).
  - RFC 4180 CSV Catalog export/import (Excel / LibreOffice compatible) and daily Orders CSV export.
  - Plain-text 80mm/58mm ESC/POS-friendly receipt export (`/api/v1/orders/{id}/receipt?format=text`).
  - Optional LAN multi-station bind (`--listen 0.0.0.0:8787`) with optional write PIN (`AGRY_LAN_PIN`).

---

## Windows Installation & Quickstart

### Single-Station (Offline Local PC / Laptop)
1. Download and extract `agry-v0.1.0-windows-amd64.zip` to a folder such as `C:\Agry\`.
2. Double-click **`launch-agry.bat`** (or `agry.exe`).
3. Agry starts locally on `http://127.0.0.1:8787` and opens a dedicated Microsoft Edge app window automatically.
4. Data is stored locally in `%LOCALAPPDATA%\Agry\agry.db` (or pass `--data-dir C:\Agry\data` for portable folder storage).

### Multi-Station Drive-Thru & Android Customer Preorder (Local Wi-Fi / LAN)
1. On the main Windows PC, run **`launch-agry-lan.bat`** (or `agry.exe --listen 0.0.0.0:8787 --lan-pin 1234`).
2. Allow `agry.exe` on **Private networks** when Windows Defender Firewall prompts.
3. Open these URLs across your devices on the same Wi-Fi/router:
   - **Windows Organization / Packing / Pickup Window:** `http://<MAIN-PC-IP>:8787/`
   - **Android Customer Preorder Storefront (PWA):** `http://<MAIN-PC-IP>:8787/preorder` *(or scan the offline QR code inside the **Preorders** tab on Windows; tap "Add to Home Screen" in Android Chrome for an app icon!)*
   - **Customer Drive-Thru Monitor:** `http://<MAIN-PC-IP>:8787/customer`

### Keyboard Shortcuts (Order POS & Station Controls)
- `F2` — Focus search / barcode & scale input (`SKU` or `SKU*WEIGHT` + `Enter`)
- `F8` — Open **Cashier Shift & Cash Drawer Reconciliation** modal (works from any view)
- `F9` — Send unpaid ticket directly to Packing Queue
- `F10` — Open Pay & Send modal
- `Esc` — Close active modal

### Drive-Through Operations & Cashier Shifts
- **Multi-Lane Monitoring & Vehicle Matching**: Configure lanes under **Catalog & Tools → Store Settings**, filter **Packing Queue**, **Pickup Window**, and **`/customer?lane=...`** by lane, and search by plate, queue number, claim code, or assigned packer.
- **Packing Assignment, Scale Verification & Recall**: Assign packers or re-route lanes, verify actual scale weights (**Needs Scale** → **Weighed ✓** with exact centavo recalculation), recall ready tickets with a mandatory audit reason, verify customer pickup (**Claim Code / Vehicle Tag / Order #**), and flag no-show/abandoned orders with stock restoration control.
- **Cashier Shift & Cash Drawer Reconciliation**: Open shifts with an opening float, record `PAID_IN` / `PAID_OUT` / `CASH_DROP` movements, track real-time expected cash drawer balance, close shifts with physical cash count & Over/Short variance, and export **Shifts CSV** (`/api/v1/interop/shifts.csv`).

### Agricultural Inventory Management & Philippine-Time Business Reporting
- **Suppliers, Purchase Orders & Bulk Pack Conversion**: Register farm/coop suppliers, configure bulk pack conversions (`1 sack = 25 kg`), create purchase orders, and receive partial/full deliveries that update stock, recalculate weighted moving-average `cost_cents`, and log traceable **Lots & Expiry** (FEFO).
- **Spoilage/Wastage & Physical Stocktake**: Log `SPOILAGE`, `WASTAGE`, `DAMAGE`, `SHRINKAGE`, or `CORRECTION` with a mandatory reason and optional lot disposal, or commit multi-SKU **Physical Stocktake** variance counts atomically.
- **Valuation, Profitability & Excel/LibreOffice CSVs (PHT)**: Track exact stock cost/retail valuation, low-stock reorder alerts, expiring lots, and Philippine-time (`UTC+8`) sales/COGS/gross profit using immutable order-item cost snapshots. Export formula-safe CSVs: `/api/v1/interop/inventory-valuation.csv`, `wastage.csv`, `profitability.csv`, and `purchases.csv`.

### Cloud/SQLite Parity, Offline Sync & Verified Backups
- **Single-Owner Authority (`docs/API_CONTRACT.md`)**: Local Windows `agry.exe` (`local-sqlite-primary`) remains 100% offline-capable with zero cloud dependency; Cloudflare Workers + D1 (`cloudflare-d1-standalone`) operates as an optional cloud extension verified byte-for-byte against the shared contract suite (`npm run test:contract`).
- **Disconnected Station Queue & Conflict Quarantine**: Offline orders deduplicate by `client_request_id`, retry with bounded exponential backoff (`2s..32s`, max 5 attempts), and quarantine non-retriable conflicts in **Sync Queue & Backups** for explicit operator review.
- **Verified Backup & Offline Restore**: Create on-demand verified snapshots (`POST /api/v1/admin/backups`) or restore safely offline via `agry.exe --restore <backup.db> --db <agry.db>` (pre-verifies `quick_check`, foreign keys, and schema version and preserves a `.pre-restore-*.bak` safety copy).

### Hardware Peripherals & Windows HIL Kit (Zero CGO)
- **Direct ESC/POS Thermal Printing & RJ11 Cash Drawer**: Open **Catalog & Tools → Hardware & Peripherals** to configure 80mm (`42`-col) or 58mm (`32`-col) thermal printers via native Windows RAW spooler (`winspool.drv`), LAN TCP `:9100`, or spool file, enable auditable RJ11 drawer kicks, or use **Browser Print** / raw `.ESCPOS` download.
- **Agricultural Weighing Scale & Freshness Watchdog**: Connect RS-232/USB-serial (`COM3` via `kernel32.dll`), Ethernet TCP, USB keyboard-wedge (`SKU*WEIGHT` + `Enter`), or built-in QA **Scale Simulator**. Inside **Packing Queue → Actual Scale Weight**, **Read Live Scale** enforces stability (`ST` vs `US` motion rejection) and the configurable freshness watchdog (`scale_max_age_ms`, default `5000ms`).
- **Windows HIL Field Validation Kit**: Every Windows release ZIP bundles `windows-hil-smoke.ps1` and `WINDOWS_HIL_RUNBOOK.md` covering all 9 booth HIL validation scenarios.

### Staff Accounts, RBAC & Batch Stock Acceptance
- Agry uses individual staff accounts with **Role-Based Access Control (RBAC)**:
  - **`ADMIN`**: Full access, Staff Account management (**Manage Staff**), **Verify DB Integrity**, and **Download SQLite Backup (.db)**.
  - **`MANAGER`**: Product catalog edits, **Receive Stock (Batch)**, CSV catalog import, Store Settings, Order Voids, and **Security Audit** log.
  - **`CASHIER`**: Order POS creation, payment collection, and order completion.
  - **`PACKING`**: Packing Queue transitions (`QUEUED -> PACKING -> READY`) and actual scale-weight adjustments (cannot take payments, void orders, or finalize completion).
- **Mandatory First-Run Password Rotation**: On a brand-new local database, sign in once with `admin` / `admin`; Agry blocks privileged actions (`403 password_change_required`) and prompts immediately to set a strong password (minimum 8 characters with at least one letter and one number). Accounts automatically lock for 5 minutes after 5 failed login attempts.
- **Safe Product Removal**: Removing an unused product deletes it permanently; removing a product referenced by past orders or stock movements safely archives it (`active = 0`) so POS and Android `/preorder` hide it without breaking historical receipts, stock logs, or Z-Reports.
- **Power-Interruption Fail-Safes**: Startup `PRAGMA quick_check`, atomic `VACUUM INTO` backups, automatic pre-migration snapshots, rotating 7-day daily backups (`<data-dir>/backups/agry-auto-YYYY-MM-DD.db`), and automatic browser draft-ticket recovery across reloads/brownouts.

---

## CLI Options & Configuration

Copy `agry.config.example.json` to `agry.config.json` beside `agry.exe`, or pass flags:

| Flag | Env Variable | Default | Purpose |
| --- | --- | --- | --- |
| `--listen` | `AGRY_LISTEN` | `127.0.0.1:8787` | Bind address (`0.0.0.0:8787` for LAN stations) |
| `--data-dir` | `AGRY_DATA_DIR` | `%LOCALAPPDATA%\Agry` (Win) / `data` | Directory for local SQLite DB |
| `--db` | `AGRY_DB_PATH` | `<data-dir>/agry.db` | Explicit SQLite file path |
| `--lan-pin` | `AGRY_LAN_PIN` | *(empty)* | Optional shared station PIN header (`X-Agry-Pin`) |
| `--no-browser` | `AGRY_NO_BROWSER` | `false` | Start headless without launching app window |
| `--config` | `AGRY_CONFIG` | `agry.config.json` | Optional JSON config file |
| `--dev-ui` | — | *(embedded)* | Serve `web/static` live from disk during development |
| `--version` | — | — | Print version and commit hash |

---

## Build, Test & Package from Source

Requires Go 1.26+ (per `go.mod`). Zero CGo or Node.js required for the Windows POS binary.

```bash
go vet ./...
go test -race -count=1 ./...
./scripts/build-windows.sh
```

---

## Payment Gateways & Offline Cash-Only Mode

Agry integrates payments through a **provider-independent adapter layer** (`internal/payments/`):
- **Offline Cash (`cash`)** is always enabled and never depends on internet connectivity.
- **Local Sandbox (`sandbox`)** activates automatically when no live gateway keys are set, allowing safe offline testing of **Dynamic QR Ph**, **GCash**, **Card**, signed webhooks, failures, refunds, and **Daily Payment Reconciliation**.
- **Live Philippine Gateways (Optional — configured via environment variables only, never stored in the UI):**
  - **PayMongo:** `AGRY_PAYMONGO_SECRET_KEY`, `AGRY_PAYMONGO_WEBHOOK_SECRET`
  - **Maya:** `AGRY_MAYA_PUBLIC_KEY`, `AGRY_MAYA_SECRET_KEY`, `AGRY_MAYA_WEBHOOK_SECRET`
  - **Xendit:** `AGRY_XENDIT_SECRET_KEY`, `AGRY_XENDIT_CALLBACK_TOKEN`
  - **Offline / Cash-Only Override:** `AGRY_OFFLINE_MODE=true` (or toggle **Offline Cash-Only** in **Catalog & Tools** as `ADMIN`/`MANAGER`).
- **Payment Security Rule**: Agry never trusts browser redirects or customer screenshots as proof of payment and never stores raw card numbers or CVVs. Online payments settle strictly via server-side verification or cryptographically signed, idempotent webhooks (`POST /api/v1/webhooks/payments/{provider}`).

---

## Optional Cloud Extension: Cloudflare Workers + D1

Agry's **Go + SQLite Windows executable (`agry.exe`)** is the dependable offline-first local POS for daily sales. As an optional cloud extension (not required for offline counter sales), Agry also ships a **Cloudflare Workers (with Static Assets) + Cloudflare D1** TypeScript backend (`worker/src/*`, `migrations/0001_init.sql`..`0003_payments.sql`) sharing the exact same `web/static/` frontend.

1. **Create D1 database:**
   ```bash
   npx wrangler d1 create agry-db
   ```
   Copy the returned `database_id` into `wrangler.jsonc` (replacing `REPLACE_WITH_YOUR_D1_DATABASE_ID`).
2. **Apply D1 migrations:**
   ```bash
   npm ci
   npm run db:migrate:remote
   ```
3. **Set production secrets (required for public Internet safety):**
   ```bash
   npx wrangler secret put AGRY_STAFF_PIN
   npx wrangler secret put AGRY_SESSION_SECRET
   # Recommended: set a strong initial admin password before first launch
   npx wrangler secret put AGRY_ADMIN_PASSWORD
   ```
4. **Connect GitHub → Cloudflare Workers Builds:**
   - **Build command:** `npm run build`
   - **Deploy command:** `npx wrangler deploy`
   - **Local dev test:** copy `.dev.vars.example` → `.dev.vars`, run `npm run db:migrate:local && npm run dev`.

---

## Upgrade & Rollback Procedure

1. **Before upgrading**: Sign in as `ADMIN` and click **Download SQLite Backup (.db)** under **Catalog & Tools** (or stop Agry and copy `%LOCALAPPDATA%\Agry\agry.db`). Retain the previous `agry.exe` binary.
2. **Upgrade**: Stop Agry (`Ctrl+C` or close terminal window), replace `agry.exe` with the new version, and launch. Schema migrations (including automatic pre-migration safety backup) run automatically on startup.
3. **Rollback**: Stop the new `agry.exe`, restore the backed-up `agry.db` (if a release introduced a higher schema version), and restore the previous `agry.exe` binary.

---

## Compliance & Release Status Notice

- **Test Candidate (`v0.5.0-rc.1`)**: Automated Go (`-race`), payment adapter & webhook tests, TypeScript/Vitest, and D1 migration gates pass, and Windows x64 binaries are built in CI. Physical Windows 10/11 hardware-in-the-loop (HIL) validation (thermal printer, USB scale/scanner, multi-laptop Wi-Fi soak, and live merchant gateway credentials) remains required before promoting to a stable release.
- **Philippine BIR Notice**: Agry generates internal operational receipts and Philippine Standard Time (`UTC+8`) sales reports for drive-thru operations. It is **not** a BIR-accredited POS or Official Receipt / Sales Invoice system; merchants subject to Philippine BIR invoicing and POS accreditation rules must complete formal BIR Permit-to-Use (PTU) / accreditation review before issuing official tax invoices.

---

## Documentation Index

- [Architecture & MVP Spec](docs/ARCHITECTURE.md)
- [Manual Code Edit Guide](docs/CODE_EDIT_GUIDE.md)
- [QA Gates, Testing & Windows HIL Procedure](docs/TESTING.md)
- [Known Issues & Limitations](docs/KNOWN_ISSUES.md)
- [Changelog](CHANGELOG.md)

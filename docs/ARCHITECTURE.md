# Agry Architecture & Commercial Specification

Version: `1.0.0-rc.1` | Target Platform: Windows 10/11 (x64 PC / Laptop) + Optional Cloudflare Extension | Mode: Local Offline + Optional LAN Multi-Station

## 1. Problem Statement & MVP Scope

Agry is a fast-food-style drive-thru ordering and Point-of-Sale (POS) platform tailored for agricultural products (fresh produce sold by exact weight, grains/sacks, poultry/egg trays, bundles). It is designed to run reliably on budget Windows PCs and laptops with zero internet connection and zero paid runtime dependencies.

### In-Scope (MVP v0.1.0)
1. **Order Window POS (`/`)**: Fast category/search catalog, keyboard-wedge barcode & scale entry (`SKU` or `SKU*WEIGHT`), fractional weight & integer quantity support, drive-thru lane & vehicle tagging, flat/percentage discounts, configurable tax, idempotent order submission (`Send to Packing` or `Pay & Send`), exact cash change & multi-tender recording.
2. **Packing & Weighing Bay Queue (KDS)**: Real-time drive-thru board (`QUEUED` -> `PACKING` -> `READY`), elapsed SLA timers (normal / warning / critical), **live actual-weight adjustment** during packing with automatic total recalculation.
3. **Pickup & Cashier Window**: Ready-queue view, payment collection at window for unpaid drive-thru tickets, order completion, auditable void/cancellation with mandatory reason, and 80mm/58mm printable + plain-text receipt generation.
4. **Customer Queue Display (`/customer`)**: Dedicated high-visibility "Preparing" / "Ready for Pickup" screen suitable for a secondary monitor or spare LAN laptop.
5. **Catalog, Reports & Inter-System Operation**:
   - Local offline SQLite database (WAL mode, ACID transactions, schema migrations, audit trail).
   - Multi-station LAN sync via versioned `/api/v1/*` REST + Server-Sent Events (`/api/v1/events`).
   - RFC 4180 CSV & JSON catalog import/export and daily order/Z-report export.
   - Safe online SQLite backup (`VACUUM INTO`) and plain-text ESC/POS-friendly receipts.

### Non-Goals (Out of Scope for v0.1.0)
- Cloud sync, online payment gateway processing, or SaaS accounts.
- Direct proprietary USB/COM serial drivers for specific scale or fiscal printer models (interoperates via standard keyboard-wedge input, Windows print dialog, and plain-text/CSV/JSON exports).
- Multi-branch inventory replication or user/role Active Directory authentication (optional shared LAN write PIN is provided instead).

## 2. Drive-Thru User Flows

```
[Vehicle arrives at Lane 1 / Lane 2]
        │
        ▼
(1) Order POS: Scan/tap agri items, set estimated weight/qty, tag vehicle/lane
        ├─► [Send to Packing (F9)]  ──► Order created (QUEUED, UNPAID)
        └─► [Pay & Send (F10)]      ──► Order created (QUEUED, PAID)
        │
        ▼
(2) Packing Bay (KDS): Tap "Start Packing" (PACKING)
        │   Weigh actual produce (e.g. 2.00 kg ordered -> 2.15 kg weighed)
        │   Adjust line weight -> Totals recalculate atomically
        └─► Tap "Mark Ready" (READY) ──► Appears on Pickup Window & Customer Display
        │
        ▼
(3) Pickup Window: Verify bags & vehicle tag
        ├─► If UNPAID: Collect cash/e-wallet/card/voucher, calculate change -> PAID
        └─► Tap "Complete Handoff" (COMPLETED) -> Print/Export 80mm receipt
```

## 3. Core Data & State Machine Rules

### Exact Units
- **Money**: `int64` minor units (`cents` / centavos). Example: `₱145.50` is stored as `14550`.
- **Quantity / Weight**: `int64` milli-units (`qty_milli`). Example: `1 pc` = `1000`, `2.25 kg` = `2250`.
- **Line Total Formula**: `round_half_up((unit_price_cents * qty_milli) / 1000)`.
- **Order Total Formula**: `subtotal_cents - discount_cents + tax_cents`, clamped `>= 0`.

### Order Lifecycle (`internal/domain/state.go`)
| From | Allowed Transitions | Notes |
| --- | --- | --- |
| `QUEUED` | `PACKING`, `READY`, `COMPLETED`, `CANCELLED` | `COMPLETED` allowed for grab-and-go walk-ups if paid |
| `PACKING` | `QUEUED`, `READY`, `CANCELLED` | `QUEUED` recall supported if needed |
| `READY` | `PACKING`, `COMPLETED`, `CANCELLED` | `COMPLETED` requires `payment_status == PAID` |
| `COMPLETED` | `VOIDED` | Requires mandatory void reason; restores stock |
| `CANCELLED` | *(terminal)* | Stock restored atomically on cancellation |
| `VOIDED` | *(terminal)* | Preserved in audit trail and Z-report |

### Optimistic Concurrency & Idempotency
- **Idempotency**: `POST /api/v1/orders` accepts `client_request_id`. Duplicate requests return the existing order (`200 OK`) instead of double-charging or duplicating queue numbers.
- **Version check**: Mutations on existing orders require or check `version`. Stale concurrent edits across LAN stations fail safely with `409 Conflict` and prompt a refresh.

## 4. Interfaces & Inter-System Operation

- **HTTP JSON API (`/api/v1`)**:
  - `GET /api/v1/health` — DB status, WAL mode, schema version, LAN mode, active SSE clients.
  - `GET /api/v1/products`, `POST /api/v1/products`, `PUT /api/v1/products/{id}`
  - `GET /api/v1/orders`, `POST /api/v1/orders`, `GET /api/v1/orders/{id}`
  - `POST /api/v1/orders/{id}/status` — Transition state (with version check).
  - `POST /api/v1/orders/{id}/items/{itemId}/weight` — Packing-bay actual weight update.
  - `POST /api/v1/orders/{id}/pay` — Record payment & compute change.
  - `POST /api/v1/orders/{id}/void` — Void completed order with reason.
  - `GET /api/v1/orders/{id}/receipt?format=text|json` — 80mm/58mm receipt output.
  - `GET /api/v1/reports/daily?date=YYYY-MM-DD` — Shift/daily Z-report summary.
  - `GET/PUT /api/v1/settings` — Store configuration.
  - `GET /api/v1/interop/catalog.csv`, `POST /api/v1/interop/catalog.csv` — CSV catalog export/import.
  - `GET /api/v1/interop/orders.csv?date=YYYY-MM-DD` — Daily orders CSV export.
  - `GET /api/v1/interop/backup.db` — Safe hot SQLite snapshot via `VACUUM INTO`.
  - `GET /api/v1/events` — Server-Sent Events stream (`order.created`, `order.updated`, `product.updated`, `settings.updated`).
- **Keyboard-Wedge Input**: Order POS search/scan box parses `SKU` (`TOM-01` -> +1.000) and `SKU*QTY` (`TOM-01*2.5` -> +2.500) directly from USB barcode scanners or keyboard-wedge digital scales.

## 5. Failure, Recovery & Safety Behavior

1. **Power loss / abrupt crash**: SQLite `journal_mode=WAL` + `synchronous=FULL` guarantees committed orders survive sudden power loss. On restart, SQLite replays the WAL automatically and resumes the daily queue counter (`A-001`, `A-002`, ...) from the highest recorded number for that date.
2. **Double-click / LAN retry storm**: `client_request_id` uniqueness prevents duplicate tickets and double stock deduction.
3. **Multi-station race**: `orders.version` prevents two laptops from silently overwriting weight or payment state (`409 Conflict`).
4. **Slow or disconnected SSE client**: Broker drops messages only for stalled subscribers (bounded per-client channel) without blocking HTTP writes or SQLite transactions; UI auto-reconnects SSE with exponential backoff and syncs full state on reconnect.
5. **Unintended LAN exposure**: Defaults strictly to `127.0.0.1:8787`. Enabling `--listen 0.0.0.0:8787` displays a visible LAN banner and supports `AGRY_LAN_PIN` (`X-Agry-Pin` header) for write protection.

## 6. Measurable Acceptance Criteria

| ID | Criterion | Verification Method |
| --- | --- | --- |
| AC-1 | Single-binary Windows x64 executable builds with `CGO_ENABLED=0` and zero runtime deps. | `GOOS=windows GOARCH=amd64 go build` + `windows-latest` CI smoke test |
| AC-2 | Complete drive-thru flow (`Order -> Pack -> Adjust Weight -> Ready -> Pay -> Complete -> Receipt`) works offline with exact integer totals. | Go integration tests + live browser E2E test |
| AC-3 | Duplicate order submission with identical `client_request_id` creates exactly one order and deducts stock once. | `store_test.go` + `server_test.go` |
| AC-4 | Concurrent order mutation with stale `version` returns `409 Conflict` without corrupting data. | `store_test.go` + `server_test.go` |
| AC-5 | Restarting against existing SQLite file preserves orders, products, settings, and daily queue sequence without duplication. | Persistence restart test in `store_test.go` |
| AC-6 | Catalog CSV round-trip export/import, Orders CSV export, plain-text receipt, and hot `VACUUM INTO` `.db` backup all produce valid parseable artifacts. | `server_test.go` + interop unit tests |
| AC-7 | Real-time SSE broadcasts reach connected Packing/Window/Customer stations within <500 ms locally and do not block writes when a client stalls. | `events` + `server_test.go` + browser E2E |
| AC-8 | Zero external network requests from the Web UI (100% offline-capable). | Static inspection + browser verification |

## 7. Commercial Hardening & Architecture Evolution (`v0.4.0-rc.1` — Phase 1)

- **Local-First Authority + Optional Cloud Extension**: The pure-Go Windows executable (`agry.exe`, `CGO_ENABLED=0`, embedded SQLite `WAL` + `synchronous=FULL`) remains the dependable local POS for daily offline drive-thru sales. The Cloudflare Workers + D1 TypeScript adapter (`worker/src/*`, `migrations/0001_init.sql`, `migrations/0002_rbac_security.sql`) is maintained as an optional cloud extension sharing the same `/api/v1/*` contract, exact integer pricing, and Philippine Standard Time (`UTC+8`) business-date reporting.
- **Individual Staff Accounts & RBAC (Schema v4 / D1 `0002_rbac_security.sql`)**:
  - Roles: `ADMIN`, `MANAGER`, `CASHIER`, `PACKING`.
  - Seeded default `admin` and newly created/reset staff accounts require mandatory password rotation (`must_change_password = 1` -> `403` `code: "password_change_required"`) under a shared strong-password policy (`8..128` chars, >=1 letter + >=1 number, common-password blocklist).
  - DB-backed brute-force lockout (`5` failed attempts -> `5m` lockout -> `429`), live `active` and `password_version` session validation, and immutable `system_audit_events` (`GET /api/v1/audit/system`).
  - Public zero-PII `GET /api/v1/display/queue` isolates `/customer` display monitors from customer contact details and financials.
  - Remote transport hardening enforces `Strict-Transport-Security` on HTTPS and rejects cleartext remote HTTP on non-private hosts (`426 Upgrade Required`).
- **Philippine BIR Non-Accreditation Notice**: Receipts and reports are operational documents only; Agry is not yet BIR-accredited and must undergo formal BIR POS/PTU review before issuing official tax invoices in the Philippines.

## 8. Provider-Independent Payment Gateway Architecture (`v0.5.0-rc.1` — Phase 2)

- **Adapter Interface (`internal/payments/provider.go`)**: Every gateway (`cash`, `sandbox`, `paymongo`, `maya`, `xendit`) implements `Provider` (`CreateSession`, `VerifyPayment`, `VerifyAndParseWebhook`, `RefundPayment`, `Capabilities`), keeping POS order/UI logic decoupled from merchant processor specifics.
- **Order vs. Payment Separation (Schema v5 / D1 `0003_payments.sql`)**: `payment_transactions`, `payment_refunds`, and `payment_webhook_events` track independent payment states (`PENDING`, `AWAITING_PAYMENT`, `PAID`, `FAILED`, `EXPIRED`, `CANCELLED`, `PARTIALLY_REFUNDED`, `REFUNDED`) without coupling to `QUEUED -> PACKING -> READY -> COMPLETED`. Raw card PANs, CVVs, and authentication secrets are never accepted or persisted.
- **Zero-Trust Settlement & Offline Cash Continuity**: Online methods settle only via server-side verification (`POST /api/v1/payments/{id}/verify`) or cryptographically verified, idempotently deduplicated webhooks (`POST /api/v1/webhooks/payments/{provider}`). When offline or when `AGRY_OFFLINE_MODE=true`, online gateways are cleanly disabled (`503`) while offline Cash remains 100% operational.

## 9. Drive-Through Operations & Cashier Shifts (`v0.6.0-rc.1` — Phase 3)

- **Multi-Lane Queue & Pickup Verification (Schema v6 / D1 `0004_operations.sql`)**: Configurable drive-thru lanes (`settings.lanes`), lane-filtered Packing/Pickup/Customer Display queues (`/api/v1/display/queue?lane=...`), packer assignment (`POST /api/v1/orders/{id}/assign`), actual-weight verification tracking (`ordered_qty_milli`, `weight_verified`), mandatory-reason ticket recall (`POST /api/v1/orders/{id}/recall`), customer pickup verification (`CLAIM_CODE` / `VEHICLE_TAG` / `ORDER_NO`), and `ABANDONED` / `NO_SHOW` exception handling with explicit `restore_stock` control.
- **Cashier Shift & Cash Drawer Reconciliation**: `cashier_shifts` and `cash_drawer_movements` track opening floats, `PAID_IN` / `PAID_OUT` / `CASH_DROP` movements, exact integer centavo expected drawer balance, counted cash over/short variance, and formula-safe Shifts CSV export (`/api/v1/interop/shifts.csv`).

## 10. Agricultural Inventory & Philippine-Time Business Reporting (`v0.7.0-rc.1` — Phase 4)

- **Suppliers, Purchase Orders, Moving-Avg Cost & FEFO Lots (Schema v7 / D1 `0005_inventory_reporting.sql`)**: `suppliers`, `purchase_orders`, `purchase_order_items`, `inventory_lots`, and `inventory_adjustments` support bulk pack-to-base receiving (e.g., sacks → kg), exact integer weighted moving-average `cost_cents`, First-Expired-First-Out (FEFO) harvest lot tracking, mandatory-reason spoilage/wastage disposal, and atomic multi-SKU physical stocktakes.
- **Immutable COGS & PHT Reporting**: `order_items.unit_cost_cents` snapshots product cost at order creation so historical gross profit and margin bps remain immutable. Business reporting (`/api/v1/reports/business`) evaluates consistently in Philippine Standard Time (`Asia/Manila`, `UTC+8`) with `branch_code` and 4 Excel/LibreOffice formula-safe CSV exports.

## 11. Authoritative API Contract, Single-Owner Sync & Verified Recovery (`v0.8.0-rc.1` — Phase 5)

- **Explicit Single-Owner Persistence (`docs/API_CONTRACT.md`)**: Local Windows `agry.exe` (`sync_ownership: "local-sqlite-primary"`) is authoritative for booth sales with zero cloud dependency; Cloudflare Workers + D1 (`sync_ownership: "cloudflare-d1-standalone"`) is an optional standalone cloud extension. Dual-runtime parity (`tests/contract/vectors.json` + live `scripts/contract-parity.mjs`) verifies byte-for-byte financial parity across Go/SQLite and Worker/D1 in CI.
- **Disconnected Station Hardening & Offline Restore**: Browser offline order queues deduplicate via `client_request_id`, use bounded exponential backoff (`2s..32s`, max 5 attempts), and move non-retriable failures into persistent **Sync Conflict Quarantine**. Verified offline restoration (`agry.exe --restore <backup.db> --db <target.db>`) pre-checks `PRAGMA quick_check`, foreign keys, and schema version while preserving a `.pre-restore-*.bak` safety copy.

## 12. Pure-Go Hardware Peripherals & Windows HIL Kit (`v0.9.0-rc.2` / `v1.0.0-rc.1` — Phases 6–7)

- **Zero-CGO Peripherals (`internal/hardware/`)**: Native Windows RAW ESC/POS thermal printing (`winspool.drv`), LAN TCP `:9100`, and file spooler; audited RJ11 cash drawer pulse; and RS-232/USB-serial weighing scale reader (`kernel32.dll` `\\.\COMx`), Ethernet TCP, file, USB keyboard-wedge, and QA simulator with explicit stability (`ST`/`US`/`OL`) and freshness watchdog (`scale_max_age_ms`) enforcement.
- **Field Validation & Commercial Readiness**: Every Windows release ZIP bundles `windows-hil-smoke.ps1`, `WINDOWS_HIL_RUNBOOK.md`, and `RELEASE_READINESS.md` (security assessment, payment spec, DB migration/rollback plan, Philippine BIR accreditation review, and Gate A–F scorecard).




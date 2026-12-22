# Agry Authoritative API Contract & Synchronization Ownership

**Contract Version:** `1.0.0` • **Schema Version:** `7` • **Baseline:** `v1.0.0-rc.1`

This document defines the single authoritative REST API contract, domain validation parity rules, explicit data ownership model, disconnected-station retry/conflict behavior, local hardware peripheral endpoints, and backup/restoration procedures shared across **Agry Local Windows POS (Go + SQLite)** and **Agry Optional Cloud Extension (Cloudflare Workers + D1)**.

---

## 1. Synchronization Ownership & Deployment Topology

Agry enforces **explicit single-owner persistence**. Multi-master bidirectional replication between local SQLite and Cloudflare D1 is **prohibited** unless formal CRDT/operational-transform ownership is introduced, because split-brain writes cause silent overselling and double-counted cash drawers.

| Deployment Mode | `sync_ownership` (`/api/v1/health`) | `sync_mode` | Authoritative Data Store | Primary Use Case |
| --- | --- | --- | --- | --- |
| **Windows Local / LAN Hub** (`agry.exe`) | `local-sqlite-primary` | `sse` | Local SQLite (`WAL`, `synchronous=FULL`, `foreign_keys=ON`) | **Recommended production booth POS** — 100% offline-capable, zero internet dependency, multi-station LAN via SSE |
| **Cloudflare Workers + D1** (`wrangler`) | `cloudflare-d1-standalone` | `poll` | Cloudflare D1 (`migrations/0001`..`0005`) | Optional cloud-hosted standalone branch or remote Android preorder portal |

### Non-Negotiable Operational Guarantees
1. **Zero Cloud Dependency for Daily Sales**: The Windows `agry.exe` binary runs completely offline on loopback (`127.0.0.1:8787`) or private booth LAN (`0.0.0.0:8787`).
2. **Authoritative Server Pricing**: Clients never send authoritative prices or totals; both runtimes compute exact integer centavo totals (`int64` / `BigInt`) from current catalog `price_cents` and snapshot immutable `unit_cost_cents`.
3. **Idempotent Deduplication**: Every client-generated order (`POST /api/v1/orders`, `POST /api/v1/preorder/orders`), batch stock receive (`POST /api/v1/inventory/receive`), payment session (`POST /api/v1/orders/{id}/payments/session`), and refund (`POST /api/v1/payments/{id}/refund`) accepts `client_request_id`. Replaying an already-committed `client_request_id` returns `200 OK` with the original record rather than creating duplicates.
4. **Optimistic Concurrency**: State transitions, packing assignments, weight updates, recalls, pickup verifications, payments, and voids accept `expected_version`. Stale station edits fail cleanly with `409 Conflict` (`version conflict`) instead of silently overwriting another station's work.

---

## 2. Disconnected Stations, Bounded Retries & Conflict Quarantine

When a browser station loses connection to its hub (Wi-Fi drop or internet outage in Cloudflare mode):
1. **Catalog Cache (`agry_cached_catalog_v1`)**: The cashier continues browsing products and ringing up orders locally.
2. **Draft Ticket Persistence (`agry_pos_draft_v1`)**: Active cart items and `client_request_id` survive page reloads and power interruptions.
3. **Offline Sale Queue (`agry_offline_order_queue_v1`)**:
   - Deduplicates by `client_request_id` on enqueue.
   - Replays queued orders on reconnect using **bounded retries (`max_attempts = 5`)** and **exponential backoff with jitter** (`2s → 4s → 8s → 16s → 32s`, capped at `32s`).
   - Transient network errors, `408`, `429`, and `5xx` responses increment `attempts` and schedule `next_retry_at`.
   - `401 Unauthorized` pauses flushing without discarding orders so the cashier can re-authenticate or enter the Staff PIN.
4. **Conflict Quarantine (`agry_sync_conflicts_v1`)**:
   - Non-retriable rejections (`400`, `404`, `409 Conflict` / out-of-stock) or orders that exhaust `max_attempts` are **never silently dropped**; they move into persistent quarantine with exact HTTP status, server error message, `client_request_id`, and payload.
   - Operators inspect quarantined conflicts in the **Sync Queue & Conflicts** modal and explicitly choose **Retry Once**, **Export JSON**, or **Dismiss**.

---

## 3. Shared Domain & Financial Parity Rules (`tests/contract/vectors.json`)

Both Go (`internal/domain/state.go`, `internal/interop/csv.go`) and Worker (`worker/src/domain.ts`, `worker/src/interop.ts`) MUST pass 100% of `tests/contract/vectors.json`:
- **Line Total**: `((unit_price_cents * qty_milli) + 500) / 1000` (exact integer round-half-up).
- **Order Totals**: `discount_cents` clamped to `[0, subtotal_cents]`, `tax_cents = ((taxable * tax_rate_bps) + 5000) / 10000`, `total_cents = taxable + tax_cents`.
- **State Machine**: `PREORDER -> QUEUED/CANCELLED`; `QUEUED -> PACKING/READY/COMPLETED/CANCELLED/ABANDONED`; `PACKING -> QUEUED/READY/CANCELLED/ABANDONED`; `READY -> PACKING/COMPLETED/CANCELLED/ABANDONED`; `COMPLETED -> VOIDED`.
- **Password Policy**: `8..128` chars, at least 1 letter + 1 digit, rejects common weak passwords and username matches; 5 failed logins trigger a 5-minute DB-backed lockout (`429`).
- **CSV Formula Neutralization**: Leading `=`, `+`, `-`, `@`, `\t`, `\r` prefixed with `'` on all text columns.
- **Philippine Standard Time (`Asia/Manila`, `UTC+8`)**: Business dates and reporting windows evaluate consistently in PHT.

---

## 4. Authoritative `/api/v1/*` Endpoint Matrix

| Domain | Endpoints | Auth / RBAC |
| --- | --- | --- |
| **Health & Public Display** | `GET /api/v1/health`, `GET /api/v1/events`, `GET /api/v1/display/queue` | Public (zero-PII display) |
| **Auth & Staff RBAC** | `GET/POST /api/v1/auth/{status,login,logout,password}`, `GET/POST /api/v1/users`, `PUT /api/v1/users/{id}`, `POST /api/v1/users/{id}/reset-password`, `GET /api/v1/audit/system` | Session token (`ADMIN` for users; `ADMIN`/`MANAGER` for audit) |
| **Settings & Catalog** | `GET/PUT /api/v1/settings`, `GET/POST /api/v1/products`, `PUT/DELETE /api/v1/products/{id}` | Mutations require `ADMIN`/`MANAGER` |
| **Orders & Drive-Thru Ops** | `GET/POST /api/v1/orders`, `GET /api/v1/orders/{id}`, `POST /api/v1/orders/{id}/{status,assign,recall,verify-pickup,abandon,pay,void}`, `POST /api/v1/orders/{id}/items/{itemId}/weight`, `GET /api/v1/orders/{id}/{receipt,audit}` | Operational roles (`ADMIN`/`MANAGER`/`CASHIER`/`PACKING`); `void` requires `ADMIN`/`MANAGER` |
| **Cashier Shifts** | `GET /api/v1/shifts`, `GET /api/v1/shifts/current`, `POST /api/v1/shifts/open`, `POST /api/v1/shifts/{id}/{movements,close}` | `ADMIN`/`MANAGER`/`CASHIER` |
| **Payments & Webhooks** | `GET /api/v1/payments/providers`, `POST /api/v1/payments/offline-mode`, `GET /api/v1/orders/{id}/payments`, `POST /api/v1/orders/{id}/payments/session`, `GET /api/v1/payments/{id}`, `GET /api/v1/payments/{id}/qr.svg`, `POST /api/v1/payments/{id}/{verify,cancel,refund}`, `POST /api/v1/webhooks/payments/{provider}`, `GET /api/v1/payments/{reconciliation,webhooks}` | Signed webhooks public; `refund`/`offline-mode`/`webhooks` require `ADMIN`/`MANAGER` |
| **Inventory & Procurement** | `POST /api/v1/inventory/receive`, `GET /api/v1/inventory/{movements,lots,adjustments,valuation}`, `POST /api/v1/inventory/{adjustments,stocktake}`, `GET/POST /api/v1/suppliers`, `PUT /api/v1/suppliers/{id}`, `GET/POST /api/v1/purchase-orders`, `GET /api/v1/purchase-orders/{id}`, `POST /api/v1/purchase-orders/{id}/{receive,cancel}` | Mutations require `ADMIN`/`MANAGER` |
| **Reports & Interop** | `GET /api/v1/reports/{daily,business}`, `GET/POST /api/v1/interop/catalog.csv`, `GET /api/v1/interop/{orders,payments,shifts,inventory-valuation,wastage,profitability,purchases}.csv`, `GET /api/v1/interop/preorder-qr.svg` | Management CSVs require `ADMIN`/`MANAGER` |
| **Hardware Peripherals** | `GET /api/v1/hardware/status`, `PUT /api/v1/hardware/config`, `POST /api/v1/hardware/printer/test`, `POST /api/v1/hardware/drawer/kick`, `GET /api/v1/hardware/scale/read`, `POST /api/v1/hardware/scale/simulate`, `POST /api/v1/orders/{id}/print`, `GET /api/v1/orders/{id}/receipt?format=escpos` | Local Windows `agry.exe` (`hardware_mode: "local-direct"`); config requires `ADMIN`/`MANAGER`; Cloudflare Worker returns `hardware_mode: "browser-only"` (`501` on direct local endpoints) |
| **Backup & Recovery** | `POST /api/v1/admin/verify-db`, `GET/POST /api/v1/admin/backups`, `GET /api/v1/interop/backup.db` | `ADMIN` only |
| **Android Preorder (Public)** | `GET /api/v1/preorder/catalog`, `POST /api/v1/preorder/orders`, `GET /api/v1/preorder/orders/{id}` (`X-Agry-Tracker-Token`) | Public rate-limited + tracker token |

---

## 5. Verified Backup & Restoration Procedures

### Local Windows SQLite (`agry.exe`)
1. **Automatic Daily Snapshots**: On startup, Agry writes an atomic `VACUUM INTO` backup to `<db-dir>/backups/agry-auto-YYYY-MM-DD.db` (7-day rolling retention) and creates a `.pre-vX-to-vY.bak` before any schema upgrade.
2. **On-Demand Verified Backup**:
   - Via UI: **Catalog & Tools → Sync & Backups → Create Snapshot Now** (`POST /api/v1/admin/backups`) or **Download SQLite Backup (.db)** (`GET /api/v1/interop/backup.db`).
   - Verify integrity anytime with **Verify DB Integrity** (`POST /api/v1/admin/verify-db`).
3. **Safe Verified Restore (Offline CLI)**:
   ```powershell
   # 1. Stop running agry.exe cleanly
   # 2. Run verified restore (checks PRAGMA quick_check, foreign_key_check & schema version BEFORE overwriting)
   .\agry.exe --restore "C:\Agry\backups\agry-backup-20261222.db" --db "C:\Agry\data\agry.db"
   # 3. Start agry.exe normally; the previous DB is preserved as agry.db.pre-restore-<timestamp>.bak
   ```
   If the candidate backup file is corrupt, missing `schema_migrations`, or from an unsupported newer schema version, `--restore` aborts with a non-zero exit code and leaves the live database untouched.

### Cloudflare Workers + D1 (Optional Cloud Extension)
- **Backup**: Download JSON snapshot via `GET /api/v1/interop/backup.db` (`ADMIN`) or use Cloudflare D1 Time Travel (`wrangler d1 time-travel info agry-db`).
- **Restore**: Restore to a specific bookmark/timestamp via `wrangler d1 time-travel restore agry-db --timestamp=<ISO8601>`.

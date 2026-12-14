# Changelog

All notable changes to **Agry** are documented in this file. Format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and Semantic Versioning.

## [0.1.0-rc.1] — 2026-12-14 (Test Candidate)

### Added
- **Single-binary Windows POS (`agry.exe`)** built with pure Go (`CGO_ENABLED=0`), embedded SQLite (`modernc.org/sqlite`), and embedded offline vanilla HTML/CSS/JS Web UI.
- **Order Window POS**: Fast agricultural product grid, keyboard-wedge `SKU*WEIGHT` barcode/scale parser, fractional weight & discrete unit controls, drive-thru lane & vehicle tagging, flat/percentage discounts, idempotent order creation (`Send to Packing` / `Pay & Send`).
- **Packing & Weighing Bay Queue (KDS)**: Real-time `QUEUED -> PACKING -> READY` workflow with live elapsed SLA alerts and packing-bay actual weight adjustment with automatic total and stock recalculation.
- **Pickup & Cashier Window**: Ready-queue settlement, exact change calculator (Cash, E-Wallet, Card, Voucher), auditable void/cancel with automatic stock restoration, and 80mm/58mm thermal receipt print/text export.
- **Customer Queue Display (`/customer`)**: Dedicated live status board for secondary monitors or LAN tablets/laptops.
- **Inter-System Operation & Durability**: SQLite `WAL` + `synchronous=FULL` persistence, optimistic concurrency (`version` -> `409 Conflict`), versioned `/api/v1/*` API + SSE live sync, RFC 4180 CSV catalog import/export, daily orders CSV export, daily shift Z-report, hot `VACUUM INTO` `.db` backup, and optional `AGRY_LAN_PIN` write protection.
- **CI/CD & Packaging**: GitHub Actions workflow testing Linux (`-race`) and native `windows-latest` build + `/api/v1/health` smoke test + ZIP/SHA256 packaging.

### Verification Status
- Released as **Test Candidate (`0.1.0-rc.1`)** pending real Windows workstation, thermal receipt printer, and USB barcode/scale field validation (see `docs/TESTING.md`).

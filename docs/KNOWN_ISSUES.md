# Known Issues & Limitations

## Verification Boundaries (`v0.8.0-rc.1`)
1. **Physical Windows Hardware & Live Payment Terminal Validation Pending (Gate E — BLOCKED, Phase 6)**:
   - Native Windows x64 compilation and `/api/v1/health` startup are verified on GitHub Actions `windows-latest`, and automated Go `-race`, payment adapter/webhook, Phase 3 operational/cashier-shift, Phase 4 agricultural inventory/reporting, Phase 5 verified backup/restore, and live dual-runtime Go/SQLite ↔ Cloudflare Worker/D1 contract parity gates (`npm run test:contract`) pass.
   - Real Windows 10/11 booth testing with a physical 80mm/58mm thermal printer, USB keyboard-wedge scale/barcode scanner, physical Android phones over booth Wi-Fi, sudden power-pull recovery, and live merchant PayMongo/Maya/Xendit credentials has not yet been performed on physical equipment. Until executed per `docs/TESTING.md` §3, releases remain **Test Candidates (`-rc.x`)**.
2. **Remote Cloudflare Production D1 Deploy Pending**:
   - Local `wrangler d1 migrations apply --local` (`0001`–`0005`), `wrangler deploy --dry-run`, and live dual-runtime `wrangler dev --local` parity checks pass; remote Cloudflare account deployment requires a real `database_id` in `wrangler.jsonc` and secrets (`AGRY_STAFF_PIN`, `AGRY_SESSION_SECRET`, `AGRY_ADMIN_PASSWORD`).

## Tracked Scope Limitations & Commercial Roadmap
1. **Live Merchant Gateway Validation Pending (PayMongo / Maya / Xendit)**:
   - Provider-independent adapters, dynamic QR generation, signed webhook verification, idempotent webhook deduplication, refunds, offline cash-only fallback, and daily reconciliation are implemented and verified against local mock/sandbox endpoints; live settlement validation requires real merchant sandbox/production API keys.
2. **Physical Hardware Integration & Field Validation (Planned — Phase 6)**:
   - Direct Windows thermal print spooling / ESC-POS utilities, USB/serial weighing scale reader bridge, and field HIL runbook execution are scheduled for Phase 6.
3. **Unsigned Windows Executable**:
   - `agry.exe` is not Authenticode code-signed (budget / free-first constraint). Windows SmartScreen may show "Windows protected your PC" on first run; operators click *More info -> Run anyway* or verify the published `SHA256SUMS.txt`.
4. **Single-Owner Local SQLite vs Optional Cloud Extension (By Design — `docs/API_CONTRACT.md`)**:
   - Local Windows LAN stations connect to one host PC running `agry.exe` (`local-sqlite-primary`). Multi-master bidirectional replication between local SQLite and Cloudflare D1 (`cloudflare-d1-standalone`) is intentionally disallowed to prevent split-brain inventory conflicts.
5. **LAN Transport Security**:
   - Local LAN mode uses plain HTTP on a trusted private booth network, protected by individual RBAC staff accounts, optional `AGRY_LAN_PIN`, and a remote cleartext HTTP guard (`426` on public hostnames). Do not expose local port `8787` directly to the public internet without a TLS-terminating reverse proxy.
6. **Philippine BIR POS Accreditation**:
   - Agry is not yet BIR-accredited and does not issue BIR Official Receipts / Sales Invoices. Formal BIR PTU/accreditation review is required prior to commercial tax-invoicing use in the Philippines.

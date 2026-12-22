# Known Issues & Limitations

## Verification Boundaries (`v0.9.0-rc.1`)
1. **Physical Windows Booth Hardware & Live Payment Terminal Validation Pending (Gate E — BLOCKED)**:
   - Pure-Go (`CGO_ENABLED=0`) ESC/POS thermal receipt printing (`winspool.drv`, TCP `:9100`, spool file), RJ11 cash drawer pulse, RS-232/USB-serial weighing scale reader (`kernel32.dll` `\\.\COMx`, TCP, file, simulator) with stability/freshness watchdog, and the runnable PowerShell HIL smoke kit (`scripts/windows-hil-smoke.ps1` + `docs/WINDOWS_HIL_RUNBOOK.md`) are implemented and verified in Linux/Windows CI.
   - Real physical booth execution of all 9 Windows HIL scenarios (`HIL-01`..`HIL-09`: physical 80mm/58mm thermal printer + RJ11 drawer, USB barcode scanner, physical COM/USB-serial weighing scale, multi-PC + Android Wi-Fi LAN soak, WAN unplug, physical AC power-pull recovery, physical Windows `--restore`, and live PayMongo/Maya/Xendit settlement) has **not yet been physically performed on real booth hardware**. Until signed off per `docs/WINDOWS_HIL_RUNBOOK.md`, releases remain **Test Candidates (`-rc.x`)**.
2. **Remote Cloudflare Production D1 Deploy Pending**:
   - Local `wrangler d1 migrations apply --local` (`0001`–`0005`), `wrangler deploy --dry-run`, and live dual-runtime `wrangler dev --local` parity checks pass; remote Cloudflare account deployment requires a real `database_id` in `wrangler.jsonc` and secrets (`AGRY_STAFF_PIN`, `AGRY_SESSION_SECRET`, `AGRY_ADMIN_PASSWORD`).

## Tracked Scope Limitations & Commercial Roadmap
1. **Live Merchant Gateway Validation Pending (PayMongo / Maya / Xendit)**:
   - Provider-independent adapters, dynamic QR generation, signed webhook verification, idempotent webhook deduplication, refunds, offline cash-only fallback, and daily reconciliation are implemented and verified against local mock/sandbox endpoints; live settlement validation requires real merchant sandbox/production API keys.
2. **Cloudflare Workers Peripheral Mode (By Design)**:
   - Cloudflare Workers runs in `hardware_mode: "browser-only"` (Browser Print + USB keyboard-wedge barcode/scale). Direct ESC/POS raw spooling, RJ11 cash drawer kick, and COM/TCP serial weighing scales require the local Windows `agry.exe` POS server (`hardware_mode: "local-direct"`).
3. **Unsigned Windows Executable**:
   - `agry.exe` is not Authenticode code-signed (budget / free-first constraint). Windows SmartScreen may show "Windows protected your PC" on first run; operators click *More info -> Run anyway* or verify the published `SHA256SUMS.txt`.
4. **Single-Owner Local SQLite vs Optional Cloud Extension (By Design — `docs/API_CONTRACT.md`)**:
   - Local Windows LAN stations connect to one host PC running `agry.exe` (`local-sqlite-primary`). Multi-master bidirectional replication between local SQLite and Cloudflare D1 (`cloudflare-d1-standalone`) is intentionally disallowed to prevent split-brain inventory conflicts.
5. **LAN Transport Security**:
   - Local LAN mode uses plain HTTP on a trusted private booth network, protected by individual RBAC staff accounts, optional `AGRY_LAN_PIN`, and a remote cleartext HTTP guard (`426` on public hostnames). Do not expose local port `8787` directly to the public internet without a TLS-terminating reverse proxy.
6. **Philippine BIR POS Accreditation**:
   - Agry is not yet BIR-accredited and does not issue BIR Official Receipts / Sales Invoices. Formal BIR PTU/accreditation review is required prior to commercial tax-invoicing use in the Philippines.

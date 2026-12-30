# Known Issues & Limitations

## Verification Boundaries (`v1.0.0-rc.22`)
1. **Physical Windows Booth Hardware & Live Payment Terminal Validation Pending (Gate E — BLOCKED)**:
   - Pure-Go (`CGO_ENABLED=0`) ESC/POS thermal receipt printing (`winspool.drv`, TCP `:9100`, spool file, 58mm RP21 32-col & 80mm 42-col, synced Cashier + Packing Watermark slips), RJ11 cash drawer pulse, RS-232/USB-serial weighing scale reader (`kernel32.dll` `\\.\COMx`, TCP, file, simulator) with stability/freshness watchdog, UDP `:8788` LAN discovery beacon, and the runnable PowerShell HIL smoke kit (`scripts/windows-hil-smoke.ps1` + `docs/WINDOWS_HIL_RUNBOOK.md`) are implemented and verified in Linux/Windows CI.
   - Real physical booth execution of all 9 Windows HIL scenarios (`HIL-01`..`HIL-09`: physical thermal printer + RJ11 drawer, USB barcode scanner, physical COM/USB-serial weighing scale, multi-tablet Android Wi-Fi LAN soak, WAN unplug, physical AC power-pull recovery, physical Windows `--restore`, and live PayMongo/Maya/Xendit settlement) has **not yet been physically signed off in full**. Until signed off per `docs/WINDOWS_HIL_RUNBOOK.md`, releases remain **Test Candidates (`-rc.x`)**.
2. **One-Time Android Upgrade Transition from Pre-`v1.0.0-rc.22` CI APKs**:
   - Persistent GitHub Actions Android signing secrets (`AGRY_ANDROID_KEYSTORE_B64`, `AGRY_ANDROID_KEYSTORE_PASS`, `AGRY_ANDROID_KEY_ALIAS`; public cert SHA-256 `A0:4F:49:9A:91:EB:69:41:49:9D:E6:7A:E2:C3:82:B4:34:F6:C6:01:7C:59:76:1D:A9:FE:61:BF:8E:22:7C:06`, valid through 2054) are **configured and active starting with published release `v1.0.0-rc.22`**.
   - Devices running an older CI-built APK (`<= v1.0.0-rc.20`, signed with ephemeral per-run keys) require a **one-time uninstall** before installing `v1.0.0-rc.22`; all subsequent releases (`v1.0.0-rc.22 -> ... -> v1.0.0`) upgrade in place seamlessly without losing app preferences.
3. **Live Merchant Payment Gateway Keys (PayMongo / Maya / Xendit)**:
   - Both Go (`internal/payments/*`) and Cloudflare Worker (`worker/src/payments.ts`) implement provider-independent checkout sessions, dynamic QR, constant-time signed webhook verification (`PayMongo`, `Maya`, `Xendit`, `Sandbox`), idempotent webhook deduplication, refunds, and offline cash-only fallback.
   - Live settlement on the deployed Cloudflare Worker (`https://agry-pos.agridrivethru.workers.dev`) currently operates in free **Static Merchant QR Ph** mode until real merchant API keys (`AGRY_PAYMONGO_SECRET_KEY` + `AGRY_PAYMONGO_WEBHOOK_SECRET`, `AGRY_MAYA_*`, or `AGRY_XENDIT_*`) are added via `wrangler secret put`.

## Tracked Scope Limitations & Operational Notes
1. **Cloudflare Workers Peripheral Mode (By Design)**:
   - Cloudflare Workers (`https://agry-pos.agridrivethru.workers.dev`, D1 `agry-db`, migrations `0001`–`0006` LIVE) runs in `hardware_mode: "browser-only"` (Browser Print + USB keyboard-wedge barcode/scale). Direct ESC/POS raw spooling, RJ11 cash drawer kick, and COM/TCP serial weighing scales require the local Windows `agry.exe` POS server (`hardware_mode: "local-direct"`).
2. **Unsigned Windows Executable**:
   - `agry.exe` is not Authenticode code-signed (budget / free-first constraint). Windows SmartScreen may display "Windows protected your PC" on first run; operators verify `SHA256SUMS.txt` and click *More info -> Run anyway*.
3. **Single-Owner Local SQLite vs Optional Cloud Extension (By Design — `docs/API_CONTRACT.md`)**:
   - Local Windows LAN stations connect to one host PC running `agry.exe` (`local-sqlite-primary`). The optional Cloud Pre-Order Sync Bridge pulls online 4G pre-orders from Cloudflare D1 idempotently (`cloud-preorder:<id>`) and pushes booth status/catalog/QR/splash updates without multi-master split-brain replication.
4. **LAN Transport Security**:
   - Local booth Wi-Fi mode uses plain HTTP on a trusted private LAN, protected by individual RBAC staff accounts, optional `AGRY_LAN_PIN` (`X-Agry-Pin`), and a remote cleartext HTTP guard (`426` on public hostnames). Do not expose local port `8787` directly to the public internet without a TLS-terminating reverse proxy.
5. **Philippine BIR POS Accreditation**:
   - Agry is not yet BIR-accredited and does not issue BIR-accredited Official Receipts / Sales Invoices. Formal BIR PTU/accreditation review is required prior to commercial tax-invoicing use in the Philippines.

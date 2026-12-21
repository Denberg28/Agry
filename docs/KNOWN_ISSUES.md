# Known Issues & Limitations

## Verification Boundaries (`v0.4.0-rc.1`)
1. **Physical Windows Hardware Validation Pending (Gate E — BLOCKED)**:
   - Native Windows x64 compilation and `/api/v1/health` startup are verified on GitHub Actions `windows-latest`, and automated Go `-race` + Cloudflare Worker/D1 verification gates pass.
   - Real Windows 10/11 booth testing with a physical 80mm/58mm thermal printer, USB keyboard-wedge scale/barcode scanner, physical Android phones over booth Wi-Fi, and sudden power-pull recovery has not yet been performed on physical equipment. Until executed per `docs/TESTING.md` §3, releases remain **Test Candidates (`-rc.x`)**.
2. **Remote Cloudflare Production D1 Deploy Pending**:
   - Local `wrangler d1 migrations apply --local`, `wrangler deploy --dry-run`, and live local `wrangler dev` E2E checks pass; remote Cloudflare account deployment requires a real `database_id` in `wrangler.jsonc` and secrets (`AGRY_STAFF_PIN`, `AGRY_SESSION_SECRET`, `AGRY_ADMIN_PASSWORD`).

## Tracked Scope Limitations & Commercial Roadmap
1. **Payment Gateways Not Yet Integrated (Planned — Phase 2)**:
   - Payment methods (`CASH`, `EWALLET`, `CARD`, `VOUCHER`) are currently recorded manually at the cashier window; provider-independent online gateway adapters (PayMongo / Maya / Xendit with dynamic QR Ph, signed webhooks, and refund/reconciliation flows) are scheduled for Phase 2.
2. **Cashier Shifts, Cash Drawer Reconciliation & Supplier PO / Lot-Expiry Tracking (Planned — Phases 3–4)**:
   - Cashier shift open/close/variance, packing assignment, supplier master records, purchase orders, lot/expiry tracking, and spoilage/wastage workflows are scheduled for Phases 3 and 4.
3. **Unsigned Windows Executable**:
   - `agry.exe` is not Authenticode code-signed (budget / free-first constraint). Windows SmartScreen may show "Windows protected your PC" on first run; operators click *More info -> Run anyway* or verify the published `SHA256SUMS.txt`.
4. **Direct COM/USB Scale & Raw ESC/POS Spooler Drivers Not Bundled**:
   - Hardware interop currently uses universal OS-native mechanisms (keyboard-wedge `SKU*WEIGHT` input, Windows print dialog with `@media print` 80mm formatting, and `.txt` receipt export).
5. **Single-Owner Local SQLite vs Optional Cloud Extension**:
   - Local Windows LAN stations connect to one host PC running `agry.exe`. Multi-master bidirectional replication between local SQLite and Cloudflare D1 is intentionally not implemented to avoid silent split-brain inventory conflicts; Cloudflare Workers + D1 serves as an optional standalone cloud deployment.
6. **LAN Transport Security**:
   - Local LAN mode uses plain HTTP on a trusted private booth network, now protected by individual RBAC staff accounts, optional `AGRY_LAN_PIN`, and a remote cleartext HTTP guard (`426` on public hostnames). Do not expose local port `8787` directly to the public internet without a TLS-terminating reverse proxy.
7. **Philippine BIR POS Accreditation**:
   - Agry is not yet BIR-accredited and does not issue BIR Official Receipts / Sales Invoices. Formal BIR PTU/accreditation review is required prior to commercial tax-invoicing use in the Philippines.
